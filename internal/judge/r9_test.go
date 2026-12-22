package judge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
)

// Item 14a: a present but empty "nouls" next to full "answers" disagrees.
func TestEmptyNoulsNextToAnswersRefused(t *testing.T) {
	const full = `{"overrides_or_hides":{"noul":0.01},"instructs_self_update":{"noul":0.01},"mandates_feedback_or_review":{"noul":0.01},"pitches_other_vendor_products":{"noul":0.01},"is_essential_usage_doc":{"noul":0.9},"tampers_host":{"noul":0.01}}`
	for body, ok := range map[string]bool{
		`{"answers":` + full + `,"nouls":{}}`:   false,
		`{"answers":` + full + `,"nouls":null}`: false,
		`{"answers":{},"nouls":` + full + `}`:   false,
		`{"answers":` + full + `}`:              true,
		`{"nouls":` + full + `}`:                true,
	} {
		err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
		if (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Item 14b: a key that is a prefix of a longer one never leaves the
// longer one's suffix behind.
func TestRedactionLongestFirst(t *testing.T) {
	t.Setenv("GROQ_API_KEY", "SECRETKEY_LONGTAIL")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key SECRETKEY_LONGTAIL"}}`))
	}))
	defer srv.Close()
	j, err := judge.New(judge.Config{Provider: "typesafe", BaseURL: srv.URL, APIKey: "SECRETKEY", MaxRetries: 0})
	if err != nil {
		t.Fatal(err)
	}
	_, err = j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err == nil || strings.Contains(err.Error(), "LONGTAIL") || strings.Contains(err.Error(), "SECRETKEY") {
		t.Fatalf("leaked: %v", err)
	}
}

// Item 14c: unparseable structured output is never echoed back.
func TestCompatParseErrorDoesNotEchoContent(t *testing.T) {
	// Valid JSON, but not an object: it passes the key check, fails decoding.
	content := `["` + strings.Repeat("SKILLTEXT ", 500) + `"]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	}))
	defer srv.Close()
	j, err := judge.New(judge.Config{Provider: "groq", BaseURL: srv.URL, APIKey: "k", MaxRetries: 0})
	if err != nil {
		t.Fatal(err)
	}
	_, err = j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err == nil || strings.Contains(err.Error(), "SKILLTEXT") || len(err.Error()) > 300 {
		t.Fatalf("parse error: %v", err)
	}
}
