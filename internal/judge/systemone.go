package judge

import (
	"context"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// SystemOneJudge implements the universal POST /v1/systemone wire protocol used by
// TypeSafe Jev, OpenRouter, Liquid AI, Nace AI, Fastino, Azure Foundry, and local Nemotron.
type SystemOneJudge struct{ driver }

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

// sysOneResponse is also Gemini's reply shape (which never sets Nouls).
type sysOneResponse struct {
	Model   string                       `json:"model"`
	Answers map[string]sysOneAnswerEntry `json:"answers"`
	Nouls   map[string]sysOneAnswerEntry `json:"nouls"`
}

type sysOneAnswerEntry struct {
	Noul *float64 `json:"noul"`
}

func nouls(src map[string]sysOneAnswerEntry) map[string]*float64 {
	got := make(map[string]*float64, len(src))
	for id, a := range src {
		got[id] = a.Noul
	}
	return got
}

func (j *SystemOneJudge) Evaluate(ctx context.Context, b markdown.Block, qs []circuit.Question) (Result, error) {
	qMap := make(map[string]sysOneNoulSchema, len(qs))
	for _, q := range qs {
		qMap[q.ID] = sysOneNoulSchema{
			Type:         "noul",
			Instructions: q.Instructions,
			Criteria:     map[string]string{"true": q.TrueDescription, "false": q.FalseDescription},
		}
	}
	var resp sysOneResponse
	if err := j.post(ctx, j.provider, j.bearer(), sysOneRequest{Model: j.model, State: buildStateMap(b), Questions: qMap}, &resp); err != nil {
		return Result{}, err
	}
	src := resp.Answers
	if len(src) == 0 {
		src = resp.Nouls
	}
	return j.result(qs, nouls(src), resp.Model)
}
