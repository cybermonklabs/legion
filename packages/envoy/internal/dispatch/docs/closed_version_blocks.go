package docs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type indexedBlock struct {
	id, typ, sum string
}

func indexedBlocks(ctx context.Context, q store.Queryer, artifactID string) ([]indexedBlock, error) {
	rows, err := q.Query(ctx, `
		select block_id, type, text_sha256 from document_blocks where artifact_id = $1
		order by position, block_id
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the indexed blocks of %s: %w", artifactID, err)
	}
	indexed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (indexedBlock, error) {
		var block indexedBlock
		err := row.Scan(&block.id, &block.typ, &block.sum)
		return block, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the indexed blocks of %s: %w", artifactID, err)
	}
	return indexed, nil
}

func closedVersionBlocks(ctx context.Context, codec doctext.Codec, stored, live string, liveBlocks []pmdoc.BlockOffset, indexed []indexedBlock) (blocks []pmdoc.BlockOffset, unnamed int, err error) {
	tree, offsets, err := storedOffsets(ctx, codec, stored)
	if err != nil {
		return nil, 0, err
	}
	// A row keeps the marker that its list had when its words last changed.
	firstMarker := refs.FirstMarkerSum(stored, offsets)
	for at := range indexed {
		indexed[at].sum = firstMarker(indexed[at].sum)
	}
	match := newVersionMatch(stored, offsets, liveBlocks, indexed, firstMarker)
	if !match.takeRowsOfVersion(indexed) {
		match.readLive(live, match.matchTypedBlocks())
		anchors := match.alignRows()
		match.claimRows(indexed)
		match.alignGaps(anchors)
		match.pairLeftovers()
		if match.pairsRemain() {
			liveTree, liveOffsets, err := storedOffsets(ctx, codec, live)
			if failed := doctext.Unanswered(ctx, err); failed != nil {
				return nil, 0, failed
			}
			if err == nil {
				match.readSums(sumsAt(tree, offsets), sumsAt(liveTree, liveOffsets))
				match.pairLeftovers()
			}
		}
	}
	blocks = match.blocks()
	return blocks, len(offsets) - len(blocks), nil
}

func storedOffsets(ctx context.Context, codec doctext.Codec, markdown string) (*pmdoc.Node, []pmdoc.BlockOffset, error) {
	tree, reading, err := doctext.ReadStored(ctx, codec, markdown, nil)
	if err != nil {
		return nil, nil, err
	}
	offsets, err := pmdoc.StoredOffsets(tree, reading.Source)
	return tree, offsets, err
}

func sumsAt(tree *pmdoc.Node, offsets []pmdoc.BlockOffset) map[[2]int]string {
	sums := make(map[string]string, len(offsets))
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" && node.Type != "list_item" {
			sums[node.ID()] = pmdoc.BlockSum(node)
		}
		return node.Type != "table"
	})
	at := make(map[[2]int]string, len(offsets))
	for _, offset := range offsets {
		at[[2]int{offset.From, offset.To}] = sums[offset.ID]
	}
	return at
}

type versionMatch struct {
	markdown       string
	offsets        []pmdoc.BlockOffset
	liveBlocks     []pmdoc.BlockOffset
	firstHolder    map[string]int
	rows           map[string]indexedBlock
	ids            []string
	used           map[string]bool
	sums           []string
	versionUntyped []int
	versionKeys    []string
	liveUntyped    []int
	liveKeys       []string
}

func newVersionMatch(
	markdown string, offsets []pmdoc.BlockOffset, liveBlocks []pmdoc.BlockOffset, indexed []indexedBlock, firstMarker func(sum string) string,
) *versionMatch {
	match := &versionMatch{
		markdown:    markdown,
		offsets:     offsets,
		liveBlocks:  liveBlocks,
		firstHolder: make(map[string]int, len(liveBlocks)),
		rows:        make(map[string]indexedBlock, len(indexed)),
		ids:         make([]string, len(offsets)),
		used:        make(map[string]bool, len(offsets)),
		sums:        make([]string, len(offsets)),
	}
	for index, block := range liveBlocks {
		if _, held := match.firstHolder[block.ID]; !held {
			match.firstHolder[block.ID] = index
		}
	}
	for _, row := range indexed {
		match.rows[row.id] = row
	}
	for index, offset := range offsets {
		body := markdown[offset.From:offset.To]
		match.sums[index] = offset.Type + "\x00" + firstMarker(refs.BlockTextSum(body))
		if !pmdoc.IsTypedBlock(offset.Type) {
			match.versionUntyped = append(match.versionUntyped, index)
			match.versionKeys = append(match.versionKeys, offset.Type+"\x00"+body)
		}
	}
	return match
}

func (m *versionMatch) take(index int, id string) bool {
	if m.ids[index] != "" || m.used[id] {
		return false
	}
	m.ids[index], m.used[id] = id, true
	return true
}

func (m *versionMatch) takeRowsOfVersion(indexed []indexedBlock) bool {
	if len(indexed) != len(m.offsets) {
		return false
	}
	for index, row := range indexed {
		if row.typ+"\x00"+row.sum != m.sums[index] || pmdoc.IsTypedBlock(row.typ) && row.id != m.offsets[index].ID {
			return false
		}
	}
	for index, row := range indexed {
		m.take(index, row.id)
	}
	return true
}

func (m *versionMatch) matchTypedBlocks() map[string]string {
	typedTexts := map[string]string{}
	for index, offset := range m.offsets {
		if !pmdoc.IsTypedBlock(offset.Type) {
			continue
		}
		if at, held := m.firstHolder[offset.ID]; held && m.liveBlocks[at].Type == offset.Type && m.take(index, offset.ID) {
			typedTexts[offset.ID] = m.markdown[offset.From:offset.To]
		}
	}
	return typedTexts
}

func (m *versionMatch) readLive(live string, typedTexts map[string]string) {
	for index, block := range m.liveBlocks {
		if pmdoc.IsTypedBlock(block.Type) || m.firstHolder[block.ID] != index {
			continue
		}
		m.liveUntyped = append(m.liveUntyped, index)
		m.liveKeys = append(m.liveKeys, block.Type+"\x00"+versionText(live, m.liveBlocks, index, typedTexts))
	}
}

func (m *versionMatch) alignRows() [][2]int {
	versionSums := make([]string, len(m.versionUntyped))
	for at, index := range m.versionUntyped {
		versionSums[at] = m.sums[index]
	}
	var liveSums []string
	var liveIndexed []int
	for at, index := range m.liveUntyped {
		if row, held := m.rows[m.liveBlocks[index].ID]; held {
			liveSums = append(liveSums, row.typ+"\x00"+row.sum)
			liveIndexed = append(liveIndexed, at)
		}
	}
	var anchors [][2]int
	for _, pair := range alignInOrder(versionSums, liveSums) {
		anchor := [2]int{pair[0], liveIndexed[pair[1]]}
		if m.take(m.versionUntyped[anchor[0]], m.liveBlocks[m.liveUntyped[anchor[1]]].ID) {
			anchors = append(anchors, anchor)
		}
	}
	return anchors
}

const alignRounds = 8

// alignInOrder pairs equal keys of a and b, ascending in both, in work that grows with n log n:
// a match of two whole texts cannot be stopped once it runs, so no text may make it quadratic.
// Keys that a gap holds more than once on a side cannot anchor it, so it leaves a gap of only
// those, and what alignRounds rounds do not reach, unpaired.
func alignInOrder(a, b []string) [][2]int {
	type gap struct{ fromA, toA, fromB, toB int }
	var pairs [][2]int
	gaps := []gap{{0, len(a), 0, len(b)}}
	for range alignRounds {
		var inner []gap
		for _, g := range gaps {
			for g.fromA < g.toA && g.fromB < g.toB && a[g.fromA] == b[g.fromB] {
				pairs = append(pairs, [2]int{g.fromA, g.fromB})
				g.fromA, g.fromB = g.fromA+1, g.fromB+1
			}
			for g.fromA < g.toA && g.fromB < g.toB && a[g.toA-1] == b[g.toB-1] {
				g.toA, g.toB = g.toA-1, g.toB-1
				pairs = append(pairs, [2]int{g.toA, g.toB})
			}
			anchors := longestAscending(onceInBoth(a, g.fromA, g.toA, b, g.fromB, g.toB))
			if len(anchors) == 0 {
				continue
			}
			for _, anchor := range anchors {
				if anchor[0] < g.fromA {
					continue
				}
				atA, atB := anchor[0], anchor[1]
				for atA > g.fromA && atB > g.fromB && a[atA-1] == b[atB-1] {
					atA, atB = atA-1, atB-1
				}
				if atA > g.fromA && atB > g.fromB {
					inner = append(inner, gap{g.fromA, atA, g.fromB, atB})
				}
				for atA < g.toA && atB < g.toB && a[atA] == b[atB] {
					pairs = append(pairs, [2]int{atA, atB})
					atA, atB = atA+1, atB+1
				}
				g.fromA, g.fromB = atA, atB
			}
			if g.fromA < g.toA && g.fromB < g.toB {
				inner = append(inner, g)
			}
		}
		gaps = inner
	}
	slices.SortFunc(pairs, func(one, other [2]int) int { return cmp.Compare(one[0], other[0]) })
	return pairs
}

// onceInBoth is where each key stands that a[fromA:toA] and b[fromB:toB] hold once each, in the
// order of a.
func onceInBoth(a []string, fromA, toA int, b []string, fromB, toB int) [][2]int {
	type holders struct{ inA, inB, atB int }
	held := make(map[string]holders, toA-fromA)
	for at := fromA; at < toA; at++ {
		key := held[a[at]]
		key.inA++
		held[a[at]] = key
	}
	for at := fromB; at < toB; at++ {
		if key, inA := held[b[at]]; inA {
			key.inB, key.atB = key.inB+1, at
			held[b[at]] = key
		}
	}
	var once [][2]int
	for at := fromA; at < toA; at++ {
		if key := held[a[at]]; key.inA == 1 && key.inB == 1 {
			once = append(once, [2]int{at, key.atB})
		}
	}
	return once
}

// longestAscending is a longest run of pairs, which ascend in their first place, that ascends in
// the second too.
func longestAscending(pairs [][2]int) [][2]int {
	if len(pairs) == 0 {
		return nil
	}
	before := make([]int, len(pairs))
	var ends []int
	for at, pair := range pairs {
		length, _ := slices.BinarySearchFunc(ends, pair[1], func(end, second int) int { return cmp.Compare(pairs[end][1], second) })
		before[at] = -1
		if length > 0 {
			before[at] = ends[length-1]
		}
		if length == len(ends) {
			ends = append(ends, at)
		} else {
			ends[length] = at
		}
	}
	run := make([][2]int, len(ends))
	for length, at := len(ends)-1, ends[len(ends)-1]; length >= 0; length-- {
		run[length] = pairs[at]
		at = before[at]
	}
	return run
}

func (m *versionMatch) claimRows(indexed []indexedBlock) {
	rank := func(id string) int {
		if at, held := m.firstHolder[id]; held {
			return at
		}
		return len(m.liveBlocks)
	}
	slices.SortStableFunc(indexed, func(a, b indexedBlock) int { return cmp.Compare(rank(a.id), rank(b.id)) })
	holders := make(map[string][]string, len(indexed))
	for _, row := range indexed {
		key := row.typ + "\x00" + row.sum
		holders[key] = append(holders[key], row.id)
	}
	for index, offset := range m.offsets {
		if m.ids[index] != "" {
			continue
		}
		key := m.sums[index]
		if pmdoc.IsTypedBlock(offset.Type) {
			if row, held := m.rows[offset.ID]; held && row.typ+"\x00"+row.sum == key {
				m.take(index, offset.ID)
			}
			continue
		}
		for left := holders[key]; len(left) > 0 && m.ids[index] == ""; {
			m.take(index, left[0])
			left = left[1:]
			holders[key] = left
		}
	}
}

func (m *versionMatch) alignGaps(anchors [][2]int) {
	versionLeft, liveLeft := m.leftovers()
	repeated := func(key string) bool { return len(versionLeft[key]) > 1 || len(liveLeft[key]) > 1 }
	var gapVersion, gapLive []string
	var gapVersionAt, gapLiveAt []int
	fromVersion, fromLive := 0, 0
	for _, anchor := range append(anchors, [2]int{len(m.versionUntyped), len(m.liveUntyped)}) {
		gapVersion, gapVersionAt = gapVersion[:0], gapVersionAt[:0]
		for at := fromVersion; at < anchor[0]; at++ {
			if m.ids[m.versionUntyped[at]] == "" && !repeated(m.versionKeys[at]) {
				gapVersion, gapVersionAt = append(gapVersion, m.versionKeys[at]), append(gapVersionAt, m.versionUntyped[at])
			}
		}
		gapLive, gapLiveAt = gapLive[:0], gapLiveAt[:0]
		for at := fromLive; at < anchor[1]; at++ {
			if !m.used[m.liveBlocks[m.liveUntyped[at]].ID] && !repeated(m.liveKeys[at]) {
				gapLive, gapLiveAt = append(gapLive, m.liveKeys[at]), append(gapLiveAt, m.liveUntyped[at])
			}
		}
		if len(gapVersion) > 0 && len(gapLive) > 0 {
			for _, pair := range alignInOrder(gapVersion, gapLive) {
				m.take(gapVersionAt[pair[0]], m.liveBlocks[gapLiveAt[pair[1]]].ID)
			}
		}
		fromVersion, fromLive = anchor[0]+1, anchor[1]+1
	}
}

func (m *versionMatch) leftovers() (versionLeft, liveLeft map[string][]int) {
	versionLeft, liveLeft = map[string][]int{}, map[string][]int{}
	for at, index := range m.versionUntyped {
		if m.ids[index] == "" {
			versionLeft[m.versionKeys[at]] = append(versionLeft[m.versionKeys[at]], index)
		}
	}
	for at, index := range m.liveUntyped {
		if !m.used[m.liveBlocks[index].ID] {
			liveLeft[m.liveKeys[at]] = append(liveLeft[m.liveKeys[at]], index)
		}
	}
	return versionLeft, liveLeft
}

func (m *versionMatch) pairLeftovers() {
	versionLeft, liveLeft := m.leftovers()
	for key, left := range versionLeft {
		holding := liveLeft[key]
		if len(holding) != len(left) {
			continue
		}
		for step, index := range left {
			m.take(index, m.liveBlocks[holding[step]].ID)
		}
	}
}

func (m *versionMatch) pairsRemain() bool {
	versionLeft, liveLeft := m.leftovers()
	return len(versionLeft) > 0 && len(liveLeft) > 0
}

func (m *versionMatch) readSums(version, live map[[2]int]string) {
	key := func(block pmdoc.BlockOffset, sums map[[2]int]string, text string) string {
		if sum, read := sums[[2]int{block.From, block.To}]; read {
			return block.Type + "\x00" + sum
		}
		return text
	}
	for at, index := range m.versionUntyped {
		m.versionKeys[at] = key(m.offsets[index], version, m.versionKeys[at])
	}
	for at, index := range m.liveUntyped {
		m.liveKeys[at] = key(m.liveBlocks[index], live, m.liveKeys[at])
	}
}

func (m *versionMatch) blocks() []pmdoc.BlockOffset {
	blocks := make([]pmdoc.BlockOffset, 0, len(m.offsets))
	for index, offset := range m.offsets {
		if m.ids[index] != "" {
			blocks = append(blocks, pmdoc.BlockOffset{ID: m.ids[index], Type: offset.Type, From: offset.From, To: offset.To})
		}
	}
	return blocks
}

func versionText(live string, blocks []pmdoc.BlockOffset, index int, typedTexts map[string]string) string {
	outer := blocks[index]
	var text strings.Builder
	at := outer.From
	for _, inner := range blocks[index+1:] {
		if inner.From >= outer.To {
			break
		}
		held, typed := typedTexts[inner.ID]
		if inner.From < at || !typed || !pmdoc.IsTypedBlock(inner.Type) {
			continue
		}
		text.WriteString(live[at:inner.From])
		text.WriteString(held)
		at = inner.To
	}
	if at == outer.From {
		return live[outer.From:outer.To]
	}
	text.WriteString(live[at:outer.To])
	return text.String()
}
