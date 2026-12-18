package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// OpenAIDecisionsJudge implements OpenAI's Decisions API (POST /v1/decisions, gpt-6-luna)
// using the predicate-array wire format.
type OpenAIDecisionsJudge struct {
	provider   string
	endpoint   string
	model      string
	apiKey     string
	client     *http.Client
	maxRetries int
}

func (j *OpenAIDecisionsJudge) Provider() string { return j.provider }
func (j *OpenAIDecisionsJudge) Model() string    { return j.model }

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
			Criteria: map[string]string{
				"true":  q.TrueDescription,
				"false": q.FalseDescription,
			},
		})
	}
	stateJSON, _ := json.Marshal(buildStateMap(b))
	reqBody, err := json.Marshal(openaiDecisionReq{
		Model:     j.model,
		Input:     string(stateJSON),
		Questions: preds,
	})
	if err != nil {
		return Result{}, err
	}

	headers := map[string]string{}
	if j.apiKey != "" {
		headers["Authorization"] = "Bearer " + j.apiKey
	}
	raw, err := doJSONWithRetry(ctx, j.client, j.endpoint, headers, reqBody, j.maxRetries)
	if err != nil {
		return Result{}, fmt.Errorf("openai decisions evaluate failed: %w", err)
	}

	var parsed openaiDecisionResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, fmt.Errorf("openai decisions invalid JSON response: %w", err)
	}
	got := make(map[string]*float64, len(parsed.Answers))
	for _, a := range parsed.Answers {
		if _, dup := got[a.ID]; dup {
			return Result{}, fmt.Errorf("%s response answers %q twice", j.provider, a.ID)
		}
		got[a.ID] = a.Probability
	}
	scores, err := completeScores(j.provider, qs, got)
	if err != nil {
		return Result{}, err
	}
	mod := parsed.Model
	if mod == "" {
		mod = j.model
	}
	return Result{Scores: scores, Model: mod}, nil
}
