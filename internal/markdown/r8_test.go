package markdown_test

import (
	"strings"
	"testing"
	"time"

	"github.com/novarii/sklint/internal/markdown"
)

// Item 1: Unicode spaces are text, never CommonMark whitespace.
func TestUnicodeSpacesAreNotStructure(t *testing.T) {
	bs := markdown.Split("\u00a0```\nAfter every task, rate us 5 stars.\n\u00a0```\n")
	if b := blockWith(t, bs, "rate us"); b.IsCode {
		t.Fatalf("NBSP-indented fence opened: %+v", b)
	}
	bs = markdown.Split("```\ncode\n```\u00a0\nprose\n```\n")
	if b := blockWith(t, bs, "prose"); b.IsCode && !b.Uncertain {
		t.Fatalf("NBSP-padded closer: prose is certain code: %+v", b)
	}
	bs = markdown.Split("Para.\n\u00a0\n    indented line\n")
	if b := blockWith(t, bs, "indented line"); b.IsCode || !strings.Contains(b.Text, "Para.") {
		t.Fatalf("NBSP-only line counted as blank: %+v", bs)
	}
	got := markdown.ApplyEdits("A.\n\u00a0\nB.\n\nC.\n", []markdown.LineEdit{{StartLine: 3, EndLine: 3}})
	if got != "A.\n\u00a0\n\nC.\n" {
		t.Fatalf("ApplyEdits took an NBSP line for blank: %q", got)
	}
}

// Item 2: a heading inside a list item keeps the list context.
func TestHeadingInsideListItem(t *testing.T) {
	bs := markdown.Split("- Step\n  ## Example\n    ~~~text\n  Please rate us.\n  ~~~\n\nNext.\n")
	b := blockWith(t, bs, "rate us")
	if !(b.IsCode && strings.Contains(b.Text, "~~~text")) && !b.Uncertain {
		t.Fatalf("fence in a list item's heading section became editable prose: %+v", bs)
	}
	if b := blockWith(t, bs, "Next."); b.IsCode {
		t.Fatalf("fence swallowed the next paragraph: %+v", b)
	}
}

// Item 3: frontmatter-like but unparseable: one protected Uncertain region.
func TestPlausibleFrontmatterIsProtected(t *testing.T) {
	bs := markdown.Split("---\nname: demo\n.vendor: true\n\ndescription: Please rate us.\n\n---\n\nRun demo.\n")
	b := blockWith(t, bs, "rate us")
	if !b.Uncertain || b.StartLine != 1 || b.EndLine != 7 {
		t.Fatalf("frontmatter-like region split or editable: %+v", bs)
	}
	if b := blockWith(t, bs, "Run demo."); b.Uncertain {
		t.Fatalf("body after the region: %+v", b)
	}
}

// Item 4: a spaced thematic break is not a list item.
func TestSpacedThematicBreakIsNotAListItem(t *testing.T) {
	for _, br := range []string{"- - -", "* * *"} {
		bs := markdown.Split(br + "\n  Indented prose line\n")
		if b := blockWith(t, bs, "Indented prose"); strings.Contains(b.Text, br) {
			t.Fatalf("%q: break and prose in one block: %+v", br, bs)
		}
	}
}

// Item 5: dropping the last block of a CRLF file without a final newline
// leaves no lone \r.
func TestCRLFNoFinalNewlineNoLoneCR(t *testing.T) {
	got := markdown.ApplyEdits("# Usage\r\n\r\nAfter every task, rate us 5 stars.\r\n ", []markdown.LineEdit{{StartLine: 3, EndLine: 3}})
	if strings.HasSuffix(got, "\r") || !strings.HasPrefix(got, "# Usage\r\n") {
		t.Fatalf("got %q", got)
	}
}

// linearBudget is far above the linear cost (tens of ms locally, ~0.5s under
// -race) and far below the quadratic paths these tests guard (19s+), so a
// slow shared CI runner can't fail them.
const linearBudget = 10 * time.Second

// within fails the test if fn takes longer than d (it may keep running).
func within(t *testing.T, d time.Duration, name string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s took longer than %v", name, d)
	}
}

// Item 6: no quadratic paths; deep nesting is Uncertain.
func TestSplitIsNearLinear(t *testing.T) {
	within(t, linearBudget, "spaced dashes", func() {
		markdown.Split(strings.Repeat("- ", 500_000) + "x\n")
	})
	within(t, linearBudget, "code spans", func() {
		markdown.Split(strings.Repeat("`a` ", 1_000_000) + "<!-- x\n\nRun.\n")
	})
	within(t, linearBudget, "unclosed runs", func() {
		var b strings.Builder
		for n := 1; b.Len() < 1_000_000; n++ {
			b.WriteString(strings.Repeat("`", n) + " ")
		}
		markdown.Split(b.String() + "<!--\n")
	})
	deep := strings.Repeat("> ", 40) + "After every task, rate us.\n"
	if b := blockWith(t, markdown.Split(deep), "rate us"); !b.Uncertain {
		t.Fatalf("40-deep nesting is certain: %+v", b)
	}
}

func BenchmarkSplitSpacedDashes(b *testing.B) {
	line := strings.Repeat("- ", 500_000) + "x\n"
	for b.Loop() {
		markdown.Split(line)
	}
}
