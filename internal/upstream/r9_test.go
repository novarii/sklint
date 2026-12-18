package upstream

import (
	"os"
	"path/filepath"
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
