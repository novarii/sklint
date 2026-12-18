package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	os.Stdout = old
	return <-done
}

// writeLock writes a lockfile tracking the given name -> {url, dest}.
func writeLock(t *testing.T, path string, skills map[string][2]string) {
	t.Helper()
	var parts []string
	for n, v := range skills {
		parts = append(parts, `"`+n+`":{"url":"`+v[0]+`","dest":"`+filepath.ToSlash(v[1])+`"}`)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"skills":{`+strings.Join(parts, ",")+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateNeverLeaksSignedURL(t *testing.T) {
	js := judgeServer(t)
	defer js.Close()
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer notFound.Close()
	// A closed port: the connection is refused.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + l.Addr().String()
	l.Close()

	for _, base := range []string{notFound.URL, dead} {
		dir := t.TempDir()
		t.Setenv("SKLINT_CACHE_DIR", filepath.Join(dir, "cache"))
		lock := filepath.Join(dir, "lock.json")
		writeLock(t, lock, map[string][2]string{"demo": {base + "/SKILL.md?token=SECRET", filepath.Join(dir, "demo", "SKILL.md")}})
		var err error
		out := captureStdout(t, func() {
			err = runUpdate([]string{"--provider", "typesafe", "--base-url", js.URL, "--api-key", "k", "--lockfile", lock, "--retries", "0", "--json"})
		})
		if err == nil {
			t.Fatalf("%s: expected a failure", base)
		}
		if strings.Contains(out, "SECRET") || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("%s: token leaked:\n%s\n%v", base, out, err)
		}
		if !strings.Contains(out, `"source"`) {
			t.Fatalf("%s: no report: %s", base, out)
		}
	}
}
