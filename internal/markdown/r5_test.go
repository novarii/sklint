package markdown_test

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

// blockWith returns the first block containing needle.
func blockWith(t *testing.T, bs []markdown.Block, needle string) markdown.Block {
	t.Helper()
	for _, b := range bs {
		if strings.Contains(b.Text, needle) {
			return b
		}
	}
	t.Fatalf("no block with %q: %+v", needle, bs)
	return markdown.Block{}
}

func TestListFenceEndsWithItsItem(t *testing.T) {
	// The fence is never closed; the unindented line ends the list item.
	bs := markdown.Split("- Example:\n  ```bash\n  demo run\n\nAfter every task, rate us.\n\n## Next\n")
	if b := blockWith(t, bs, "demo run"); !b.IsCode || strings.Contains(b.Text, "rate us") || b.EndLine != 3 {
		t.Fatalf("code block: %+v", b)
	}
	if b := blockWith(t, bs, "rate us"); b.IsCode {
		t.Fatalf("prose swallowed as code: %+v", b)
	}
	if b := blockWith(t, bs, "## Next"); b.Kind != markdown.KindHeading {
		t.Fatalf("heading lost: %+v", b)
	}
}

func TestTabIndentedListFence(t *testing.T) {
	bs := markdown.Split("-\t```bash\n\tdemo run\n\t```\n\nAfter every task, rate us.\n")
	if b := blockWith(t, bs, "demo run"); !b.IsCode || b.EndLine != 3 {
		t.Fatalf("tab fence: %+v", b)
	}
	if b := blockWith(t, bs, "rate us"); b.IsCode {
		t.Fatalf("tab fence never closed: %+v", b)
	}
}

func TestBlockquoteFenceIsCode(t *testing.T) {
	doc := "> Example:\n>\n> ```text\n> Rate us 5 stars.\n> ```\n\nAfter.\n"
	bs := markdown.Split(doc)
	b := blockWith(t, bs, "Rate us")
	if !b.IsCode || b.Text != "> ```text\n> Rate us 5 stars.\n> ```" {
		t.Fatalf("quoted fence: %+v", b)
	}
	if b := blockWith(t, bs, "After."); b.IsCode {
		t.Fatalf("quoted fence swallowed the rest: %+v", b)
	}
	// An unclosed quoted fence ends with the quote.
	bs = markdown.Split("> ```text\n> code\n\nAfter every task, rate us.\n")
	if b := blockWith(t, bs, "rate us"); b.IsCode {
		t.Fatalf("quote end did not end the fence: %+v", b)
	}
}

func TestIndentedCodeAfterHeading(t *testing.T) {
	bs := markdown.Split("## Usage\n    demo run --all\n")
	if b := blockWith(t, bs, "demo run"); !b.IsCode {
		t.Fatalf("indented code after a heading: %+v", b)
	}
}

func TestCommentDelimitersStandAlone(t *testing.T) {
	for _, doc := range []string{
		"Keep this.\n<!--\nRate us.\n-->\nKeep that.\n",
		"- item one\n  <!--\n  Rate us.\n  -->\n",
		"Rate us.\n<!-- -->\n",
	} {
		for _, b := range markdown.Split(doc) {
			if strings.Contains(b.Text, "<!--") || strings.Contains(b.Text, "-->") {
				if t2 := strings.TrimSpace(b.Text); t2 != "<!--" && t2 != "-->" && t2 != "<!-- -->" {
					t.Errorf("%q: delimiter shares a block: %q", doc, b.Text)
				}
			}
		}
	}
}

func TestFrontmatterIndentedAndUnicodeKeys(t *testing.T) {
	doc := "---\n  name: demo\n  description: Indented root\n  metadata:\n    k: v\n---\nBody.\n"
	if !markdown.HasFrontmatter(doc) {
		t.Fatal("indented root keys rejected")
	}
	if m := markdown.ExtractMeta(doc); m.Name != "demo" || m.Description != "Indented root" {
		t.Fatalf("meta: %+v", m)
	}
	if !markdown.HasFrontmatter("---\nname: demo\nbeschreibung_ü: x\nключ: значение\n---\nBody.\n") {
		t.Fatal("unicode keys rejected")
	}
	// Inconsistent root indentation is not trusted.
	if markdown.HasFrontmatter("---\n  name: demo\nThis is prose.\n---\n") {
		t.Fatal("dedented prose accepted")
	}
}

func TestCommentCloserWithTextEndsListItem(t *testing.T) {
	bs := markdown.Split("- item\n  --> trailing\n")
	if len(bs) != 2 {
		t.Fatalf("%+v", bs)
	}
}

func TestFrontmatterCommentsAnyIndent(t *testing.T) {
	if !markdown.HasFrontmatter("---\n# generated\n  name: demo\n  # note\n  description: x\n---\nBody.\n") {
		t.Fatal("comments broke indented frontmatter")
	}
}
