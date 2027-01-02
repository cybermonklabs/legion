package main

import (
	"bytes"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// seats finds where the paragraphs of a block stand in its text, as whole paragraphs. It compares
// letters alone. Letters that no value, no entity and no line break can part in the text stand there at
// least as often as in the tree, in the same order. So if they stand as often, the n-th place in the
// tree is the n-th place in the text. The engine refuses a place whose text reads otherwise.
type seats struct {
	text   string
	each   []*paragraphAt
	starts []int
	tree   []byte
	source []byte
	// parted are the places in the letters of the tree at which the text may have more letters.
	parted []int
}

// mayPart are the characters of a text that may be written with letters, or that the letters of the
// text hold as a place between two cells or two lines.
const mayPart = "&|\n\r"

// apart stands in the letters between two paragraphs, two lines or two cells. No letter is it.
const apart = 0

// fewLetters is how many letters are looked for at most.
const fewLetters = 160

func seatsOf(block *pmdoc.Node, text string) *seats {
	s := &seats{text: text, each: paragraphsIn(block, -1), tree: make([]byte, 0, len(text)), source: make([]byte, 0, len(text))}
	next := 0
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if next < len(s.each) && s.each[next].node == node {
			s.starts = append(s.starts, len(s.tree))
			next++
		}
		if plain := isPlain(node); node.Type == "text" {
			if !plain {
				s.parted = append(s.parted, len(s.tree))
			}
			for rest := node.Text; rest != ""; {
				end := strings.IndexAny(rest, mayPart)
				s.tree = onlyLetters(s.tree, rest[:max(end, 0)])
				if end < 0 {
					s.tree = onlyLetters(s.tree, rest)
					break
				}
				s.parted, rest = append(s.parted, len(s.tree)), rest[end+1:]
			}
			if !plain {
				s.parted = append(s.parted, len(s.tree))
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
		if node.Type != "text" {
			s.tree = append(s.tree, apart)
		}
	}
	walk(block)
	for index := range len(text) {
		if char := text[index]; isLetter[char] {
			s.source = append(s.source, char)
		} else if char == '\n' || char == '|' {
			s.source = append(s.source, apart)
		}
	}
	return s
}

// often is how many places with the same letters are told apart at most.
const often = 500

func everyPlace(text, letters []byte) []int {
	var out []int
	for at := 0; len(out) <= often; {
		next := bytes.Index(text[at:], letters)
		if next < 0 {
			break
		}
		out = append(out, at+next)
		at += next + 1
	}
	return out
}

// twins gives the places of the letters in the tree and in the text, if each place in the tree is the
// one with the same number in the text.
func (s *seats) twins(letters []byte) (tree, source []int) {
	if len(letters) == 0 {
		return nil, nil
	}
	tree, source = everyPlace(s.tree, letters), everyPlace(s.source, letters)
	if len(tree) != len(source) || len(tree) > often || slices.ContainsFunc(tree, func(at int) bool {
		next, _ := slices.BinarySearch(s.parted, at+1)
		return next < len(s.parted) && s.parted[next] < at+len(letters)
	}) {
		return nil, nil
	}
	return tree, source
}

// byteOf is the byte of the text with a letter of the source.
func (s *seats) byteOf(letter int) int {
	for index := range len(s.text) {
		if char := s.text[index]; isLetter[char] || char == '\n' || char == '|' {
			if letter == 0 {
				return index
			}
			letter--
		}
	}
	return len(s.text)
}

// isPlain says whether a text node's letters stand in the text with nothing else of the node between.
func isPlain(node *pmdoc.Node) bool {
	return node.Type == "text" && !slices.ContainsFunc(node.Marks, func(mark pmdoc.Mark) bool {
		return mark.Type != "strong" && mark.Type != "emphasis" && mark.Type != "strike_through" && mark.Type != "inlineCode"
	})
}

func isWordLetter(char rune) bool { return char >= 128 || isLetter[char] }

// place gives the bytes of the text in which a paragraph stands. A paragraph with a blank before its first
// letter has none: the text before that letter is not known by letters.
func (s *seats) place(index int) (span, bool) {
	p := s.each[index]
	if p.broken && !p.inCell || p.node.Type != "paragraph" || len(p.runs) == 0 {
		return span{}, false
	}
	first := 0
	for run, child := range p.node.Children {
		if !isPlain(child) && (run > 0 || child.Type != "text") {
			break
		}
		first = p.runs[run].at.to
		if !isPlain(child) {
			break
		}
	}
	if before := strings.IndexFunc(p.flat[:first], isWordLetter); before > 0 && strings.ContainsAny(p.flat[:before], " \t") {
		return span{}, false
	}
	letters := onlyLetters(nil, p.flat[:first])
	letters = letters[:min(len(letters), fewLetters)]
	here, there := s.twins(letters)
	at := slices.Index(here, s.starts[index])
	if at < 0 {
		return span{}, false
	}
	at = there[at]
	begin := s.byteOf(at)
	line := span{strings.LastIndexByte(s.text[:begin], '\n') + 1, len(s.text)}
	if end := strings.IndexByte(s.text[begin:], '\n'); end >= 0 {
		line.to = begin + end
	}
	out := span{max(line.from, strings.LastIndexByte(s.text[:begin], ' ')+1), line.to}
	if p.inCell {
		out.to = cellsEnd(s.text, begin)
	}
	return out, true
}

// holding gives the paragraph around a change of the text and its place there.
func (s *seats) holding(from, to int) (*paragraphAt, span, bool) {
	line := span{strings.LastIndexByte(s.text[:from], '\n') + 1, len(s.text)}
	if end := strings.IndexByte(s.text[from:], '\n'); end >= 0 {
		line.to = from + end
	}
	if to > line.to {
		return nil, span{}, false
	}
	before := 0
	for index := range line.from {
		if char := s.text[index]; isLetter[char] || char == '\n' || char == '|' {
			before++
		}
	}
	type piece struct{ at, letter, size int }
	var pieces []piece
	letter := before
	for index := line.from; index < line.to; index++ {
		switch char := s.text[index]; {
		case isLetter[char]:
			if last := len(pieces) - 1; last >= 0 && pieces[last].letter+pieces[last].size == letter && !strings.ContainsFunc(s.text[pieces[last].at:index], isMark) {
				pieces[last].size++
			} else {
				pieces = append(pieces, piece{index, letter, 1})
			}
			letter++
		case char == '|':
			letter++
		}
	}
	far := func(p piece) int { return max(p.at-to, from-p.at, 0) }
	slices.SortStableFunc(pieces, func(a, b piece) int { return far(a) - far(b) })
	for _, one := range pieces[:min(len(pieces), 8)] {
		letters := s.source[one.letter:][:min(one.size, fewLetters)]
		there, here := s.twins(letters)
		at := slices.Index(here, one.letter)
		if at < 0 {
			continue
		}
		index, found := slices.BinarySearch(s.starts, there[at])
		if !found {
			index--
		}
		if index < 0 {
			continue
		}
		if place, ok := s.place(index); ok && place.from <= from && from <= place.to {
			return s.each[index], place, true
		}
	}
	return nil, span{}, false
}

func isMark(char rune) bool { return char < 128 && isSign[char] }

// seat names the place of a paragraph as the engine takes it, and as the comparison counts it.
func seatOf(ancestors []*pmdoc.Node, index int) (seat, place string) {
	parent := ancestors[len(ancestors)-1]
	depth := 0
	for _, node := range ancestors {
		if strings.HasSuffix(node.Type, "_list") {
			depth++
		}
	}
	nested := ""
	if depth > 1 {
		nested = " of a nested list"
	}
	switch {
	case strings.HasPrefix(parent.Type, "table_"):
		return "cell", "in a cell"
	case parent.Type == "list_item" && index > 0:
		return "line", "later in an item" + nested
	case parent.Type == "list_item":
		if item, ok := parent.Attrs.Core.(pmdoc.ListItemAttrs); ok {
			if checked, is := item.Checked.Get(); is && checked {
				return "done task", "first in an item with a box" + nested
			} else if is {
				return "open task", "first in an item with a box" + nested
			}
		}
		return "item", "first in an item" + nested
	case parent.Type == "blockquote":
		return "line", "in a quotation"
	case parent.Type == "doc":
		return "line", "by itself"
	}
	return "line", "in another block"
}
