package textparts

import (
	"strings"
	"unicode/utf8"
)

const (
	// anchorSize is how many bytes from the start of a word have to stand once in each text for the
	// two places to be taken as one.
	anchorSize = 32
	// nearWords is how many equal bytes between two changes make them one.
	nearWords = 200
)

// Words answers where the new text of one block differs from the stored one, in order and at whole
// characters. It serves a small change in a long block: what it answers always makes the new text of
// the stored one, but need not be the least that does.
func Words(stored, next string) []Part {
	if stored == next {
		return nil
	}
	front := commonPrefix(stored, next)
	back := commonSuffix(stored[front:], next[front:])
	was, is := stored[front:len(stored)-back], next[front:len(next)-back]
	var parts []Part
	from, at := 0, 0
	differs := func(to, end int) {
		part := wholeCharacters(stored, next, Part{Stored: Range{front + from, front + to}, New: Range{front + at, front + end}})
		if last := len(parts) - 1; last >= 0 && part.Stored.Start-parts[last].Stored.End < nearWords {
			parts[last].Stored.End, parts[last].New.End = part.Stored.End, part.New.End
			return
		}
		parts = append(parts, part)
	}
	places, others := anchorsOf(was), anchorsOf(is)
	for place := 0; place >= 0; place = nextWord(is, place) {
		anchor := anchorAt(is, place)
		found, stands := places[anchor]
		if !stands || found < from || place < at || others[anchor] != place {
			continue
		}
		before := commonSuffix(was[from:found], is[at:place])
		after := commonPrefix(was[found:], is[place:])
		differs(found-before, place-before)
		from, at = found+after, place+after
	}
	if from < len(was) || at < len(is) {
		differs(len(was), len(is))
	}
	return parts
}

// anchorsOf answers where each anchor of text stands, or -1 for one that stands twice.
func anchorsOf(text string) map[string]int {
	out := map[string]int{}
	for at := 0; at >= 0; at = nextWord(text, at) {
		anchor := anchorAt(text, at)
		if _, twice := out[anchor]; twice || anchor == "" {
			out[anchor] = -1
			continue
		}
		out[anchor] = at
	}
	return out
}

func anchorAt(text string, at int) string {
	if at+anchorSize > len(text) {
		return ""
	}
	return text[at : at+anchorSize]
}

func nextWord(text string, at int) int {
	space := strings.IndexByte(text[at:], ' ')
	if space < 0 {
		return -1
	}
	return at + space + 1
}

func wholeCharacters(stored, next string, part Part) Part {
	inside := func(text string, at int) bool { return at < len(text) && !utf8.RuneStart(text[at]) }
	for part.Stored.Start > 0 && part.New.Start > 0 && (inside(stored, part.Stored.Start) || inside(next, part.New.Start)) {
		part.Stored.Start--
		part.New.Start--
	}
	for inside(stored, part.Stored.End) || inside(next, part.New.End) {
		part.Stored.End++
		part.New.End++
	}
	return part
}
