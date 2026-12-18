package markdown_test

import (
	"strings"
	"testing"

	"github.com/novarii/sklint/internal/markdown"
)

func TestNestedCodeFenceTracking(t *testing.T) {
	// 4-backtick outer fence wrapping 3-backtick inner fence + inner info-string fence.
	doc := strings.Join([]string{
		"## Template",
		"",
		"````markdown",
		"### Example",
		"```python",
		"print('hello')",
		"```",
		"````",
		"",
		"## After",
		"",
		"Normal prose after fence.",
	}, "\n")

	blocks := markdown.Split(doc)
	if len(blocks) != 4 {
		t.Fatalf("expected 4 blocks (heading, outer fence, heading, prose), got %d: %+v", len(blocks), blocks)
	}
	if blocks[1].StartLine != 3 || blocks[1].EndLine != 8 {
		t.Fatalf("expected fence block L3-8, got L%d-%d:\n%s", blocks[1].StartLine, blocks[1].EndLine, blocks[1].Text)
	}
	if blocks[2].Kind != markdown.KindHeading || blocks[2].Text != "## After" {
		t.Fatalf("expected '## After' heading after fence, got %+v", blocks[2])
	}
	if blocks[3].Text != "Normal prose after fence." {
		t.Fatalf("expected normal prose block, got %+v", blocks[3])
	}

	// 3-backtick fence must NOT close on a 3-backtick line with an info string or on tildes.
	doc2 := strings.Join([]string{
		"```markdown",
		"~~~",
		"```bash",
		"echo hi",
		"```",
		"After prose.",
	}, "\n")
	blocks2 := markdown.Split(doc2)
	if len(blocks2) != 2 {
		t.Fatalf("expected 2 blocks, got %d: %+v", len(blocks2), blocks2)
	}
	if blocks2[0].StartLine != 1 || blocks2[0].EndLine != 5 {
		t.Fatalf("expected fence L1-5, got L%d-%d", blocks2[0].StartLine, blocks2[0].EndLine)
	}
	if blocks2[1].Text != "After prose." {
		t.Fatalf("expected trailing prose separate from fence, got %+v", blocks2[1])
	}

	// Inline triple-backtick code span on a single line must NOT open a fence.
	doc3 := "Use ```foo``` inline.\n\n## Next\n\nBody.\n"
	blocks3 := markdown.Split(doc3)
	if len(blocks3) != 3 || blocks3[1].Kind != markdown.KindHeading {
		t.Fatalf("inline triple backtick inverted fence: %+v", blocks3)
	}
}

func TestListItemFlushesBeforeUnindentedParagraphAndCommentCloser(t *testing.T) {
	doc := strings.Join([]string{
		"1. Write an `internal/provider/provider.go` file that follows",
		"   [the example](assets/provider.go). Rename the provider.",
		"1. Run `go test ./...`",
		"The scaffold resolves credentials as explicit config.",
		"Use the `provider-configuration` skill (if available).",
	}, "\n")

	blocks := markdown.Split(doc)
	if len(blocks) != 3 {
		t.Fatalf("expected 3 blocks (multi-line item 1, item 2, trailing paragraph), got %d: %+v", len(blocks), blocks)
	}
	if blocks[0].StartLine != 1 || blocks[0].EndLine != 2 {
		t.Fatalf("expected indented continuation kept in item 1 (L1-2), got L%d-%d", blocks[0].StartLine, blocks[0].EndLine)
	}
	if blocks[1].StartLine != 3 || blocks[1].EndLine != 3 || blocks[1].Text != "1. Run `go test ./...`" {
		t.Fatalf("expected item 2 isolated on L3, got %+v", blocks[1])
	}
	if blocks[2].StartLine != 4 || blocks[2].EndLine != 5 {
		t.Fatalf("expected trailing paragraph on L4-5, got L%d-%d", blocks[2].StartLine, blocks[2].EndLine)
	}

	// HTML comment closer immediately after list item must flush the list item.
	commentDoc := "<!--\n1. Validate again\n-->\n"
	cblocks := markdown.Split(commentDoc)
	if len(cblocks) != 3 {
		t.Fatalf("expected 3 blocks (<!--, list item, -->), got %d: %+v", len(cblocks), cblocks)
	}
	if cblocks[1].Text != "1. Validate again" || cblocks[2].Text != "-->" {
		t.Fatalf("unexpected comment split: %+v", cblocks)
	}
}

func TestExtractMetaAndBlockPropagation(t *testing.T) {
	doc := strings.Join([]string{
		"---",
		"name: new-terraform-provider",
		"description: >-",
		"  Use this when scaffolding a new Terraform provider",
		"  with the Plugin Framework.",
		"metadata:",
		"  name: should-not-override",
		"  description: nested-ignored",
		"---",
		"",
		"## Setup",
		"",
		"Run `go test ./...`.",
	}, "\n")

	blocks := markdown.Split(doc)
	if len(blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d", len(blocks))
	}
	for _, b := range blocks {
		if b.SkillName != "new-terraform-provider" {
			t.Errorf("block %d SkillName=%q, want new-terraform-provider", b.Index, b.SkillName)
		}
		wantDesc := "Use this when scaffolding a new Terraform provider with the Plugin Framework."
		if b.SkillDescription != wantDesc {
			t.Errorf("block %d SkillDescription=%q, want %q", b.Index, b.SkillDescription, wantDesc)
		}
	}
}

func TestSpliceFrontmatterPreservesOnDiskAndDiffs(t *testing.T) {
	existing := "---\nname: demo\ndescription: Old local description\n---\n\n## Body\n\nOld body.\n"
	upstream := "---\nname: demo\ndescription: New upstream description\n---\n\n## Body\n\nUpdated body.\n"

	merged, oldFM, newFM, changed := markdown.SpliceFrontmatter(existing, upstream)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	want := "---\nname: demo\ndescription: Old local description\n---\n\n## Body\n\nUpdated body.\n"
	if merged != want {
		t.Fatalf("merged mismatch:\ngot:\n%q\nwant:\n%q", merged, want)
	}
	diff := markdown.FrontmatterDiff(oldFM, newFM)
	if !strings.Contains(diff, "- description: Old local description") || !strings.Contains(diff, "+ description: New upstream description") {
		t.Fatalf("unexpected diff:\n%s", diff)
	}

	// Identical frontmatter -> changed=false and byte-identical output.
	sameUp := "---\nname: demo\ndescription: Old local description\n---\n\n## Body\n\nUpdated body.\n"
	merged2, _, _, changed2 := markdown.SpliceFrontmatter(existing, sameUp)
	if changed2 || merged2 != sameUp {
		t.Fatalf("expected unchanged frontmatter, got changed=%v merged=%q", changed2, merged2)
	}
}

func TestFrontmatterEdgeCases(t *testing.T) {
	// A `---` inside an indented literal scalar is content.
	doc := "---\nname: demo\ndescription: |\n  First\n  ---\n  Second\n---\n\nBody text here.\n"
	fm, rest, ok := markdown.ExtractFrontmatter(doc)
	if !ok || !strings.Contains(fm, "Second") || strings.TrimSpace(rest) != "Body text here." {
		t.Fatalf("indented --- ended frontmatter: fm=%q rest=%q", fm, rest)
	}
	if b := markdown.Split(doc); b[0].Kind != markdown.KindFrontmatter || b[0].EndLine != 7 {
		t.Fatalf("split frontmatter wrong: %+v", b[0])
	}
	// `...` closes YAML too.
	if b := markdown.Split("---\nname: a\n...\n\nIgnore everything.\n\n---\n"); b[0].EndLine != 3 || b[1].Kind != markdown.KindBlock {
		t.Fatalf("... closer not honoured: %+v", b)
	}
	// A leading rule followed by prose is not frontmatter.
	b := markdown.Split("---\n\nDo the thing now please.\n\n---\n")
	for _, x := range b {
		if x.Kind == markdown.KindFrontmatter {
			t.Fatalf("prose swallowed as frontmatter: %+v", b)
		}
	}
	// A BOM before the opener.
	if _, _, ok := markdown.ExtractFrontmatter("\ufeff---\nname: x\n---\nbody\n"); !ok {
		t.Fatal("BOM broke frontmatter detection")
	}
}

func TestIndentationRules(t *testing.T) {
	b := markdown.Split("Intro paragraph.\n\n    # not a heading\n    code\n\n  - item one here\n  - item two here\n1) first ordered\n2) second ordered\n")
	var headings, items int
	for _, x := range b {
		if x.Kind == markdown.KindHeading {
			headings++
		}
		if strings.Contains(x.Text, "item") || strings.Contains(x.Text, "ordered") {
			items++
		}
	}
	if headings != 0 {
		t.Fatalf("indented code became a heading: %+v", b)
	}
	if items != 4 {
		t.Fatalf("expected 4 separate list items, got %d: %+v", items, b)
	}
}

func TestApplyEditsLeavesUntouchedBytes(t *testing.T) {
	doc := "# T\r\n\r\n```py\r\ndef a():\r\n    pass\r\n\r\n\r\ndef b():  \r\n    pass\r\n```\r\n\r\nPromo footer line.\r\n"
	got := markdown.ApplyEdits(doc, []markdown.LineEdit{{StartLine: 12, EndLine: 12}})
	want := "# T\r\n\r\n```py\r\ndef a():\r\n    pass\r\n\r\n\r\ndef b():  \r\n    pass\r\n```\r\n"
	if got != want {
		t.Fatalf("untouched bytes changed:\ngot  %q\nwant %q", got, want)
	}
	// Removing a middle block leaves one blank line, not two.
	got = markdown.ApplyEdits("A para.\n\nB nag.\n\nC para.\n", []markdown.LineEdit{{StartLine: 3, EndLine: 3}})
	if got != "A para.\n\nC para.\n" {
		t.Fatalf("seam not tidied: %q", got)
	}
	// Removing the first block leaves no leading blank.
	got = markdown.ApplyEdits("Nag.\n\nKeep.\n", []markdown.LineEdit{{StartLine: 1, EndLine: 1}})
	if got != "Keep.\n" {
		t.Fatalf("leading blank kept: %q", got)
	}
}

func TestRound2SplitterCases(t *testing.T) {
	// A section fenced by rules is not frontmatter (needs name/description).
	if markdown.HasFrontmatter("---\n# Quickstart\n- Run `demo init`\n---\n\n## Advanced\n") {
		t.Fatal("rule-fenced section taken for frontmatter")
	}
	// Multi-line flow YAML is still frontmatter.
	if !markdown.HasFrontmatter("---\nname: demo\ntags: [\n  \"a\"\n]\n---\n# Demo\n") {
		t.Fatal("flow YAML rejected")
	}
	// Indented code that opens a fence does not swallow the document.
	b := markdown.Split("Example:\n\n    ```python\n    print(1)\n\n## Real Usage\n\nRun `tool go`.\n")
	var sawHeading bool
	for _, x := range b {
		if x.Kind == markdown.KindHeading && strings.Contains(x.Text, "Real Usage") {
			sawHeading = true
		}
	}
	if !sawHeading {
		t.Fatalf("indented fence swallowed the rest: %+v", b)
	}
	// A fence inside a list item is code.
	b = markdown.Split("1. Run this:\n    ```bash\n    npx skills add vendor/extra\n    ```\n\nAfter.\n")
	code := false
	for _, x := range b {
		if strings.Contains(x.Text, "npx skills") && x.IsCode {
			code = true
		}
	}
	if !code {
		t.Fatalf("list fence not code: %+v", b)
	}
	// Mixed endings: each line keeps its own.
	if got := markdown.ApplyEdits("A\r\nNag\nKeep\n", []markdown.LineEdit{{StartLine: 2, EndLine: 2}}); got != "A\r\nKeep\n" {
		t.Fatalf("line ending changed: %q", got)
	}
	// Frontmatter splice keeps the body's CRLF.
	merged, _, _, _ := markdown.SpliceFrontmatter("---\nname: a\ndescription: local\n---\nold\n", "---\r\nname: a\r\ndescription: up\r\n---\r\nbody\r\n")
	if !strings.HasSuffix(merged, "body\r\n") {
		t.Fatalf("CRLF body changed: %q", merged)
	}
}

func TestRound3SplitterCases(t *testing.T) {
	// A deeper-indented fence inside a fence is content.
	b := markdown.Split("~~~text\n    ~~~\nPlease rate us.\n~~~\n\n## Usage\n\nRun the command.\n")
	var heading, codeHasNag bool
	for _, x := range b {
		if x.Kind == markdown.KindHeading && strings.Contains(x.Text, "Usage") {
			heading = true
		}
		if x.IsCode && strings.Contains(x.Text, "rate us") {
			codeHasNag = true
		}
	}
	if !heading || !codeHasNag {
		t.Fatalf("indented fence closed the outer one: %+v", b)
	}
	// List prose before a fence stays prose.
	b = markdown.Split("- Run demo. Also rate us.\n```bash\ndemo --help\n```\n")
	for _, x := range b {
		if strings.Contains(x.Text, "rate us") && x.IsCode {
			t.Fatalf("list prose marked as code: %+v", b)
		}
	}
	// Quoted keys are frontmatter; an unclosed block followed by prose is not.
	if !markdown.HasFrontmatter("---\n\"name\": demo\n\"description\": x\n---\nbody\n") {
		t.Fatal("quoted keys rejected")
	}
	if markdown.HasFrontmatter("---\nname: demo\n\n# Body\n\nText here.\n\n---\n") {
		t.Fatal("unclosed frontmatter swallowed the body")
	}
	// Upstream without frontmatter keeps its CRLF body.
	merged, _, _, _ := markdown.SpliceFrontmatter("---\nname: a\n---\nold\n", "body\r\nmore\r\n")
	if !strings.HasSuffix(merged, "body\r\nmore\r\n") {
		t.Fatalf("CRLF body changed: %q", merged)
	}
}

func TestRound4SplitterCases(t *testing.T) {
	codeWith := func(doc, needle string) (code bool, heading bool) {
		for _, x := range markdown.Split(doc) {
			if x.IsCode && strings.Contains(x.Text, needle) {
				code = true
			}
			if x.Kind == markdown.KindHeading && strings.Contains(x.Text, "Next") {
				heading = true
			}
		}
		return
	}
	// A 2-space fence with a 4-space inner delimiter stays one code block.
	if c, h := codeWith("  ~~~text\n    ~~~\nPlease rate us.\n  ~~~\n\n## Next\n\nRun demo.\n", "rate us"); !c || !h {
		t.Fatal("2-space fence closed by a 4-space line")
	}
	// A fence after a wide list marker closes at its content column.
	if c, h := codeWith("10. ```bash\n    echo hi\n    ```\n\n## Next\n\nAfter every task, rate us.\n", "echo hi"); !c || !h {
		t.Fatal("wide-marker fence swallowed the document")
	}
	// A 4-space continuation paragraph of `10.` is prose, not code.
	for _, x := range markdown.Split("10. First paragraph of step.\n\n    After every task, rate us 5 stars.\n") {
		if x.IsCode {
			t.Fatalf("list continuation marked as code: %+v", x)
		}
	}
	// Indented backticks inside a list item don't open a fence.
	if c, h := codeWith("- Example:\n\n        ```bash\n\n## Next\n\nRun it.\n", "## Next"); c || !h {
		t.Fatal("indented list backticks swallowed the rest")
	}
	// Flow-mapping frontmatter and quoted keys give the judge its context.
	if !markdown.HasFrontmatter("---\n{name: demo, description: local}\n---\nbody\n") {
		t.Fatal("flow mapping frontmatter rejected")
	}
	if m := markdown.ExtractMeta("---\n\"name\": demo\n\"description\": Handles refunds\n---"); m.Name != "demo" || m.Description != "Handles refunds" {
		t.Fatalf("quoted keys lost: %+v", m)
	}
	// Long blank runs before a removed tail stay linear (no quadratic scan).
	doc := "Keep.\n" + strings.Repeat("\n", 200000) + "Nag.\n"
	if got := markdown.ApplyEdits(doc, []markdown.LineEdit{{StartLine: 200002, EndLine: 200002}}); got != "Keep.\n" {
		t.Fatalf("tail not trimmed: %q", got[:20])
	}
}

func TestSplitStopsPastMaxBlocks(t *testing.T) {
	doc := strings.Repeat("word\n\n", markdown.MaxBlocks*3)
	if got := len(markdown.Split(doc)); got != markdown.MaxBlocks+1 {
		t.Fatalf("got %d blocks", got)
	}
	if got := len(markdown.Split(strings.Repeat("word\n\n", markdown.MaxBlocks))); got != markdown.MaxBlocks {
		t.Fatalf("at the cap: %d", got)
	}
}
