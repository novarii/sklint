package upstream

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Item 1: SaveLockfile refuses a lockfile its own reader would reject.
func TestSaveLockfileRoundTrips(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock.json")
	e := LockEntry{URL: "https://x.example/SKILL.md", Dest: "/a/SKILL.md"}
	lf := &Lockfile{Version: 1, Skills: map[string]LockEntry{"Foo": e, "foo": e}}
	if err := SaveLockfile(p, lf); err == nil || !strings.Contains(err.Error(), "would not load back") {
		t.Fatalf("saved an unloadable lockfile: %v", err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("written")
	}
	delete(lf.Skills, "foo")
	if err := SaveLockfile(p, lf); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLockfile(p); err != nil || len(got.Skills) != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

// Item 2: ~/ is expanded without cleaning, so `..` after a symlink goes up
// from the link's target, as the shell's expansion would.
func TestExpandPathKeepsDotDotForSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	_ = os.MkdirAll(filepath.Join(home, "real", "sub"), 0o755)
	_ = os.Symlink(filepath.Join(home, "real", "sub"), filepath.Join(home, "link"))
	p := ExpandPath("~/link/../demo/SKILL.md")
	if !strings.Contains(p, "..") {
		t.Fatalf("ExpandPath cleaned the path: %q", p)
	}
	if got, want := Canonical("~/link/../demo/SKILL.md"), filepath.Join(home, "real", "demo", "SKILL.md"); got != want {
		t.Fatalf("Canonical: got %q, want %q", got, want)
	}
	if got := ExpandPath("~"); got != home {
		t.Fatalf("~: %q", got)
	}
	if got := ExpandPath("~/a/b"); got != home+string(filepath.Separator)+"a/b" {
		t.Fatalf("~/a/b: %q", got)
	}
}
