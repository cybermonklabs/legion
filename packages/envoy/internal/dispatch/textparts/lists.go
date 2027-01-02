package textparts

import (
	"slices"
	"strings"
)

// BesideItem says whether the line of a list item stands right before or right after a list that the
// texts before and after surround. A reader can take the two for one list then, whatever their stored
// signs are.
func BesideItem(before, after string) bool {
	return endsInList(before) || opensItem(firstLine(strings.TrimLeft(after, "\n")))
}

// Openings are the bytes of text where a line without indentation opens it or follows an empty line.
func Openings(text string) []int {
	var out []int
	opens := true
	for at := 0; at < len(text); {
		line := firstLine(text[at:])
		if blank(line) {
			opens = true
		} else if opens {
			if opens = false; !indented(line) {
				out = append(out, at)
			}
		}
		at += len(line)
	}
	return out
}

// Lines are the bytes of text where a line that is not empty starts.
func Lines(text string) []int {
	var out []int
	for at := 0; at < len(text); {
		line := firstLine(text[at:])
		if !blank(line) {
			out = append(out, at)
		}
		at += len(line)
	}
	return out
}

// SameReach says whether one and other, read alike alone, do so in every document. That holds where
// neither leaves a line open or holds a link definition, and both define the same footnotes in the same
// spelling.
func SameReach(one, other string) bool {
	first, second := readLines(one), readLines(other)
	return first.reason() == "" && second.reason() == "" && slices.Equal(first.labels, second.labels)
}
