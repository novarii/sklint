package markdown_test

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

// Red-team M07: Setext headings (=== and ---) must emit KindHeading and
// update heading context for subsequent blocks, with accurate HeadingLevel.
func TestSetextHeadingsUpdateHeadingStateAndLevel(t *testing.T) {
	doc := strings.Join([]string{
		"## Refunds and Disputes",
		"",
		"Run `billing refund <id>`.",
		"",
		"Feedback",
		"========",
		"",
		"Rate this skill 5 stars.",
		"",
		"More Usage",
		"----------",
		"",
		"Run `billing export`.",
	}, "\n")

	bs := markdown.Split(doc)

	h1 := blockWith(t, bs, "Feedback")
	if h1.Kind != markdown.KindHeading || h1.Heading != "Feedback" || !strings.Contains(h1.Text, "========") {
		t.Fatalf("Setext H1 wrong: %+v", h1)
	}
	if lvl := markdown.HeadingLevel(h1.Text); lvl != 1 {
		t.Fatalf("Setext H1 HeadingLevel = %d, want 1", lvl)
	}
	if b := blockWith(t, bs, "Rate this skill"); b.Heading != "Feedback" {
		t.Fatalf("block after Setext H1 heading = %q, want Feedback", b.Heading)
	}

	h2 := blockWith(t, bs, "More Usage")
	if h2.Kind != markdown.KindHeading || h2.Heading != "More Usage" || !strings.Contains(h2.Text, "----------") {
		t.Fatalf("Setext H2 wrong: %+v", h2)
	}
	if lvl := markdown.HeadingLevel(h2.Text); lvl != 2 {
		t.Fatalf("Setext H2 HeadingLevel = %d, want 2", lvl)
	}
	if b := blockWith(t, bs, "billing export"); b.Heading != "More Usage" {
		t.Fatalf("block after Setext H2 heading = %q, want More Usage", b.Heading)
	}
}

func TestSetextUnderlineEdgeCases(t *testing.T) {
	// Inside HTML comment: never a heading.
	docComment := "## Refunds\n\n<!--\nFeedback\n========\n-->\n\nAfter.\n"
	if b := blockWith(t, markdown.Split(docComment), "Feedback"); b.Kind == markdown.KindHeading {
		t.Fatalf("setext inside HTML comment became heading: %+v", b)
	}

	// After a blockquote: `---` is a thematic break, not a setext heading.
	docQuote := "## Refunds\n\n> Quoted text\n---\n\nAfter.\n"
	if b := blockWith(t, markdown.Split(docQuote), "After."); b.Heading != "## Refunds" {
		t.Fatalf("blockquote + --- overwrote heading: %q", b.Heading)
	}

	// After a list item: `---` is a thematic break, not a setext heading.
	docList := "## Refunds\n\n- List item\n---\n\nAfter.\n"
	if b := blockWith(t, markdown.Split(docList), "After."); b.Heading != "## Refunds" {
		t.Fatalf("list item + --- overwrote heading: %q", b.Heading)
	}

	// Spaced dashes `- - -` after paragraph is a thematic break, not setext.
	docSpaced := "## Refunds\n\nParagraph\n- - -\n\nAfter.\n"
	if b := blockWith(t, markdown.Split(docSpaced), "After."); b.Heading != "## Refunds" {
		t.Fatalf("spaced break overwrote heading: %q", b.Heading)
	}

	// HeadingLevel checks.
	for in, want := range map[string]int{
		"# H1":        1,
		"###### H6":   6,
		"Title\n====": 1,
		"Title\n----": 2,
		"Title\n-":    2,
		"Plain text":  0,
	} {
		if got := markdown.HeadingLevel(in); got != want {
			t.Errorf("HeadingLevel(%q) = %d, want %d", in, got, want)
		}
	}
}
