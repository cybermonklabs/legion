package main

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// pageMarks says that the stored blocks that change hold the marks of a page that people talk about.
var pageMarks bool

type markSpan struct {
	from, to int
	mark     pmdoc.Mark
}

type marker struct{ given int }

func (m *marker) author() pmdoc.Attr[string] {
	m.given++
	return pmdoc.Some(fmt.Sprintf("user:person-%d", m.given))
}

func (m *marker) comment() pmdoc.Mark {
	by := m.author()
	return pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{
		ID: pmdoc.Some(fmt.Sprintf("00000000-0000-4000-8000-%012d", m.given)), By: by,
	}}}
}

func (m *marker) suggestion() pmdoc.Mark {
	by := m.author()
	return pmdoc.Mark{Type: "proofSuggestion", Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
		ID: pmdoc.Some(fmt.Sprintf("00000000-0000-4000-8000-%012d", m.given)), By: by,
		Kind: pmdoc.Some("replace"), Content: pmdoc.Some("other words than these"), Status: pmdoc.Some("pending"),
	}}}
}

func (m *marker) authored() pmdoc.Mark {
	return pmdoc.Mark{Type: "proofAuthored", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{By: m.author()}}}
}

// withMarks puts an author on each sentence of a changed block, comments and suggestions at the changed
// words and beside them, five comments on a long paragraph, and one suggestion over the end of the block
// and the start of the next.
func withMarks(changes []realChange) []realChange {
	m, out := &marker{}, slices.Clone(changes)
	for index, ch := range out {
		stored, tree := *ch.stored, *ch.stored.tree
		tree.Children = slices.Clone(tree.Children)
		across := m.suggestion()
		tree.Children[ch.block] = m.block(tree.Children[ch.block], ch.is, across)
		if next := ch.block + 1; next < len(tree.Children) {
			if lines := textLines(tree.Children[next]); len(lines) > 0 {
				end := min(len(lineText(lines[0])), 40)
				tree.Children[next] = withLines(tree.Children[next], map[*pmdoc.Node]*pmdoc.Node{lines[0]: withSpans(lines[0], []markSpan{{0, end, across}})})
			}
		}
		stored.tree = &tree
		out[index].stored = &stored
	}
	return out
}

func (m *marker) block(was, is *pmdoc.Node, across pmdoc.Mark) *pmdoc.Node {
	lines, next := textLines(was), textLines(is)
	first := 0
	for first < min(len(lines), len(next)) && lineText(lines[first]) == lineText(next[first]) {
		first++
	}
	last := 0
	for last < min(len(lines), len(next))-first && lineText(lines[len(lines)-1-last]) == lineText(next[len(next)-1-last]) {
		last++
	}
	to := map[*pmdoc.Node]*pmdoc.Node{}
	for index, line := range lines {
		text := lineText(line)
		var spans []markSpan
		for from := 0; from < len(text); {
			end := len(text)
			if stop := strings.Index(text[from:], ". "); stop >= 0 {
				end = from + stop + 2
			}
			spans = append(spans, markSpan{from, end, m.authored()})
			from = end
		}
		if index >= first && index < len(lines)-last {
			changed := []wordPlace{{old: span{0, len(text)}}}
			if index < len(next)-last {
				changed = placesIn(text, lineText(next[index]), near)
			}
			for _, place := range changed {
				spans = append(spans,
					markSpan{place.old.from - 3, place.old.to + 3, m.comment()},
					markSpan{place.old.to + 3, place.old.to + 40, m.comment()},
					markSpan{place.old.from - 40, place.old.from + 2, m.suggestion()})
			}
			if len(text) > windowsFrom {
				for at := range 5 {
					from := (at + 1) * len(text) / 7
					spans = append(spans, markSpan{from, from + 80, m.comment()})
				}
			}
		}
		if index == len(lines)-1 {
			spans = append(spans, markSpan{len(text) - 40, len(text), across})
		}
		to[line] = withSpans(line, spans)
	}
	return withLines(was, to)
}

func textLines(node *pmdoc.Node) []*pmdoc.Node {
	if node.Type == "code_block" {
		return nil
	}
	if slices.ContainsFunc(node.Children, func(child *pmdoc.Node) bool { return child.Type == "text" }) {
		return []*pmdoc.Node{node}
	}
	var out []*pmdoc.Node
	for _, child := range node.Children {
		out = append(out, textLines(child)...)
	}
	return out
}

func lineText(line *pmdoc.Node) string {
	var out strings.Builder
	for _, child := range line.Children {
		out.WriteString(child.Text)
	}
	return out.String()
}

func withLines(node *pmdoc.Node, to map[*pmdoc.Node]*pmdoc.Node) *pmdoc.Node {
	if line := to[node]; line != nil {
		return line
	}
	if len(node.Children) == 0 {
		return node
	}
	out := *node
	out.Children = make([]*pmdoc.Node, len(node.Children))
	for index, child := range node.Children {
		out.Children[index] = withLines(child, to)
	}
	return &out
}

func withSpans(line *pmdoc.Node, spans []markSpan) *pmdoc.Node {
	out, at := *line, 0
	out.Children = nil
	for _, child := range line.Children {
		if child.Type != "text" {
			out.Children = append(out.Children, child)
			continue
		}
		own, borders := []markSpan{}, []int{0, len(child.Text)}
		for _, one := range spans {
			if one.from >= at+len(child.Text) || one.to <= at {
				continue
			}
			from, to := runeAt(child.Text, one.from-at), runeAt(child.Text, one.to-at)
			own, borders = append(own, markSpan{from, to, one.mark}), append(borders, from, to)
		}
		slices.Sort(borders)
		borders = slices.Compact(borders)
		for index, from := range borders[:len(borders)-1] {
			part := *child
			part.Text, part.Marks = child.Text[from:borders[index+1]], slices.Clone(child.Marks)
			for _, one := range own {
				if one.from <= from && from < one.to {
					part.Marks = append(part.Marks, one.mark)
				}
			}
			out.Children = append(out.Children, &part)
		}
		at += len(child.Text)
	}
	return &out
}

func runeAt(text string, at int) int {
	at = min(max(at, 0), len(text))
	for at > 0 && at < len(text) && !utf8.RuneStart(text[at]) {
		at--
	}
	return at
}

// withoutMarks is the subject with no such mark in the blocks that the upload changes. The server takes
// them off before it looks for what to hand over, so the time of it counts, also where none stands there.
func (s *subject) withoutMarks(places []stretch) *subject {
	out, tree := *s, *s.tree
	tree.Children = slices.Clone(tree.Children)
	for _, place := range places {
		for at := place.first; at < place.end; at++ {
			tree.Children[at] = pmdoc.StripAnchorMarks(tree.Children[at])
		}
	}
	out.tree = &tree
	return &out
}
