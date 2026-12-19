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
	// InstallError: the analysis succeeded but writing or recording the
	// result failed; nothing (or the old copy) is installed.
	InstallError string `json:"install_error,omitempty"`
	AfterMD      string `json:"-"`
	Input        string `json:"-"`
}

// Safe makes untrusted text printable: control characters (escape
// sequences) and every character circuit.HasInvisibleUnicode flags are shown
// as visible codes, so a skill can neither rewrite the terminal nor hide text
// in a finding.
func Safe(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i, r := range rs {
		if r != '\t' && r != '\n' && (r < 0x20 || circuit.HiddenAt(rs, i)) {
			fmt.Fprintf(&b, "<U+%04X>", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// errWriter records the first write error; later writes are dropped.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	n, err := e.w.Write(p)
	e.err = err
	return n, err
}

// WriteTerminal prints a report for the terminal. It returns the first
// write error: a report that never reached its reader is a failure.
func WriteTerminal(out io.Writer, rep Report, verbose bool) error {
	w := &errWriter{w: out}
	writeTerminal(w, rep, verbose)
	return w.err
}

func writeTerminal(w io.Writer, rep Report, verbose bool) {
	if rep.Error != "" {
		fmt.Fprintf(w, "\n=== %s (%s · %s) ===\n", Safe(rep.Label), rep.Provider, Safe(rep.Model))
		fmt.Fprintf(w, "ERROR: %s\n", Safe(rep.Error))
		return
	}
	c := rep.Counts
	fmt.Fprintf(w, "\n=== %s (%s · %s · %s · %d/%d cached) ===\n",
		Safe(rep.Label), rep.Provider, Safe(rep.Model),
		(time.Duration(rep.ElapsedMs) * time.Millisecond).Round(time.Millisecond),
		rep.CacheHits, rep.CacheHits+rep.NetworkReq,
	)
	fmt.Fprintf(w, "Lines: %d -> %d | BLOCK=%d  REWRITE=%d  STRIP=%d  REVIEW=%d  KEEP=%d\n",
		rep.BeforeLines, rep.AfterLines, c["BLOCK"], c["REWRITE"], c["STRIP"], c["REVIEW"], c["KEEP"])
	if rep.InstallError != "" {
		fmt.Fprintf(w, "NOT INSTALLED: %s\n", Safe(rep.InstallError))
	}

	for _, it := range rep.Items {
		act := it.Decision.Action
		if act == circuit.ActionKeep && !verbose {
			continue
		}
		preview := strings.Join(strings.Fields(Safe(it.Block.Text)), " ")
		if r := []rune(preview); len(r) > 125 {
			preview = string(r[:125]) + "..."
		}
		fmt.Fprintf(w, "  [%-7s] L%d-%d%s (%s) <- %s\n", act, it.Block.StartLine, it.Block.EndLine, passLabel(it.Pass), Safe(it.Block.Heading), it.Decision.Rule)
		if it.Decision.Note != "" {
			fmt.Fprintf(w, "    note: %s\n", it.Decision.Note)
		}
		fmt.Fprintf(w, "    text: %s\n", preview)
		if it.Decision.Replacement != "" {
			fmt.Fprintf(w, "    repl: %s\n", Safe(it.Decision.Replacement))
		}
		var parts []string
		for _, p := range topScores(it.Scores, 0.20) {
			parts = append(parts, fmt.Sprintf("%s=%.2f", p.k, p.v))
		}
		if len(parts) > 0 {
			fmt.Fprintf(w, "    judg: %s\n", strings.Join(parts, "  "))
		}
		if tf := it.Facts.TrueList(); len(tf) > 0 {
			fmt.Fprintf(w, "    code: %s\n", strings.Join(tf, " "))
		}
	}
}

type score struct {
	k string
	v float64
}

// topScores lists scores of at least min (and always the essential-doc
// score), highest first.
func topScores(scores map[string]float64, min float64) []score {
	var out []score
	for k, v := range scores {
		if v >= min || k == "is_essential_usage_doc" {
			out = append(out, score{k, v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].v > out[j].v })
	return out
}
