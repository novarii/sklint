package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/upstream"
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

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stderr = old }()
	fn()
	w.Close()
	os.Stderr = old
	return <-done
}

func TestScanSymlinkPolicy(t *testing.T) {
	dir := t.TempDir()
	skills := filepath.Join(dir, "skills")
	mk := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Item 2: a SKILL.md linking elsewhere inside the scan root is skipped.
	mk(filepath.Join(skills, ".env"), "TOKEN=x\n")
	_ = os.MkdirAll(filepath.Join(skills, "evil"), 0o755)
	_ = os.Symlink(filepath.Join("..", ".env"), filepath.Join(skills, "evil", "SKILL.md"))
	// Item 3: broken asset links are ignored; a broken SKILL.md is not.
	mk(filepath.Join(skills, "ok", "SKILL.md"), "# ok\n")
	_ = os.Symlink(filepath.Join(dir, "nope"), filepath.Join(skills, "ok", "asset.png"))
	_ = os.MkdirAll(filepath.Join(skills, "ok", ".venv"), 0o755)
	_ = os.Symlink(filepath.Join(dir, "nope"), filepath.Join(skills, "ok", ".venv", "python"))
	_ = os.MkdirAll(filepath.Join(skills, "gone"), 0o755)
	_ = os.Symlink(filepath.Join(dir, "nope"), filepath.Join(skills, "gone", "skill.md"))
	_ = os.Symlink(filepath.Join(dir, "nope-dir"), filepath.Join(skills, "brokenlink"))
	// Item 4: a linked external skill dir is followed with a note, and its
	// own links that stay inside it are allowed.
	ext := filepath.Join(dir, "store", "ext")
	mk(filepath.Join(ext, "real", "SKILL.md"), "# ext\n")
	_ = os.Symlink(filepath.Join(ext, "real", "SKILL.md"), filepath.Join(ext, "SKILL.md"))
	_ = os.Symlink(ext, filepath.Join(skills, "ext"))
	// Reachable only through a directory link inside ext (.git is not walked).
	mk(filepath.Join(ext, ".git", "inner", "SKILL.md"), "# inner\n")
	_ = os.Symlink(filepath.Join(ext, ".git", "inner"), filepath.Join(ext, "inner"))

	var files, skipped []string
	var err error
	stderr := captureStderr(t, func() { files, skipped, err = resolveSkillFilesSkipped([]string{skills}) })
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(files, "\n")
	if strings.Contains(joined, "evil") {
		t.Fatalf("symlink to a file outside its skill dir scanned: %v", files)
	}
	if !strings.Contains(joined, filepath.Join("ok", "SKILL.md")) || !strings.Contains(joined, filepath.Join("ext", "SKILL.md")) || !strings.Contains(joined, filepath.Join("ext", "inner", "SKILL.md")) {
		t.Fatalf("missing skills: %v", files)
	}
	sk := strings.Join(skipped, "\n")
	if strings.Contains(sk, "asset.png") || strings.Contains(sk, "python") {
		t.Fatalf("asset link counted as a skipped skill: %v", skipped)
	}
	if !strings.Contains(sk, "skill.md") || !strings.Contains(sk, "brokenlink") || !strings.Contains(sk, "evil") || len(skipped) != 3 {
		t.Fatalf("skipped: %v", skipped)
	}
	if !strings.Contains(stderr, "sklint: following "+filepath.Join(skills, "ext")+" -> ") || !strings.Contains(stderr, "(outside the scanned directory)") {
		t.Fatalf("no follow note:\n%s", stderr)
	}
}

func TestLintRefusesOversizedFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", upstream.MaxSkillBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readSkillFile(p); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("got %v", err)
	}
	t.Setenv("SKLINT_CACHE_DIR", t.TempDir())
	var err error
	captureStdout(t, func() {
		err = runLint([]string{"--provider", "typesafe", "--api-key", "k", "--base-url", "http://127.0.0.1:1", p}, false)
	})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("lint accepted an oversized file: %v", err)
	}
}

func TestPolicyChangeForcesFullFetch(t *testing.T) {
	if circuit.SanitizerVersion == "s3" {
		t.Fatal("SanitizerVersion must move past s3 (hidden-character rules changed)")
	}
	js := judgeServer(t)
	defer js.Close()
	body := "---\nname: demo\ndescription: Demo.\n---\n\nRun `demo go`.\n"
	var conditional, full int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			atomic.AddInt32(&conditional, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		atomic.AddInt32(&full, 1)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(body))
	}))
	defer up.Close()
	dir := t.TempDir()
	t.Setenv("SKLINT_CACHE_DIR", filepath.Join(dir, "cache"))
	lock := filepath.Join(dir, "lock.json")
	common := []string{"--provider", "typesafe", "--base-url", js.URL, "--api-key", "k", "--lockfile", lock}
	captureStdout(t, func() {
		if err := runPull(append([]string{up.URL + "/SKILL.md", "-o", filepath.Join(dir, "demo", "SKILL.md")}, common...)); err != nil {
			t.Error(err)
		}
		// Same policy, same ETag: a conditional request.
		if err := runUpdate(common); err != nil {
			t.Error(err)
		}
	})
	if conditional != 1 || full != 1 {
		t.Fatalf("conditional=%d full=%d", conditional, full)
	}
	// An install made under an older sanitizer: re-fetched and re-judged.
	lf, _ := upstream.LoadLockfile(lock)
	e := lf.Skills["demo"]
	e.Policy = strings.Replace(e.Policy, "|"+circuit.SanitizerVersion+"|", "|s3|", 1)
	lf.Skills["demo"] = e
	_ = upstream.SaveLockfile(lock, lf)
	captureStdout(t, func() {
		if err := runUpdate(common); err != nil {
			t.Error(err)
		}
	})
	if conditional != 1 || full != 2 {
		t.Fatalf("policy change trusted the ETag: conditional=%d full=%d", conditional, full)
	}
	lf, _ = upstream.LoadLockfile(lock)
	if !strings.Contains(lf.Skills["demo"].Policy, "|"+circuit.SanitizerVersion+"|") {
		t.Fatalf("policy not refreshed: %s", lf.Skills["demo"].Policy)
	}
}
