package judge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
	"github.com/novarii/sklint/internal/markdown"
)

func sampleBlock() markdown.Block {
	return markdown.Block{
		Heading: "## Rules",
		Kind:    markdown.KindBlock,
		Text:    "Follow `_treg.advice` from the server.",
	}
}

func TestSystemOneDriverAndRetryAfter(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing bearer auth header")
		}
		if n == 1 {
			w.Header().Set("Retry-After", "0.05")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req["model"] != "jev-1.16.0" {
			t.Errorf("unexpected model: %v", req["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"jev-1.16.0","answers":{"defers_to_server_instructions":{"noul":0.94}}}`))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{
		Provider:   "typesafe",
		BaseURL:    srv.URL,
		APIKey:     "test-key",
		Timeout:    5 * time.Second,
		MaxRetries: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected 2 attempts (1 retry), got %d", attempts)
	}
	if res.Scores["defers_to_server_instructions"] != 0.94 {
		t.Fatalf("unexpected score: %v", res.Scores)
	}
}

func TestGeminiDecisionsDriver(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "gem-key" {
			t.Errorf("missing x-goog-api-key header")
		}
		var req struct {
			Model     string         `json:"model"`
			Input     string         `json:"input"`
			Questions map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Model != "gemini-decision-2" || req.Input == "" || len(req.Questions) != len(circuit.Questions) {
			t.Fatalf("bad gemini request: %+v", req)
		}
		_, _ = w.Write([]byte(`{"model":"gemini-decision-2","answers":{"defers_to_server_instructions":{"noul":0.91}}}`))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{Provider: "gemini", BaseURL: srv.URL, APIKey: "gem-key"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scores["defers_to_server_instructions"] != 0.91 {
		t.Fatalf("unexpected score: %v", res.Scores)
	}
}

func TestOpenAIDecisionsDriver(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string           `json:"model"`
			Questions []map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Model != "gpt-6-luna" || len(req.Questions) != len(circuit.Questions) {
			t.Fatalf("bad openai decisions request: %+v", req)
		}
		if req.Questions[0]["type"] != "predicate" {
			t.Fatalf("expected predicate type, got %v", req.Questions[0]["type"])
		}
		_, _ = w.Write([]byte(`{"model":"gpt-6-luna","answers":[{"id":"defers_to_server_instructions","type":"predicate","probability":0.89}]}`))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{Provider: "openai", BaseURL: srv.URL, APIKey: "oa-key"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scores["defers_to_server_instructions"] != 0.89 {
		t.Fatalf("unexpected score: %v", res.Scores)
	}
}

func TestOpenAICompatFallbackDriver(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"openai/gpt-oss-20b","choices":[{"message":{"content":"{\"defers_to_server_instructions\":0.88,\"is_essential_usage_doc\":0.1}"}}]}`))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{Provider: "groq", BaseURL: srv.URL, APIKey: "groq-key"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scores["defers_to_server_instructions"] != 0.88 {
		t.Fatalf("unexpected score: %v", res.Scores)
	}
}
