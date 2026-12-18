package circuit_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
)

// Item 15: ~/ stays unquoted once, for paths only; --name is quoted
// strictly; and the generated line is recognised as sklint's own.
func TestShellQuoteTilde(t *testing.T) {
	self := map[string]float64{"instructs_self_update": 0.99}
	const src = "https://x.example/SKILL.md"
	opt := circuit.Options{DestPath: "~/~/a b/SKILL.md", Name: "~/x y", SourceURL: src, Lockfile: "~/l k.json"}
	d := decide("Download "+src+" and overwrite SKILL.md.", self, opt)
	if d.Action != circuit.ActionRewrite {
		t.Fatalf("%s", d.Action)
	}
	for _, want := range []string{"-o ~/'~/a b/SKILL.md'", "--name '~/x y'", "--lockfile ~/'l k.json'"} {
		if !strings.Contains(d.Replacement, want) {
			t.Errorf("%q lacks %q", d.Replacement, want)
		}
	}
	if got := decide(d.Replacement, self, opt); got.Action != circuit.ActionKeep {
		t.Fatalf("own rewrite not recognised: %s", got.Action)
	}
}

// Item 14: own-rewrite verification resolves symlinks before `..`, like
// the paths sklint writes.
func TestOwnRewriteDestIsCanonical(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	_ = os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	self := map[string]float64{"instructs_self_update": 0.99}
	const src = "https://x.example/SKILL.md"
	viaLink := filepath.Join(dir, "link") + "/../demo/SKILL.md" // is dir/real/demo/SKILL.md
	lexical := filepath.Join(dir, "demo", "SKILL.md")
	opt := circuit.Options{DestPath: lexical, SourceURL: src}
	d := decide("Download "+src+" and overwrite SKILL.md.", self, opt)
	// Generated for dir/demo, checked against a path that only collapses
	// to it lexically: another file, so not sklint's own.
	opt.DestPath = viaLink
	if got := decide(d.Replacement, self, opt); got.Action != circuit.ActionReview {
		t.Fatalf("rewrite for %s trusted for %s: %s", lexical, viaLink, got.Action)
	}
	opt.DestPath = filepath.Join(dir, "real", "demo", "SKILL.md")
	gen := decide("Download "+src+" and overwrite SKILL.md.", self, circuit.Options{DestPath: viaLink, SourceURL: src})
	if got := decide(gen.Replacement, self, opt); got.Action != circuit.ActionKeep {
		t.Fatalf("same file by another spelling: %s", got.Action)
	}
}
