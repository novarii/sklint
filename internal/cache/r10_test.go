package cache

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

// Item 9: a cache root with `..` after a symlink is the directory the OS
// resolves (up from the link's target), for reads, writes and clear alike.
func TestCacheRootDotDotAfterSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	_ = os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "link") + string(filepath.Separator) + ".." + string(filepath.Separator) + "cache"
	s := New(root)
	key := Key("p", "m", markdown.Block{Text: "x"})
	s.Put("p", "m", key, Entry{Model: "m", Scores: map[string]float64{"a": 0.5}})
	physical := filepath.Join(dir, "real", "cache", namespace)
	if _, err := os.Stat(physical); err != nil {
		t.Fatalf("not written under the physical root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache")); err == nil {
		t.Fatal("written under the lexical root")
	}
	if _, ok := New(root).Get("p", "m", key); !ok {
		t.Fatal("not read back")
	}
	// A foreign namespace under the lexical root is never cleared.
	foreign := filepath.Join(dir, "cache", namespace, "keep")
	_ = os.MkdirAll(foreign, 0o755)
	if err := New(root).Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(physical); err == nil {
		t.Fatal("physical cache not cleared")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("cleared the lexical path")
	}
}
