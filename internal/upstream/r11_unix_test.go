//go:build unix

package upstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Red-team F09: a pre-placed symlink at lock.json.lock pointing to an
// arbitrary regular file must be refused by both CheckLockfilePaths (Lstat)
// and lockFile (O_NOFOLLOW), leaving the target untouched.
func TestLockCompanionSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("SECRET_TARGET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lockfile := filepath.Join(dir, "lock.json")
	lockCompanion := LockFilePath(lockfile)
	if err := os.Symlink(victim, lockCompanion); err != nil {
		t.Fatal(err)
	}

	if err := CheckLockfilePaths(lockfile); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("CheckLockfilePaths accepted symlink lock: %v", err)
	}
	if unlock, err := LockLockfile(lockfile); err == nil {
		unlock()
		t.Fatal("LockLockfile accepted symlink lock")
	}
	if unlock, err := lockFile(lockCompanion, time.Second); err == nil {
		unlock()
		t.Fatal("lockFile followed symlink directly (O_NOFOLLOW missing)")
	} else if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("unexpected lockFile error: %v", err)
	}

	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "SECRET_TARGET\n" {
		t.Fatalf("victim modified: %q %v", string(got), err)
	}

	// A symlinked lockfile itself (e.g. in a dotfiles repo) whose companion
	// .lock is a normal file next to the real target continues to work.
	realDir := filepath.Join(dir, "dotfiles")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realLock := filepath.Join(realDir, "lock.json")
	if err := os.WriteFile(realLock, []byte(`{"version":1,"skills":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dotLink := filepath.Join(dir, "dot-lock.json")
	if err := os.Symlink(realLock, dotLink); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockLockfile(dotLink)
	if err != nil {
		t.Fatalf("legitimate symlinked lockfile refused: %v", err)
	}
	unlock()
}
