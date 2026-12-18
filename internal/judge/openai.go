package judge

import (
	"context"
	"encoding/json"
	"fmt"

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
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

type openaiDecisionResp struct {
	Model   string                `json:"model"`
	Answers []openaiDecisionEntry `json:"answers"`
}

type openaiDecisionEntry struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Probability *float64 `json:"probability"`
}

func (j *OpenAIDecisionsJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	preds := make([]openaiPredicate, 0, len(qs))
	for _, q := range qs {
		preds = append(preds, openaiPredicate{
			ID:           q.ID,
			Type:         "predicate",
			Instructions: q.Instructions,
			Criteria:     map[string]string{"true": q.TrueDescription, "false": q.FalseDescription},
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
		if _, dup := got[a.ID]; dup {
			return Result{}, fmt.Errorf("%s response answers %q twice", j.provider, a.ID)
		}
		got[a.ID] = a.Probability
	}
	return j.result(qs, got, resp.Model)
}
