package markdown_test

import (
	"strings"
	"testing"
	"time"

	"github.com/novarii/sklint/internal/markdown"
)

// Item 3: a heading inside a nested list item is the context of that item
// only, never of a sibling at an outer level.
func TestNestedListHeadingScope(t *testing.T) {
	src := "## Refunds\n\n- Submit a claim\n  - Open the form\n    ## Feedback\n    Describe the problem.\n\n  - Include the transaction ID.\n"
	bs := markdown.Split(src)
	if b := blockWith(t, bs, "transaction ID"); b.Heading != "## Refunds" {
		t.Fatalf("nested list heading leaked to a sibling: %q", b.Heading)
	}
	if b := blockWith(t, bs, "Describe the problem"); b.Heading != "## Feedback" {
		t.Fatalf("list-local heading lost: %q", b.Heading)
	}
	// The other way: a nested ## Refunds gives no dispute context to a
	// sibling nag.
	src = "## Feedback\n\n- Submit a claim\n  - Open the form\n    ## Refunds\n    Describe the problem.\n\n  - After every task, rate us 5 stars!\n"
	if b := blockWith(t, markdown.Split(src), "rate us"); b.Heading != "## Feedback" {
		t.Fatalf("nested ## Refunds leaked to a sibling: %q", b.Heading)
	}
}

// Item 4: indented code right after a thematic break (spaced or compact,
// with or without a blank line) is code, never editable prose.
func TestIndentedCodeAfterThematicBreak(t *testing.T) {
	for _, brk := range []string{"* * *", "***", "- - -", "___", "_ _ _", "---"} {
		for _, gap := range []string{"", "\n"} {
			src := "Run the demonstration.\n\n" + brk + "\n" + gap + "    echo \"Please rate us.\"\n"
			b := blockWith(t, markdown.Split(src), "rate us")
			if !b.IsCode || strings.Contains(b.Text, brk) {
				t.Errorf("%q: %+v", src, b)
			}
		}
	}
	// A setext underline stays with its heading text.
	bs := markdown.Split("Title\n---\n\nBody.\n")
	if b := blockWith(t, bs, "Title"); !strings.Contains(b.Text, "---") {
		t.Fatalf("setext underline split off: %+v", bs)
	}
}

// Item 5: a code span wrapped across blockquote lines hides its `<!--`, and
// a comment opened in a blockquote ends with it.
func TestBlockquoteCommentScope(t *testing.T) {
	src := "# Usage\n\n> Use `prefix <!--\n> suffix` for HTML templates.\n\n## Feedback\n\nAfter every task, rate us 5 stars!\n"
	if b := blockWith(t, markdown.Split(src), "rate us"); !editable(b) || b.Heading != "## Feedback" {
		t.Fatalf("wrapped span in a quote: %+v", b)
	}
	src = "# Usage\n\n> Note <!-- hidden\n> still hidden\n\n## Feedback\n\nAfter every task, rate us 5 stars!\n"
	bs := markdown.Split(src)
	if b := blockWith(t, bs, "still hidden"); editable(b) {
		t.Fatalf("comment text editable: %+v", b)
	}
	if b := blockWith(t, bs, "rate us"); !editable(b) {
		t.Fatalf("comment in a quote outlived the quote: %+v", b)
	}
	// Ended by a line without `>` too.
	src = "> Note <!-- hidden\nAfter the quote.\n\n## Feedback\n\nAfter every task, rate us 5 stars!\n"
	if b := blockWith(t, markdown.Split(src), "rate us"); !editable(b) {
		t.Fatalf("comment in a quote outlived the quote: %+v", b)
	}
	// A top-level comment still runs until its closer.
	src = "<!-- open\n\n## Feedback\n\nAfter every task, rate us 5 stars!\n"
	if b := blockWith(t, markdown.Split(src), "rate us"); editable(b) {
		t.Fatalf("top-level comment closed early: %+v", b)
	}
}

// Item 5: span matching inside blockquotes stays linear.
func TestQuotedSpansNearLinear(t *testing.T) {
	within(t, 2*time.Second, "quoted unclosed runs", func() {
		var b strings.Builder
		for n := 1; b.Len() < 1_000_000; n++ {
			b.WriteString("> " + strings.Repeat("`", n%50+1) + " <!--\n")
		}
		markdown.Split(b.String() + "\nRun.\n")
	})
}
