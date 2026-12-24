package citebody

import "regexp"

type Reads struct {
	Passes, Spans, Handed, Longest int
}

type Body struct {
	text  string
	reads *Reads
}

func New(text string, reads *Reads) Body {
	return Body{text: text, reads: reads}
}

func (b Body) Find(re *regexp.Regexp) [][]int {
	if b.reads != nil {
		b.reads.Passes++
	}
	return re.FindAllStringSubmatchIndex(b.text, -1)
}

func (b Body) Span(from, to int) string {
	if b.reads != nil {
		b.reads.Spans++
		b.reads.Handed += to - from
		b.reads.Longest = max(b.reads.Longest, to-from)
	}
	return b.text[from:to]
}
