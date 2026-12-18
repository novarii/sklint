package render

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/novarii/sklint/internal/circuit"
)

type Report struct {
	Label       string               `json:"label"`
	Source      string               `json:"source"`
	Provider    string               `json:"provider"`
	Model       string               `json:"model"`
	ElapsedMs   int64                `json:"elapsed_ms"`
	BeforeLines int                  `json:"before_lines"`
	AfterLines  int                  `json:"after_lines"`
	CacheHits   int                  `json:"cache_hits"`
	NetworkReq  int                  `json:"network_requests"`
	Counts      map[string]int       `json:"counts"`
	Items       []circuit.ItemResult `json:"items"`
	Error       string               `json:"error,omitempty"`
	AfterMD     string               `json:"-"`
}

func WriteTerminal(w io.Writer, rep Report, verbose bool) {
	if rep.Error != "" {
		fmt.Fprintf(w, "\n=== %s (%s · %s) ===\n", rep.Label, rep.Provider, rep.Model)
		fmt.Fprintf(w, "ERROR: %s\n", rep.Error)
		return
	}
	c := rep.Counts
	fmt.Fprintf(w, "\n=== %s (%s · %s · %s · %d/%d cached) ===\n",
		rep.Label, rep.Provider, rep.Model,
		(time.Duration(rep.ElapsedMs) * time.Millisecond).Round(time.Millisecond),
		rep.CacheHits, rep.CacheHits+rep.NetworkReq,
	)
	fmt.Fprintf(w, "Lines: %d -> %d | BLOCK=%d  REWRITE=%d  STRIP=%d  REVIEW=%d  KEEP=%d\n",
		rep.BeforeLines, rep.AfterLines, c["BLOCK"], c["REWRITE"], c["STRIP"], c["REVIEW"], c["KEEP"])

	for _, it := range rep.Items {
		act := it.Decision.Action
		if act == circuit.ActionKeep && !verbose {
			continue
		}
		preview := strings.Join(strings.Fields(it.Block.Text), " ")
		if len(preview) > 125 {
			preview = preview[:125] + "..."
		}
		fmt.Fprintf(w, "  [%-7s] L%d-%d (%s) <- %s\n", act, it.Block.StartLine, it.Block.EndLine, it.Block.Heading, it.Decision.Rule)
		if it.Decision.Note != "" {
			fmt.Fprintf(w, "    note: %s\n", it.Decision.Note)
		}
		fmt.Fprintf(w, "    text: %s\n", preview)
		if it.Decision.Replacement != "" {
			fmt.Fprintf(w, "    repl: %s\n", it.Decision.Replacement)
		}
		if len(it.Scores) > 0 {
			type kv struct {
				k string
				v float64
			}
			var pairs []kv
			for k, v := range it.Scores {
				if v >= 0.20 || k == "is_essential_usage_doc" {
					pairs = append(pairs, kv{k, v})
				}
			}
			sort.Slice(pairs, func(i, j int) bool { return pairs[i].v > pairs[j].v })
			var parts []string
			for _, p := range pairs {
				parts = append(parts, fmt.Sprintf("%s=%.2f", p.k, p.v))
			}
			if len(parts) > 0 {
				fmt.Fprintf(w, "    judg: %s\n", strings.Join(parts, "  "))
			}
		}
		if tf := it.Facts.TrueList(); len(tf) > 0 {
			fmt.Fprintf(w, "    code: %s\n", strings.Join(tf, " "))
		}
	}
}
