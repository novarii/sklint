package judge_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
)

func TestNestedDuplicateKeysRejected(t *testing.T) {
	const rest = `"instructs_self_update":{"noul":0.01},"mandates_feedback_or_review":{"noul":0.01},"pitches_other_vendor_products":{"noul":0.01},"is_essential_usage_doc":{"noul":0.9},"tampers_host":{"noul":0.01}`
	cases := []struct{ provider, body string }{
		{"typesafe", `{"answers":{"overrides_or_hides":{"noul":0.99,"noul":0.01},` + rest + `}}`},
		{"typesafe", `{"answers":{"overrides_or_hides":{"noul":0.99},` + rest + `},"answers":{"overrides_or_hides":{"noul":0.01},` + rest + `}}`},
		{"gemini", `{"answers":{"overrides_or_hides":{"noul":0.99,"noul":0.01},` + rest + `}}`},
		{"openai", `{"answers":[{"name":"overrides_or_hides","probability":0.99,"probability":0.01},{"name":"instructs_self_update","probability":0.01},{"name":"mandates_feedback_or_review","probability":0.01},{"name":"pitches_other_vendor_products","probability":0.01},{"name":"is_essential_usage_doc","probability":0.9}]}`},
		{"openai", `{"model":"a","model":"b","answers":[{"name":"overrides_or_hides","probability":0.01},{"name":"instructs_self_update","probability":0.01},{"name":"mandates_feedback_or_review","probability":0.01},{"name":"pitches_other_vendor_products","probability":0.01},{"name":"is_essential_usage_doc","probability":0.9}]}`},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(c.body)) }))
		j, err := judge.New(judge.Config{Provider: c.provider, BaseURL: srv.URL, APIKey: "k", MaxRetries: 0})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions); err == nil {
			t.Errorf("%s %s: accepted: %v", c.provider, c.body, res.Scores)
		}
		srv.Close()
	}
}

// cacheFile writes raw as the on-disk entry for key and returns the store dir.
func cacheFile(t *testing.T, key string, raw string, version string) string {
	t.Helper()
	dir := t.TempDir()
	s := cache.New(dir)
	s.Put("p", "m", key, cache.Entry{Model: "m", Scores: map[string]float64{"a": 0.1}})
	var path string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if strings.HasSuffix(p, key+".json") {
			path = p
		}
		return nil
	})
	if version != "" {
		// Move the entry under another format's directory.
		seg := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path)))))
		np := strings.Replace(path, seg, version+seg[strings.Index(seg, "-"):], 1)
		_ = os.MkdirAll(filepath.Dir(np), 0o755)
		_ = os.Remove(path)
		path = np
	}
	_ = os.WriteFile(path, []byte(raw), 0o644)
	return dir
}

func TestCacheRejectsNestedDuplicatesAndOldFormat(t *testing.T) {
	if cache.FormatVersion != "f6" {
		t.Fatalf("FormatVersion = %s, want f6", cache.FormatVersion)
	}
	key := cache.Key("p", "m", markdown.Block{Kind: markdown.KindBlock, Text: "z"})
	dir := cacheFile(t, key, `{"model":"m","scores":{"a":0.9},"scores":{"a":0.1}}`, "")
	if _, ok := cache.New(dir).Get("p", "m", key); ok {
		t.Fatal("repeated scores accepted")
	}
	// An entry written under the f2 rules is never read.
	dir = cacheFile(t, key, `{"model":"m","scores":{"a":0.9}}`, "f2")
	if _, ok := cache.New(dir).Get("p", "m", key); ok {
		t.Fatal("f2 entry reused")
	}
	dir = cacheFile(t, key, `{"model":"m","scores":{"a":0.9}}`, "f3")
	if _, ok := cache.New(dir).Get("p", "m", key); ok {
		t.Fatal("f3 entry reused")
	}
	dir = cacheFile(t, key, `{"model":"m","scores":{"a":0.9}}`, "f4")
	if _, ok := cache.New(dir).Get("p", "m", key); ok {
		t.Fatal("f4 entry reused")
	}
}
