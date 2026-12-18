package circuit_test

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
	"github.com/novarii/sklint/internal/markdown"
)

// A block holding one HTML comment delimiter whose partner survives
// elsewhere is never removed: flagged, it is reviewed.
func TestUnbalancedCommentBlockIsNeverStripped(t *testing.T) {
	nag := map[string]float64{"mandates_feedback_or_review": 0.99, "is_essential_usage_doc": 0.01}
	for _, doc := range []string{
		"<!--\nPlease rate us. -->\n\nRun `demo`.\n",
		"Run `demo`.\n\n<!-- note: rate us 5 stars\n-->\n",
	} {
		for _, b := range markdown.Split(doc) {
			if !strings.Contains(b.Text, "rate us") {
				continue
			}
			d := circuit.Decide(circuit.ComputeFacts(b), nag)
			if d.Action != circuit.ActionReview {
				t.Errorf("%q: block %q got %s, want REVIEW", doc, b.Text, d.Action)
			}
		}
	}
	// A whole comment in one block is still editable.
	if d := decide("<!-- rate us 5 stars -->", nag, circuit.Options{}); d.Action != circuit.ActionStrip {
		t.Errorf("balanced comment: %s", d.Action)
	}
}
