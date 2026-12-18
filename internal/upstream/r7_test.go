package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Item 17: validators never travel past a redirect, and a redirected 304
// is never taken as "unchanged".
func TestConditionalFetchAcrossRedirect(t *testing.T) {
	redirect := false
	alwaysNotModified := false
	var otherINM string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/SKILL.md" && redirect:
			http.Redirect(w, r, "/other/SKILL.md", http.StatusFound)
		case r.URL.Path == "/SKILL.md", r.URL.Path == "/other/SKILL.md":
			if r.URL.Path == "/other/SKILL.md" {
				otherINM = r.Header.Get("If-None-Match")
			}
			if alwaysNotModified || r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte("Run `demo`.\n"))
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	first, err := Fetch(ctx, srv.Client(), srv.URL+"/SKILL.md", "", "", 0)
	if err != nil || first.ETag != `"v1"` {
		t.Fatalf("direct: %+v %v", first, err)
	}
	redirect = true
	got, err := Fetch(ctx, srv.Client(), srv.URL+"/SKILL.md", first.ETag, "", 0)
	if err != nil || got.NotModified || otherINM != "" || !got.Redirected {
		t.Fatalf("redirected: %+v %v (If-None-Match sent on: %q)", got, err, otherINM)
	}
	// A target that answers 304 to anything is asked again unconditionally,
	// and its 304 then is no answer.
	alwaysNotModified = true
	if got, err := Fetch(ctx, srv.Client(), srv.URL+"/SKILL.md", first.ETag, "", 0); err == nil || got.NotModified {
		t.Fatalf("redirected 304 accepted: %+v %v", got, err)
	}
}

// Item 11: a body that is only a BOM and blanks is empty.
func TestFetchRefusesBOMOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("\ufeff\n \n"))
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "", 0); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("BOM-only body: %v", err)
	}
}
