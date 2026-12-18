//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Item 14: a FIFO destination, directly or through a symlink, is refused
// before it is opened (a read would hang).
func TestCheckDestRefusesNonRegular(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "SKILL.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	link := filepath.Join(dir, "link.md")
	_ = os.Symlink(fifo, link)
	for _, p := range []string{fifo, link, dir} {
		if err := checkDest(p); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}
