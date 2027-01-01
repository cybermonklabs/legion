package pmdoc

import (
	"slices"
	"sort"
	"strings"
)

// changedChildrenOf answers which children of a typed container an edit changed, each with the next
// written child on both sides that is no list, because the marker of a list follows the lists
// before it. Of a container that the edit left alone it answers no child.
func changedChildrenOf(before, after *Node) (children changedWindow, ok bool) {
	if before == nil || before.Type != after.Type || len(before.Children) == 0 || len(after.Children) == 0 {
		return changedWindow{}, false
	}
	if _, typed := typedBlock(after.Type); !typed {
		return changedWindow{}, false
	}
	old, next := before.Children, after.Children
	shorter, first, following := min(len(old), len(next)), 0, 0
	for first < shorter && old[first].EqualWithBlockIDs(next[first]) {
		first++
	}
	if first == len(old) && first == len(next) {
		return changedWindow{}, true
	}
	for following < shorter-first && old[len(old)-1-following].EqualWithBlockIDs(next[len(next)-1-following]) {
		following++
	}
	for first > 0 {
		first--
		if writtenClass(next[first]) == 0 {
			break
		}
	}
	for following > 0 {
		following--
		if writtenClass(next[len(next)-1-following]) == 0 {
			break
		}
	}
	return changedWindow{blockSpan{first, len(old) - following}, blockSpan{first, len(next) - following}}, true
}

func childrenToRead(container *Node, changed blockSpan) []int {
	last := len(container.Children) - 1
	var read []int
	if changed.empty() || changed.first > 0 {
		read = append(read, 0)
	}
	for child := changed.first; child < changed.end; child++ {
		read = append(read, child)
	}
	if read[len(read)-1] < last {
		read = append(read, last)
	}
	return read
}

func containerOfChildren(container *Node, children []int) *Node {
	small := *container
	small.Children = make([]*Node, len(children))
	for index, child := range children {
		small.Children[index] = container.Children[child]
	}
	return &small
}

func (kept *PairReads) sharesFence(blocks ...*Node) bool {
	if blocks[0].Type == "table" {
		return true
	}
	fence := kept.fence(blocks[0])
	return !slices.ContainsFunc(blocks[1:], func(block *Node) bool { return kept.fence(block) != fence })
}

type textSpan struct{ from, to int }

func (d laidOut) childSpans(block int) []textSpan {
	from, to := d.layout.start(block), int(d.layout.ends[block])
	children := d.tree.Children[block].Children
	spans := make([]textSpan, 0, len(children))
	end := from
	for at := 1 + sort.Search(len(d.offsets), func(index int) bool { return d.offsets[index].From >= from }); at < len(d.offsets) && d.offsets[at].From < to; at++ {
		offset := d.offsets[at]
		if len(spans) > 0 && offset.From <= end {
			continue
		}
		if len(spans) == len(children) || offset.ID != children[len(spans)].ID() {
			return nil
		}
		spans, end = append(spans, textSpan{offset.From, offset.To}), offset.To
	}
	if len(spans) != len(children) {
		return nil
	}
	return spans
}

func (d laidOut) ofChildren(block int, children []int) (part documentText, same []string, ok bool) {
	spans := d.childSpans(block)
	if spans == nil {
		return documentText{}, nil, false
	}
	opening := d.markdown[d.layout.start(block):spans[0].from]
	end := d.markdown[spans[len(spans)-1].to:d.layout.ends[block]]
	same = []string{opening[:len(opening)-len(strings.TrimLeft(opening, ":"))], end}
	var text strings.Builder
	text.WriteString(opening)
	for index, child := range children {
		if index > 0 {
			text.WriteString("\n\n")
			if previous := children[index-1]; child > previous+1 {
				same = append(same, d.markdown[spans[previous].to:spans[child].from])
			}
		}
		text.WriteString(d.markdown[spans[child].from:spans[child].to])
	}
	text.WriteString(end)
	return documentText{doc: containerOfChildren(d.tree.Children[block], children), markdown: text.String()}, same, true
}
