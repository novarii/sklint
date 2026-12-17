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
	Text      string    `json:"text"`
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

	// Optional YAML frontmatter
	if n > 0 && strings.TrimSpace(lines[0]) == "---" {
		end := 1
		for end < n && strings.TrimSpace(lines[end]) != "---" {
			end++
		}
		if end < n {
			blocks = append(blocks, Block{
				Index:     0,
				StartLine: 1,
				EndLine:   end + 1,
				Heading:   "(frontmatter)",
				Kind:      KindFrontmatter,
				Text:      strings.Join(lines[0:end+1], "\n"),
			})
			i = end + 1
		}
	}

	heading := "(top)"
	var buf []string
	bufStart := i + 1
	inFence := false

	flush := func(endLine int) {
		if len(buf) == 0 {
			return
		}
		txt := strings.TrimRight(strings.Join(buf, "\n"), " \t\n")
		if strings.TrimSpace(txt) != "" {
			blocks = append(blocks, Block{
				Index:     len(blocks),
				StartLine: bufStart,
				EndLine:   endLine,
				Heading:   heading,
				Kind:      KindBlock,
				Text:      txt,
			})
		}
		buf = buf[:0]
	}

	for i < n {
		line := lines[i]
		stripped := strings.TrimSpace(line)

		if strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~") {
			if !inFence {
				flush(i)
				bufStart = i + 1
				buf = append(buf, line)
				inFence = true
			} else {
				buf = append(buf, line)
				inFence = false
				flush(i + 1)
			}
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
				Index:     len(blocks),
				StartLine: i + 1,
				EndLine:   i + 1,
				Heading:   heading,
				Kind:      KindHeading,
				Text:      line,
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
			i++
			continue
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

// Reconstruct removes the exact 1-indexed line ranges marked for removal while
// preserving original formatting byte-for-byte on all untouched lines.
func Reconstruct(content string, removedRanges [][2]int) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	removed := make([]bool, len(lines)+2)
	for _, r := range removedRanges {
		for ln := r[0]; ln <= r[1] && ln < len(removed); ln++ {
			if ln >= 1 {
				removed[ln] = true
			}
		}
	}
	kept := make([]string, 0, len(lines))
	for idx, line := range lines {
		if !removed[idx+1] {
			kept = append(kept, line)
		}
	}
	out := multiNLRe.ReplaceAllString(strings.Join(kept, "\n"), "\n\n")
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	return out + "\n"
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
