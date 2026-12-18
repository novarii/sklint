package judge

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/jsonx"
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

type sysOneResponse struct {
	Model   string    `json:"model"`
	Answers answerMap `json:"answers"`
	Nouls   answerMap `json:"nouls"`
}

// answerMap is an answers object in which no question appears twice.
type answerMap map[string]sysOneAnswerEntry

func (m *answerMap) UnmarshalJSON(raw []byte) error {
	if err := jsonx.UniqueKeys(raw); err != nil {
		return fmt.Errorf("answers: %w", err)
	}
	return json.Unmarshal(raw, (*map[string]sysOneAnswerEntry)(m))
}

type sysOneAnswerEntry struct {
	Noul *float64 `json:"noul"`
}

func sameNoul(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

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
	req := sysOneRequest{Model: j.model, State: buildStateMap(b), Questions: qMap}
	var resp sysOneResponse
	if err := j.post(ctx, j.provider+" evaluate failed", j.provider+" invalid JSON response", j.bearer(), req, &resp); err != nil {
		return Result{}, err
	}
	src := resp.Answers
	switch {
	case len(src) == 0:
		src = resp.Nouls
	case len(resp.Nouls) > 0 && !maps.EqualFunc(nouls(resp.Answers), nouls(resp.Nouls), sameNoul):
		// Two answer sets that disagree: neither is the answer.
		return Result{}, fmt.Errorf("%s response has \"answers\" and \"nouls\" that disagree", j.provider)
	}
	return j.result(qs, nouls(src), resp.Model)
}
