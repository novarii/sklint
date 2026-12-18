package upstream

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type LockEntry struct {
	URL            string `json:"url"`
	Dest           string `json:"dest"`
	ETag           string `json:"etag,omitempty"`
	LastModified   string `json:"last_modified,omitempty"`
	UpstreamSHA256 string `json:"upstream_sha256"`
	CleanSHA256    string `json:"clean_sha256"`
	// Policy fingerprints how the clean copy was made (mode, question set,
	// provider, model); a change means the upstream must be re-judged.
	Policy    string `json:"policy,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

type Lockfile struct {
	Version int                  `json:"version"`
	Skills  map[string]LockEntry `json:"skills"`
}

type FetchResult struct {
	Content      string
	NotModified  bool
	ETag         string
	LastModified string
	SHA256       string
}

func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// MaxSkillBytes caps an upstream SKILL.md; anything larger is refused, never truncated.
const MaxSkillBytes = 5 << 20

// Fetch downloads an upstream SKILL.md with retries, a size cap and optional
// ETag/Last-Modified. It only accepts a complete 200 response with a non-empty
// text body (or 304 when it asked conditionally).
func Fetch(ctx context.Context, client *http.Client, rawURL, etag, lastMod string, maxRetries int) (FetchResult, error) {
	if maxRetries < 0 {
		maxRetries = 0
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return FetchResult{}, fmt.Errorf("not an http(s) URL: %q", rawURL)
	}
	// Never follow a redirect from https down to plain http.
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		for _, v := range via {
			if v.URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect from https to %s", req.URL.Redacted())
			}
		}
		return nil
	}
	conditional := etag != "" || lastMod != ""
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			t := time.NewTimer(time.Duration(300<<min(attempt-1, 5)) * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return FetchResult{}, ctx.Err()
			case <-t.C:
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return FetchResult{}, err
		}
		req.Header.Set("User-Agent", "sklint/0.1")
		req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, */*;q=0.1")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		if lastMod != "" {
			req.Header.Set("If-Modified-Since", lastMod)
		}

		resp, err := c.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return FetchResult{}, ctx.Err()
			}
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxSkillBytes+1))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		switch {
		case resp.StatusCode == http.StatusNotModified && conditional:
			return FetchResult{NotModified: true, ETag: etag, LastModified: lastMod}, nil
		case resp.StatusCode == http.StatusOK:
			if len(body) > MaxSkillBytes {
				return FetchResult{}, fmt.Errorf("GET %s: larger than %d bytes; refusing", rawURL, MaxSkillBytes)
			}
			if strings.TrimSpace(string(body)) == "" {
				return FetchResult{}, fmt.Errorf("GET %s: empty body; refusing", rawURL)
			}
			if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(ct, "text/html") {
				return FetchResult{}, fmt.Errorf("GET %s returned an HTML page, not markdown (use the raw file URL)", rawURL)
			}
			txt := string(body)
			return FetchResult{
				Content:      txt,
				ETag:         resp.Header.Get("ETag"),
				LastModified: resp.Header.Get("Last-Modified"),
				SHA256:       SHA256Hex(txt),
			}, nil
		}
		lastErr = fmt.Errorf("GET %s -> HTTP %d", rawURL, resp.StatusCode)
		if resp.StatusCode < 500 && resp.StatusCode != 429 && resp.StatusCode != 408 {
			return FetchResult{}, lastErr
		}
	}
	return FetchResult{}, lastErr
}

func LoadLockfile(path string) (*Lockfile, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &Lockfile{Version: 1, Skills: map[string]LockEntry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var lf Lockfile
	if err := json.Unmarshal(raw, &lf); err != nil {
		return nil, err
	}
	if lf.Skills == nil {
		lf.Skills = map[string]LockEntry{}
	}
	return &lf, nil
}

func SaveLockfile(path string, lf *Lockfile) error {
	raw, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(path, append(raw, '\n'))
}

// WriteAtomic writes data to a unique temporary file next to path and renames
// it into place, so a reader never sees a partial file. An existing file's
// permissions are kept.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(mode)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LockLockfile takes an exclusive, cross-process lock on the lockfile for a
// short read-modify-write and returns its release. The lock file names its
// owner (pid and a random token); it is only broken when that process is
// gone, and released only by its owner.
func LockLockfile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	lock := path + ".lock"
	var tok [8]byte
	_, _ = rand.Read(tok[:])
	me := fmt.Sprintf("%d %s", os.Getpid(), hex.EncodeToString(tok[:]))
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, werr := f.WriteString(me)
			f.Close()
			if werr != nil {
				os.Remove(lock)
				return nil, werr
			}
			return func() {
				if b, err := os.ReadFile(lock); err == nil && string(b) == me {
					os.Remove(lock)
				}
			}, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if b, rerr := os.ReadFile(lock); rerr == nil {
			var pid int
			if _, serr := fmt.Sscanf(string(b), "%d", &pid); serr == nil && pid > 0 && !processAlive(pid) {
				os.Remove(lock) // its owner is gone
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lockfile %s is locked by another sklint run (remove %s if none is running)", path, lock)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func ExpandPath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
