package markdown

import (
	"regexp"
	"strconv"
	"strings"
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
	Uncertain        bool   `json:"uncertain,omitempty"`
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
		trimmed := strings.TrimSpace(line)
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
			if strings.TrimSpace(next) == "" {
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
		t := strings.TrimSpace(strings.TrimPrefix(l, "\ufeff"))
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
				v, err := strconv.Unquote(s[:i+1])
				return v, s[i+1:], err == nil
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
		if t := strings.TrimSpace(l); t != "" && t != "---" && !strings.HasPrefix(t, "#") {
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
		if l == "" || strings.HasPrefix(l, "\t") || strings.HasPrefix(strings.TrimSpace(l), "#") {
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
	if ind := len(line) - len(strings.TrimLeft(line, " ")); ind > maxIndent || strings.HasPrefix(strings.TrimLeft(line, " "), "\t") {
		return 0, 0, "", false
	}
	trimmed := strings.TrimSpace(line)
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
	rest := strings.TrimSpace(trimmed[n:])
	// Per CommonMark, backtick fence info strings cannot contain backticks (prevents inline ```foo```).
	if c == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, "", false
	}
	return c, n, rest, true
}

var (
	headingRe  = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]|$)`)
	listItemRe = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d{1,9}[.)])[ \t]`)
)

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
	add := func(start, end int, heading string, kind BlockKind, code, unsure bool, text string) {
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
		add(1, end+1, "(frontmatter)", KindFrontmatter, false, false, fmText)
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
	prevBlank := true
	inComment := false // inside a multi-line HTML comment
	// containerFence: a fence opened inside a list item or blockquote, and
	// the container it was in has not ended. What follows in that container
	// is Uncertain: fence tracking there is where the splitter can be wrong.
	containerFence := false

	flush := func(endLine int) {
		inListItem = false
		code, u := isCode, unsure
		isCode, unsure = false, false
		if len(buf) == 0 {
			return
		}
		txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
		if strings.TrimSpace(txt) != "" {
			add(bufStart, endLine, heading, KindBlock, code, u, txt)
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
		for len(buf) > 0 && strings.TrimSpace(buf[len(buf)-1]) == "" {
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
		stripped := strings.TrimSpace(line)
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
			if strings.TrimSpace(view) != "" && vind < fenceBase {
				// CommonMark: a line indented less than its list item's
				// content ends the item, and the code block in it.
				endFence()
				continue
			}
			buf = append(buf, line)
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
			continue
		}

		// The list items a line belongs to: they stay open across blank
		// lines while lines are indented to their content columns.
		for len(lists) > 0 && ind < lists[len(lists)-1] {
			lists = lists[:len(lists)-1]
		}
		base := 0
		if len(lists) > 0 {
			base = lists[len(lists)-1]
		}
		// The container markers (`>`, list markers, in any order) opening
		// the line past its list items' content column.
		cont, depth, outer, opened, listed := peel(el[base:], base)
		if base == 0 && depth == 0 {
			containerFence = false // a top-level line: earlier containers ended
		}

		// Inside an HTML comment nothing opens: its lines are the
		// comment's text, and never edited (Uncertain).
		wasInComment := inComment
		lineUnsure := containerFence || wasInComment || strings.Contains(line, "<!--") || strings.Contains(line, "-->")

		// A fence opens at 0-3 spaces past its container's content column.
		if ch, flen, _, isFence := parseFenceIndent(cont, 3); isFence && !wasInComment {
			flush(i)
			bufStart = i + 1
			lists = append(lists, opened...)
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
			bufStart = i + 1
			isCode = true
			unsure = base > 0 || containerFence
			for i < n && (strings.TrimSpace(lines[i]) == "" || indentOf(expandIndent(lines[i])) >= codeAt) {
				buf = append(buf, lines[i])
				i++
			}
			end := i
			for len(buf) > 0 && strings.TrimSpace(buf[len(buf)-1]) == "" {
				buf = buf[:len(buf)-1]
				end--
			}
			flush(end)
			prevBlank = true
			continue
		}

		inComment = commentOpenAfter(inComment, line)

		// A bare HTML comment delimiter is a block of its own, whatever
		// precedes it, so removing a neighbouring paragraph never takes the
		// delimiter (and with it the comment's boundary) along.
		if commentDelimRe.MatchString(stripped) {
			flush(i)
			add(i+1, i+1, heading, KindBlock, false, true, strings.TrimRight(line, " \t"))
			i++
			prevBlank = false
			continue
		}

		// A `#` line inside a comment is comment text, never a heading.
		if headingRe.MatchString(el) && !wasInComment {
			flush(i)
			lists = lists[:0]
			heading = truncateRunes(stripped, maxContextRunes)
			add(i+1, i+1, heading, KindHeading, false, lineUnsure, line)
			i++
			prevBlank = true // a heading ends a paragraph: indented code may follow
			continue
		}
		prevBlank = false

		breakLine := thematicBreakRe.MatchString(el)
		if breakLine {
			lists = lists[:0] // a thematic break (`- - -` too) ends a list
		} else if !wasInComment {
			lists = append(lists, opened...)
		}
		if m := listItemRe.FindString(el); m != "" {
			flush(i)
			bufStart = i + 1
			buf = append(buf, line)
			unsure = lineUnsure
			inListItem = true
			i++
			continue
		}

		// Flush a list item before an unindented paragraph line or a line
		// opening with a comment closer, while preserving indented
		// continuation lines as part of the list item.
		if inListItem && (ind == 0 || strings.HasPrefix(stripped, "-->")) {
			flush(i)
		}

		if len(buf) == 0 {
			bufStart = i + 1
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

// peel strips the container markers that open s (which starts at column
// col): blockquote `>`s and list markers, in any order, each at most 3
// spaces past the one before. It returns the rest of the line; the
// blockquote depth; the column of the first `>` (col if none); the content
// columns of the list items opened before any `>`; and whether any list
// marker was stripped.
func peel(s string, col int) (rest string, depth, outer int, opened []int, listed bool) {
	rest, outer = s, col
	at := func() int { return col + len(s) - len(rest) }
	for {
		t := strings.TrimLeft(rest, " ")
		if len(rest)-len(t) > 3 || thematicBreakRe.MatchString(t) {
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
		if w > 4 || strings.TrimSpace(after) == "" {
			w = min(w, 1)
		}
		rest, listed = after[w:], true
		if depth == 0 {
			opened = append(opened, at())
		}
	}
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
func commentOpenAfter(open bool, line string) bool {
	for line != "" {
		if open {
			i := strings.Index(line, "-->")
			if i < 0 {
				return true
			}
			line, open = line[i+3:], false
			continue
		}
		o, b := strings.Index(line, "<!--"), strings.IndexByte(line, '`')
		switch {
		case o < 0:
			return false
		case b >= 0 && b < o:
			line = skipCodeSpan(line[b:])
		default:
			line, open = line[o+4:], true
		}
	}
	return open
}

// skipCodeSpan returns what follows the code span s starts with: an opening
// run of N backticks closes only at a run of exactly N. With no closer the
// run is literal text, and only it is skipped.
func skipCodeSpan(s string) string {
	n := len(s) - len(strings.TrimLeft(s, "`"))
	run := s[:n]
	for rest := s[n:]; ; {
		i := strings.Index(rest, run)
		if i < 0 {
			return s[n:]
		}
		j := i + n
		if j < len(rest) && rest[j] == '`' {
			// A longer run: not the closer; skip all of it.
			for j < len(rest) && rest[j] == '`' {
				j++
			}
			rest = rest[j:]
			continue
		}
		return rest[j:]
	}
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
	if len(edits) == 0 {
		return content
	}
	trailingNL := strings.HasSuffix(content, "\n")
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	editAt := make(map[int]LineEdit, len(edits))
	for _, e := range edits {
		editAt[e.StartLine] = e
	}
	blank := func(l string) bool { return strings.TrimSpace(l) == "" }
	type out struct {
		line string
		seam bool // a removal happened just before this line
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
					kept = append(kept, out{line: r, seam: seam})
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
		kept = append(kept, out{line: lines[ln-1], seam: seam})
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
	}
	if len(res) == 0 {
		return ""
	}
	joined := strings.Join(res, "\n")
	if trailingNL || endSeam {
		joined += "\n"
	}
	return joined
}

// Reconstruct removes the exact 1-indexed line ranges marked for removal.
func Reconstruct(content string, removedRanges [][2]int) string {
	edits := make([]LineEdit, 0, len(removedRanges))
	for _, r := range removedRanges {
		edits = append(edits, LineEdit{StartLine: r[0], EndLine: r[1]})
	}
	return ApplyEdits(content, edits)
}

// HeadingLevel returns 1..6 for markdown headings, or 0 otherwise.
func HeadingLevel(line string) int {
	s := strings.TrimLeft(line, " \t")
	lvl := 0
	for lvl < len(s) && s[lvl] == '#' {
		lvl++
	}
	return lvl
}
