//go:build unix

package upstream

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Item 14: a lockfile that is a FIFO or directory, directly or through a
// symlink, is refused before it is opened.
func TestLockfileMustBeRegular(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	link := filepath.Join(dir, "link.json")
	_ = os.Symlink(fifo, link)
	sub := filepath.Join(dir, "sub.json")
	_ = os.Mkdir(sub, 0o755)
	for _, p := range []string{fifo, link, sub} {
		if _, err := LoadLockfile(p); err == nil {
			t.Errorf("load %s accepted", p)
		}
		if err := SaveLockfile(p, &Lockfile{Version: 1}); err == nil {
			t.Errorf("save %s accepted", p)
		}
		if unlock, err := LockLockfile(p); err == nil {
			unlock()
			t.Errorf("lock %s accepted", p)
		}
	}
}
