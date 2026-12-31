package pmdoc

import (
	"sync"
	"sync/atomic"
)

type blockRecord struct {
	weight, nodes, padding int32
	spanless, written      int32
	tasks, checked         int32
	flags                  blockRecordFlags
	c                      int32
	typ                    string
}

type blockRecordFlags uint8

const (
	blockReadsBack blockRecordFlags = 1 << iota
	blockPaddingRefused
	blockCounted
)

func (r blockRecord) readsAsOthers(written bool) bool {
	return written && r.flags&blockReadsBack != 0 && r.c != 1
}

type measuredBlock struct {
	record      blockRecord
	stored      blockStored
	since       int32
	uncreatable []Element
	written     bool
}

type blockTotals struct {
	weight, nodes, padding, spanless, written int64
	tasks, checked, reads                     int64
	unrenderable, refused, uncounted          int64
	paddingRefused, unaligned, exceptional    int64
}

func (t blockTotals) plus(other blockTotals) blockTotals {
	return blockTotals{
		weight: t.weight + other.weight, nodes: t.nodes + other.nodes, padding: t.padding + other.padding,
		spanless: t.spanless + other.spanless, written: t.written + other.written,
		tasks: t.tasks + other.tasks, checked: t.checked + other.checked, reads: t.reads + other.reads,
		unrenderable: t.unrenderable + other.unrenderable,
		refused:      t.refused + other.refused, uncounted: t.uncounted + other.uncounted,
		paddingRefused: t.paddingRefused + other.paddingRefused, unaligned: t.unaligned + other.unaligned,
		exceptional: t.exceptional + other.exceptional,
	}
}

func (b *measuredBlock) totals() blockTotals {
	r := b.record
	written := b.written
	return blockTotals{
		weight: int64(r.weight), nodes: int64(r.nodes), padding: int64(r.padding),
		spanless: int64(max(r.spanless, r.padding)), written: int64(max(r.written, r.padding)),
		tasks: int64(r.tasks), checked: int64(r.checked), reads: int64(r.c),
		unrenderable: int64(boolInt(r.spanless < 0 || r.written < 0)), refused: int64(boolInt(r.flags&blockReadsBack == 0)),
		uncounted: int64(boolInt(r.flags&blockCounted == 0)), paddingRefused: int64(boolInt(r.flags&blockPaddingRefused != 0)),
		unaligned: int64(boolInt(r.readsAsOthers(written))), exceptional: int64(boolInt(b.stored.nonEmpty())),
	}
}

type measuredRecords struct {
	left, right *measuredRecords
	leaf        []measuredBlock
	count       int
	height      int
	totals      blockTotals
}

func measuredLeaf(blocks []measuredBlock) *measuredRecords {
	if len(blocks) == 0 {
		return nil
	}
	if len(blocks) > 32 {
		mid := len(blocks) / 2
		return measuredBranch(measuredLeaf(blocks[:mid:mid]), measuredLeaf(blocks[mid:]))
	}
	n := &measuredRecords{leaf: blocks, count: len(blocks), height: 1}
	for index := range blocks {
		n.totals = n.totals.plus(blocks[index].totals())
	}
	return n
}

func recordCount(n *measuredRecords) int {
	if n == nil {
		return 0
	}
	return n.count
}

func recordHeight(n *measuredRecords) int {
	if n == nil {
		return 0
	}
	return n.height
}

func measuredBranch(left, right *measuredRecords) *measuredRecords {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	return &measuredRecords{left: left, right: right, count: left.count + right.count,
		height: 1 + max(left.height, right.height), totals: left.totals.plus(right.totals)}
}

func joinMeasured(left, right *measuredRecords) *measuredRecords {
	if left == nil || right == nil {
		return measuredBranch(left, right)
	}
	if left.height > right.height+1 {
		return balanceMeasured(left.left, joinMeasured(left.right, right))
	}
	if right.height > left.height+1 {
		return balanceMeasured(joinMeasured(left, right.left), right.right)
	}
	return measuredBranch(left, right)
}

func balanceMeasured(left, right *measuredRecords) *measuredRecords {
	if recordHeight(left) > recordHeight(right)+1 {
		if recordHeight(left.left) >= recordHeight(left.right) {
			return measuredBranch(left.left, measuredBranch(left.right, right))
		}
		return measuredBranch(measuredBranch(left.left, left.right.left), measuredBranch(left.right.right, right))
	}
	if recordHeight(right) > recordHeight(left)+1 {
		if recordHeight(right.right) >= recordHeight(right.left) {
			return measuredBranch(measuredBranch(left, right.left), right.right)
		}
		return measuredBranch(measuredBranch(left, right.left.left), measuredBranch(right.left.right, right.right))
	}
	return measuredBranch(left, right)
}

func (n *measuredRecords) at(index int) *measuredBlock {
	if n == nil || index < 0 || index >= n.count {
		return nil
	}
	for n.leaf == nil {
		if index < n.left.count {
			n = n.left
		} else {
			index -= n.left.count
			n = n.right
		}
	}
	return &n.leaf[index]
}

func (n *measuredRecords) slice(first, last int) *measuredRecords {
	if n == nil || first == last {
		return nil
	}
	if first == 0 && last == n.count {
		return n
	}
	if n.leaf != nil {
		return measuredLeaf(n.leaf[first:last:last])
	}
	mid := n.left.count
	if last <= mid {
		return n.left.slice(first, last)
	}
	if first >= mid {
		return n.right.slice(first-mid, last-mid)
	}
	return joinMeasured(n.left.slice(first, mid), n.right.slice(0, last-mid))
}

func (n *measuredRecords) rangeTotals(first, last int) blockTotals {
	if n == nil || first == last {
		return blockTotals{}
	}
	if first == 0 && last == n.count {
		return n.totals
	}
	if n.leaf != nil {
		var totals blockTotals
		for index := first; index < last; index++ {
			totals = totals.plus(n.leaf[index].totals())
		}
		return totals
	}
	mid := n.left.count
	if last <= mid {
		return n.left.rangeTotals(first, last)
	}
	if first >= mid {
		return n.right.rangeTotals(first-mid, last-mid)
	}
	return n.left.rangeTotals(first, mid).plus(n.right.rangeTotals(0, last-mid))
}

func (n *measuredRecords) each(visit func(int, *measuredBlock) bool) bool {
	return n.eachAt(0, visit)
}

func (n *measuredRecords) eachAt(offset int, visit func(int, *measuredBlock) bool) bool {
	if n == nil {
		return true
	}
	if n.leaf != nil {
		for index := range n.leaf {
			if !visit(offset+index, &n.leaf[index]) {
				return false
			}
		}
		return true
	}
	return n.left.eachAt(offset, visit) && n.right.eachAt(offset+n.left.count, visit)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

type layoutRecords struct {
	mu            sync.Mutex
	measured      atomic.Pointer[measuredRecords]
	schema        Schema
	rootEmpty     bool
	readAlone     bool
	bareEmptyCode bool
	stamped       map[int]blockStored
}

func heldRecords(records *measuredRecords) *layoutRecords {
	held := &layoutRecords{schema: ServedSchema(), rootEmpty: true}
	held.measured.Store(records)
	return held
}

func (l *Layout) measurements() *measuredRecords {
	if l == nil || l.records == nil {
		return nil
	}
	return l.records.measured.Load()
}

// BlocksMeasured reports whether the layout holds a record for every rendered block.
func (l *Layout) BlocksMeasured() bool {
	return l != nil && l.records != nil && recordCount(l.measurements()) == len(l.ends) && l.records.schema == ServedSchema()
}

// Schema identifies the schema that measured this layout's block records.
func (l *Layout) Schema() Schema {
	if l == nil || l.records == nil {
		return Schema{}
	}
	return l.records.schema
}

func (l *Layout) blocksReadAlone() bool {
	return l != nil && l.records != nil && l.records.readAlone && l.flaggedCause() == ""
}

func (l *Layout) renderingBareEmptyCode() bool {
	return l != nil && l.records != nil && l.records.bareEmptyCode
}
