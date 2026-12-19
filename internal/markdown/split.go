package markdown

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type BlockKind string

const (
	KindFrontmatter BlockKind = "frontmatter"
	KindHeading     BlockKind = "heading"
	KindBlock       BlockKind = "block"
)

type Block struct {
	Index     int       `json:"index"`
	StartLine int       `json:"start_line"` // 1-indexed inclusive
	EndLine   int       `json:"end_line"`   // 1-indexed inclusive
	Heading   string    `json:"heading"`
	Kind      BlockKind `json:"kind"`
	// IsCode marks a fenced or indented code block, as the splitter saw it.
	IsCode bool `json:"is_code,omitempty"`
	// Uncertain marks a block whose structure the splitter can't vouch
	// for: in or around an HTML comment, after a fence opened in a list
	// item or blockquote, or in a fence no closing fence line ended. It is
	// never edited automatically.
	Uncertain bool `json:"uncertain,omitempty"`
	// OwnerLine is the line (1-indexed) of the list marker of the list
	// item this block is part of (nested items, continuation paragraphs,
	// lazy lines, code): the block holding that line owns it. 0: none.
	OwnerLine        int    `json:"owner_line,omitempty"`
	Text             string `json:"text"`
	SkillName        string `json:"-"`
	SkillDescription string `json:"-"`
}

type SkillMeta struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

const maxDescriptionRunes = 250

// maxContextRunes caps a heading or skill name as context for other blocks.
const maxContextRunes = 200

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max])) + "..."
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

// ExtractMeta parses top-level YAML frontmatter `name` and `description` fields
// without external dependencies. Description is normalized and truncated for compact judge context.
func ExtractMeta(frontmatter string) SkillMeta {
	var meta SkillMeta
	frontmatter = strings.ReplaceAll(frontmatter, "\r\n", "\n")
	lines := strings.Split(frontmatter, "\n")
	if m, ok := flowMeta(lines); ok {
		return m
	}
	root := rootIndent(lines)
	// deeper reports a line indented past the root keys (a continuation).
	deeper := func(l string) bool {
		return strings.HasPrefix(l, "\t") || len(l)-len(strings.TrimLeft(l, " ")) > root
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := trimWS(line)
		if trimmed == "" || trimmed == "---" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Only match root-level keys.
		if deeper(line) || len(line)-len(strings.TrimLeft(line, " ")) < root {
			continue
		}
		line = line[root:]
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := unquoteYAML(strings.TrimSpace(line[:colon]))
		if key != "name" && key != "description" {
			continue
		}
		val := strings.TrimSpace(line[colon+1:])
		// A block scalar (`>`, `|`, or nothing) spans blank lines; a plain
		// scalar's indented continuation lines end at the first blank one.
		block := val == "" || val == ">" || val == ">-" || val == ">+" || val == "|" || val == "|-" || val == "|+"
		var parts []string
		if !block {
			parts = append(parts, unquoteYAML(val))
		}
		for i+1 < len(lines) {
			next := lines[i+1]
			if t := strings.TrimRight(next, " \t\r"); t == "---" || t == "..." {
				break
			}
			if trimWS(next) == "" {
				if !block {
					break
				}
				i++
				continue
			}
			if !deeper(next) {
				break
			}
			parts = append(parts, strings.TrimSpace(next))
			i++
		}
		val = strings.Join(parts, " ")
		val = strings.Join(strings.Fields(unquoteYAML(val)), " ")
		if key == "name" && meta.Name == "" {
			meta.Name = val
		} else if key == "description" && meta.Description == "" {
			meta.Description = truncateRunes(val, maxDescriptionRunes)
		}
	}
	return meta
}

// flowMeta reads name and description from frontmatter written as one
// flow mapping (`{name: demo, description: x}`), the simple subset: plain or
// quoted scalars, no nesting. ok is false when it isn't one.
func flowMeta(lines []string) (SkillMeta, bool) {
	var body []string
	for i, l := range lines {
		t := trimWS(strings.TrimPrefix(l, "\ufeff"))
		if i > 0 && (t == "---" || t == "...") {
			break // the closing delimiter: the body follows
		}
		if t != "" && t != "---" && !strings.HasPrefix(t, "#") {
			body = append(body, t)
		}
	}
	s := strings.Join(body, " ")
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return SkillMeta{}, false
	}
	var meta SkillMeta
	for _, pair := range splitFlow(s[1 : len(s)-1]) {
		k, v, ok := cutFlowPair(pair)
		if !ok {
			return SkillMeta{}, false
		}
		v = strings.Join(strings.Fields(v), " ")
		if k == "name" && meta.Name == "" {
			meta.Name = v
		} else if k == "description" && meta.Description == "" {
			meta.Description = truncateRunes(v, maxDescriptionRunes)
		}
	}
	return meta, true
}

// splitFlow splits a flow mapping's inside on commas outside quotes.
func splitFlow(s string) []string {
	var out []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"' && c == '\\':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// cutFlowPair splits `key: value` into its unquoted scalars.
func cutFlowPair(pair string) (string, string, bool) {
	pair = strings.TrimSpace(pair)
	key, rest, ok := flowScalar(pair, true)
	if !ok {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, ":") {
		return "", "", false
	}
	val, tail, ok := flowScalar(strings.TrimSpace(rest[1:]), false)
	if !ok || strings.TrimSpace(tail) != "" {
		return "", "", false
	}
	return key, val, true
}

// flowScalar reads one plain or quoted scalar from the start of s and returns
// it with what follows. A plain key ends at its `:`; a plain value runs to the end.
func flowScalar(s string, key bool) (string, string, bool) {
	if s == "" {
		return "", "", !key
	}
	switch s[0] {
	case '\'':
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String(), s[i+1:], true
			}
			b.WriteByte(s[i])
		}
		return "", "", false
	case '"':
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++
				continue
			}
			if s[i] == '"' {
				// An escape may decode to a control character (\u0000, \e):
				// such metadata is not the simple subset.
				v, err := strconv.Unquote(s[:i+1])
				return v, s[i+1:], err == nil && !strings.ContainsFunc(v, unicode.IsControl)
			}
		}
		return "", "", false
	case '{', '[', '&', '*', '!', '|', '>':
		return "", "", false // nesting, anchors, tags, block scalars: not the simple subset
	}
	if key {
		i := strings.IndexByte(s, ':')
		if i <= 0 {
			return "", "", false
		}
		return strings.TrimSpace(s[:i]), s[i:], true
	}
	return strings.TrimSpace(s), "", true
}

var (
	skillKeyRe = regexp.MustCompile(`^(?:\{.*)?["']?(?:name|description)["']?\s*:`)
	// yamlTopRe: what may start a root-level line inside YAML frontmatter
	// (keys, quoted keys, which may hold a colon, sequence items, comments,
	// flow collections).
	yamlTopRe = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"\s*:(?:\s|$)|'(?:[^']|'')*'\s*:(?:\s|$)|["']?[\p{L}\p{N}_$][^:]*["']?\s*:(?:\s|$)|- |-$|#|[\]}{\[])`)
)

// rootIndent is the indentation of the first content line of frontmatter
// lines: YAML allows the whole mapping to be indented, consistently.
func rootIndent(lines []string) int {
	for _, l := range lines {
		if t := trimWS(l); t != "" && t != "---" && !strings.HasPrefix(t, "#") {
			return len(l) - len(strings.TrimLeft(l, " "))
		}
	}
	return 0
}

// frontmatterEnd returns the index of the line closing a leading YAML
// frontmatter block, or -1. Delimiters sit at column 0 (`---` opens; `---` or
// `...` closes), so a `---` inside an indented scalar is content. The block
// must define a root-level `name` or `description` (every SKILL.md does), so a
// document that merely starts with a `---` rule, or a section fenced by rules,
// is never taken for frontmatter. Root keys may be indented, all alike.
func frontmatterEnd(lines []string) int {
	if len(lines) < 2 || !opensFrontmatter(lines[0]) {
		return -1
	}
	hasKey := false
	root := -1
	for end := 1; end < len(lines); end++ {
		l := strings.TrimRight(lines[end], " \t\r")
		if l == "---" || l == "..." {
			// A flow mapping (`{` ... `}`) may spread its keys over lines.
			if m, ok := flowMeta(lines[:end+1]); ok && (m.Name != "" || m.Description != "") {
				hasKey = true
			}
			if !hasKey {
				return -1
			}
			return end
		}
		// Blank lines, tab-indented lines and comments (at any indent) are
		// never root keys.
		if l == "" || strings.HasPrefix(l, "\t") || strings.HasPrefix(trimWS(l), "#") {
			continue
		}
		ind := len(l) - len(strings.TrimLeft(l, " "))
		if root < 0 {
			root = ind
		}
		switch {
		case root >= 0 && ind < root:
			return -1 // less indented than the root keys: not YAML we trust
		case ind == root:
			if skillKeyRe.MatchString(l[ind:]) {
				hasKey = true
			}
			// Root-level prose means the opening --- was a rule, not frontmatter.
			if !yamlTopRe.MatchString(l[ind:]) {
				return -1
			}
		}
	}
	return -1
}

// maxFrontmatterLines bounds how far a plausible frontmatter closer is looked for.
const maxFrontmatterLines = 100

// keyLikeRe matches a root-level line that looks like a YAML `key:`.
var keyLikeRe = regexp.MustCompile(`^[^\s#][^:]*:(?:\s|$)`)

// plausibleFrontmatterEnd returns the index of the line closing what looks
// like frontmatter the parser can't fully handle (a `---` opener, a
// key-like line, a `---`/`...` closer within maxFrontmatterLines), or -1.
func plausibleFrontmatterEnd(lines []string) int {
	if len(lines) < 2 || !opensFrontmatter(lines[0]) {
		return -1
	}
	keyed := false
	for end := 1; end < len(lines) && end <= maxFrontmatterLines; end++ {
		l := strings.TrimRight(lines[end], " \t\r")
		if l == "---" || l == "..." {
			if keyed {
				return end
			}
			return -1
		}
		keyed = keyed || keyLikeRe.MatchString(l)
	}
	return -1
}

// opensFrontmatter reports whether a first line is a `---` delimiter.
func opensFrontmatter(first string) bool {
	return strings.TrimRight(strings.TrimPrefix(first, "\ufeff"), " \t\r") == "---"
}

// StartsLikeFrontmatter reports whether content opens with a `---` line,
// whether or not a frontmatter block follows.
func StartsLikeFrontmatter(content string) bool {
	first, _, _ := strings.Cut(content, "\n")
	return opensFrontmatter(first)
}

// HasFrontmatter reports whether content starts with a skill frontmatter block.
func HasFrontmatter(content string) bool {
	return frontmatterEnd(strings.Split(content, "\n")) > 0
}

// ExtractFrontmatter splits a leading YAML frontmatter block (including its closing line)
// from the remainder of the document.
func ExtractFrontmatter(content string) (fm string, rest string, ok bool) {
	lines := strings.Split(content, "\n")
	end := frontmatterEnd(lines)
	if end < 0 {
		return "", content, false
	}
	fm = strings.Join(lines[:end+1], "\n")
	if end+1 < len(lines) {
		rest = strings.Join(lines[end+1:], "\n")
	}
	return fm, rest, true
}

// SpliceFrontmatter preserves the existing on-disk YAML frontmatter onto newContent's body.
// Returns the merged markdown, existing frontmatter, upstream frontmatter, and whether frontmatter differed.
func SpliceFrontmatter(existingContent, newContent string) (merged, existingFM, newFM string, changed bool) {
	exFM, _, hasEx := ExtractFrontmatter(existingContent)
	// Frontmatter is compared without a leading byte-order mark.
	exCmp := strings.TrimPrefix(exFM, "\ufeff")
	if !hasEx {
		return newContent, "", "", false
	}
	// A byte-order mark belongs at byte 0 only: spliced under the local
	// frontmatter it would land mid-file, where it reads as hidden text.
	newContent = strings.TrimPrefix(newContent, "\ufeff")
	upFM, upRest, hasUp := ExtractFrontmatter(newContent)
	if !hasUp {
		// Only leading blank lines go; the body keeps its bytes.
		body := strings.TrimLeft(newContent, "\r\n")
		if body == "" {
			return exFM + "\n", exFM, "", true
		}
		return exFM + "\n\n" + body, exFM, "", true
	}
	if exFM == upFM {
		return newContent, exFM, upFM, false
	}
	if strings.ReplaceAll(exCmp, "\r\n", "\n") == strings.ReplaceAll(upFM, "\r\n", "\n") {
		// Same frontmatter, other line endings: keep the local bytes, no notice.
		return exFM + "\n" + upRest, exFM, upFM, false
	}
	if upRest == "" {
		return exFM + "\n", exFM, upFM, true
	}
	return exFM + "\n" + upRest, exFM, upFM, true
}

// FrontmatterDiff shows the on-disk and upstream frontmatter in full, in order.
func FrontmatterDiff(oldFM, newFM string) string {
	var b strings.Builder
	b.WriteString("--- on-disk frontmatter\n")
	for _, l := range strings.Split(strings.ReplaceAll(oldFM, "\r\n", "\n"), "\n") {
		b.WriteString("- " + l + "\n")
	}
	b.WriteString("+++ upstream frontmatter\n")
	for _, l := range strings.Split(strings.ReplaceAll(newFM, "\r\n", "\n"), "\n") {
		b.WriteString("+ " + l + "\n")
	}
	return b.String()
}

// parseFenceIndent parses a CommonMark fenced code opener/closer line with up
// to maxIndent leading spaces (CommonMark: 3; more inside a list item's content).
// Returns the fence character ('`' or '~'), run length (>=3), trimmed info string, and ok.
func parseFenceIndent(line string, maxIndent int) (ch byte, length int, info string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > maxIndent || strings.HasPrefix(trimmed, "\t") {
		return 0, 0, "", false
	}
	trimmed = strings.TrimRight(trimmed, " \t\r")
	if len(trimmed) < 3 {
		return 0, 0, "", false
	}
	c := trimmed[0]
	if c != '`' && c != '~' {
		return 0, 0, "", false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == c {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	rest := trimWS(trimmed[n:])
	// Per CommonMark, backtick fence info strings cannot contain backticks (prevents inline ```foo```).
	if c == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, "", false
	}
	return c, n, rest, true
}

// trimWS trims CommonMark whitespace (ASCII space, tab, line endings) only.
// Unicode spaces such as U+00A0 are text: they never open or close a fence
// or make a line blank.
func trimWS(s string) string { return strings.Trim(s, " \t\r\n") }

// unicodeFence reports a line that would be a fence only if Unicode spaces
// counted as whitespace. Renderers differ there, so what it touches is
// Uncertain.
func unicodeFence(line string) bool {
	t := strings.TrimSpace(line)
	if t == trimWS(line) {
		return false
	}
	_, _, _, ok := parseFenceIndent(t, 0)
	return ok
}

var (
	headingRe         = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]|$)`)
	setextUnderlineRe = regexp.MustCompile(`^ {0,3}(?:=+|-+)[ \t]*$`)
	listItemRe        = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d{1,9}[.)])[ \t]`)
)

func setextTitle(buf []string) string {
	parts := make([]string, 0, len(buf))
	for _, l := range buf {
		if t := trimWS(l); t != "" {
			parts = append(parts, t)
		}
	}
	return truncateRunes(strings.Join(parts, " "), maxContextRunes)
}

// MaxBlocks caps the blocks Split returns. A longer document comes back with
// MaxBlocks+1 blocks (the rest unsplit), which callers must refuse: nothing
// past the cap is ever allocated or judged.
const MaxBlocks = 10000

// Split deterministically divides a SKILL.md document into frontmatter, headings,
// fenced code blocks, paragraphs, and individual top-level list items so surgical
// stripping never damages sibling list items or code blocks.
func Split(content string) []Block {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	// A byte-order mark is not part of the first line's text.
	if len(lines) > 0 {
		lines[0] = strings.TrimPrefix(lines[0], "\ufeff")
	}
	n := len(lines)
	blocks := make([]Block, 0, 64)
	i := 0
	var meta SkillMeta
	// add appends a block carrying the skill's name and description.
	add := func(start, end int, heading string, kind BlockKind, code, unsure bool, text string, owner int) {
		if len(blocks) > MaxBlocks {
			return
		}
		blocks = append(blocks, Block{
			Index:            len(blocks),
			StartLine:        start,
			EndLine:          end,
			Heading:          heading,
			Kind:             kind,
			IsCode:           code,
			Uncertain:        unsure,
			OwnerLine:        owner,
			Text:             text,
			SkillName:        meta.Name,
			SkillDescription: meta.Description,
		})
	}

	// Optional YAML frontmatter
	if end := frontmatterEnd(lines); end > 0 {
		fmText := strings.Join(lines[0:end+1], "\n")
		meta = ExtractMeta(fmText)
		meta.Name = truncateRunes(meta.Name, maxContextRunes)
		add(1, end+1, "(frontmatter)", KindFrontmatter, false, false, fmText, 0)
		i = end + 1
	} else if end := plausibleFrontmatterEnd(lines); end > 0 {
		// Frontmatter in a shape the parser doesn't support: one protected
		// region, never split into editable prose.
		add(1, end+1, "(top)", KindBlock, false, true, strings.Join(lines[0:end+1], "\n"), 0)
		i = end + 1
	}

	heading := "(top)"
	var buf []string
	bufStart := i + 1
	unsure := false // the buffered block is Uncertain
	inFence := false
	fenceDepth := 0 // blockquote levels around the open fence
	fenceOuter := 0 // column before a quoted fence's first `>` (its list items)
	isCode := false
	fenceBase := 0 // column the fence's container content starts at
	var fenceChar byte
	fenceLen := 0
	inListItem := false
	var lists []int // content columns of the open list items, innermost last
	// listLines: the marker line of each entry in lists; owner: the
	// innermost one open at the current line's start (0: none), bufOwner
	// the buffered block's.
	var listLines []int
	owner, bufOwner, bufDepth := 0, 0, 0
	openLists := func(cols []int) {
		for _, c := range cols {
			lists = append(lists, c)
			listLines = append(listLines, i+1)
		}
	}
	prevBlank := true
	inComment := false // inside a multi-line HTML comment
	// commentDepth: the blockquote depth the open comment started at; it
	// ends with that blockquote (CommonMark: a container's end closes the
	// HTML in it).
	commentDepth := 0
	paraDepth := 0 // blockquote depth of the paragraph being read
	// containerFence: a fence opened inside a list item or blockquote, and
	// the container it was in has not ended. What follows in that container
	// is Uncertain: fence tracking there is where the splitter can be wrong.
	containerFence := false
	// A heading inside a list item is the context of that item only: the
	// heading it replaced comes back when the list depth drops below the
	// depth it was set at, once the block buffered then is flushed
	// (restoreHeading, to restoreTo). listHeadings stacks (list depth,
	// heading before it), outermost first.
	type scopedHeading struct {
		depth int
		prev  string
	}
	var listHeadings []scopedHeading
	restoreHeading, restoreTo := false, ""
	// tick: the length of a backtick run opening a code span that a later
	// line of the same paragraph closes (0: none); a `<!--` inside it is
	// text. spans answers whether such a later line exists.
	tick := 0
	var spans spanIndex

	flush := func(endLine int) {
		inListItem = false
		code, u := isCode, unsure
		isCode, unsure = false, false
		defer func() {
			if restoreHeading {
				heading, restoreHeading = restoreTo, false
			}
		}()
		if len(buf) == 0 {
			return
		}
		txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
		if trimWS(txt) != "" {
			add(bufStart, endLine, heading, KindBlock, code, u, txt, bufOwner)
		}
		buf = buf[:0]
	}
	// endFence ends a fence before line i that no closing fence line closed
	// (its container ended, or the document did): the code block is what
	// came before, trailing blank lines excluded. It is Uncertain.
	endFence := func() {
		inFence, fenceDepth, fenceChar, fenceLen = false, 0, 0, 0
		unsure = true
		end := i
		for len(buf) > 0 && trimWS(buf[len(buf)-1]) == "" {
			buf = buf[:len(buf)-1]
			end--
		}
		flush(end)
		prevBlank = end < i
	}

	for i < n && len(blocks) <= MaxBlocks {
		line := lines[i]
		// el is the line as structure sees it: leading tabs expanded to
		// 4-column stops. Blocks always keep the original bytes.
		el := expandIndent(line)
		stripped := trimWS(line)
		ind := indentOf(el)

		if inFence {
			view := el
			if fenceDepth > 0 {
				// A quoted fence sees its lines with exactly its own `>`
				// prefix removed (a deeper `> >` line is content). A line
				// leaving its list item, or with fewer markers, ended the
				// blockquote, and the code block with it.
				if ind < fenceOuter && stripped != "" {
					endFence()
					continue
				}
				v, depth := unquote(el[min(fenceOuter, len(el)):], fenceDepth)
				if depth < fenceDepth {
					endFence()
					continue
				}
				view = v
			}
			vind := indentOf(view)
			if trimWS(view) != "" && vind < fenceBase {
				// CommonMark: a line indented less than its list item's
				// content ends the item, and the code block in it.
				endFence()
				continue
			}
			buf = append(buf, line)
			unsure = unsure || unicodeFence(view)
			// CommonMark: a closing fence sits at most 3 spaces past its
			// container's content column (never past the opener's indent).
			if ch, flen, info, ok := parseFenceIndent(view, fenceBase+3); ok && vind >= fenceBase && ch == fenceChar && flen >= fenceLen && info == "" {
				inFence, fenceDepth, fenceChar, fenceLen = false, 0, 0, 0
				flush(i + 1)
				prevBlank = true
			}
			i++
			continue
		}

		if stripped == "" {
			flush(i)
			i++
			prevBlank = true
			tick = 0
			if inComment && commentDepth > 0 {
				inComment, commentDepth = false, 0 // a blank line ends the blockquote
			}
			continue
		}

		// The list items a line belongs to: they stay open across blank
		// lines while lines are indented to their content columns.
		for len(lists) > 0 && ind < lists[len(lists)-1] {
			lists = lists[:len(lists)-1]
		}
		listLines = listLines[:len(lists)]
		owner = 0
		if len(listLines) > 0 {
			owner = listLines[len(listLines)-1]
		}
		if n := len(listHeadings); n > 0 && len(lists) < listHeadings[n-1].depth {
			// The list item a heading was set in ended: its own heading
			// context goes with it, back to what it was before (the
			// outermost such heading ended).
			for n > 0 && len(lists) < listHeadings[n-1].depth {
				restoreTo = listHeadings[n-1].prev
				n--
			}
			listHeadings = listHeadings[:n]
			restoreHeading = true
			if len(buf) == 0 {
				flush(i)
			}
		}
		base := 0
		if len(lists) > 0 {
			base = lists[len(lists)-1]
		}
		// The container markers (`>`, list markers, in any order) opening
		// the line past its list items' content column.
		cont, depth, outer, opened, listed, deep := peel(el[base:], base)
		if base == 0 && depth == 0 {
			containerFence = false // a top-level line: earlier containers ended
		}

		// A comment opened in a blockquote ends with it. The line that
		// ended it is structure again, but Uncertain (it might have been a
		// lazy continuation of the comment's paragraph).
		quoteClosed := false
		if inComment && commentDepth > 0 && depth < commentDepth {
			inComment, commentDepth, quoteClosed = false, 0, true
		}
		// Inside an HTML comment nothing opens: its lines are the
		// comment's text, and never edited (Uncertain).
		wasInComment := inComment
		lineUnsure := containerFence || wasInComment || quoteClosed || strings.Contains(line, "<!--") || strings.Contains(line, "-->") || unicodeFence(line) || deep || len(lists) > maxNesting

		// A fence opens at 0-3 spaces past its container's content column.
		if ch, flen, _, isFence := parseFenceIndent(cont, 3); isFence && !wasInComment {
			flush(i)
			tick = 0
			bufStart, bufOwner = i+1, owner
			openLists(opened)
			fenceOuter, fenceBase = 0, len(el)-len(cont)
			if depth > 0 {
				view, _ := unquote(el[outer:], depth)
				fenceOuter, fenceBase = outer, max(len(view)-len(cont), 0)
			}
			if base > 0 || depth > 0 || listed {
				containerFence = true
			}
			buf = append(buf, line)
			unsure = containerFence || lineUnsure
			inFence, fenceDepth, isCode, fenceChar, fenceLen = true, depth, true, ch, flen
			i++
			continue
		}

		// Indented code: 4+ columns past the container's content column,
		// after a blank line or a heading. Inside a list item it is a guess.
		codeAt := base + 4
		if prevBlank && len(buf) == 0 && ind >= codeAt && !wasInComment {
			tick = 0
			bufStart, bufOwner = i+1, owner
			isCode = true
			unsure = base > 0 || containerFence
			for i < n && (trimWS(lines[i]) == "" || indentOf(expandIndent(lines[i])) >= codeAt) {
				buf = append(buf, lines[i])
				i++
			}
			end := i
			for len(buf) > 0 && trimWS(buf[len(buf)-1]) == "" {
				buf = buf[:len(buf)-1]
				end--
			}
			flush(end)
			prevBlank = true
			continue
		}

		if len(buf) == 0 || quotedBoundary(line, paraDepth) {
			tick = 0 // a new paragraph: no code span carries into it
			paraDepth = depth
		}
		inComment, tick = commentOpenAfterIn(inComment, tick, line, func(n int) bool { return spans.later(lines, i, n, paraDepth) })
		if inComment && !wasInComment {
			commentDepth = depth
		}

		// A bare HTML comment delimiter is a block of its own, whatever
		// precedes it, so removing a neighbouring paragraph never takes the
		// delimiter (and with it the comment's boundary) along.
		if commentDelimRe.MatchString(stripped) {
			flush(i)
			add(i+1, i+1, heading, KindBlock, false, true, strings.TrimRight(line, " \t"), owner)
			i++
			prevBlank = false
			continue
		}

		// A `#` line inside a comment is comment text, never a heading. One
		// inside an open list item belongs to it: the list stays open, and
		// the heading is Uncertain.
		if headingRe.MatchString(el[base:]) && !wasInComment {
			flush(i)
			if base == 0 {
				lists, listLines = lists[:0], listLines[:0]
				listHeadings = listHeadings[:0]
			}
			if n := len(listHeadings); base > 0 && (n == 0 || listHeadings[n-1].depth < len(lists)) {
				listHeadings = append(listHeadings, scopedHeading{len(lists), heading})
			}
			restoreHeading = false
			heading = truncateRunes(stripped, maxContextRunes)
			add(i+1, i+1, heading, KindHeading, false, lineUnsure || base > 0, line, owner)
			i++
			prevBlank = true // a heading ends a paragraph: indented code may follow
			continue
		}
		prevBlank = false

		// A setext heading underline (`===` or `---`) immediately following
		// non-empty paragraph text (not a list item, blockquote, HTML comment,
		// or leading thematic break) turns the buffered lines into a heading
		// and updates heading context.
		if len(buf) > 0 && !inListItem && bufDepth == 0 && !wasInComment && setextUnderlineRe.MatchString(el[base:]) && !thematicBreakRe.MatchString(expandIndent(buf[0])) {
			if base == 0 {
				lists, listLines = lists[:0], listLines[:0]
				listHeadings = listHeadings[:0]
			}
			if n := len(listHeadings); base > 0 && (n == 0 || listHeadings[n-1].depth < len(lists)) {
				listHeadings = append(listHeadings, scopedHeading{len(lists), heading})
			}
			restoreHeading = false
			heading = setextTitle(buf)
			buf = append(buf, line)
			txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
			add(bufStart, i+1, heading, KindHeading, false, unsure || lineUnsure || base > 0, txt, bufOwner)
			buf = buf[:0]
			isCode, unsure, inListItem = false, false, false
			i++
			prevBlank = true
			continue
		}

		// A thematic break (`- - -` too) ends the list items its
		// indentation ends (already popped above), and no others.
		breakLine := thematicBreakRe.MatchString(el[base:])
		if breakLine {
			// Every break ends the block before it and is finished
			// itself: the next line starts fresh, as after a heading
			// (indented code may follow).
			compactDash := strings.Trim(stripped, "-") == ""
			switch {
			case compactDash && len(buf) > 0 && (!inListItem || base > 0):
				// `---` under paragraph text is its setext underline: the
				// heading it makes ends there.
				buf = append(buf, line)
				unsure = unsure || lineUnsure
				flush(i + 1)
			case compactDash && i+1 < n && trimWS(lines[i+1]) != "" && indentOf(expandIndent(lines[i+1])) < base+4:
				// A plain `---` opening text keeps that text with it, so
				// removing what comes before never leaves a `---` line
				// opening the document on its own (frontmatter-shaped).
				flush(i)
				bufStart, bufOwner = i+1, owner
				buf = append(buf, line)
				unsure = unsure || lineUnsure
				i++
				continue
			default:
				// A spaced break (`- - -`, `* * *`) looks like a list
				// item but isn't one; `***` and `___` interrupt a
				// paragraph.
				flush(i)
				add(i+1, i+1, heading, KindBlock, false, lineUnsure, strings.TrimRight(line, " \t"), owner)
			}
			i++
			prevBlank = true
			continue
		}
		if !breakLine && !wasInComment {
			openLists(opened)
		}
		if m := listItemRe.FindString(el); m != "" {
			flush(i)
			bufStart, bufOwner = i+1, owner
			buf = append(buf, line)
			// Content 4+ columns past the marker is indented code in the
			// item: never prose an edit may touch.
			codeItem := listed && indentOf(cont) >= 4
			unsure = lineUnsure || codeItem
			isCode = codeItem
			inListItem = true
			i++
			continue
		}

		// Flush a list item before an unindented paragraph line or a line
		// opening with a comment closer, while preserving indented
		// continuation lines as part of the list item.
		if inListItem && (ind == 0 || strings.HasPrefix(stripped, "-->")) {
			// An unindented line straight after an item's text is a lazy
			// continuation of it: a block of its own, owned by the item.
			item := bufStart
			flush(i)
			bufStart, bufOwner, bufDepth = i+1, item, depth
		} else if len(buf) == 0 {
			bufStart, bufOwner, bufDepth = i+1, owner, depth
		}
		buf = append(buf, line)
		unsure = unsure || lineUnsure
		i++
	}
	if inFence {
		endFence() // unclosed at the end of the document
	} else {
		flush(n)
	}
	return blocks
}

// listMarkerRe matches a list marker followed by whitespace or the line end.
var listMarkerRe = regexp.MustCompile(`^(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)`)

// maxNesting caps the containers (blockquotes, list items) the splitter
// follows; a line nested deeper is Uncertain.
const maxNesting = 32

// peel strips the container markers that open s (which starts at column
// col): blockquote `>`s and list markers, in any order, each at most 3
// spaces past the one before. It returns the rest of the line; the
// blockquote depth; the column of the first `>` (col if none); the content
// columns of the list items opened before any `>`; whether any list
// marker was stripped; and whether it stopped at maxNesting.
func peel(s string, col int) (rest string, depth, outer int, opened []int, listed, deep bool) {
	rest, outer = s, col
	at := func() int { return col + len(s) - len(rest) }
	// Only a suffix inside the line's trailing run of break characters can
	// be a thematic break: the regex runs at most once per line.
	breakAt := breakTail(s)
	for n := 0; ; n++ {
		if n == maxNesting {
			deep = true
			return
		}
		t := strings.TrimLeft(rest, " ")
		if len(rest)-len(t) > 3 || (len(s)-len(t) >= breakAt && thematicBreakRe.MatchString(t)) {
			return
		}
		if strings.HasPrefix(t, ">") {
			if depth == 0 {
				outer = at()
			}
			rest = strings.TrimPrefix(t[1:], " ")
			depth++
			continue
		}
		m := listMarkerRe.FindString(t)
		if m == "" {
			return
		}
		m = strings.TrimRight(m, " \t")
		after := t[len(m):]
		// Content starts 1-4 spaces past the marker; with 5 or more, one
		// space, the rest being indented code.
		w := indentOf(after)
		if w > 4 || trimWS(after) == "" {
			w = min(w, 1)
		}
		rest, listed = after[w:], true
		if depth == 0 {
			opened = append(opened, at())
		}
	}
}

// breakTail returns where s's trailing run of one thematic-break character
// (`-`, `*` or `_`, with spaces and tabs) starts.
func breakTail(s string) int {
	var ch byte
	i := len(s)
	for ; i > 0; i-- {
		c := s[i-1]
		if c == ' ' || c == '\t' {
			continue
		}
		if (c != '-' && c != '*' && c != '_') || (ch != 0 && c != ch) {
			break
		}
		ch = c
	}
	return i
}

// commentDelimRe matches a line that is only an HTML comment opener, closer,
// or an empty comment.
var commentDelimRe = regexp.MustCompile(`^(?:<!--|-->|<!--\s*-->)$`)

var (
	thematicBreakRe = regexp.MustCompile(`^ {0,3}(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$`)
)

// commentOpenAfter reports whether an HTML comment is still open after line,
// given whether one was open before it. Inside a comment only `-->` counts
// (HTML knows no code spans); outside, a `<!--` inside a code span is text.
// A code span opened by a run of N backticks closes at the next run of
// exactly N; with none, the run is literal text. `<!-->` and `<!--->` are
// complete (empty) comments. One pass over the line.
func commentOpenAfter(open bool, line string) bool {
	open, _ = commentOpenAfterIn(open, 0, line, nil)
	return open
}

// commentOpenAfterIn is commentOpenAfter for a line of a paragraph whose
// code spans may wrap: tick is the length of a backtick run an earlier line
// opened and has not closed (0: none), and later(n) reports whether a later
// line of the paragraph holds a run of n backticks to close one this line
// opens. It returns the comment state and the tick carried to the next line.
func commentOpenAfterIn(open bool, tick int, line string, later func(int) bool) (bool, int) {
	type run struct{ start, end, next int } // next: index of the next run as long, or -1
	var runs []run
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(line) && line[j] == '`' {
			j++
		}
		runs = append(runs, run{i, j, -1})
		i = j
	}
	last := map[int]int{}
	for k := len(runs) - 1; k >= 0; k-- {
		n := runs[k].end - runs[k].start
		if m, ok := last[n]; ok {
			runs[k].next = m
		}
		last[n] = k
	}
	pos, k, o := 0, 0, -1 // o: the next `<!--` at or after pos, once found
	if open {
		tick = 0
	}
	if tick > 0 {
		// Inside a code span from an earlier line: it ends at the first run
		// of exactly tick backticks; until then everything is code.
		m := slices.IndexFunc(runs, func(r run) bool { return r.end-r.start == tick })
		if m < 0 {
			return false, tick
		}
		pos, k, tick = runs[m].end, m+1, 0
	}
	for pos < len(line) {
		if open {
			i := strings.Index(line[pos:], "-->")
			if i < 0 {
				return true, 0
			}
			pos, open = pos+i+3, false
			continue
		}
		if o < pos {
			i := strings.Index(line[pos:], "<!--")
			if i < 0 {
				o = len(line) // none: only unclosed runs matter now
			} else {
				o = pos + i
			}
		}
		for k < len(runs) && runs[k].start < pos {
			k++
		}
		switch {
		case k < len(runs) && runs[k].start < o && runs[k].next >= 0:
			pos, k = runs[runs[k].next].end, runs[k].next+1
		case k < len(runs) && runs[k].start < o && later != nil && later(runs[k].end-runs[k].start):
			// Closed on a later line of the paragraph: the rest is code.
			return false, runs[k].end - runs[k].start
		case k < len(runs) && runs[k].start < o:
			pos = runs[k].end // no closer: a literal run
		case o >= len(line):
			return false, 0
		case strings.HasPrefix(line[o+4:], ">"):
			pos = o + 5 // `<!-->`: a complete comment
		case strings.HasPrefix(line[o+4:], "->"):
			pos = o + 6 // `<!--->`: a complete comment
		default:
			pos, open = o+4, true
		}
	}
	return open, 0
}

// spanIndex answers, for the lines of the paragraph being split, which
// backtick run lengths appear on a line after a given one. It is computed
// once per paragraph, from the first line that asks, so the scan stays
// linear.
type spanIndex struct {
	start, end int         // lines[start:end] indexed
	depth      int         // the paragraph's blockquote depth
	last       map[int]int // run length -> last line holding it
}

// later reports whether a line after i, in i's paragraph (at blockquote
// depth depth), has a run of exactly n backticks.
func (s *spanIndex) later(lines []string, i, n, depth int) bool {
	if s.last == nil || i < s.start || i >= s.end || depth != s.depth {
		s.start, s.depth, s.last = i, depth, map[int]int{}
		s.end = i + 1
		for s.end < len(lines) && !quotedBoundary(lines[s.end], depth) {
			s.end++
		}
		for l := i + 1; l < s.end; l++ {
			line := lines[l]
			for p := 0; p < len(line); {
				if line[p] != '`' {
					p++
					continue
				}
				q := p
				for q < len(line) && line[q] == '`' {
					q++
				}
				s.last[q-p] = l
				p = q
			}
		}
	}
	m, ok := s.last[n]
	return ok && m > i
}

// quotedBoundary is paragraphBoundary for a paragraph inside depth
// blockquotes: a line continues it only with that many `>` markers (none:
// a lazy line, taken as a boundary) and content that continues a paragraph.
func quotedBoundary(line string, depth int) bool {
	if depth == 0 {
		return paragraphBoundary(line)
	}
	v, d := unquote(strings.TrimLeft(expandIndent(line), " "), depth)
	if d < depth {
		return true
	}
	if _, more := unquote(v, 1); more > 0 {
		return true // a deeper blockquote
	}
	return paragraphBoundary(v)
}

// paragraphBoundary reports a line that does not continue a paragraph's
// text: blank, a heading, fence, thematic break, list item, blockquote or
// one starting an HTML comment (an HTML block, which interrupts a
// paragraph). Code spans never wrap across one.
func paragraphBoundary(line string) bool {
	el := expandIndent(line)
	t := trimWS(el)
	if t == "" || headingRe.MatchString(el) || thematicBreakRe.MatchString(el) || listItemRe.MatchString(el) || strings.HasPrefix(t, ">") {
		return true
	}
	if indentOf(el) <= 3 && strings.HasPrefix(t, "<!--") {
		return true
	}
	_, _, _, ok := parseFenceIndent(el, 3)
	return ok
}

// UnbalancedComment reports whether text holds an HTML comment delimiter
// without its partner (`<!-- note:` or `rate us. -->`). Removing such a block
// would leave the other delimiter behind and change what the rest of the file
// means, so it is never edited automatically.
func UnbalancedComment(text string) bool {
	open := false
	for rest := text; ; {
		o, c := strings.Index(rest, "<!--"), strings.Index(rest, "-->")
		switch {
		case o < 0 && c < 0:
			return open
		case !open && (o < 0 || (c >= 0 && c < o)):
			return true // a closer with no opener
		case !open && (strings.HasPrefix(rest[o+4:], ">") || strings.HasPrefix(rest[o+4:], "->")):
			rest = rest[o+4:] // `<!-->`, `<!--->`: complete comments
			rest = rest[strings.IndexByte(rest, '>')+1:]
		case !open:
			open, rest = true, rest[o+4:]
		case c < 0:
			return true // an opener never closed
		default:
			open, rest = false, rest[c+3:]
		}
	}
}

func indentOf(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

// expandIndent replaces tabs in a line's leading run of whitespace and
// container markers (list bullets/numbers, `>`) with spaces to 4-column tab
// stops, so indentation is measured as CommonMark does. Lines without such a
// tab are returned as is.
func expandIndent(line string) string {
	end := 0
	for end < len(line) && strings.IndexByte(" \t-*+.)>0123456789", line[end]) >= 0 {
		end++
	}
	if strings.IndexByte(line[:end], '\t') < 0 {
		return line
	}
	var b strings.Builder
	col := 0
	for i := 0; i < end; i++ {
		if line[i] == '\t' {
			w := 4 - col%4
			b.WriteString(strings.Repeat(" ", w))
			col += w
			continue
		}
		b.WriteByte(line[i])
		col++
	}
	b.WriteString(line[end:])
	return b.String()
}

// unquote strips up to max blockquote markers (`>` with up to 3 spaces
// before and one optional space after; max < 0: all of them) and returns the
// rest with how many it stripped (the quote depth).
func unquote(s string, max int) (string, int) {
	depth := 0
	for max < 0 || depth < max {
		t := strings.TrimLeft(s, " ")
		if len(s)-len(t) > 3 || !strings.HasPrefix(t, ">") {
			break
		}
		s = strings.TrimPrefix(t[1:], " ")
		depth++
	}
	return s, depth
}

type LineEdit struct {
	StartLine   int    // 1-indexed inclusive
	EndLine     int    // 1-indexed inclusive
	Replacement string // empty string deletes the range; non-empty replaces it in-place
}

// ApplyEdits removes or replaces exact 1-indexed line ranges. Untouched lines
// stay byte-for-byte identical, line endings included; blank lines are only
// tidied where a removal left two blank runs touching (or a blank run at the
// very start or end of the document).
func ApplyEdits(content string, edits []LineEdit) string {
	out, _ := ApplyEditsMap(content, edits)
	return out
}

// ApplyEditsMap is ApplyEdits, also returning for each line of the result
// the 1-indexed line of content it is (0: a replacement line).
func ApplyEditsMap(content string, edits []LineEdit) (string, []int) {
	if len(edits) == 0 {
		n := len(strings.Split(strings.TrimSuffix(content, "\n"), "\n"))
		if content == "" {
			n = 0
		}
		ident := make([]int, n)
		for k := range ident {
			ident[k] = k + 1
		}
		return content, ident
	}
	trailingNL := strings.HasSuffix(content, "\n")
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	editAt := make(map[int]LineEdit, len(edits))
	for _, e := range edits {
		editAt[e.StartLine] = e
	}
	blank := func(l string) bool { return trimWS(l) == "" }
	type out struct {
		line string
		seam bool // a removal happened just before this line
		eof  bool // the document's own last line (no line ending)
		orig int  // the line of content it is (0: a replacement line)
	}
	kept := make([]out, 0, len(lines))
	seam := false
	for ln := 1; ln <= len(lines); ln++ {
		if e, ok := editAt[ln]; ok {
			if e.Replacement != "" {
				// Replacement lines take the replaced line's own ending.
				// The last line of a file without a final newline keeps no
				// \r of its own: one is added only before a \n.
				eol := strings.HasSuffix(lines[ln-1], "\r")
				rs := strings.Split(e.Replacement, "\n")
				atEOF := max(e.EndLine, ln) >= len(lines) && !trailingNL
				for k, r := range rs {
					if eol && !(atEOF && k == len(rs)-1) {
						r += "\r"
					}
					kept = append(kept, out{line: r, seam: seam, eof: atEOF && k == len(rs)-1})
					seam = false
				}
			} else {
				seam = true
			}
			if e.EndLine > ln {
				ln = e.EndLine
			}
			continue
		}
		kept = append(kept, out{line: lines[ln-1], seam: seam, eof: ln == len(lines) && !trailingNL, orig: ln})
		seam = false
	}
	endSeam := seam
	lastText := -1
	for i := len(kept) - 1; i >= 0; i-- {
		if !blank(kept[i].line) {
			lastText = i
			break
		}
	}
	var res []string
	var origins []int
	lastEOF := false // res ends with the document's own unterminated last line
	for i, k := range kept {
		if blank(k.line) {
			// Drop a blank that a removal made redundant: right after another
			// blank across a seam, at the very top after a removal, or as part of
			// a blank run a removal pushed to the end.
			prevBlank := len(res) > 0 && blank(res[len(res)-1])
			seamHere := k.seam || (i > 0 && kept[i-1].seam && blank(kept[i-1].line))
			if seamHere && (prevBlank || len(res) == 0) {
				continue
			}
			if endSeam && i > lastText {
				break
			}
		}
		res = append(res, k.line)
		origins = append(origins, k.orig)
		lastEOF = k.eof
	}
	if !trailingNL && !endSeam && !lastEOF {
		// The unterminated last line was dropped as a redundant blank: the
		// line now last had an ending of its own (\r\n too), which stays,
		// and a blank left before it goes with it.
		for len(res) > 0 && blank(res[len(res)-1]) {
			res = res[:len(res)-1]
		}
		endSeam = true
	}
	origins = origins[:len(res)]
	if len(res) == 0 {
		return "", nil
	}
	joined := strings.Join(res, "\n")
	if trailingNL || endSeam {
		joined += "\n"
	}
	return joined, origins
}

// Reconstruct removes the exact 1-indexed line ranges marked for removal.
func Reconstruct(content string, removedRanges [][2]int) string {
	edits := make([]LineEdit, 0, len(removedRanges))
	for _, r := range removedRanges {
		edits = append(edits, LineEdit{StartLine: r[0], EndLine: r[1]})
	}
	return ApplyEdits(content, edits)
}

// HeadingLevel returns 1..6 for markdown headings (ATX `#` or Setext `=`/`-`), or 0 otherwise.
func HeadingLevel(line string) int {
	s := strings.TrimLeft(line, " \t")
	lvl := 0
	for lvl < len(s) && s[lvl] == '#' {
		lvl++
	}
	if lvl > 0 && lvl <= 6 {
		return lvl
	}
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		under := trimWS(line[i+1:])
		if under != "" {
			if strings.Trim(under, "=") == "" {
				return 1
			}
			if strings.Trim(under, "-") == "" {
				return 2
			}
		}
	}
	return 0
}
