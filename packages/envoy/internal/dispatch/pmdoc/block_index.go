package pmdoc

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"slices"
	"unsafe"
)

var blockNameSeed = maphash.MakeSeed()

func hashOfBlockName(id string) uint32 { return uint32(maphash.String(blockNameSeed, id) >> 32) }

// BlockIndex finds the path of a block in the tree that it was made of. It holds 16 bytes for each
// block, and no node and no id of the tree.
type BlockIndex struct {
	places  []blockPlace
	hashed  []hashedBlock
	headers map[int32][][]int
}

type blockPlace struct{ parent, child int32 }

type hashedBlock struct {
	hash  uint32
	place int32
}

// BlockIndexAndTableRows makes the index of the document's blocks and lists its tables' rows as
// TableRows does, in one walk.
func (d ValidDocument) BlockIndexAndTableRows() (*BlockIndex, map[string][]TableRow, error) {
	if d.doc == nil {
		return nil, nil, wantsDocument("BlockIndexAndTableRows")
	}
	walker := blockIndexWalker{rows: map[string][]TableRow{}, spans: &renderer{spanBudget: maxSpanCells}}
	walker.children(d.doc, -1)
	slices.SortFunc(walker.index.hashed, func(a, b hashedBlock) int {
		return cmp.Or(cmp.Compare(a.hash, b.hash), cmp.Compare(a.place, b.place))
	})
	index := &BlockIndex{places: slices.Clone(walker.index.places), hashed: slices.Clone(walker.index.hashed), headers: walker.index.headers}
	return index, walker.rows, nil
}

type blockIndexWalker struct {
	index BlockIndex
	rows  map[string][]TableRow
	spans *renderer
}

func (w *blockIndexWalker) children(parent *Node, at int32) {
	for child, node := range parent.Children {
		if isInlineNodeType(node.Type) {
			continue
		}
		place := int32(len(w.index.places))
		w.index.places = append(w.index.places, blockPlace{parent: at, child: int32(child)})
		if id, named := node.Attrs.BlockID.Get(); named {
			w.index.hashed = append(w.index.hashed, hashedBlock{hash: hashOfBlockName(id), place: place})
		}
		if node.Type == "table" {
			w.table(node, place)
		}
		w.children(node, place)
	}
}

func (w *blockIndexWalker) table(table *Node, place int32) {
	layout := layoutTable(w.spans, table)
	cells, heads := make([][]string, len(table.Children)), make([][]int, len(table.Children))
	straight := true
	for index, row := range table.Children {
		cells[index], heads[index] = cellOpenings(row), layout.cellHeaders(table, index)
		for column, header := range heads[index] {
			straight = straight && header == straightHeader(table, column)
		}
	}
	if !straight {
		if w.index.headers == nil {
			w.index.headers = map[int32][][]int{}
		}
		w.index.headers[place] = heads
	}
	id := table.ID()
	if _, earlier := w.rows[id]; id != "" && !earlier {
		w.rows[id] = listRows(table, cells, heads)
	}
}

func straightHeader(table *Node, column int) int {
	if column < len(table.Children[0].Children) {
		return column
	}
	return -1
}

// PathOf answers as BlockPathOf does for doc, the tree that the index was made of. It reads the
// blocks on the path, and of a table on it the block's row and the header above the block.
func (x *BlockIndex) PathOf(doc *Node, blockID string) (BlockPath, error) {
	hash := hashOfBlockName(blockID)
	at, _ := slices.BinarySearchFunc(x.hashed, hash, func(name hashedBlock, hash uint32) int { return cmp.Compare(name.hash, hash) })
	for ; at < len(x.hashed) && x.hashed[at].hash == hash; at++ {
		var places []int32
		for place := x.hashed[at].place; place >= 0; place = x.places[place].parent {
			places = append(places, place)
		}
		slices.Reverse(places)
		node, indexes := doc, make([]int, len(places))
		for depth, place := range places {
			indexes[depth] = int(x.places[place].child)
			node = node.Children[indexes[depth]]
		}
		if node.ID() != blockID {
			continue
		}
		return blockPathAt(doc, blockID, indexes, func(depth, row, column int, table *Node) (string, bool) {
			header := straightHeader(table, column)
			if heads, bent := x.headers[places[depth]]; bent {
				header = heads[row][column]
			}
			return headerText(table, header)
		}), nil
	}
	return BlockPath{}, fmt.Errorf("%w: block %q", ErrTargetNotFound, blockID)
}

// HeapBytes is what the index holds of the heap.
func (x *BlockIndex) HeapBytes() int64 {
	if x == nil {
		return 0
	}
	weight := int64(unsafe.Sizeof(*x)) + int64(cap(x.places))*int64(unsafe.Sizeof(blockPlace{})) + int64(cap(x.hashed))*int64(unsafe.Sizeof(hashedBlock{}))
	for _, rows := range x.headers {
		weight += int64(cap(rows)) * int64(unsafe.Sizeof([]int(nil)))
		for _, row := range rows {
			weight += int64(cap(row)) * int64(unsafe.Sizeof(0))
		}
	}
	return weight
}
