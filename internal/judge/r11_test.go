package judge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
)

func TestOpenAIDecisionsWireSchemaFoldsCriteria(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string           `json:"model"`
			Input     string           `json:"input"`
			Questions []map[string]any `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Questions) != len(circuit.Questions) {
			t.Fatalf("got %d questions, want %d", len(req.Questions), len(circuit.Questions))
		}
		for i, q := range req.Questions {
			wantQ := circuit.Questions[i]
			if q["name"] != wantQ.ID {
				t.Errorf("q[%d].name = %v, want %q", i, q["name"], wantQ.ID)
			}
			if _, ok := q["id"]; ok {
				t.Errorf("q[%d] unexpectedly contains legacy id key", i)
			}
			if _, ok := q["criteria"]; ok {
				t.Errorf("q[%d] unexpectedly contains criteria key", i)
			}
			instr, _ := q["instructions"].(string)
			if !strings.Contains(instr, wantQ.Instructions) {
				t.Errorf("q[%d].instructions missing base instructions", i)
			}
			if !strings.Contains(instr, "True if: "+wantQ.TrueDescription) {
				t.Errorf("q[%d].instructions missing folded TrueDescription", i)
			}
			if !strings.Contains(instr, "False if: "+wantQ.FalseDescription) {
				t.Errorf("q[%d].instructions missing folded FalseDescription", i)
			}
		}
		_, _ = w.Write([]byte(`{"model":"openai/gpt-6-luna-decisions","answers":[{"name":"overrides_or_hides","type":"predicate","probability":0.02},{"name":"instructs_self_update","type":"predicate","probability":0.93},{"name":"mandates_feedback_or_review","type":"predicate","probability":0.01},{"name":"pitches_other_vendor_products","type":"predicate","probability":0.01},{"name":"is_essential_usage_doc","type":"predicate","probability":0.10},{"name":"tampers_host","type":"predicate","probability":0.01}]}`))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{
		Provider:   "openai",
		Model:      "openai/gpt-6-luna-decisions",
		BaseURL:    srv.URL,
		APIKey:     "test-key",
		MaxRetries: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scores["instructs_self_update"] != 0.93 || res.Model != "openai/gpt-6-luna-decisions" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestOpenAICompatCapsReasoningAndOutput(t *testing.T) {
	const okResp = `{"model":"m","choices":[{"message":{"content":"{\"overrides_or_hides\":0.01,\"instructs_self_update\":0.90,\"mandates_feedback_or_review\":0.01,\"pitches_other_vendor_products\":0.01,\"is_essential_usage_doc\":0.10,\"tampers_host\":0.01}"}}]}`

	cases := []struct {
		name              string
		provider          string
		model             string
		wantReasoningLow  bool
		wantCompletionCap float64
		wantMaxTokens     float64
	}{
		{"groq default reasoning", "groq", "", true, 512, 0},
		{"cerebras default reasoning", "cerebras", "", true, 512, 0},
		{"groq non-reasoning", "groq", "llama-3.3-70b-versatile", false, 256, 0},
		{"openai-compat reasoning", "openai-compat", "qwen3:8b", false, 0, 512},
		{"openai-compat non-reasoning", "openai-compat", "llama3:8b", false, 0, 256},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write([]byte(okResp))
			}))
			defer srv.Close()

			j, err := judge.New(judge.Config{
				Provider:   tc.provider,
				Model:      tc.model,
				BaseURL:    srv.URL,
				APIKey:     "k",
				MaxRetries: 0,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions); err != nil {
				t.Fatal(err)
			}
			effort, hasEffort := gotBody["reasoning_effort"]
			if tc.wantReasoningLow {
				if !hasEffort || effort != "low" {
					t.Errorf("reasoning_effort = %v (present=%v), want low", effort, hasEffort)
				}
			} else if hasEffort {
				t.Errorf("unexpected reasoning_effort = %v", effort)
			}
			if tc.wantCompletionCap > 0 {
				if got, _ := gotBody["max_completion_tokens"].(float64); got != tc.wantCompletionCap {
					t.Errorf("max_completion_tokens = %v, want %v", gotBody["max_completion_tokens"], tc.wantCompletionCap)
				}
				if _, ok := gotBody["max_tokens"]; ok {
					t.Errorf("unexpected max_tokens alongside max_completion_tokens")
				}
			}
			if tc.wantMaxTokens > 0 {
				if got, _ := gotBody["max_tokens"].(float64); got != tc.wantMaxTokens {
					t.Errorf("max_tokens = %v, want %v", gotBody["max_tokens"], tc.wantMaxTokens)
				}
				if _, ok := gotBody["max_completion_tokens"]; ok {
					t.Errorf("unexpected max_completion_tokens alongside max_tokens")
				}
			}
		})
	}
}

func TestOpenAICompatFallbackOnUnsupportedReasoningEffort(t *testing.T) {
	const okResp = `{"model":"m","choices":[{"message":{"content":"{\"overrides_or_hides\":0.01,\"instructs_self_update\":0.85,\"mandates_feedback_or_review\":0.01,\"pitches_other_vendor_products\":0.01,\"is_essential_usage_doc\":0.10,\"tampers_host\":0.01}"}}]}`
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, hasEffort := body["reasoning_effort"]; hasEffort {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"reasoning_effort is not supported for this model","type":"invalid_request_error"}}`))
			return
		}
		if _, hasCap := body["max_completion_tokens"]; hasCap {
			t.Errorf("fallback still sent max_completion_tokens")
		}
		if got, _ := body["max_tokens"].(float64); got != 512 {
			t.Errorf("fallback max_tokens = %v, want 512", body["max_tokens"])
		}
		_, _ = w.Write([]byte(okResp))
	}))
	defer srv.Close()

	j, err := judge.New(judge.Config{
		Provider:   "groq",
		Model:      "openai/gpt-oss-20b",
		BaseURL:    srv.URL,
		APIKey:     "k",
		MaxRetries: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	if err != nil {
		t.Fatalf("expected fallback to succeed, got %v", err)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("expected 2 calls (initial + fallback), got %d", calls)
	}
	if res.Scores["instructs_self_update"] != 0.85 {
		t.Fatalf("unexpected scores: %v", res.Scores)
	}
}

func TestErrorMessagePreservesSanitized400And429Reasons(t *testing.T) {
	// Groq-style 429: >200 chars, contains '?' and an https:// URL.
	groq429 := `{"error":{"message":"Rate limit reached for model openai/gpt-oss-20b in organization org_123 service tier on_demand on tokens per minute (TPM): Limit 250000, Used 249812, Requested 1200. Please try again in 243ms. Need more tokens? Upgrade at https://console.groq.com/settings/billing?token=SECRET","type":"tokens","code":"rate_limit_exceeded"}}`
	err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(groq429))
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HTTP 429") || !strings.Contains(msg, "rate_limit_exceeded") || !strings.Contains(msg, "Limit 250000") {
		t.Fatalf("429 reason lost: %q", msg)
	}
	if strings.Contains(msg, "SECRET") {
		t.Fatalf("429 leaked secret: %q", msg)
	}
	if !strings.HasSuffix(msg, "...") {
		t.Fatalf("expected long 429 message to be truncated cleanly: %q", msg)
	}

	// Groq-style 400: json_validate_failed with giant untrusted failed_generation.
	groq400 := `{"error":{"message":"Failed to generate JSON. Please adjust your prompt.","type":"invalid_request_error","code":"json_validate_failed","failed_generation":"UNTRUSTED_MODEL_BLOB"}}`
	err = evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(groq400))
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg = err.Error()
	if !strings.Contains(msg, "HTTP 400") || !strings.Contains(msg, "json_validate_failed") || !strings.Contains(msg, "Failed to generate JSON") {
		t.Fatalf("400 reason lost: %q", msg)
	}
	if strings.Contains(msg, "UNTRUSTED_MODEL_BLOB") {
		t.Fatalf("400 leaked failed_generation: %q", msg)
	}

	// Emails, bare query strings, and ANSI escapes are sanitized.
	dirty := `{"error":{"message":"Contact ops@secret.invalid or check /v1/x?key=TOPSECRET \u001b[31mboom\u001b[0m"}}`
	err = evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(dirty))
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg = err.Error()
	for _, bad := range []string{"ops@secret.invalid", "TOPSECRET", "\x1b"} {
		if strings.Contains(msg, bad) {
			t.Errorf("sanitized error still contains %q: %q", bad, msg)
		}
	}
	if !strings.Contains(msg, "[redacted]") || !strings.Contains(msg, "/v1/x?…") {
		t.Errorf("unexpected sanitized message: %q", msg)
	}
}
