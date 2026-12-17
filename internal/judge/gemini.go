package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// GeminiJudge implements Google's Gemini Decisions API (POST /v1beta/decisions, gemini-decision-2).
type GeminiJudge struct {
	provider   string
	endpoint   string
	model      string
	apiKey     string
	client     *http.Client
	maxRetries int
}

func (j *GeminiJudge) Provider() string { return j.provider }
func (j *GeminiJudge) Model() string    { return j.model }

type geminiDecisionReq struct {
	Model     string                      `json:"model"`
	Input     string                      `json:"input"`
	Questions map[string]geminiNoulSchema `json:"questions"`
}

type geminiNoulSchema struct {
	Type         string         `json:"type"`
	Instructions string         `json:"instructions"`
	Criteria     geminiCriteria `json:"criteria"`
}

type geminiCriteria struct {
	TrueDescription  string `json:"true_description"`
	FalseDescription string `json:"false_description"`
}

type geminiDecisionResp struct {
	Model   string                       `json:"model"`
	Answers map[string]sysOneAnswerEntry `json:"answers"`
}

func (j *GeminiJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	qMap := make(map[string]geminiNoulSchema, len(qs))
	for _, q := range qs {
		qMap[q.ID] = geminiNoulSchema{
			Type:         "noul",
			Instructions: q.Instructions,
			Criteria: geminiCriteria{
				TrueDescription:  q.TrueDescription,
				FalseDescription: q.FalseDescription,
			},
		}
	}
	stateJSON, _ := json.Marshal(map[string]any{
		"block": map[string]any{
			"heading":        b.Heading,
			"is_frontmatter": b.Kind == markdown.KindFrontmatter,
			"text":           b.Text,
		},
	})
	reqBody, err := json.Marshal(geminiDecisionReq{
		Model:     j.model,
		Input:     string(stateJSON),
		Questions: qMap,
	})
	if err != nil {
		return Result{}, err
	}

	headers := map[string]string{
		"x-goog-api-key": j.apiKey,
	}
	raw, err := doJSONWithRetry(ctx, j.client, j.endpoint, headers, reqBody, j.maxRetries)
	if err != nil {
		return Result{}, fmt.Errorf("gemini evaluate failed: %w", err)
	}

	var parsed geminiDecisionResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, fmt.Errorf("gemini invalid JSON response: %w", err)
	}
	scores := make(map[string]float64, len(qs))
	for _, q := range qs {
		scores[q.ID] = parsed.Answers[q.ID].Noul
	}
	mod := parsed.Model
	if mod == "" {
		mod = j.model
	}
	return Result{Scores: scores, Model: mod}, nil
}
