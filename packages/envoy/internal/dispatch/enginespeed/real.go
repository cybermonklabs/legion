package main

import (
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// place is a byte of one run of a textblock.
type place struct{ Run, Byte int }

// inlineRange is a range of a textblock and the range of its next form that stands for it.
type inlineRange struct{ from, to, nextFrom, nextTo place }

// inlineChange is what differs between two forms of one block: some ranges of one textblock.
type inlineChange struct {
	path       []int
	block      *pmdoc.Node
	next       *pmdoc.Node
	ranges     []inlineRange
	start      int
	nestedText bool
}

func isText(block *pmdoc.Node) bool {
	return block.Type == "paragraph" || block.Type == "heading" || block.Type == "table_cell" || block.Type == "table_header"
}

func sameFrame(a, b *pmdoc.Node) bool {
	x, y := *a, *b
	x.Children, y.Children = nil, nil
	return x.Equal(&y)
}

// inlineChangeOf follows the one child that differs down to a textblock, or says where the two
// differ in their blocks.
func inlineChangeOf(was, is *pmdoc.Node) (inlineChange, string) {
	ch := inlineChange{}
	position := 0
	for {
		if was.Type != is.Type {
			return ch, "another kind of block"
		}
		if !sameFrame(was, is) {
			return ch, "another attribute of a " + was.Type
		}
		if was.Type == "code_block" {
			return ch, "code"
		}
		if isText(was) {
			break
		}
		if len(was.Children) != len(is.Children) {
			return ch, "other blocks in a " + was.Type
		}
		differs := -1
		at := 0
		for index := range was.Children {
			if was.Children[index].Equal(is.Children[index]) {
				continue
			}
			if differs >= 0 {
				return ch, "several blocks in a " + was.Type
			}
			differs = index
		}
		if differs < 0 {
			return ch, "nothing differs"
		}
		for _, before := range was.Children[:differs] {
			at += sizeOf(before)
		}
		position += 1 + at
		ch.path = append(ch.path, differs)
		was, is = was.Children[differs], is.Children[differs]
	}
	ch.block, ch.next, ch.start = was, is, position+1
	ch.nestedText = len(ch.path) > 0
	old, next := flatten(was), flatten(is)
	for _, one := range inlinePlaces(old, next) {
		ch.ranges = append(ch.ranges, inlineRange{
			placeIn(was, old, one.old.from), placeIn(was, old, one.old.to),
			placeIn(is, next, one.next.from), placeIn(is, next, one.next.to),
		})
	}
	if len(ch.ranges) == 0 {
		return ch, "nothing differs"
	}
	return ch, ""
}

type atom struct {
	char rune
	node *pmdoc.Node
	run  int
	byte int
}

func (a atom) same(b atom) bool {
	if a.char != b.char {
		return false
	}
	if a.char < 0 {
		return a.node.Equal(b.node)
	}
	return a.node == b.node || sameMarks(a.node, b.node)
}

func sameMarks(a, b *pmdoc.Node) bool {
	if len(a.Marks) != len(b.Marks) {
		return false
	}
	if len(a.Marks) == 0 {
		return true
	}
	x, y := *a, *b
	x.Text, y.Text = "x", "x"
	return x.Equal(&y)
}

func flatten(block *pmdoc.Node) []atom {
	var out []atom
	for run, child := range block.Children {
		if child.Type != "text" {
			out = append(out, atom{-1, child, run, 0})
			continue
		}
		for at, char := range child.Text {
			out = append(out, atom{char, child, run, at})
		}
	}
	return out
}

func placeIn(block *pmdoc.Node, atoms []atom, index int) place {
	if index < len(atoms) {
		return place{Run: atoms[index].run, Byte: atoms[index].byte}
	}
	if len(block.Children) == 0 {
		return place{}
	}
	last := len(block.Children) - 1
	return place{Run: last, Byte: len(block.Children[last].Text)}
}

// units counts the UTF-16 units of a text: one for each character, and one more for each of four bytes.
func units(text string) int {
	size := len(text)
	for len(text) > 0 {
		if len(text) >= 8 && (text[0]|text[1]|text[2]|text[3]|text[4]|text[5]|text[6]|text[7]) < utf8.RuneSelf {
			text = text[8:]
			continue
		}
		part := min(len(text), 8)
		for at := range part {
			if char := text[at]; char >= 0xF0 {
				size++
			} else if char >= utf8.RuneSelf && char < 0xC0 {
				size--
			}
		}
		text = text[part:]
	}
	return size
}

func sizeOf(node *pmdoc.Node) int {
	if node.Type == "text" {
		return units(node.Text)
	}
	if len(node.Children) == 0 && !holdsContent(node.Type) {
		return 1
	}
	size := 2
	for _, child := range node.Children {
		size += sizeOf(child)
	}
	return size
}

func holdsContent(kind string) bool {
	switch kind {
	case "hardbreak", "image", "footnote_reference", "html", "hr":
		return false
	}
	return true
}

func sizeBefore(block *pmdoc.Node, at place) int {
	size := 0
	for _, child := range block.Children[:min(at.Run, len(block.Children))] {
		size += sizeOf(child)
	}
	if at.Run < len(block.Children) {
		size += units(block.Children[at.Run].Text[:at.Byte])
	}
	return size
}

func cutRuns(block *pmdoc.Node, from, to place) []*pmdoc.Node {
	var out []*pmdoc.Node
	for run := from.Run; run <= to.Run && run < len(block.Children); run++ {
		child := block.Children[run]
		if child.Type != "text" {
			if run < to.Run || to.Byte > 0 {
				out = append(out, child)
			}
			continue
		}
		start, end := 0, len(child.Text)
		if run == from.Run {
			start = from.Byte
		}
		if run == to.Run {
			end = to.Byte
		}
		if start < end {
			part := *child
			part.Text = child.Text[start:end]
			out = append(out, &part)
		}
	}
	return out
}

func joined(parts ...[]*pmdoc.Node) []*pmdoc.Node {
	var out []*pmdoc.Node
	for _, part := range parts {
		for _, node := range part {
			if last := len(out) - 1; last >= 0 && node.Type == "text" && out[last].Type == "text" && sameMarks(node, out[last]) {
				whole := *out[last]
				whole.Text += node.Text
				out[last] = &whole
				continue
			}
			out = append(out, node)
		}
	}
	return out
}

// withRuns is block with what stands from first to last of the textblock at path replaced.
func withRuns(block *pmdoc.Node, path []int, first, last place, inner []*pmdoc.Node) *pmdoc.Node {
	out := *block
	if len(path) > 0 {
		out.Children = slices.Clone(block.Children)
		out.Children[path[0]] = withRuns(block.Children[path[0]], path[1:], first, last, inner)
		return &out
	}
	end := place{Run: len(block.Children)}
	out.Children = joined(cutRuns(block, place{}, first), inner, cutRuns(block, last, end))
	return &out
}
