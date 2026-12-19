package upstream

import (
	"bytes"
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
	"slices"
	"strings"
	"time"

	"github.com/novarii/sklint/internal/jsonx"
	"github.com/novarii/sklint/internal/markdown"
	"github.com/novarii/sklint/internal/redact"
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
	// Redirected: the content came from another URL than the one asked
	// for. Its validators belong to that URL, which may change next time.
	Redirected bool
}

func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// errBadRedirect marks a redirect Fetch refuses; retrying would not help.
var errBadRedirect = errors.New("bad redirect")

// checkLocation refuses a redirect whose Location can't be parsed before the
// client sees it: Go's own error for one quotes the raw header, which may
// carry a signed URL.
type checkLocation struct{ next http.RoundTripper }

func (t checkLocation) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode < 300 || resp.StatusCode > 399 {
		return resp, err
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		if _, perr := req.URL.Parse(loc); perr != nil {
			resp.Body.Close()
			return nil, errBadRedirect
		}
	}
	return resp, nil
}

func cmpOr(a, b http.RoundTripper) http.RoundTripper {
	if a != nil {
		return a
	}
	return b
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
		return FetchResult{}, fmt.Errorf("not an http(s) URL: %q", redact.URL(rawURL))
	}
	// Never follow a redirect from https down to plain http, or anywhere
	// but http(s). redirected records whether this attempt followed any
	// redirect, even one back to the URL asked for.
	var redirected bool
	c := *client
	c.Transport = checkLocation{cmpOr(client.Transport, http.DefaultTransport)}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		redirected = true
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return errBadRedirect
		}
		req.Header.Del("Referer") // a signed URL's query must not travel on
		// Validators belong to the URL asked for: another URL's 304 would
		// vouch for content it never served.
		req.Header.Del("If-None-Match")
		req.Header.Del("If-Modified-Since")
		if len(via) >= 10 {
			return errBadRedirect
		}
		for _, v := range via {
			if v.URL.Scheme == "https" && req.URL.Scheme != "https" {
				return errBadRedirect
			}
		}
		return nil
	}
	// fail wraps a transport error without its URL: Go's *url.Error carries
	// the full URL, query (a signed token) included. A refused redirect says
	// only that: its target may carry a token too.
	fail := func(err error) error {
		if errors.Is(err, errBadRedirect) {
			return fmt.Errorf("GET %s: %w", redact.URL(rawURL), errBadRedirect)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("GET %s: %w", redact.URL(rawURL), err)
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

		redirected = false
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
		case resp.StatusCode == http.StatusNotModified && conditional && redirected:
			// A 304 from a URL the validators don't belong to says
			// nothing: ask once more, unconditionally.
			etag, lastMod, conditional = "", "", false
			attempt--
			continue
		case resp.StatusCode == http.StatusNotModified && conditional:
			return FetchResult{NotModified: true, ETag: etag, LastModified: lastMod}, nil
		case resp.StatusCode == http.StatusOK:
			if len(body) > MaxSkillBytes {
				return FetchResult{}, fmt.Errorf("GET %s: larger than %d bytes; refusing", redact.URL(rawURL), MaxSkillBytes)
			}
			if t := strings.TrimPrefix(string(body), "\ufeff"); strings.TrimSpace(t) == "" {
				return FetchResult{}, fmt.Errorf("GET %s: empty body; refusing", redact.URL(rawURL))
			} else if len(markdown.Split(t)) == 0 {
				return FetchResult{}, fmt.Errorf("GET %s: upstream has no content; refusing", redact.URL(rawURL))
			}
			if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(ct, "text/html") {
				return FetchResult{}, fmt.Errorf("GET %s returned an HTML page, not markdown (use the raw file URL)", redact.URL(rawURL))
			}
			txt := string(body)
			if redirected {
				// The validators belong to wherever it redirected this time.
				return FetchResult{Content: txt, SHA256: SHA256Hex(txt), Redirected: true}, nil
			}
			return FetchResult{
				Content:      txt,
				ETag:         resp.Header.Get("ETag"),
				LastModified: resp.Header.Get("Last-Modified"),
				SHA256:       SHA256Hex(txt),
			}, nil
		}
		lastErr = fmt.Errorf("GET %s -> HTTP %d", redact.URL(rawURL), resp.StatusCode)
		if resp.StatusCode < 500 && resp.StatusCode != 429 && resp.StatusCode != 408 {
			return FetchResult{}, lastErr
		}
	}
	return FetchResult{}, lastErr
}

// RealPath is the file a write to path must replace: a symlink's target, so
// the link survives (a lockfile or skill kept in a dotfiles repo), or path
// itself when nothing exists there yet. A broken symlink is refused: an
// atomic write would replace the link with a plain file.
func RealPath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		return real, nil
	}
	if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a broken symlink; refusing to replace it", path)
	}
	return path, nil // doesn't exist yet
}

// regularOrMissing refuses an existing path (after symlinks) that is not a
// regular file: a FIFO would block a read, a device or directory is no
// lockfile or skill.
func regularOrMissing(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, lerr := os.Lstat(path); lerr == nil {
				return fmt.Errorf("%s is a broken symlink; refusing", path)
			}
			return nil
		}
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; refusing", path)
	}
	return nil
}

// CheckRegular is regularOrMissing for callers outside the package.
func CheckRegular(path string) error { return regularOrMissing(path) }

func LoadLockfile(path string) (*Lockfile, error) {
	path, err := RealPath(path)
	if err != nil {
		return nil, err
	}
	if err := regularOrMissing(path); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &Lockfile{Version: 1, Skills: map[string]LockEntry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	lf, err := parseLockfile(raw)
	if err != nil {
		return nil, fmt.Errorf("lockfile %s: %w", path, err)
	}
	return lf, nil
}

// parseLockfile decodes a lockfile strictly: one object with version 1 and
// a skills object (no other keys, none repeated), each entry naming its
// URL and destination. Anything else is an error, never an empty lockfile.
func parseLockfile(raw []byte) (*Lockfile, error) {
	if err := jsonx.UniqueKeys(raw); err != nil {
		return nil, err
	}
	var top struct {
		Version *int                  `json:"version"`
		Skills  map[string]*LockEntry `json:"skills"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&top); err != nil {
		return nil, err
	}
	switch {
	case bytes.Equal(bytes.TrimSpace(raw), []byte("null")):
		return nil, errors.New("is null")
	case top.Version == nil || *top.Version != 1:
		return nil, errors.New("missing or unsupported version (want 1)")
	case top.Skills == nil:
		return nil, errors.New("missing skills")
	}
	lf := &Lockfile{Version: 1, Skills: make(map[string]LockEntry, len(top.Skills))}
	for n, e := range top.Skills {
		if e == nil || e.URL == "" || e.Dest == "" {
			return nil, fmt.Errorf("entry %q lacks a url or dest", n)
		}
		lf.Skills[n] = *e
	}
	return lf, nil
}

func SaveLockfile(path string, lf *Lockfile) error {
	path, err := RealPath(path)
	if err != nil {
		return err
	}
	if err := regularOrMissing(path); err != nil {
		return err
	}
	out := *lf
	if out.Skills == nil {
		out.Skills = map[string]LockEntry{} // `null` would not load back
	}
	raw, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	// Never write a lockfile the next run could not read (two names equal
	// but for case are one key to the reader).
	if _, err := parseLockfile(raw); err != nil {
		return fmt.Errorf("refusing to save lockfile %s: it would not load back: %w", path, err)
	}
	// Private: tracked URLs can carry access tokens. Always 0600, even if
	// an older file was more open.
	return writeAtomicMode(path, append(raw, '\n'), 0o600, false)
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
	if err := CheckLockfilePaths(path); err != nil {
		return nil, err
	}
	real, _ := RealPath(path)
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		return nil, err
	}
	return lockFile(LockFilePath(path), 30*time.Second)
}

// LockFilePath is the file LockLockfile locks for the lockfile at path:
// next to the file a symlinked lockfile points at. (A broken link: next to
// the link, though LockLockfile refuses it.)
func LockFilePath(path string) string {
	if real, err := RealPath(path); err == nil {
		path = real
	}
	return path + ".lock"
}

// regularNoSymlinkOrMissing refuses an existing path that is a symlink or not
// a regular file, without following symlinks.
func regularNoSymlinkOrMissing(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; refusing", path)
	}
	return nil
}

// CheckLockfilePaths is LockLockfile's side-effect-free preflight: the
// lockfile must be a regular file or missing (following a dotfiles symlink),
// and its .lock companion must be a regular file or missing and never a symlink.
func CheckLockfilePaths(path string) error {
	real, err := RealPath(path)
	if err != nil {
		return err
	}
	if err := regularOrMissing(real); err != nil {
		return err
	}
	return regularNoSymlinkOrMissing(LockFilePath(path))
}

// ExpandPath expands a leading ~ or ~/ to the home directory. The rest is
// attached as written, never cleaned: `..` after a symlink must go up from
// the link's target (as the shell's own expansion does), which only the
// filesystem can resolve.
func ExpandPath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return strings.TrimRight(home, `/\`) + string(filepath.Separator) + p[2:]
		}
	}
	return p
}

// HasDotDot reports whether p has a `..` component.
func HasDotDot(p string) bool {
	return slices.Contains(strings.FieldsFunc(p, isSep), "..")
}

func isSep(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) }

// Canonical is p's real path: walked one component at a time, each
// existing one resolved through its symlinks before the next applies, so
// `..` after a symlink goes up from the link's target, as the OS does.
// What doesn't exist yet is attached as written.
func Canonical(p string) string {
	p = ExpandPath(p)
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return filepath.Clean(p)
		}
		p = wd + string(filepath.Separator) + p // not Join: it would collapse `..`
	}
	vol := filepath.VolumeName(p)
	cur := vol + string(filepath.Separator)
	parts := strings.FieldsFunc(p[len(vol):], isSep)
	for i, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		if _, err := os.Lstat(next); err != nil {
			return filepath.Join(append([]string{cur}, parts[i:]...)...)
		}
		if r, err := filepath.EvalSymlinks(next); err == nil {
			next = r
		}
		cur = next
	}
	return cur
}
