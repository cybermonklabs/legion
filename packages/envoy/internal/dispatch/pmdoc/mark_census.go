package pmdoc

import (
	"slices"
	"sort"

	"github.com/reearth/ygo/crdt"
)

// markCensus is where the top-level blocks of the live document hold the marks that anchor a
// comment, a suggestion or an ask, without the text they mark.
type markCensus struct {
	textless []uint32
	marked   []censusMark
}

type censusMark struct {
	block uint32
	blockMark
}

type blockMark struct {
	markKey
	bytes  uint32
	opens  bool
	closes bool
	split  bool
}

type markKey struct {
	ref   MarkRef
	named bool
}

type markRuns struct {
	runs  int
	at    map[markKey]int
	marks []anchoredRun
}

type anchoredRun struct {
	markKey
	bytes       uint32
	first, last int
	split       bool
}

func (r *markRuns) text(marks []Mark) {
	r.runs++
	for _, mark := range marks {
		if !AnchorMark(mark.Type) {
			continue
		}
		id, named := mark.Attrs.ID().Get()
		key := markKey{ref: MarkRef{Type: mark.Type, ID: id}, named: named}
		if at, seen := r.at[key]; seen {
			r.marks[at].split = r.marks[at].split || r.marks[at].last < r.runs-1
			r.marks[at].last = r.runs
			continue
		}
		if r.at == nil {
			r.at = make(map[markKey]int)
		}
		r.at[key] = len(r.marks)
		run := anchoredRun{markKey: key, first: r.runs, last: r.runs}
		for value := range mark.Strings() {
			run.bytes += uint32(len(value))
		}
		r.marks = append(r.marks, run)
	}
}

func (r *markRuns) endBlock(visit func(blockMark)) (text bool) {
	for _, mark := range r.marks {
		visit(blockMark{markKey: mark.markKey, bytes: mark.bytes, opens: mark.first == 1, closes: mark.last == r.runs, split: mark.split})
	}
	text = r.runs > 0
	clear(r.at)
	r.runs, r.marks = 0, r.marks[:0]
	return text
}

func (r *markRuns) liveText(attrs crdt.Attributes) error {
	var marks []Mark
	if len(attrs) > 0 {
		var err error
		if marks, err = marksOfYAttributes(nil, attrs, AnchorMark); err != nil {
			return err
		}
	}
	r.text(marks)
	return nil
}

func (c *markCensus) endBlock(block uint32, runs *markRuns) {
	if !runs.endBlock(func(mark blockMark) { c.marked = append(c.marked, censusMark{block: block, blockMark: mark}) }) {
		c.textless = append(c.textless, block)
	}
}

func (c *markCensus) marksOf(block uint32) []censusMark {
	start := sort.Search(len(c.marked), func(at int) bool { return c.marked[at].block >= block })
	end := start
	for end < len(c.marked) && c.marked[end].block == block {
		end++
	}
	return c.marked[start:end]
}

func (c *markCensus) holdsText(block uint32) bool {
	_, textless := slices.BinarySearch(c.textless, block)
	return !textless
}

// AnchorMarkSplits is each mark of d that anchors a comment, a suggestion or an ask, and whether
// text without it stands between two parts of it, as ListMarks answers for the whole document. A
// block that still stands for a live one is read from census.
func (d *SparseDocument) AnchorMarkSplits(census BlockIDCensus) map[MarkRef]bool {
	if d.Blocks() == 0 || census.Blocks() > 0 && len(census.marks.marked) == 0 {
		return nil
	}
	type place struct {
		text   int
		closes bool
	}
	splits, lasts := make(map[MarkRef]bool), make(map[MarkRef]place)
	d.eachAnchorMark(census, func(text int, mark blockMark) {
		if !mark.named {
			return
		}
		last, seen := lasts[mark.ref]
		apart := seen && (!last.closes || !mark.opens || last.text != text-1)
		splits[mark.ref] = splits[mark.ref] || mark.split || apart
		lasts[mark.ref] = place{text: text, closes: mark.closes}
	})
	return splits
}

// AnchorMarkBytes is how many bytes of text the marks of d that anchor a comment, a suggestion or
// an ask hold in their attributes, each mark once. A block that still stands for a live one is read
// from census.
func (d *SparseDocument) AnchorMarkBytes(census BlockIDCensus) int {
	seen, bytes := make(map[MarkRef]struct{}), 0
	d.eachAnchorMark(census, func(_ int, mark blockMark) {
		if _, counted := seen[mark.ref]; !counted {
			seen[mark.ref] = struct{}{}
			bytes += int(mark.bytes)
		}
	})
	return bytes
}

func (d *SparseDocument) eachAnchorMark(census BlockIDCensus, visit func(text int, mark blockMark)) {
	if d.Blocks() == 0 {
		return
	}
	texts := 0
	inBlock := func(mark blockMark) { visit(texts, mark) }
	var runs markRuns
	for _, block := range d.doc.Children {
		if live, stands := d.liveIndex(block); stands && live < census.Blocks() {
			if !census.marks.holdsText(uint32(live)) {
				continue
			}
			for _, mark := range census.marks.marksOf(uint32(live)) {
				inBlock(mark.blockMark)
			}
			texts++
			continue
		}
		Walk(block, func(node *Node) bool {
			if node.Type == "text" {
				runs.text(node.Marks)
			}
			return true
		})
		if runs.endBlock(inBlock) {
			texts++
		}
	}
}

// PlaceReadMarks is PlaceMarks of the blocks d holds read. A mark that also stands in an unread
// block is found in the read ones alone, and IDs holds the ids of the read ones. FirstHolder counts
// the ids of the unread blocks too, which census holds.
func (d *SparseDocument) PlaceReadMarks(census BlockIDCensus, keys []MarkRef) (MarkPlaces, error) {
	places, err := PlaceMarks(d.node(), keys)
	if err != nil {
		return MarkPlaces{}, err
	}
	for ref, block := range places.Blocks {
		if block.FirstHolder && d.unreadHolderBefore(census, block.ID, places.Found[ref][0].Range.From) {
			block.FirstHolder = false
			places.Blocks[ref] = block
		}
	}
	return places, nil
}

func (d *SparseDocument) unreadHolderBefore(census BlockIDCensus, id string, position int) bool {
	if census.Count(id) == 0 {
		return false
	}
	pos := 0
	for _, block := range d.doc.Children {
		if pos > position {
			return false
		}
		if block.unfilled() {
			start, end := census.blockIDs(block.standInIndex())
			for at := start; at < end; at++ {
				if census.id(at) == id {
					return true
				}
			}
		}
		pos += nodeSize(block)
	}
	return false
}
