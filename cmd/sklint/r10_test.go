package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// skipUnreadable skips where a mode-0200 file can still be read (root,
// Windows).
func skipUnreadable(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced here")
	}
}

// Item 1: strip -o never replaces a destination it can't read, even with
// a result that would otherwise pass (empty input, empty output).
func TestStripOutputRefusesUnreadableDest(t *testing.T) {
	skipUnreadable(t)
	dir := t.TempDir()
	t.Setenv("SKLINT_CACHE_DIR", filepath.Join(dir, "cache"))
	in := filepath.Join(dir, "in.md")
	_ = os.WriteFile(in, nil, 0o644)
	out := filepath.Join(dir, "out.md")
	_ = os.WriteFile(out, []byte("Run `demo`.\n"), 0o644)
	if err := os.Chmod(out, 0o200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(out, 0o644) })
	js := judgeServer(t)
	defer js.Close()
	var err error
	captureStderr(t, func() {
		err = runLint(append([]string{"-o", out, in}, judgeFlags(js, filepath.Join(dir, "lock.json"))...), true)
	})
	if err == nil {
		t.Fatal("strip -o over an unreadable destination succeeded")
	}
	_ = os.Chmod(out, 0o644)
	if b, _ := os.ReadFile(out); string(b) != "Run `demo`.\n" {
		t.Fatalf("destination replaced: %q", b)
	}
}

// Item 1: every write path refuses an unreadable destination.
func TestWritePathsRefuseUnreadableDest(t *testing.T) {
	skipUnreadable(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "SKILL.md")
	_ = os.WriteFile(p, []byte("Run `demo`.\n"), 0o644)
	_ = os.Chmod(p, 0o200)
	t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
	if _, err := fileDigest(p); err == nil {
		t.Error("fileDigest: no error")
	}
	if err := checkInstall("", "", p); err == nil {
		t.Error("checkInstall: accepted")
	}
	if _, err := writeFileIfChanged(p, []byte("x\n")); err == nil {
		t.Error("writeFileIfChanged: wrote")
	}
	_ = os.Chmod(p, 0o644)
	if b, _ := os.ReadFile(p); string(b) != "Run `demo`.\n" {
		t.Fatalf("replaced: %q", b)
	}
	if d, err := fileDigest(filepath.Join(dir, "missing.md")); err != nil || d != "" {
		t.Errorf("missing file: %q %v", d, err)
	}
}

// digestOf is fileDigest for tests that only need the digest.
func digestOf(p string) string {
	d, _ := fileDigest(p)
	return d
}
