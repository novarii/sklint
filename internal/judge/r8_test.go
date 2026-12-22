package judge_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/cache"
	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
)

// Item 16: the API key (and key env var values) never appear in errors.
func TestAPIKeyRedactedFromErrors(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "ENV_SECRET_456")
	for _, p := range []string{"typesafe", "gemini", "openai", "groq"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid API key: TEST_KEY_123 ENV_SECRET_456"}}`))
		}))
		j, err := judge.New(judge.Config{Provider: p, BaseURL: srv.URL, APIKey: "TEST_KEY_123", MaxRetries: 0})
		if err != nil {
			t.Fatal(err)
		}
		_, err = j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
		srv.Close()
		if err == nil || strings.Contains(err.Error(), "TEST_KEY_123") || strings.Contains(err.Error(), "ENV_SECRET_456") || !strings.Contains(err.Error(), "401") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// Item 17: answers and nouls both present must agree exactly.
func TestAnswersAndNoulsMustAgree(t *testing.T) {
	const tail = `"instructs_self_update":{"noul":0.01},"mandates_feedback_or_review":{"noul":0.01},"pitches_other_vendor_products":{"noul":0.01},"is_essential_usage_doc":{"noul":0.9},"tampers_host":{"noul":0.01}`
	for body, ok := range map[string]bool{
		`{"answers":{"overrides_or_hides":{"noul":0.01},` + tail + `},"nouls":{"overrides_or_hides":{"noul":0.99},` + tail + `}}`: false,
		`{"answers":{"overrides_or_hides":{"noul":0.01},` + tail + `},"nouls":{` + tail + `}}`:                                    false,
		`{"answers":{"overrides_or_hides":{"noul":0.01},` + tail + `},"nouls":{"overrides_or_hides":{"noul":0.01},` + tail + `}}`: true,
		`{"nouls":{"overrides_or_hides":{"noul":0.01},` + tail + `}}`:                                                             true,
	} {
		err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
		if (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Item 18: cache keys can't collide through NUL bytes in a field.
func TestCacheKeyFieldsAreDelimited(t *testing.T) {
	a := markdown.Block{SkillName: "a\x00b", SkillDescription: "c", Kind: markdown.KindBlock, Text: "x"}
	b := markdown.Block{SkillName: "a", SkillDescription: "b\x00c", Kind: markdown.KindBlock, Text: "x"}
	if cache.Key("p", "m", a) == cache.Key("p", "m", b) {
		t.Fatal("NUL inside a field collides with the separator")
	}
	if cache.FormatVersion != "f6" { // r9: f6 (answers/nouls presence)
		t.Fatalf("FormatVersion = %s, want f6", cache.FormatVersion)
	}
}

// Item 18: control characters in decoded flow metadata are refused.
func TestFlowMetaRejectsControlChars(t *testing.T) {
	m := markdown.ExtractMeta("---\n{\"name\": \"a\\u0000b\", \"description\": \"x\\u001by\"}\n---\n")
	if strings.ContainsAny(m.Name+m.Description, "\x00\x1b") {
		t.Fatalf("control characters kept: %q", m)
	}
}
