package markdown

import (
	"regexp"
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
	IsCode           bool   `json:"is_code,omitempty"`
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

var (
	skillKeyRe = regexp.MustCompile(`^(?:\{.*)?["']?(?:name|description)["']?\s*:`)
	// yamlTopRe: what may start a root-level line inside YAML frontmatter
	// (keys, quoted keys, sequence items, comments, flow closers).
	yamlTopRe = regexp.MustCompile(`^(?:["']?[\p{L}\p{N}_$][^:]*["']?\s*:(?:\s|$)|- |-$|#|[\]}{\[])`)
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
	if !hasEx {
		return newContent, "", "", false
	}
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
	if strings.ReplaceAll(exFM, "\r\n", "\n") == strings.ReplaceAll(upFM, "\r\n", "\n") {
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
	add := func(start, end int, heading string, kind BlockKind, code bool, text string) {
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
		add(1, end+1, "(frontmatter)", KindFrontmatter, false, fmText)
		i = end + 1
	}

	heading := "(top)"
	var buf []string
	bufStart := i + 1
	inFence := false
	fenceQuote := false // the open fence sits inside a blockquote
	isCode := false
	fenceBase := 0 // column the fence's container content starts at
	var fenceChar byte
	fenceLen := 0
	inListItem := false
	listCol := -1 // content column of the open list item, across blank lines
	prevBlank := true

	flush := func(endLine int) {
		inListItem = false
		code := isCode
		isCode = false
		if len(buf) == 0 {
			return
		}
		txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
		if strings.TrimSpace(txt) != "" {
			add(bufStart, endLine, heading, KindBlock, code, txt)
		}
		buf = buf[:0]
	}
	// endFence ends an unclosed fence before line i (its container ended):
	// the code block is what came before, trailing blank lines excluded.
	endFence := func() {
		inFence, fenceQuote, fenceChar, fenceLen = false, false, 0, 0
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
			if fenceQuote {
				v, quoted := unquote(el)
				if !quoted {
					endFence() // the blockquote ended, and its code block with it
					continue
				}
				view = v
			}
			vind := indentOf(view)
			if strings.TrimSpace(view) != "" && vind < fenceBase {
				// CommonMark: a line indented less than its list item's
				// content ends the item, and the code block in it.
				endFence()
				listCol = -1
				continue
			}
			buf = append(buf, line)
			// CommonMark: a closing fence sits at most 3 spaces past its
			// container's content column (never past the opener's indent).
			if ch, flen, info, ok := parseFenceIndent(view, fenceBase+3); ok && vind >= fenceBase && ch == fenceChar && flen >= fenceLen && info == "" {
				inFence, fenceQuote, fenceChar, fenceLen = false, false, 0, 0
				flush(i + 1)
				prevBlank = true
			}
			i++
			continue
		}

		// The list item a line belongs to: it stays open across blank lines
		// while lines are indented to its content column.
		if stripped != "" && listCol >= 0 && ind < listCol && !listItemRe.MatchString(el) {
			listCol = -1
		}
		base := 0
		if listCol >= 0 && ind >= listCol {
			base = listCol
		}

		// A fence opens at 0-3 spaces past its container's content column, or
		// right after a list marker (`- ```text`). In a blockquote, the `>`
		// prefix is the container.
		view, quoted := unquote(el)
		fenceLine, fenceAt := view, base
		if quoted {
			fenceAt = 0
		}
		if m := listItemRe.FindString(view); m != "" {
			rest := view[len(m):]
			if _, _, _, ok := parseFenceIndent(rest, 3); ok {
				fenceAt = len(m) + indentOf(rest)
				fenceLine = strings.Repeat(" ", len(m)) + rest
			}
		}
		if ch, flen, _, isFence := parseFenceIndent(fenceLine, fenceAt+3); isFence && indentOf(fenceLine) >= fenceAt {
			flush(i)
			bufStart = i + 1
			if fenceLine != view && !quoted {
				listCol = fenceAt
			}
			fenceBase = fenceAt
			buf = append(buf, line)
			inFence, fenceQuote, isCode, fenceChar, fenceLen = true, quoted, true, ch, flen
			i++
			continue
		}

		// Indented code: 4+ columns past the container's content column,
		// after a blank line or a heading.
		codeAt := base + 4
		if prevBlank && len(buf) == 0 && stripped != "" && ind >= codeAt {
			bufStart = i + 1
			isCode = true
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

		// A bare HTML comment delimiter is a block of its own, whatever
		// precedes it, so removing a neighbouring paragraph never takes the
		// delimiter (and with it the comment's boundary) along.
		if commentDelimRe.MatchString(stripped) {
			flush(i)
			add(i+1, i+1, heading, KindBlock, false, strings.TrimRight(line, " \t"))
			i++
			prevBlank = false
			continue
		}

		if headingRe.MatchString(el) {
			flush(i)
			listCol = -1
			heading = truncateRunes(stripped, maxContextRunes)
			add(i+1, i+1, heading, KindHeading, false, line)
			i++
			prevBlank = true // a heading ends a paragraph: indented code may follow
			continue
		}

		if stripped == "" {
			flush(i)
			i++
			prevBlank = true
			continue
		}
		prevBlank = false

		if m := listItemRe.FindString(el); m != "" {
			flush(i)
			bufStart = i + 1
			buf = append(buf, line)
			inListItem = true
			listCol = listContentCol(el, m)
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
		i++
	}
	flush(n)
	return blocks
}

// commentDelimRe matches a line that is only an HTML comment opener, closer,
// or an empty comment.
var commentDelimRe = regexp.MustCompile(`^(?:<!--|-->|<!--\s*-->)$`)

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

// unquote strips blockquote markers (`>` with up to 3 spaces before and one
// optional space after, nested ones too) and reports whether there were any.
func unquote(s string) (string, bool) {
	quoted := false
	for {
		t := strings.TrimLeft(s, " ")
		if len(s)-len(t) > 3 || !strings.HasPrefix(t, ">") {
			return s, quoted
		}
		s = strings.TrimPrefix(t[1:], " ")
		quoted = true
	}
}

// listContentCol is where a list item's content starts: after its marker m
// and up to 3 more spaces (more than that is indented code in the item).
func listContentCol(line, m string) int {
	rest := line[len(m):]
	if extra := indentOf(rest); extra <= 3 && strings.TrimSpace(rest) != "" {
		return len(m) + extra
	}
	return len(m)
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
				eol := strings.HasSuffix(lines[ln-1], "\r")
				for _, r := range strings.Split(e.Replacement, "\n") {
					if eol {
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
