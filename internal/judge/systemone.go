package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// SystemOneJudge implements the universal POST /v1/systemone wire protocol used by
// TypeSafe Jev, OpenRouter, Liquid AI, Nace AI, Fastino, Azure Foundry, and local Nemotron.
type SystemOneJudge struct {
	provider   string
	endpoint   string
	model      string
	apiKey     string
	client     *http.Client
	maxRetries int
}

func (j *SystemOneJudge) Provider() string { return j.provider }
func (j *SystemOneJudge) Model() string    { return j.model }

type sysOneRequest struct {
	Model     string                      `json:"model"`
	State     map[string]any              `json:"state"`
	Questions map[string]sysOneNoulSchema `json:"questions"`
}

type sysOneNoulSchema struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

type sysOneResponse struct {
	Model   string                       `json:"model"`
	Answers map[string]sysOneAnswerEntry `json:"answers"`
	Nouls   map[string]sysOneAnswerEntry `json:"nouls"`
}

type sysOneAnswerEntry struct {
	Noul float64 `json:"noul"`
}

func (j *SystemOneJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	qMap := make(map[string]sysOneNoulSchema, len(qs))
	for _, q := range qs {
		qMap[q.ID] = sysOneNoulSchema{
			Type:         "noul",
			Instructions: q.Instructions,
			Criteria: map[string]string{
				"true":  q.TrueDescription,
				"false": q.FalseDescription,
			},
		}
	}
	reqBody, err := json.Marshal(sysOneRequest{
		Model: j.model,
		State: map[string]any{
			"block": map[string]any{
				"heading":        b.Heading,
				"is_frontmatter": b.Kind == markdown.KindFrontmatter,
				"text":           b.Text,
			},
		},
		Questions: qMap,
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
		return Result{}, fmt.Errorf("%s evaluate failed: %w", j.provider, err)
	}

	var parsed sysOneResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, fmt.Errorf("%s invalid JSON response: %w", j.provider, err)
	}
	src := parsed.Answers
	if len(src) == 0 {
		src = parsed.Nouls
	}
	scores := make(map[string]float64, len(qs))
	for _, q := range qs {
		scores[q.ID] = src[q.ID].Noul
	}
	mod := parsed.Model
	if mod == "" {
		mod = j.model
	}
	return Result{Scores: scores, Model: mod}, nil
}
