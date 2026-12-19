//go:build unix

package main

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/novarii/sklint/internal/render"
	"github.com/novarii/sklint/internal/upstream"
)

// Item 14: a FIFO that appears at a destination after the upfront check is
// refused, never opened for a blocking read.
func TestFIFODestNeverBlocks(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "SKILL.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	in := filepath.Join(dir, "in.md")
	for name, run := range map[string]func() error{
		"commitSkill": func() error {
			_, err := commitSkill(skillCommit{
				lockPath: filepath.Join(dir, "lock.json"), name: "demo", dest: fifo, before: "",
				content: "new\n", command: "pull", verify: func(*upstream.Lockfile) error { return nil },
			})
			return err
		},
		"writeSanitized -o": func() error {
			return writeSanitized(sanitizedWrite{input: in, dest: fifo, shown: fifo}, render.Report{Input: "x\n", AfterMD: "x\n"})
		},
		"writeSanitized -w": func() error {
			return writeSanitized(sanitizedWrite{input: fifo, dest: fifo, shown: fifo, inPlace: true}, render.Report{Input: "x\n", AfterMD: "x\n"})
		},
		"fileDigest": func() error { _, err := fileDigest(fifo); return err },
	} {
		done := make(chan error, 1)
		go func() { done <- run() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: FIFO accepted", name)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: blocked on a FIFO", name)
		}
	}
}
