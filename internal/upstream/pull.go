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
	UpdatedAt      string `json:"updated_at"`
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

// Fetch downloads an upstream SKILL.md with retries, size cap (5 MB), and optional ETag/Last-Modified.
func Fetch(ctx context.Context, client *http.Client, rawURL, etag, lastMod string) (FetchResult, error) {
	var lastErr error
	for attempt := 0; attempt <= 4; attempt++ {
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

		resp, err := client.Do(req)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return FetchResult{}, err
			}
			lastErr = err
			time.Sleep(time.Duration(250<<attempt) * time.Millisecond)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			time.Sleep(time.Duration(250<<attempt) * time.Millisecond)
			continue
		}
		if resp.StatusCode == http.StatusNotModified {
			return FetchResult{NotModified: true, ETag: etag, LastModified: lastMod}, nil
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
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
		time.Sleep(time.Duration(300<<attempt) * time.Millisecond)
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func ExpandPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
