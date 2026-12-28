//go:build corpus

package docs

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type corpusBaseCarrier struct {
	named map[string]int
}

func corpusBaseCarry(next, live *pmdoc.Node) {
	carrier := corpusBaseCarrier{named: map[string]int{}}
	pmdoc.Walk(next, func(node *pmdoc.Node) bool {
		if corpusBlock(node) && node.ID() != "" {
			carrier.named[node.ID()]++
		}
		return true
	})
	carrier.carryChildren(next.Children, pmdoc.StripAnchorMarks(live).Children)
}

type corpusBaseChild struct {
	element *pmdoc.Node
	text    []*pmdoc.Node
}

func corpusBaseChildren(nodes []*pmdoc.Node) []corpusBaseChild {
	out := make([]corpusBaseChild, 0, len(nodes))
	for index := 0; index < len(nodes); {
		if nodes[index].Type != "text" {
			out = append(out, corpusBaseChild{element: nodes[index]})
			index++
			continue
		}
		start := index
		for index < len(nodes) && nodes[index].Type == "text" {
			index++
		}
		out = append(out, corpusBaseChild{text: nodes[start:index]})
	}
	return out
}

func (c corpusBaseCarrier) carryChildren(next, live []*pmdoc.Node) {
	nextChildren, liveChildren := corpusBaseChildren(next), corpusBaseChildren(live)
	left, right := corpusBaseUnchangedEnds(nextChildren, liveChildren)
	for index := range left {
		c.carryUnchangedChild(nextChildren[index], liveChildren[index])
	}
	for index := 1; index <= right; index++ {
		c.carryUnchangedChild(nextChildren[len(nextChildren)-index], liveChildren[len(liveChildren)-index])
	}
	leftAt, rightAt := -1, -1
	var leftFactor, rightFactor int
	for len(liveChildren)-left-right > 0 && len(nextChildren)-left-right > 0 {
		leftLive, leftNext := liveChildren[left], nextChildren[left]
		rightLive, rightNext := liveChildren[len(liveChildren)-right-1], nextChildren[len(nextChildren)-right-1]
		if leftLive.element == nil && leftNext.element == nil {
			left++
			continue
		}
		leftMatches := leftLive.element != nil && corpusBaseSameChildKind(leftNext, leftLive)
		rightMatches := rightLive.element != nil && corpusBaseSameChildKind(rightNext, rightLive)
		if leftMatches && rightMatches {
			if leftAt != left {
				leftFactor, leftAt = corpusBaseChildEqualityFactor(leftNext.element, leftLive.element), left
			}
			if rightAt != right {
				rightFactor, rightAt = corpusBaseChildEqualityFactor(rightNext.element, rightLive.element), right
			}
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}
		switch {
		case leftMatches:
			c.carryKept(leftNext.element, leftLive.element)
			left++
		case rightMatches:
			c.carryKept(rightNext.element, rightLive.element)
			right++
		default:
			run := 1
			for left+run < len(liveChildren)-right && left+run < len(nextChildren)-right && !corpusBaseSameChildKind(nextChildren[left+run], liveChildren[left+run]) {
				run++
			}
			left += run
		}
	}
}

func (c corpusBaseCarrier) carryKept(next, live *pmdoc.Node) {
	if corpusBaseUnchanged(next, live) {
		c.carryUnchanged(next, live)
		return
	}
	if pmdoc.IsTypedBlock(next.Type) {
		if next.ID() == "" || next.ID() != live.ID() {
			return
		}
	} else if corpusBaseContainer(next.Type) {
		c.carryID(next, live)
	}
	c.carryChildren(next.Children, live.Children)
}

func corpusBaseContainer(kind string) bool {
	switch kind {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	}
	return false
}

func (c corpusBaseCarrier) carryUnchangedChild(next, live corpusBaseChild) {
	if next.element != nil {
		c.carryUnchanged(next.element, live.element)
	}
}

func (c corpusBaseCarrier) carryUnchanged(next, live *pmdoc.Node) {
	if next.Type == "text" {
		return
	}
	c.carryID(next, live)
	for index, child := range next.Children {
		c.carryUnchanged(child, live.Children[index])
	}
}

func (c corpusBaseCarrier) carryID(next, live *pmdoc.Node) {
	if !corpusBlock(next) || next.ID() != "" {
		return
	}
	id := live.ID()
	if id == "" || strings.ContainsRune(id, 0) || c.named[id] > 0 {
		return
	}
	next.SetID(id)
}

func corpusBaseChildEqualityFactor(next, live *pmdoc.Node) int {
	left, right := corpusBaseUnchangedEnds(corpusBaseChildren(next.Children), corpusBaseChildren(live.Children))
	return left + right
}

func corpusBaseUnchangedEnds(next, live []corpusBaseChild) (left, right int) {
	limit := min(len(live), len(next))
	for left < limit && corpusBaseUnchangedChild(next[left], live[left]) {
		left++
	}
	for left+right < limit && corpusBaseUnchangedChild(next[len(next)-right-1], live[len(live)-right-1]) {
		right++
	}
	return left, right
}

func corpusBaseSameChildKind(next, live corpusBaseChild) bool {
	if next.element == nil || live.element == nil {
		return next.element == nil && live.element == nil
	}
	return next.element.Type == live.element.Type
}

func corpusBaseUnchangedChild(next, live corpusBaseChild) bool {
	if next.element == nil || live.element == nil {
		return next.element == nil && live.element == nil && slices.EqualFunc(next.text, live.text, corpusBaseUnchanged)
	}
	return corpusBaseUnchanged(next.element, live.element)
}

func corpusBaseUnchanged(next, live *pmdoc.Node) bool {
	if !corpusSameOwn(next, live, false, false) || len(next.Children) != len(live.Children) {
		return false
	}
	for index, child := range next.Children {
		if !corpusBaseUnchanged(child, live.Children[index]) {
			return false
		}
	}
	return true
}

func corpusSameOwn(next, live *pmdoc.Node, ignoreIDs, written bool) bool {
	n, l := *next, *live
	n.Children, l.Children = nil, nil
	if written {
		n.Attrs = pmdoc.Attrs{Core: n.Attrs.Core, Block: n.Attrs.Block}
		l.Attrs = pmdoc.Attrs{Core: l.Attrs.Core, Block: l.Attrs.Block}
		n.Marks, l.Marks = corpusWrittenMarks(n.Marks), corpusWrittenMarks(l.Marks)
	}
	if ignoreIDs || !pmdoc.IsTypedBlock(n.Type) || n.ID() == "" {
		n.Attrs.BlockID, l.Attrs.BlockID = pmdoc.Attr[string]{}, pmdoc.Attr[string]{}
	}
	return n.EqualOutsideServerState(&l)
}

func corpusWrittenMarks(marks []pmdoc.Mark) []pmdoc.Mark {
	out := slices.Clone(marks)
	for index := range out {
		out[index].Attrs = pmdoc.MarkAttrs{Core: out[index].Attrs.Core}
	}
	return out
}

func corpusBlock(node *pmdoc.Node) bool {
	switch node.Type {
	case "doc", "text", "hardbreak", "image", "html", "footnote_reference":
		return false
	}
	return true
}
