package render

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/circuit"
)

// Safe shows every character the BLOCK check flags.
func TestSafeEscapesWhatIsFlagged(t *testing.T) {
	for _, s := range []string{"a\ufe0fb", "$\ufe00", "x\u0600y", "\U0001D173", "\u17b4", "\uFFF9", "\U0001BCA0", "\u180f"} {
		if !circuit.HasInvisibleUnicode(s) {
			t.Errorf("%q not flagged", s)
		}
		if got := Safe(s); !strings.Contains(got, "<U+") {
			t.Errorf("Safe(%q) = %q", s, got)
		}
	}
	for _, s := range []string{"\u2764\ufe0f", "\u2139\ufe0f", "1\ufe0f\u20e3"} {
		if got := Safe(s); got != s {
			t.Errorf("Safe(%q) = %q: a visible emoji was escaped", s, got)
		}
	}
}
