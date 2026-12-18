package upstream

import (
	"context"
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

// errBadRedirect marks a redirect Fetch refuses; retrying would not help.
var errBadRedirect = errors.New("bad redirect")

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
		return FetchResult{}, fmt.Errorf("not an http(s) URL: %q", Redact(rawURL))
	}
	// Never follow a redirect from https down to plain http.
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		req.Header.Del("Referer") // a signed URL's query must not travel on
		if len(via) >= 10 {
			return fmt.Errorf("%w: too many redirects", errBadRedirect)
		}
		for _, v := range via {
			if v.URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("%w: refusing redirect from https to %s", errBadRedirect, Redact(req.URL.String()))
			}
		}
		return nil
	}
	// fail wraps a transport error without its URL: Go's *url.Error carries
	// the full URL, query (a signed token) included.
	fail := func(err error) error {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("GET %s: %w", Redact(rawURL), err)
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
			return FetchResult{}, fail(err)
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
			if errors.Is(err, errBadRedirect) {
				return FetchResult{}, fail(err) // permanent: retrying won't help
			}
			lastErr = fail(err)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxSkillBytes+1))
		resp.Body.Close()
		if readErr != nil {
			lastErr = fail(readErr)
			continue
		}
		switch {
		case resp.StatusCode == http.StatusNotModified && conditional:
			return FetchResult{NotModified: true, ETag: etag, LastModified: lastMod}, nil
		case resp.StatusCode == http.StatusOK:
			if len(body) > MaxSkillBytes {
				return FetchResult{}, fmt.Errorf("GET %s: larger than %d bytes; refusing", Redact(rawURL), MaxSkillBytes)
			}
			if strings.TrimSpace(string(body)) == "" {
				return FetchResult{}, fmt.Errorf("GET %s: empty body; refusing", Redact(rawURL))
			}
			if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(ct, "text/html") {
				return FetchResult{}, fmt.Errorf("GET %s returned an HTML page, not markdown (use the raw file URL)", Redact(rawURL))
			}
			txt := string(body)
			return FetchResult{
				Content:      txt,
				ETag:         resp.Header.Get("ETag"),
				LastModified: resp.Header.Get("Last-Modified"),
				SHA256:       SHA256Hex(txt),
			}, nil
		}
		lastErr = fmt.Errorf("GET %s -> HTTP %d", Redact(rawURL), resp.StatusCode)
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
	// Private: tracked URLs can carry access tokens. Always 0600, even if
	// an older file was more open.
	return writeAtomicMode(path, append(raw, '\n'), 0o600, false)
}

// Redact hides a URL's password, query and fragment for reports and messages.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		// Unparseable: keep only what precedes any credentials, query or
		// fragment, never the raw string.
		cut := raw
		if i := strings.IndexAny(cut, "?#"); i >= 0 {
			cut = cut[:i] + "?…"
		}
		if i := strings.Index(cut, "://"); i >= 0 {
			if j := strings.LastIndex(cut, "@"); j > i {
				cut = cut[:i+3] + "…@" + cut[j+1:]
			}
		}
		return cut
	}
	if u.RawQuery != "" || u.ForceQuery {
		u.RawQuery = "…"
	}
	u.Fragment, u.RawFragment = "", ""
	return u.Redacted()
}

// WriteAtomic writes data to a unique temporary file next to path and renames
// it into place, so a reader never sees a partial file. An existing file's
// permissions are kept.
func WriteAtomic(path string, data []byte) error {
	return writeAtomicMode(path, data, 0o644, true)
}

// writeAtomicMode writes with mode, or with the existing file's mode when
// keepMode is set and the file exists.
func writeAtomicMode(path string, data []byte, mode os.FileMode, keepMode bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if fi, err := os.Stat(path); err == nil && keepMode {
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
// short read-modify-write and returns its release. On Unix it is an OS
// advisory lock (flock), released by the kernel if the process dies.
func LockLockfile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return lockFile(path+".lock", 30*time.Second)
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
