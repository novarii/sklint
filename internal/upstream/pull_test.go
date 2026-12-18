package upstream

import (
	"os"
	"path/filepath"
	"runtime"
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
