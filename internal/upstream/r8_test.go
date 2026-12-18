package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bounceServer: every odd request to /a redirects to /b, which redirects
// back to /a; the even one gets final(w, r).
func bounceServer(final http.HandlerFunc) *httptest.Server {
	hits := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/b" {
			http.Redirect(w, r, "/a", http.StatusFound)
			return
		}
		if hits++; hits%2 == 1 {
			http.Redirect(w, r, "/b", http.StatusFound)
			return
		}
		final(w, r)
	}))
}

// Item 19: a redirect that comes back to the URL asked for (A→B→A) is
// still a redirect: its 304 is re-asked unconditionally, its 200 carries
// no validators.
func TestBounceRedirect(t *testing.T) {
	srv := bounceServer(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified) // a 304 to anything
	})
	defer srv.Close()
	got, err := Fetch(context.Background(), srv.Client(), srv.URL+"/a", `"v1"`, "", 0)
	if err == nil || got.NotModified {
		t.Fatalf("bounced 304 accepted: %+v %v", got, err)
	}
}

func TestBounceRedirect200IsRedirected(t *testing.T) {
	srv := bounceServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte("Run `demo`.\n"))
	})
	defer srv.Close()
	got, err := Fetch(context.Background(), srv.Client(), srv.URL+"/a", "", "", 0)
	if err != nil || !got.Redirected || got.ETag != "" {
		t.Fatalf("redirected 200: %+v %v", got, err)
	}
}

// Item 19: redirects to anything but http(s) are refused.
func TestRedirectToOtherSchemeRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "ftp://example.com/SKILL.md")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	_, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "", 0)
	if !errors.Is(err, errBadRedirect) {
		t.Fatalf("ftp redirect: %v", err)
	}
}

// Item 13: only a missing lockfile is empty; anything malformed is an
// error naming the file.
func TestLockfileValidation(t *testing.T) {
	dir := t.TempDir()
	for i, body := range []string{
		`null`,
		`{}`,
		`{"skills":{}}`,
		`{"version":2,"skills":{}}`,
		`{"version":1,"skills":null}`,
		`{"version":1}`,
		`{"version":1,"skills":{},"extra":1}`,
		`[]`,
		`{"version":1,"skills":{"a":{"dest":"/x"}}}`,
		`{"version":1,"skills":{"a":{"url":"https://x.example/S.md"}}}`,
		`{"version":1,"skills":{"a":null}}`,
		`{"version":1,"version":1,"skills":{}}`,
		`{"version":1,"skills":{"a":{"url":"https://x.example/S.md","dest":"/x","URL":"https://y.example/"}}}`,
	} {
		p := filepath.Join(dir, "lock"+string(rune('a'+i))+".json")
		_ = os.WriteFile(p, []byte(body), 0o600)
		if _, err := LoadLockfile(p); err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v", body, err)
		}
	}
	if lf, err := LoadLockfile(filepath.Join(dir, "missing.json")); err != nil || len(lf.Skills) != 0 {
		t.Fatalf("missing lockfile: %v", err)
	}
	ok := filepath.Join(dir, "ok.json")
	_ = os.WriteFile(ok, []byte(`{"version":1,"skills":{"a":{"url":"https://x.example/S.md","dest":"/x","etag":"e"}}}`), 0o600)
	if lf, err := LoadLockfile(ok); err != nil || lf.Skills["a"].ETag != "e" {
		t.Fatalf("valid lockfile: %v", err)
	}
}
