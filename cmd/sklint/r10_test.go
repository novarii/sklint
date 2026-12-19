package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/novarii/sklint/internal/upstream"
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

// Item 6: with the lockfile a symlink, its lock sits next to the target;
// outputs there collide, before any judging.
func TestSymlinkedLockfileLockCollides(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("SKLINT_LOCKFILE", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("SKLINT_CACHE_DIR", filepath.Join(home, "cache"))
	other := filepath.Join(home, "other")
	_ = os.MkdirAll(other, 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".config", "sklint"), 0o755)
	_ = os.WriteFile(filepath.Join(other, "lock.json"), []byte(`{"version":1,"skills":{}}`), 0o600)
	if err := os.Symlink(filepath.Join(other, "lock.json"), filepath.Join(home, ".config", "sklint", "lock.json")); err != nil {
		t.Fatal(err)
	}
	if got := defaultLockfile(); got != filepath.Join(home, ".config", "sklint", "lock.json") {
		t.Fatalf("default lockfile %s", got)
	}
	lockLock := filepath.Join(other, "lock.json.lock")
	in := filepath.Join(home, "x.md")
	_ = os.WriteFile(in, []byte("Run.\n"), 0o644)
	var hits int32
	js := countingJudge(t, &hits, nil)
	defer js.Close()
	up := upstreamServing("Run `demo`.\n")
	defer up.Close()
	flags := []string{"--provider", "typesafe", "--base-url", js.URL, "--api-key", "k", "--retries", "0"}
	for name, run := range map[string]func() error{
		"strip -o":      func() error { return runLint(append([]string{"-o", lockLock, in}, flags...), true) },
		"lint --html":   func() error { return runLint(append([]string{"--html", lockLock, in}, flags...), false) },
		"pull -o":       func() error { return runPull(append([]string{up.URL + "/SKILL.md", "-o", lockLock}, flags...)) },
		"update --html": func() error { return runUpdate(append([]string{"--html", lockLock}, flags...)) },
	} {
		var err error
		captureStderr(t, func() { captureStdout(t, func() { err = run() }) })
		if err == nil || !strings.Contains(err.Error(), "same file") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if hits != 0 {
		t.Fatalf("judged %d", hits)
	}
	if b, err := os.ReadFile(lockLock); err == nil && len(b) > 0 {
		t.Fatalf("lock file overwritten: %q", b)
	}
	// commitSkill's own re-check covers the lock too.
	_, err := commitSkill(skillCommit{
		lockPath: filepath.Join(home, ".config", "sklint", "lock.json"), name: "demo", dest: lockLock,
		content: "new\n", command: "pull", verify: func(*upstream.Lockfile) error { return nil },
	})
	if err == nil {
		t.Fatal("commitSkill wrote onto the lock file")
	}
}
