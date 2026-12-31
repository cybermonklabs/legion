package pmdoctest

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type writtenSignature struct {
	kind, text, term, children string
}

type writtenClass struct {
	node   *pmdoc.Node
	number int
}

// WrittenClasses numbers the blocks of the trees it reads so that two blocks share a number
// exactly when their content is the same: as markdown writes it when written is true, with
// every attribute and mark otherwise. A typed block whose id is in named is told apart by it.
type WrittenClasses struct {
	written bool
	named   map[string]bool
	buckets map[writtenSignature][]writtenClass
	class   map[*pmdoc.Node]int
	next    int
}

// NewWrittenClasses returns classes that have read no tree.
func NewWrittenClasses(named map[string]bool, written bool) *WrittenClasses {
	return &WrittenClasses{written: written, named: named,
		buckets: map[writtenSignature][]writtenClass{}, class: map[*pmdoc.Node]int{}}
}

// Read numbers node and every node under it.
func (c *WrittenClasses) Read(node *pmdoc.Node) {
	var children []byte
	for _, child := range node.Children {
		c.Read(child)
		children = binary.AppendUvarint(children, uint64(c.class[child]))
	}
	term := ""
	if pmdoc.IsTypedBlock(node.Type) && c.named[node.ID()] {
		term = node.ID()
	}
	key := writtenSignature{node.Type, node.Text, term, string(children)}
	for _, old := range c.buckets[key] {
		if SameOwn(node, old.node, true, c.written) {
			c.class[node] = old.number
			return
		}
	}
	c.next++
	c.class[node] = c.next
	c.buckets[key] = append(c.buckets[key], writtenClass{node, c.next})
}

// Class is the number of a node that Read numbered, and 0 for any other.
func (c *WrittenClasses) Class(node *pmdoc.Node) int {
	return c.class[node]
}

// Count gives how many blocks of tree hold each number.
func (c *WrittenClasses) Count(tree *pmdoc.Node) map[int]int {
	counts := map[int]int{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if Block(node) {
			counts[c.class[node]]++
		}
		return true
	})
	return counts
}

// SameOwn reports whether next and live hold the same content of their own, children aside:
// as markdown writes it when written is true, and with their block ids compared only for a
// typed block that holds one, unless ignoreIDs.
func SameOwn(next, live *pmdoc.Node, ignoreIDs, written bool) bool {
	n, l := *next, *live
	n.Children, l.Children = nil, nil
	if written {
		n.Attrs = pmdoc.Attrs{Core: n.Attrs.Core, Block: n.Attrs.Block}
		l.Attrs = pmdoc.Attrs{Core: l.Attrs.Core, Block: l.Attrs.Block}
		n.Marks, l.Marks = writtenMarks(n.Marks), writtenMarks(l.Marks)
	}
	if ignoreIDs || !pmdoc.IsTypedBlock(n.Type) || n.ID() == "" {
		n.Attrs.BlockID, l.Attrs.BlockID = pmdoc.Attr[string]{}, pmdoc.Attr[string]{}
	}
	return n.EqualOutsideServerState(&l)
}

func writtenMarks(marks []pmdoc.Mark) []pmdoc.Mark {
	out := slices.Clone(marks)
	for index := range out {
		out[index].Attrs = pmdoc.MarkAttrs{Core: out[index].Attrs.Core}
	}
	return out
}

// Block reports whether node is a block: no document, text, hard break or inline atom.
func Block(node *pmdoc.Node) bool {
	switch node.Type {
	case "doc", "text", "hardbreak", "image", "html", "footnote_reference":
		return false
	}
	return true
}

// Twins pairs each block under from with the block at the same place under to, which must
// hold blocks of the same shape and types.
func Twins(from, to *pmdoc.Node) (map[*pmdoc.Node]*pmdoc.Node, error) {
	twins := map[*pmdoc.Node]*pmdoc.Node{}
	var pair func(*pmdoc.Node, *pmdoc.Node) error
	pair = func(a, b *pmdoc.Node) error {
		kids := func(node *pmdoc.Node) []*pmdoc.Node {
			return slices.DeleteFunc(slices.Clone(node.Children), func(child *pmdoc.Node) bool { return !Block(child) })
		}
		aa, bb := kids(a), kids(b)
		if len(aa) != len(bb) {
			return fmt.Errorf("block shapes differ")
		}
		for index, child := range aa {
			if child.Type != bb[index].Type {
				return fmt.Errorf("block types differ")
			}
			twins[child] = bb[index]
			if err := pair(child, bb[index]); err != nil {
				return err
			}
		}
		return nil
	}
	if err := pair(from, to); err != nil {
		return nil, err
	}
	return twins, nil
}

// CertainPlaces maps each block of live whose place is certain to the block of next at that
// place. The shared start is the longest run of top-level blocks, from the first, that hold the
// same written content at the same position in both trees, and the shared end the longest such
// run, from the last, of the blocks the start leaves. A block's place is certain when it lies in
// that start or end and no copy of its written content lies between them in either tree, at any
// depth. classes must have read both trees with written true.
func CertainPlaces(live, next *pmdoc.Node, classes *WrittenClasses) (map[*pmdoc.Node]*pmdoc.Node, error) {
	shorter := min(len(live.Children), len(next.Children))
	start, end := 0, 0
	for start < shorter && classes.class[live.Children[start]] == classes.class[next.Children[start]] {
		start++
	}
	for end < shorter-start && classes.class[live.Children[len(live.Children)-1-end]] == classes.class[next.Children[len(next.Children)-1-end]] {
		end++
	}
	middle := map[int]bool{}
	for _, root := range slices.Concat(live.Children[start:len(live.Children)-end], next.Children[start:len(next.Children)-end]) {
		pmdoc.Walk(root, func(node *pmdoc.Node) bool {
			middle[classes.class[node]] = true
			return true
		})
	}
	certain := map[*pmdoc.Node]*pmdoc.Node{}
	pair := func(held, uploaded *pmdoc.Node) error {
		pairs, err := Twins(held, uploaded)
		if err != nil {
			return err
		}
		pairs[held] = uploaded
		for block, counterpart := range pairs {
			if !middle[classes.class[block]] {
				certain[block] = counterpart
			}
		}
		return nil
	}
	for at := range start {
		if err := pair(live.Children[at], next.Children[at]); err != nil {
			return nil, err
		}
	}
	for at := 1; at <= end; at++ {
		if err := pair(live.Children[len(live.Children)-at], next.Children[len(next.Children)-at]); err != nil {
			return nil, err
		}
	}
	return certain, nil
}
