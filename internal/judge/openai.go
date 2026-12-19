package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// OpenAIDecisionsJudge implements OpenAI's Decisions API (POST /v1/decisions, gpt-6-luna)
// using the predicate-array wire format.
type OpenAIDecisionsJudge struct{ driver }

type openaiDecisionReq struct {
	Model     string            `json:"model"`
	Input     string            `json:"input"`
	Questions []openaiPredicate `json:"questions"`
}

type openaiPredicate struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

type openaiDecisionResp struct {
	Model   string                `json:"model"`
	Answers []openaiDecisionEntry `json:"answers"`
}

type openaiDecisionEntry struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Probability *float64 `json:"probability"`
}

// formatPredicateInstructions folds true/false criteria into instructions so
// OpenAI-compatible Decisions endpoints that do not accept a separate criteria
// object still evaluate the exact same rubric.
func formatPredicateInstructions(q circuit.Question) string {
	var parts []string
	if s := strings.TrimSpace(q.Instructions); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(q.TrueDescription); s != "" {
		parts = append(parts, "True if: "+s)
	}
	if s := strings.TrimSpace(q.FalseDescription); s != "" {
		parts = append(parts, "False if: "+s)
	}
	return strings.Join(parts, "\n")
}

func (j *OpenAIDecisionsJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	preds := make([]openaiPredicate, 0, len(qs))
	for _, q := range qs {
		preds = append(preds, openaiPredicate{
			Name:         q.ID,
			Type:         "predicate",
			Instructions: formatPredicateInstructions(q),
		})
	}
	stateJSON, _ := json.Marshal(buildStateMap(b))
	req := openaiDecisionReq{Model: j.model, Input: string(stateJSON), Questions: preds}
	var resp openaiDecisionResp
	err := j.post(ctx, "openai decisions evaluate failed", "openai decisions invalid JSON response", j.bearer(), req, &resp)
	if err != nil {
		return Result{}, err
	}
	got := make(map[string]*float64, len(resp.Answers))
	for _, a := range resp.Answers {
		if _, dup := got[a.Name]; dup {
			return Result{}, fmt.Errorf("%s response answers %q twice", j.provider, a.Name)
		}
		got[a.Name] = a.Probability
	}
	return j.result(qs, got, resp.Model)
}
