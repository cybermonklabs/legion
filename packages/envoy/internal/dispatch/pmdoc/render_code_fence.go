package pmdoc

import (
	"strings"
)

// Stored Markdown sizes a code span's fence and padding from every adjacent code node after its
// opener, even when a different mark closes the span earlier. Keep that suffix's facts without
// copying its text at every opener.
type codeSuffix struct {
	length      int
	first, last byte
	nonPadding  bool
	longest     int
	leading     int
}

// A backtick run crossing a node boundary must count whole, including across all-backtick nodes.
func codeSuffixes(nodes []*Node) []codeSuffix {
	suffixes := make([]codeSuffix, len(nodes)+1)
	for index := len(nodes) - 1; index >= 0; index-- {
		if node := nodes[index]; node.Type == "text" && HasMark(node, "inlineCode") {
			suffixes[index] = suffixes[index+1].after(node.Text)
		}
	}
	return suffixes[:len(nodes)]
}

func (s codeSuffix) after(text string) codeSuffix {
	if text == "" {
		return s
	}
	leading := len(text) - len(strings.TrimLeft(text, "`"))
	trailing := len(text) - len(strings.TrimRight(text, "`"))
	joined := codeSuffix{
		length:     len(text) + s.length,
		first:      text[0],
		last:       s.last,
		nonPadding: s.nonPadding || strings.Trim(text, " \n") != "",
		longest:    max(longestRun(text, '`'), s.longest, trailing+s.leading),
		leading:    leading,
	}
	if s.length == 0 {
		joined.last = text[len(text)-1]
	}
	if leading == len(text) {
		joined.leading += s.leading
	}
	return joined
}

func (s codeSuffix) fence() string {
	return strings.Repeat("`", s.longest+1)
}

func (s codeSuffix) padded() bool {
	if s.length == 0 {
		return false
	}
	return s.first == '`' || s.last == '`' ||
		s.length >= 2 && isCodePadding(s.first) && isCodePadding(s.last) && s.nonPadding
}
