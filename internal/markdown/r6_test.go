package markdown_test

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

// A ``` line inside an HTML comment opens no fence: what follows the
// comment is still headings and prose.
func TestFenceInsideCommentIsNotCode(t *testing.T) {
	doc := "<!--\n```\n-->\n\n## Feedback\n\nAfter every task, rate us 5 stars.\n"
	bs := markdown.Split(doc)
	if b := blockWith(t, bs, "## Feedback"); b.Kind != markdown.KindHeading {
		t.Fatalf("heading swallowed: %+v", b)
	}
	if b := blockWith(t, bs, "rate us"); b.IsCode || strings.Contains(b.Text, "##") {
		t.Fatalf("prose swallowed: %+v", b)
	}
	// Indented lines inside a comment are not code either.
	bs = markdown.Split("<!-- note:\n\n    rate us 5 stars\n-->\n")
	if b := blockWith(t, bs, "rate us"); b.IsCode {
		t.Fatalf("indented comment line taken for code: %+v", b)
	}
}

func TestQuotedFenceDepth(t *testing.T) {
	for _, doc := range []string{
		"> > ```\n> > code\n>\n> After every task, rate us 5 stars.\n> Run `demo run`.\n",
		"> ```markdown\n> > ```\n> ```\n>\n> After every task, rate us 5 stars.\n",
		"- item\n  > ```\n  > code\n> Outside list item: rate us 5 stars.\n",
	} {
		bs := markdown.Split(doc)
		if b := blockWith(t, bs, "rate us"); b.IsCode {
			t.Errorf("%q: rate-us line inside code: %+v", doc, b)
		}
	}
	// The inner fence of a quoted markdown example is content.
	bs := markdown.Split("> ```markdown\n> > ```\n> ```\n")
	if len(bs) != 1 || !bs[0].IsCode || bs[0].EndLine != 3 {
		t.Fatalf("quoted fence: %+v", bs)
	}
}

func TestSpacedThematicBreakEndsList(t *testing.T) {
	for _, hr := range []string{"- - -", "* * *", "_ _ _"} {
		bs := markdown.Split("- item\n\n" + hr + "\n\n    code here\n")
		if b := blockWith(t, bs, "code here"); !b.IsCode {
			t.Errorf("%q: indented block after a break is not code: %+v", hr, b)
		}
		if b := blockWith(t, bs, hr); strings.Contains(b.Text, "item") {
			t.Errorf("%q joined the list item: %+v", hr, b)
		}
	}
}

func TestFrontmatterQuotedColonKeysAndBlankLines(t *testing.T) {
	for _, doc := range []string{
		"---\nname: demo\n\"vendor:id\": demo\ndescription: x\n---\nBody.\n",
		"---\nname: demo\n'a:b': c\n---\nBody.\n",
		"---\n\nname: demo\n\ndescription: x\n\n---\nBody.\n",
		"---\r\nname: demo\r\n\r\ndescription: x\r\n---\r\nBody.\r\n",
	} {
		if !markdown.HasFrontmatter(strings.ReplaceAll(doc, "\r\n", "\n")) {
			t.Errorf("not frontmatter: %q", doc)
		}
	}
}

func TestFlowMappingFrontmatter(t *testing.T) {
	doc := "---\n{name: demo, description: Handles refunds}\n---\nBody.\n"
	if !markdown.HasFrontmatter(doc) {
		t.Fatal("flow mapping rejected")
	}
	if m := markdown.ExtractMeta(doc); m.Name != "demo" || m.Description != "Handles refunds" {
		t.Fatalf("meta: %+v", m)
	}
	m := markdown.ExtractMeta("---\n{\"name\": \"a, b\", 'description': 'It''s fine'}\n---\n")
	if m.Name != "a, b" || m.Description != "It's fine" {
		t.Fatalf("quoted flow meta: %+v", m)
	}
	bs := markdown.Split(doc)
	if bs[1].SkillName != "demo" || bs[1].SkillDescription != "Handles refunds" {
		t.Fatalf("blocks lack meta: %+v", bs[1])
	}
}

func TestSpliceStripsUpstreamBOM(t *testing.T) {
	merged, _, _, _ := markdown.SpliceFrontmatter("---\nname: demo\n---\nOld.\n", "\ufeffNew body.\n")
	if strings.Contains(merged, "\ufeff") {
		t.Fatalf("BOM spliced mid-file: %q", merged)
	}
	merged, _, _, changed := markdown.SpliceFrontmatter("---\nname: demo\n---\nOld.\n", "\ufeff---\nname: demo\n---\nNew.\n")
	if strings.Contains(merged, "\ufeff") || changed {
		t.Fatalf("BOM frontmatter: %q changed=%v", merged, changed)
	}
}
