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

func (kept *PairReads) containerOfChangedChildren(before, after *Node) (*Node, bool) {
	changed, ok := changedChildrenOf(before, after)
	if !ok {
		return nil, false
	}
	children := childrenToRead(after, changed.next)
	if len(children) == len(after.Children) {
		return nil, false
	}
	small := containerOfChildren(after, children)
	fence := kept.fence(after)
	return small, fence == kept.fence(before) && fence == kept.fence(small)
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

func changedChildrenTexts(from laidOut, was int, to laidOut, now int) (before, after documentText, ok bool) {
	changed, ok := changedChildrenOf(from.tree.Children[was], to.tree.Children[now])
	if !ok {
		return documentText{}, documentText{}, false
	}
	old, next := containerText{laidOut: from, block: was}, containerText{laidOut: to, block: now}
	old.read, next.read = childrenToRead(from.tree.Children[was], changed.old), childrenToRead(to.tree.Children[now], changed.next)
	if len(next.read) == len(to.tree.Children[now].Children) || !old.find() || !next.find() ||
		old.fence() != next.fence() || old.end() != next.end() || !slices.Equal(old.between(), next.between()) {
		return documentText{}, documentText{}, false
	}
	return old.text(), next.text(), true
}

type containerText struct {
	laidOut
	block int
	read  []int
	spans []textSpan
}

func (c *containerText) find() bool {
	c.spans = c.childSpans(c.block)
	return c.spans != nil
}

func (c *containerText) fence() string {
	opening := c.markdown[c.layout.start(c.block):c.spans[0].from]
	return opening[:len(opening)-len(strings.TrimLeft(opening, ":"))]
}

func (c *containerText) end() string {
	return c.markdown[c.spans[len(c.spans)-1].to:c.layout.ends[c.block]]
}

func (c *containerText) between() (unread []string) {
	for index := 1; index < len(c.read); index++ {
		if previous, child := c.read[index-1], c.read[index]; child > previous+1 {
			unread = append(unread, c.markdown[c.spans[previous].to:c.spans[child].from])
		}
	}
	return unread
}

func (c *containerText) text() documentText {
	var text strings.Builder
	text.WriteString(c.markdown[c.layout.start(c.block):c.spans[0].from])
	for index, child := range c.read {
		if index > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(c.markdown[c.spans[child].from:c.spans[child].to])
	}
	text.WriteString(c.end())
	return documentText{doc: containerOfChildren(c.tree.Children[c.block], c.read), markdown: text.String()}
}
