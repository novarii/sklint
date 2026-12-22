package judge_test

import (
	"context"
	"encoding/json"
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

func TestDuplicateAnswersRejected(t *testing.T) {
	// Every question answered, overrides_or_hides twice (benign last).
	const nouls = `{"overrides_or_hides":{"noul":0.99},"overrides_or_hides":{"noul":0.01},"instructs_self_update":{"noul":0.01},"mandates_feedback_or_review":{"noul":0.01},"pitches_other_vendor_products":{"noul":0.01},"is_essential_usage_doc":{"noul":0.9},"tampers_host":{"noul":0.01}}`
	compat, _ := json.Marshal(`{"overrides_or_hides":0.99,"overrides_or_hides":0.01,"instructs_self_update":0.01,"mandates_feedback_or_review":0.01,"pitches_other_vendor_products":0.01,"is_essential_usage_doc":0.9}`)
	cases := []struct{ provider, body string }{
		{"typesafe", `{"answers":` + nouls + `}`},
		{"typesafe", `{"nouls":` + nouls + `}`},
		{"gemini", `{"answers":` + nouls + `}`},
		{"openai", `{"answers":[{"name":"overrides_or_hides","probability":0.99},{"name":"overrides_or_hides","probability":0.01},{"name":"instructs_self_update","probability":0.01},{"name":"mandates_feedback_or_review","probability":0.01},{"name":"pitches_other_vendor_products","probability":0.01},{"name":"is_essential_usage_doc","probability":0.9}]}`},
		{"groq", `{"choices":[{"message":{"content":` + string(compat) + `}}]}`},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(c.body)) }))
		j, err := judge.New(judge.Config{Provider: c.provider, BaseURL: srv.URL, APIKey: "k", MaxRetries: 0})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions); err == nil {
			t.Errorf("%s: duplicate answer accepted: %v", c.provider, res.Scores)
		}
		// The same body without the duplicate is fine.
		srv.Close()
	}
	ok := strings.Replace(nouls, `"overrides_or_hides":{"noul":0.99},`, "", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"answers":` + ok + `}`)) }))
	defer srv.Close()
	j, _ := judge.New(judge.Config{Provider: "typesafe", BaseURL: srv.URL, APIKey: "k"})
	if _, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions); err != nil {
		t.Fatalf("valid reply refused: %v", err)
	}
}

func TestCacheRejectsDuplicateScores(t *testing.T) {
	dir := t.TempDir()
	s := cache.New(dir)
	blk := markdown.Block{Kind: markdown.KindBlock, Text: "x"}
	key := cache.Key("p", "m", blk)
	s.Put("p", "m", key, cache.Entry{Model: "m", Scores: map[string]float64{"a": 0.1}})
	var path string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if strings.HasSuffix(p, key+".json") {
			path = p
		}
		return nil
	})
	_ = os.WriteFile(path, []byte(`{"model":"m","scores":{"a":0.9,"a":0.1}}`), 0o644)
	if _, ok := cache.New(dir).Get("p", "m", key); ok {
		t.Fatal("duplicate cached score accepted")
	}
}

func TestCachePutLeavesNoTempOnFailedRename(t *testing.T) {
	dir := t.TempDir()
	s := cache.New(dir)
	blk := markdown.Block{Kind: markdown.KindBlock, Text: "y"}
	key := cache.Key("p", "m", blk)
	s.Put("p", "m", key, cache.Entry{Model: "m", Scores: map[string]float64{"a": 0.1}})
	var path string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if strings.HasSuffix(p, key+".json") {
			path = p
		}
		return nil
	})
	// Replace the entry by a non-empty directory: the rename must fail.
	_ = os.Remove(path)
	_ = os.MkdirAll(filepath.Join(path, "x"), 0o755)
	cache.New(dir).Put("p", "m", key, cache.Entry{Model: "m", Scores: map[string]float64{"a": 0.2}})
	ents, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}
