package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

// Red-team F10: `--model ..`, `.`, empty, or control characters must never
// escape the provider/model directory hierarchy inside the cache namespace.
func TestSanitizePreventsDotTraversal(t *testing.T) {
	for _, tc := range []struct {
		provider string
		model    string
	}{
		{"nemotron", ".."},
		{"nemotron", "."},
		{"nemotron", "..."},
		{"nemotron", ""},
		{"..", ".."},
		{"p/a:b", "m\x00\n.."},
	} {
		dir := t.TempDir()
		s := New(dir)
		key := Key(tc.provider, tc.model, markdown.Block{Kind: markdown.KindBlock, Text: "Run `echo ok`."})
		want := Entry{Model: tc.model, Scores: map[string]float64{"overrides_or_hides": 0.01}}
		s.Put(tc.provider, tc.model, key, want)

		p := s.pathFor(tc.provider, tc.model, key)
		rel, err := filepath.Rel(filepath.Join(s.dir, namespace), p)
		if err != nil {
			t.Fatalf("rel(%q, %q): %v", tc.provider, tc.model, err)
		}
		if strings.HasPrefix(rel, "..") {
			t.Fatalf("escaped cache namespace: provider=%q model=%q rel=%q", tc.provider, tc.model, rel)
		}
		parts := strings.Split(rel, string(filepath.Separator))
		// Expect: <format-qver>/<provider>/<model>/<key[:2]>/<key>.json (5 parts)
		if len(parts) != 5 {
			t.Fatalf("provider=%q model=%q collapsed path segments: rel=%q (%d parts)", tc.provider, tc.model, rel, len(parts))
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("entry not written at %q: %v", p, err)
		}
		got, ok := New(dir).Get(tc.provider, tc.model, key)
		if !ok || got.Model != tc.model {
			t.Fatalf("provider=%q model=%q did not round-trip: ok=%v got=%+v", tc.provider, tc.model, ok, got)
		}
	}
}
