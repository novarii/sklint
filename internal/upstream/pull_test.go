package upstream

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSaveLockfileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	p := filepath.Join(t.TempDir(), "lock.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveLockfile(p, &Lockfile{Version: 1}); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// Skill files keep their mode.
	s := filepath.Join(filepath.Dir(p), "SKILL.md")
	_ = os.WriteFile(s, []byte("x"), 0o640)
	if err := WriteAtomic(s, []byte("y")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(s); fi.Mode().Perm() != 0o640 {
		t.Fatalf("skill mode changed: %v", fi.Mode().Perm())
	}
}

func TestSymlinkedLockfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "lock.json")
	_ = os.MkdirAll(filepath.Dir(real), 0o755)
	_ = os.WriteFile(real, []byte(`{"version":1,"skills":{"a":{"url":"https://x.example/a","dest":"/a"}}}`), 0o600)
	link := filepath.Join(dir, "config", "lock.json")
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockLockfile(link)
	if err != nil {
		t.Fatal(err)
	}
	lf, err := LoadLockfile(link)
	if err != nil || len(lf.Skills) != 1 {
		t.Fatalf("load: %v %v", lf, err)
	}
	lf.Skills["b"] = LockEntry{URL: "https://x.example/b", Dest: "/b"}
	if err := SaveLockfile(link, lf); err != nil {
		t.Fatal(err)
	}
	unlock()
	if fi, _ := os.Lstat(link); fi == nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink replaced by a copy")
	}
	if b, _ := os.ReadFile(real); !strings.Contains(string(b), `"b"`) {
		t.Fatalf("real file not updated: %s", b)
	}
	// The lock sits next to the real file, so every path to it shares one lock.
	if _, err := os.Stat(real + ".lock"); err != nil {
		t.Fatal("lock not taken on the real file")
	}
	// A broken symlink is refused, never replaced.
	broken := filepath.Join(dir, "broken.json")
	_ = os.Symlink(filepath.Join(dir, "missing", "lock.json"), broken)
	if _, err := LoadLockfile(broken); err == nil {
		t.Error("load through a broken symlink")
	}
	if err := SaveLockfile(broken, &Lockfile{Version: 1}); err == nil {
		t.Error("save through a broken symlink")
	}
	if _, err := LockLockfile(broken); err == nil {
		t.Error("lock through a broken symlink")
	}
	if fi, _ := os.Lstat(broken); fi == nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("broken symlink replaced")
	}
}
