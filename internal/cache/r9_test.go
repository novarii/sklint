package cache

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// Item 15c: SKLINT_CACHE_DIR is trimmed and ~ expanded like the lockfile's.
func TestDefaultDirTrimsAndExpands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for in, want := range map[string]string{
		"  /tmp/c  ": "/tmp/c",
		"~/c":        home + string(filepath.Separator) + "c",
		" ~/c\n":     home + string(filepath.Separator) + "c",
		"~":          home,
	} {
		t.Setenv("SKLINT_CACHE_DIR", in)
		if got := DefaultDir(); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// Item 15c: a panicking flight still releases its waiters.
func TestGroupDoReleasesOnPanic(t *testing.T) {
	var g Group
	func() {
		defer func() { _ = recover() }()
		_, _ = g.Do("k", func() (Entry, error) { panic("boom") })
	}()
	done := make(chan error, 1)
	go func() {
		_, err := g.Do("k", func() (Entry, error) { return Entry{}, errors.New("second") })
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "second" {
			t.Fatalf("second call: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a panicked flight left its key held")
	}
}
