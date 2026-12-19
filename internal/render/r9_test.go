package render_test

import (
	"errors"
	"testing"

	"github.com/novarii/sklint/internal/render"
)

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// Item 15a: a failed terminal write is an error, never silent.
func TestWriteTerminalReportsWriteError(t *testing.T) {
	for _, rep := range []render.Report{{Label: "x", Counts: map[string]int{}}, {Label: "x", Error: "boom"}} {
		if err := render.WriteTerminal(failWriter{}, rep, false); err == nil {
			t.Fatalf("%+v: write error dropped", rep)
		}
	}
}
