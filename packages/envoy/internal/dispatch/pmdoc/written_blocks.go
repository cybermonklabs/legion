package pmdoc

import (
	"errors"
	"maps"
	"slices"

	"github.com/reearth/ygo/crdt"
)

// BlockReader reads one top-level block of a document.
type BlockReader func(*crdt.YXmlElement) (*Node, error)

// WrittenBlocks is what a write that is not stored yet changed of the top-level blocks of its document, beside what it
// read there. An id that it gave to a block without one is no change. The Yjs item that holds a block names it, so a
// block without an id has a name too, and a block that was taken out and put in again is another one.
type WrittenBlocks struct {
	readTree    *Node
	readItems   []crdt.ID
	items       []crdt.ID
	changed     []int
	own         []*Node
	listChanged bool
	wrote       bool
}

// BlockClash is where a write and somebody else changed one document. Read is the block as the write read it, which Item
// holds. List says that both changed the list of blocks. With neither, the document does not tell which block it is.
type BlockClash struct {
	Item crdt.ID
	Read *Node
	List bool
}

// ReadBlocks starts the record of a write that read frag as tree and has changed nothing yet. Where the write could not
// read the document, tree is nil, and every block counts as changed.
func ReadBlocks(frag *crdt.YXmlFragment, tree *Node) *WrittenBlocks {
	if tree == nil {
		return &WrittenBlocks{}
	}
	items, paired := childItems(frag, len(tree.Children))
	if !paired {
		return &WrittenBlocks{}
	}
	return &WrittenBlocks{readTree: tree, readItems: items, items: items}
}

// Empty says that the write changed no block and no list of blocks.
func (w *WrittenBlocks) Empty() bool { return w == nil || !w.wrote }

// With is w after the write's next operation, which turned before into after, the tree of frag now. It reads each
// changed block from frag again, for ClashMerged.
func (w *WrittenBlocks) With(frag *crdt.YXmlFragment, before, after *Node) *WrittenBlocks {
	if w.readTree == nil || before == nil || after == nil {
		return &WrittenBlocks{wrote: true}
	}
	next := &WrittenBlocks{readTree: w.readTree, readItems: w.readItems, items: w.items, listChanged: w.listChanged, wrote: true}
	if !holdsItems(frag, w.items) {
		next.items, _ = childItems(frag, len(after.Children))
		next.listChanged = true
	}
	if len(w.items) != len(before.Children) || len(next.items) != len(after.Children) {
		return &WrittenBlocks{wrote: true}
	}
	beforeAt, afterAt := samePlace, samePlace
	if next.listChanged {
		beforeAt, afterAt = itemPlaces(w.items), itemPlaces(next.items)
	}
	for at, item := range w.readItems {
		if _, earlier := slices.BinarySearch(w.changed, at); !earlier {
			was, now := childAt(before, beforeAt(at, item)), childAt(after, afterAt(at, item))
			if was == now || was != nil && now != nil && was.EqualButForGivenBlockIDs(now) {
				continue
			}
		}
		next.changed = append(next.changed, at)
	}
	if !next.readOwn(frag) {
		return &WrittenBlocks{wrote: true}
	}
	return next
}

func (w *WrittenBlocks) readOwn(frag *crdt.YXmlFragment) bool {
	held, _, paired := w.changedIn(frag)
	if !paired {
		return false
	}
	reader := unsharedReader(nil)
	w.own = make([]*Node, len(held))
	for index, element := range held {
		node, err := readHeld(element, func(element *crdt.YXmlElement) (*Node, error) { return reader.element(element, nil, 1) })
		if err != nil {
			return false
		}
		w.own[index] = node
	}
	return true
}

func holdsItems(frag *crdt.YXmlFragment, items []crdt.ID) bool {
	at, same := 0, true
	frag.EachChildItem(func(item crdt.ID, _ uint64, deleted bool) bool {
		if deleted {
			return true
		}
		same = at < len(items) && items[at] == item
		at++
		return same
	})
	return same && at == len(items)
}

func samePlace(at int, _ crdt.ID) int { return at }

func itemPlaces(items []crdt.ID) func(int, crdt.ID) int {
	places := make(map[crdt.ID]int, len(items))
	for at, item := range items {
		places[item] = at
	}
	return func(_ int, item crdt.ID) int {
		if at, stands := places[item]; stands {
			return at
		}
		return -1
	}
}

func childAt(tree *Node, at int) *Node {
	if at < 0 {
		return nil
	}
	return tree.Children[at]
}

// Clash answers where the document of frag was changed, since the write read it, in a block that the write changed too,
// or in its list of blocks where the write changed that too. It is nil where neither happened. frag holds nothing of the
// write, and the caller keeps it from changing.
func (w *WrittenBlocks) Clash(frag *crdt.YXmlFragment, read BlockReader) *BlockClash {
	if w.readTree == nil {
		return &BlockClash{}
	}
	held, items, paired := w.changedIn(frag)
	if !paired {
		return &BlockClash{}
	}
	for index, at := range w.changed {
		node, err := readHeld(held[index], read)
		if err != nil || node == nil {
			return w.clashAt(at)
		}
		if was := w.readTree.Children[at]; !node.EqualWithBlockIDs(was) && !node.EqualWithBlockIDs(withServedDefaults(was)) {
			return w.clashAt(at)
		}
	}
	if w.listChanged && !slices.Equal(items, w.readItems) {
		return &BlockClash{List: true}
	}
	return nil
}

// ErrUnreadBlocks says that a write changed blocks and holds no reading of them.
var ErrUnreadBlocks = errors.New("a write holds no reading of the blocks that it changed")

// ClashMerged answers which block of the write does not read in merged as the write left it. merged is the document
// with the write's updates in it. Words that somebody removed and brought back read as before, so Clash passes them, but
// the update of a write that replaced them no longer removes them.
func (w *WrittenBlocks) ClashMerged(merged *crdt.YXmlFragment, read BlockReader) (*BlockClash, error) {
	if w.readTree == nil {
		return &BlockClash{}, nil
	}
	if len(w.own) != len(w.changed) {
		return nil, ErrUnreadBlocks
	}
	held, _, paired := w.changedIn(merged)
	if !paired {
		return &BlockClash{}, nil
	}
	for index, at := range w.changed {
		node, err := readHeld(held[index], read)
		if wrote := w.own[index]; err != nil || (node == nil) != (wrote == nil) || node != nil && !node.EqualWithBlockIDs(wrote) {
			return w.clashAt(at), nil
		}
	}
	return nil, nil
}

func withServedDefaults(block *Node) *Node {
	served, read := active.Load(), block.Clone()
	var fill func(*Node)
	fill = func(node *Node) {
		if typ, typed := served.types[node.Type]; typed {
			node.Attrs.Block = served.withWrittenDefaults(typ, maps.Clone(node.Attrs.Block))
		}
		for _, child := range node.Children {
			fill(child)
		}
	}
	fill(read)
	return read
}

func (w *WrittenBlocks) clashAt(at int) *BlockClash {
	return &BlockClash{Item: w.readItems[at], Read: w.readTree.Children[at]}
}

func (w *WrittenBlocks) changedIn(frag *crdt.YXmlFragment) (held []*crdt.YXmlElement, items []crdt.ID, paired bool) {
	children := frag.Children()
	if items, paired = childItems(frag, len(children)); !paired {
		return nil, nil, false
	}
	place := samePlace
	if !slices.Equal(items, w.readItems) {
		place = itemPlaces(items)
	}
	held = make([]*crdt.YXmlElement, len(w.changed))
	for index, at := range w.changed {
		if now := place(at, w.readItems[at]); now >= 0 {
			held[index], _ = children[now].(*crdt.YXmlElement)
		}
	}
	return held, items, true
}

func readHeld(element *crdt.YXmlElement, read BlockReader) (*Node, error) {
	if element == nil {
		return nil, nil
	}
	return read(element)
}

// ReadChild reads the child of frag that item holds, or answers nil where frag holds it no longer or read refuses it.
func ReadChild(frag *crdt.YXmlFragment, item crdt.ID, read BlockReader) *Node {
	children := frag.Children()
	items, paired := childItems(frag, len(children))
	at := slices.Index(items, item)
	if !paired || at < 0 {
		return nil
	}
	element, _ := children[at].(*crdt.YXmlElement)
	node, err := readHeld(element, read)
	if err != nil {
		return nil
	}
	return node
}
