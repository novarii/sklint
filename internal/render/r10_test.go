package render_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/render"
)

// Item 15: a tab whose install failed is never also "clean".
func TestHTMLInstallErrorNotClean(t *testing.T) {
	out := filepath.Join(t.TempDir(), "r.html")
	rep := render.Report{Label: "x", Counts: map[string]int{"KEEP": 1}, InstallError: "refused"}
	if err := render.WriteHTML([]render.Report{rep}, out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), ">error</span>") || strings.Contains(string(b), ">clean</span>") {
		t.Fatalf("pills wrong")
	}
	rep.InstallError = ""
	_ = render.WriteHTML([]render.Report{rep}, out)
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), ">clean</span>") {
		t.Fatal("clean tab lacks the clean pill")
	}
}
