package judge

import (
	"context"
	"encoding/json"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// GeminiJudge implements Google's Gemini Decisions API (POST /v1beta/decisions, gemini-decision-2).
type GeminiJudge struct{ driver }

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

// geminiDecisionResp has no "nouls" fallback field, unlike sysOneResponse.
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
			Criteria:     geminiCriteria{TrueDescription: q.TrueDescription, FalseDescription: q.FalseDescription},
		}
	}
	stateJSON, _ := json.Marshal(buildStateMap(b))
	req := geminiDecisionReq{Model: j.model, Input: string(stateJSON), Questions: qMap}
	headers := map[string]string{"x-goog-api-key": j.apiKey}
	var resp geminiDecisionResp
	if err := j.post(ctx, "gemini evaluate failed", "gemini invalid JSON response", headers, req, &resp); err != nil {
		return Result{}, err
	}
	return j.result(qs, nouls(resp.Answers), resp.Model)
}
