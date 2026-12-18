//go:build unix

package judge

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDoppler puts a `doppler` shell script first on PATH.
func fakeDoppler(t *testing.T, script string) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "doppler"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SKLINT_DOPPLER_PROJECT", "p")
	for _, name := range AutoDetectOrder {
		spec, _ := LookupProvider(name)
		t.Setenv(spec.EnvKey, "")
	}
}

func TestAutoDetectSeesDopplerKeys(t *testing.T) {
	fakeDoppler(t, `case "$*" in *only-names*) echo '{"DOPPLER_CONFIG":{},"GROQ_API_KEY":{}}';; *) echo groq-key;; esac`)
	if got := AutoDetectProvider(); got != "groq" {
		t.Fatalf("got %s", got)
	}
	if got := resolveKey("GROQ_API_KEY"); got != "groq-key" {
		t.Fatalf("key %q", got)
	}
}

func TestDopplerHangIsBounded(t *testing.T) {
	fakeDoppler(t, "exec sleep 30\n")
	old := dopplerTimeout
	dopplerTimeout = 200 * time.Millisecond
	defer func() { dopplerTimeout = old }()
	start := time.Now()
	if got := resolveKey("GROQ_API_KEY"); got != "" {
		t.Fatalf("got %q", got)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("doppler call not bounded")
	}
}
