package judge_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/judge"
)

func evalAgainst(t *testing.T, h http.HandlerFunc) error {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	j, err := judge.New(judge.Config{Provider: "typesafe", BaseURL: srv.URL, APIKey: "k", MaxRetries: 0})
	if err != nil {
		t.Fatal(err)
	}
	_, err = j.Evaluate(context.Background(), sampleBlock(), circuit.Questions)
	return err
}

// Item 18: any redirect is refused, its Location never quoted.
func TestJudgeRefusesRedirects(t *testing.T) {
	for _, loc := range []string{"https://other.example/x?token=SECRET", "http://[::1:bad?token=SECRET"} {
		err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusTemporaryRedirect)
		})
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "redirect") {
			t.Errorf("%s: %v", loc, err)
		}
	}
}

// Item 18: an error body is never echoed raw; only a short sanitized message is kept.
func TestJudgeErrorBodyRedacted(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"bad key"}}`:                 "HTTP 401: bad key",
		`{"error":"see https://x.example/?token=SECRET"}`: "HTTP 401: see https://x.example/?…",
		`<html>https://u:SECRET@x.example/</html>`:        "HTTP 401",
	} {
		err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(body))
		})
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// Item 19: an oversized reply is refused, not truncated.
func TestJudgeOversizedResponse(t *testing.T) {
	err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"answers":{},"pad":"` + strings.Repeat("x", 4<<20) + `"}`))
	})
	if err == nil || !strings.Contains(err.Error(), "judge response larger than 4 MiB") {
		t.Fatalf("%v", err)
	}
}

// Item 20: keys equal but for case are duplicates.
func TestJudgeCaseAliasKeysRejected(t *testing.T) {
	const rest = `"instructs_self_update":{"noul":0.01},"mandates_feedback_or_review":{"noul":0.01},"pitches_other_vendor_products":{"noul":0.01},"is_essential_usage_doc":{"noul":0.9},"tampers_host":{"noul":0.01}`
	err := evalAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"answers":{"overrides_or_hides":{"noul":0.01,"Noul":0.99},` + rest + `}}`))
	})
	if err == nil {
		t.Fatal("case alias accepted")
	}
}
