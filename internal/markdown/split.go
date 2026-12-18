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
	Index            int       `json:"index"`
	StartLine        int       `json:"start_line"` // 1-indexed inclusive
	EndLine          int       `json:"end_line"`   // 1-indexed inclusive
	Heading          string    `json:"heading"`
	Kind             BlockKind `json:"kind"`
	Text             string    `json:"text"`
	SkillName        string    `json:"-"`
	SkillDescription string    `json:"-"`
}

type SkillMeta struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

const maxDescriptionRunes = 250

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

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "---" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Only match top-level keys (column 0).
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		if key != "name" && key != "description" {
			continue
		}
		val := strings.TrimSpace(line[colon+1:])
		if val == "" || val == ">" || val == ">-" || val == ">+" || val == "|" || val == "|-" || val == "|+" {
			var parts []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if strings.TrimSpace(next) == "---" {
					break
				}
				if strings.TrimSpace(next) == "" {
					i++
					continue
				}
				if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break
				}
				parts = append(parts, strings.TrimSpace(next))
				i++
			}
			val = strings.Join(parts, " ")
		} else {
			// Also join indented continuation lines for folded plain scalars.
			var parts []string
			parts = append(parts, unquoteYAML(val))
			for i+1 < len(lines) {
				next := lines[i+1]
				if strings.TrimSpace(next) == "---" || strings.TrimSpace(next) == "" {
					break
				}
				if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
					break
				}
				parts = append(parts, strings.TrimSpace(next))
				i++
			}
			val = strings.Join(parts, " ")
		}
		val = strings.Join(strings.Fields(unquoteYAML(val)), " ")
		if key == "name" && meta.Name == "" {
			meta.Name = val
		} else if key == "description" && meta.Description == "" {
			meta.Description = truncateRunes(val, maxDescriptionRunes)
		}
	}
	return meta
}

// ExtractFrontmatter splits a leading YAML frontmatter block (including its closing `---` line)
// from the remainder of the document.
func ExtractFrontmatter(content string) (fm string, rest string, ok bool) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return "", content, false
	}
	for end := 1; end < len(lines); end++ {
		if strings.TrimSpace(lines[end]) == "---" {
			fm = strings.Join(lines[:end+1], "\n")
			if end+1 < len(lines) {
				rest = strings.Join(lines[end+1:], "\n")
			}
			return fm, rest, true
		}
	}
	return "", content, false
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
		body := strings.TrimLeft(strings.ReplaceAll(newContent, "\r\n", "\n"), "\n")
		if body == "" {
			return exFM + "\n", exFM, "", true
		}
		return exFM + "\n\n" + body, exFM, "", true
	}
	if exFM == upFM {
		return newContent, exFM, upFM, false
	}
	if upRest == "" {
		return exFM + "\n", exFM, upFM, true
	}
	return exFM + "\n" + upRest, exFM, upFM, true
}

// FrontmatterDiff formats a concise line-by-line diff between oldFM and newFM for stderr notices.
func FrontmatterDiff(oldFM, newFM string) string {
	oldLines := strings.Split(strings.ReplaceAll(oldFM, "\r\n", "\n"), "\n")
	newLines := strings.Split(strings.ReplaceAll(newFM, "\r\n", "\n"), "\n")
	oldSet := make(map[string]int, len(oldLines))
	for _, l := range oldLines {
		oldSet[l]++
	}
	newSet := make(map[string]int, len(newLines))
	for _, l := range newLines {
		newSet[l]++
	}
	var b strings.Builder
	b.WriteString("--- on-disk frontmatter\n+++ upstream frontmatter\n")
	for _, l := range oldLines {
		if newSet[l] > 0 {
			newSet[l]--
		} else {
			b.WriteString("- " + l + "\n")
		}
	}
	for _, l := range newLines {
		if oldSet[l] > 0 {
			oldSet[l]--
		} else {
			b.WriteString("+ " + l + "\n")
		}
	}
	return b.String()
}

// parseFence parses a CommonMark fenced code opener/closer line.
// Returns the fence character ('`' or '~'), run length (>=3), trimmed info string, and ok.
func parseFence(line string) (ch byte, length int, info string, ok bool) {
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
	headingRe  = regexp.MustCompile(`^#{1,6}\s+`)
	listItemRe = regexp.MustCompile(`^([-*+]\s+|\d+\.\s+)`)
	multiNLRe  = regexp.MustCompile(`\n{3,}`)
)

// Split deterministically divides a SKILL.md document into frontmatter, headings,
// fenced code blocks, paragraphs, and individual top-level list items so surgical
// stripping never damages sibling list items or code blocks.
func Split(content string) []Block {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	n := len(lines)
	blocks := make([]Block, 0, 64)
	i := 0
	var meta SkillMeta

	// Optional YAML frontmatter
	if n > 0 && strings.TrimSpace(lines[0]) == "---" {
		end := 1
		for end < n && strings.TrimSpace(lines[end]) != "---" {
			end++
		}
		if end < n {
			fmText := strings.Join(lines[0:end+1], "\n")
			meta = ExtractMeta(fmText)
			blocks = append(blocks, Block{
				Index:            0,
				StartLine:        1,
				EndLine:          end + 1,
				Heading:          "(frontmatter)",
				Kind:             KindFrontmatter,
				Text:             fmText,
				SkillName:        meta.Name,
				SkillDescription: meta.Description,
			})
			i = end + 1
		}
	}

	heading := "(top)"
	var buf []string
	bufStart := i + 1
	inFence := false
	var fenceChar byte
	fenceLen := 0
	inListItem := false

	flush := func(endLine int) {
		inListItem = false
		if len(buf) == 0 {
			return
		}
		txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
		if strings.TrimSpace(txt) != "" {
			blocks = append(blocks, Block{
				Index:            len(blocks),
				StartLine:        bufStart,
				EndLine:          endLine,
				Heading:          heading,
				Kind:             KindBlock,
				Text:             txt,
				SkillName:        meta.Name,
				SkillDescription: meta.Description,
			})
		}
		buf = buf[:0]
	}

	for i < n {
		line := lines[i]
		stripped := strings.TrimSpace(line)

		if ch, flen, info, isFence := parseFence(line); isFence {
			if !inFence {
				flush(i)
				bufStart = i + 1
				buf = append(buf, line)
				inFence = true
				fenceChar = ch
				fenceLen = flen
				i++
				continue
			}
			if ch == fenceChar && flen >= fenceLen && info == "" {
				buf = append(buf, line)
				inFence = false
				fenceChar = 0
				fenceLen = 0
				flush(i + 1)
				i++
				continue
			}
			// Nested/mismatched fence line inside an active fence: keep as literal content.
			buf = append(buf, line)
			i++
			continue
		}

		if inFence {
			buf = append(buf, line)
			i++
			continue
		}

		if headingRe.MatchString(stripped) {
			flush(i)
			heading = stripped
			blocks = append(blocks, Block{
				Index:            len(blocks),
				StartLine:        i + 1,
				EndLine:          i + 1,
				Heading:          heading,
				Kind:             KindHeading,
				Text:             line,
				SkillName:        meta.Name,
				SkillDescription: meta.Description,
			})
			i++
			continue
		}

		if stripped == "" {
			flush(i)
			i++
			continue
		}

		if listItemRe.MatchString(line) {
			flush(i)
			bufStart = i + 1
			buf = append(buf, line)
			inListItem = true
			i++
			continue
		}

		// Flush a list item before an unindented paragraph line or HTML comment closer (`-->`),
		// while preserving indented continuation lines as part of the list item.
		if inListItem {
			isIndented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
			if !isIndented || strings.HasPrefix(stripped, "-->") {
				flush(i)
			}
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

type LineEdit struct {
	StartLine   int    // 1-indexed inclusive
	EndLine     int    // 1-indexed inclusive
	Replacement string // empty string deletes the range; non-empty replaces it in-place
}

// ApplyEdits removes or replaces exact 1-indexed line ranges while preserving
// original formatting byte-for-byte on all untouched lines.
func ApplyEdits(content string, edits []LineEdit) string {
	if len(edits) == 0 {
		return content
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	editAt := make(map[int]LineEdit, len(edits))
	for _, e := range edits {
		editAt[e.StartLine] = e
	}
	kept := make([]string, 0, len(lines))
	for ln := 1; ln <= len(lines); ln++ {
		if e, ok := editAt[ln]; ok {
			if e.Replacement != "" {
				kept = append(kept, strings.Split(e.Replacement, "\n")...)
			}
			ln = e.EndLine
			continue
		}
		kept = append(kept, lines[ln-1])
	}
	out := multiNLRe.ReplaceAllString(strings.Join(kept, "\n"), "\n\n")
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	return out + "\n"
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
