package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// near is how many bytes may stand between two changed places of one block that are cut as one piece.
var near = 200

type oneChange struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	With string `json:"with"`
}

// wordPlace is a range of the old words and the range of the new ones that stands for it.
type wordPlace struct{ old, next span }

// differing compares two lists of words and gives the places where they differ.
func differing(old, next []string) []wordPlace {
	var out []wordPlace
	at, to := 0, 0
	gap := func(endOld, endNext int) {
		if at < endOld || to < endNext {
			out = append(out, wordPlace{span{at, endOld}, span{to, endNext}})
		}
		at, to = endOld+1, endNext+1
	}
	for index, match := range matchLines(old, next) {
		if match >= 0 {
			gap(index, match)
		}
	}
	gap(len(old), len(next))
	return out
}

func words(text string) []string { return strings.SplitAfter(text, " ") }

// placesIn gives the places where two texts differ, in bytes, each at its first and last letter that
// differs, with those that stand near one another as one.
func placesIn(old, next string, near int) []wordPlace {
	first, last, end := textChange(old, next)
	first = strings.LastIndexByte(old[:first], ' ') + 1
	if blank := strings.IndexByte(old[last:], ' '); blank >= 0 {
		last, end = last+blank+1, end+blank+1
	} else {
		last, end = len(old), len(next)
	}
	a, b := words(old[first:last]), words(next[first:end])
	startsA, startsB := startsOf(a), startsOf(b)
	for index := range startsA {
		startsA[index] += first
	}
	for index := range startsB {
		startsB[index] += first
	}
	var out []wordPlace
	for _, place := range differing(a, b) {
		one := wordPlace{span{startsA[place.old.from], startsA[place.old.to]}, span{startsB[place.next.from], startsB[place.next.to]}}
		from, to, end := textChange(old[one.old.from:one.old.to], next[one.next.from:one.next.to])
		one = wordPlace{span{one.old.from + from, one.old.from + to}, span{one.next.from + from, one.next.from + end}}
		if last := len(out) - 1; last >= 0 && one.old.from-out[last].old.to < near {
			out[last].old.to, out[last].next.to = one.old.to, one.next.to
			continue
		}
		out = append(out, one)
	}
	return out
}

func startsOf(words []string) []int {
	starts := make([]int, len(words)+1)
	for index, word := range words {
		starts[index+1] = starts[index] + len(word)
	}
	return starts
}

// textChanges is the change from one text of a block to the next, counted in UTF-16 units.
func textChanges(old, next string) []oneChange {
	plain := isASCII(old)
	var out []oneChange
	for _, place := range placesIn(old, next, near) {
		change := oneChange{place.old.from, place.old.to, next[place.next.from:place.next.to]}
		if !plain {
			change.From = units(old[:place.old.from])
			change.To = change.From + units(old[place.old.from:place.old.to])
		}
		out = append(out, change)
	}
	return out
}

func changedText(text string, changes []oneChange) string {
	plain := isASCII(text)
	var out strings.Builder
	at := 0
	for _, change := range changes {
		from, to := change.From, change.To
		if !plain {
			from, to = bytesAt(text, from, to)
		}
		out.WriteString(text[at:from])
		out.WriteString(change.With)
		at = to
	}
	out.WriteString(text[at:])
	return out.String()
}

// inlinePlaces gives the places where two forms of one textblock differ, as ranges of their atoms.
func inlinePlaces(old, next []atom) []wordPlace {
	wordsOf := func(atoms []atom) (words []string, starts []int) {
		var word strings.Builder
		names := map[*pmdoc.Node]string{}
		for index, one := range atoms {
			if word.Len() == 0 {
				starts = append(starts, index)
			}
			name, ok := names[one.node]
			if !ok {
				bare := *one.node
				if bare.Text != "" {
					bare.Text = "x"
				}
				name = string(blockJSON(&pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{&bare}}))
				names[one.node] = name
			}
			if word.Len() == 0 {
				word.WriteString(name)
			}
			word.WriteRune(max(one.char, 0))
			if one.char < 0 || one.char == ' ' || index+1 == len(atoms) || atoms[index+1].run != one.run {
				words = append(words, word.String())
				word.Reset()
			}
		}
		return words, append(starts, len(atoms))
	}
	a, startsA := wordsOf(old)
	b, startsB := wordsOf(next)
	var out []wordPlace
	for _, place := range differing(a, b) {
		one := wordPlace{span{startsA[place.old.from], startsA[place.old.to]}, span{startsB[place.next.from], startsB[place.next.to]}}
		for one.old.from < one.old.to && one.next.from < one.next.to && old[one.old.from].same(next[one.next.from]) {
			one.old.from, one.next.from = one.old.from+1, one.next.from+1
		}
		for one.old.from < one.old.to && one.next.from < one.next.to && old[one.old.to-1].same(next[one.next.to-1]) {
			one.old.to, one.next.to = one.old.to-1, one.next.to-1
		}
		if last := len(out) - 1; last >= 0 && one.old.from-out[last].old.to < near {
			out[last].old.to, out[last].next.to = one.old.to, one.next.to
			continue
		}
		out = append(out, one)
	}
	return out
}

func (c oneChange) String() string { return fmt.Sprintf("from %d to %d with %q", c.From, c.To, c.With) }

// changeSize says how long the new text is from the first place that differs to the last, how much of
// it is new and in how many places.
func changeSize(old, next string) (span, changed, places int) {
	found := placesIn(old, next, 1)
	if len(found) == 0 {
		return 0, 0, 0
	}
	for _, place := range found {
		changed += max(place.next.to-place.next.from, place.old.to-place.old.from)
	}
	return found[len(found)-1].next.to - found[0].next.from, changed, len(found)
}
