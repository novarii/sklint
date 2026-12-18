package render

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"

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
	Input       string               `json:"-"`
}

// safe makes untrusted text printable: control characters (escape
// sequences) and invisible/bidi characters are shown as visible codes, so a
// skill can neither rewrite the terminal nor hide text in a finding.
// Safe is safe for callers outside the package (HTML report).
func Safe(s string) string { return safe(s) }

func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7F || (r >= 0x80 && r <= 0x9F) || unicode.Is(unicode.Bidi_Control, r) ||
			(r >= 0x200B && r <= 0x200F) || (r >= 0x2060 && r <= 0x206F) || r == 0xFEFF ||
			r == 0x034F || r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0x0085 || r == 0x2028 || r == 0x2029 ||
			r == 0x00AD || r == 0x180E || r == 0xFFA0 || (r >= 0xFE00 && r <= 0xFE0E) ||
			(r >= 0xE0000 && r <= 0xE007F) || (r >= 0xE0100 && r <= 0xE01EF):
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func WriteTerminal(w io.Writer, rep Report, verbose bool) {
	if rep.Error != "" {
		fmt.Fprintf(w, "\n=== %s (%s · %s) ===\n", safe(rep.Label), rep.Provider, safe(rep.Model))
		fmt.Fprintf(w, "ERROR: %s\n", safe(rep.Error))
		return
	}
	c := rep.Counts
	fmt.Fprintf(w, "\n=== %s (%s · %s · %s · %d/%d cached) ===\n",
		safe(rep.Label), rep.Provider, safe(rep.Model),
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
		preview := strings.Join(strings.Fields(safe(it.Block.Text)), " ")
		if r := []rune(preview); len(r) > 125 {
			preview = string(r[:125]) + "..."
		}
		pass := ""
		if it.Pass > 0 {
			pass = fmt.Sprintf(" [after pass %d]", it.Pass)
		}
		fmt.Fprintf(w, "  [%-7s] L%d-%d%s (%s) <- %s\n", act, it.Block.StartLine, it.Block.EndLine, pass, safe(it.Block.Heading), it.Decision.Rule)
		if it.Decision.Note != "" {
			fmt.Fprintf(w, "    note: %s\n", it.Decision.Note)
		}
		fmt.Fprintf(w, "    text: %s\n", preview)
		if it.Decision.Replacement != "" {
			fmt.Fprintf(w, "    repl: %s\n", safe(it.Decision.Replacement))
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
