package text

import "strings"

const removedBlock = "<!-- -->"

type fenceCut struct {
	drop                     func(info, body string) bool
	text                     string
	start, prefix, end, next int
	info                     string
	body, out                strings.Builder
	kept                     int
	discard, dropped         bool
}

func (c *fenceCut) open(line *lineCursor, start, end, next int, info string, discard bool) {
	if c == nil {
		return
	}
	prefix := line.at
	if line.column > line.start {
		prefix++
	}
	c.start, c.prefix, c.end, c.next = start, prefix, end, next
	c.info, c.discard = info, discard
	c.body.Reset()
}

func (c *fenceCut) content(value string) {
	if c != nil {
		c.body.WriteString(value)
	}
}

func (c *fenceCut) close(past int) {
	if c == nil || !c.drop(c.info, c.body.String()) {
		return
	}
	if !c.dropped {
		c.out.Grow(len(c.text))
	}
	c.dropped = true
	c.out.WriteString(c.text[c.kept:c.start])
	if !c.discard {
		c.out.WriteString(c.text[c.start:c.prefix])
		c.out.WriteString(removedBlock)
		c.out.WriteString(c.text[c.end:c.next])
	}
	c.kept = past
}

// DropFences removes the fenced blocks selected by drop in one reading of the original Markdown.
// The callback receives each block's info and body without its containers' markers. Retained lines
// stay byte-identical and in order; a closed comment keeps a removed block's container and boundary
// where needed. Answers have no front matter, so exposing a leading --- adds one newline.
func DropFences(markdown string, drop func(info, body string) bool) string {
	unmarked, mark := WithoutLeadingMark(markdown)
	cut := fenceCut{drop: drop, text: unmarked}
	readBlocks(unmarked, 0, false, &cut)
	if !cut.dropped {
		return markdown
	}
	cut.out.WriteString(unmarked[cut.kept:])
	return WithoutFrontMatter(markdown[:mark] + cut.out.String())
}

// WithoutFrontMatter is markdown with a newline before the --- that it opens with, if it opens with
// one: no front matter starts there, and the --- is the rule that its author wrote.
func WithoutFrontMatter(markdown string) string {
	unmarked, mark := WithoutLeadingMark(markdown)
	if past, unclosed := FrontMatterEnd(unmarked); past > 0 || unclosed {
		return markdown[:mark] + "\n" + unmarked
	}
	return markdown
}
