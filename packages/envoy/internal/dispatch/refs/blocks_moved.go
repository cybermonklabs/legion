package refs

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockReading uint8

const (
	readingUnchecked blockReading = iota
	readingUnknown
	readingSame
	readingDifferent
	readingAmbiguous
)

// ReadingCounts reports the result of each block comparison the index needed.
type ReadingCounts struct {
	Same, Different, Unknown, Ambiguous int
}

// Readings reports the comparisons that informed this indexing.
func (b BlockIndexing) Readings() ReadingCounts {
	return b.readings
}

func countReadings(readings []blockReading) ReadingCounts {
	var counts ReadingCounts
	for _, reading := range readings {
		switch reading {
		case readingSame:
			counts.Same++
		case readingDifferent:
			counts.Different++
		case readingUnknown:
			counts.Unknown++
		case readingAmbiguous:
			counts.Ambiguous++
		}
	}
	return counts
}

type readPlace struct {
	typ      string
	from, to int
}

type rowPlace struct {
	parent, sum string
}

type earlierPlace struct {
	parent int
	sum    string
}

type earlierChildren struct {
	first, count int
	same         bool
}

type typedReading struct {
	index int
	sum   blockSumHex
}

type indexedSource struct {
	version  int
	markdown string
	read     *pmdoc.VersionRead
	refused  bool
	children map[earlierPlace]earlierChildren
	typed    map[string]typedReading
}

func newIndexedSource(version int, markdown string, read *pmdoc.VersionRead) *indexedSource {
	return &indexedSource{version: version, markdown: markdown, read: read.ForMarkdown(markdown)}
}

func (s *indexedSource) whole() *pmdoc.VersionRead {
	if s.read == nil && !s.refused {
		read, err := pmdoc.ReadVersion(s.markdown)
		if err != nil || read == nil {
			s.refused = true
		} else {
			s.read = read
		}
	}
	return s.read
}

func (s *indexedSource) childrenOf(parent int, sum string) earlierChildren {
	if s.children == nil {
		s.children = make(map[earlierPlace]earlierChildren, len(s.read.Blocks))
		for index, block := range s.read.Blocks {
			if block.From < 0 || block.To < block.From || block.To > len(s.markdown) {
				continue
			}
			place := earlierPlace{parent: block.Parent, sum: BlockTextSum(s.markdown[block.From:block.To])}
			group := s.children[place]
			if group.count == 0 {
				group.first, group.same = index, true
			} else if group.same && !s.read.SameReading(group.first, s.read, index) {
				group.same = false
			}
			group.count++
			s.children[place] = group
		}
	}
	return s.children[earlierPlace{parent: parent, sum: sum}]
}

func (s *indexedSource) typedPlace(id string, row storedBlock) (int, blockReading) {
	if s.typed == nil {
		s.typed = make(map[string]typedReading)
		for index, block := range s.read.Blocks {
			name := s.read.TypedID(index)
			if name == "" {
				continue
			}
			if _, seen := s.typed[name]; seen {
				s.typed[name] = typedReading{index: -1}
				continue
			}
			if block.From < 0 || block.To < block.From || block.To > len(s.markdown) {
				continue
			}
			at := typedReading{index: index}
			blockTextSum(&at.sum, s.markdown[block.From:block.To])
			s.typed[name] = at
		}
	}
	at, found := s.typed[id]
	if !found {
		return -1, readingUnknown
	}
	if at.index < 0 {
		return -1, readingAmbiguous
	}
	if s.read.Blocks[at.index].Type != row.typ || row.sum != string(at.sum[:]) {
		return -1, readingUnknown
	}
	return at.index, readingUnknown
}

func blocksByPlace(read *pmdoc.VersionRead) map[readPlace]int {
	places := make(map[readPlace]int, len(read.Blocks))
	for index, block := range read.Blocks {
		if block.From < 0 {
			continue
		}
		place := readPlace{typ: block.Type, from: block.From, to: block.To}
		if _, duplicated := places[place]; duplicated {
			places[place] = -1
		} else {
			places[place] = index
		}
	}
	return places
}

func rowClaims(rows map[string]storedBlock) map[rowPlace]int {
	claims := make(map[rowPlace]int, len(rows))
	for _, row := range rows {
		claims[rowPlace{parent: row.parent, sum: row.sum}]++
	}
	return claims
}

func rowChain(rows map[string]storedBlock, id string) []string {
	var chain []string
	for id != "" {
		row, found := rows[id]
		if !found || row.node == "" || len(chain) == len(rows) {
			return nil
		}
		chain = append(chain, id)
		if pmdoc.IsTypedBlock(row.typ) {
			break
		}
		id = row.parent
	}
	slices.Reverse(chain)
	return chain
}

func placeEarlier(source *indexedSource, rows map[string]storedBlock, claims map[rowPlace]int, chain []string) (int, blockReading) {
	parent := -1
	for _, id := range chain {
		row := rows[id]
		if pmdoc.IsTypedBlock(row.typ) {
			at, status := source.typedPlace(id, row)
			if at < 0 {
				return at, status
			}
			parent = at
			continue
		}
		children := source.childrenOf(parent, row.sum)
		switch {
		case children.count == 0:
			return -1, readingUnknown
		case children.count != claims[rowPlace{parent: row.parent, sum: row.sum}] || !children.same:
			return -1, readingAmbiguous
		}
		parent = children.first
	}
	return parent, readingUnknown
}

type plannedBlockReadings struct {
	readings []blockReading
	sums     []blockSumHex
	parents  []string
}

func (b *BlockIndexing) planReadings(ctx context.Context, q store.Queryer, index BlockIndex, source *indexedSource,
	prior *pmdoc.VersionRead, carried *CarriedRows, nodes []model.ArtifactBlock, fits []bool) (plannedBlockReadings, error) {
	plan := plannedBlockReadings{
		readings: make([]blockReading, len(nodes)),
		sums:     make([]blockSumHex, len(nodes)),
		parents:  make([]string, len(nodes)),
	}
	parents := blockParents(nodes)
	placed, holders := placeBlocks(nodes, fits)
	for position, at := range placed {
		if parent := holders[position]; parent >= 0 {
			plan.parents[at] = nodes[parent].ID
		}
	}
	overGap := index.stand.latestIndexed != nil && *index.stand.latestIndexed < b.version-1
	var previousRead *pmdoc.VersionRead
	var earlierPositions map[string]int
	if overGap && carried != nil && carried.Version == b.version-1 {
		previousRead, earlierPositions = carried.positions()
	}
	changedContext := make([]bool, len(nodes))
	var candidates []int
	for at, block := range nodes {
		body := source.markdown[block.From:block.To]
		blockTextSum(&plan.sums[at], body)
		previous, kept := index.blocks[block.ID]
		if kept && overGap {
			if _, held := earlierPositions[block.ID]; held && fits[at] {
				candidates = append(candidates, at)
			}
			plan.readings[at] = readingDifferent
		}
		if parent := parents[at]; parent >= 0 {
			ancestor, known := index.blocks[nodes[parent].ID]
			changedContext[at] = changedContext[parent] || !known || ancestor.sum != string(plan.sums[parent][:])
		}
		changedContext[at] = changedContext[at] || previous.parent != plan.parents[at]
		if kept && index.stand.latestIndexed != nil && *index.stand.latestIndexed == b.version-1 &&
			fits[at] && previous.node != "" && (previous.sum != string(plan.sums[at][:]) ||
			(changedContext[at] || index.stand.latestOther) && strings.Contains(body, "\n")) {
			plan.readings[at] = readingUnknown
			candidates = append(candidates, at)
		}
	}
	if overGap {
		if len(candidates) == 0 {
			return plan, nil
		}
		if now := source.whole(); now != nil {
			places := blocksByPlace(now)
			for _, at := range candidates {
				block := nodes[at]
				current, placed := places[readPlace{typ: block.Type, from: block.From, to: block.To}]
				if placed && current >= 0 && previousRead.SameReading(earlierPositions[block.ID], now, current) {
					plan.readings[at] = readingSame
				}
			}
		}
		return plan, nil
	}
	if len(candidates) == 0 || index.stand.latestIndexed == nil || *index.stand.latestIndexed != b.version-1 {
		return plan, nil
	}
	previous := index.source
	if previous == nil || previous.version != b.version-1 {
		versions, err := b.form.Texts(ctx, q, b.artifactID, []int{b.version - 1})
		if err != nil {
			return plannedBlockReadings{}, err
		}
		stored, found := versions[b.version-1]
		if !found || stored.File || stored.Admit() != nil {
			return plan, nil
		}
		previous = newIndexedSource(stored.Number, stored.Text, prior)
	}
	then, now := previous.whole(), source.whole()
	if then == nil || now == nil {
		return plan, nil
	}
	places := blocksByPlace(now)
	claims := rowClaims(index.blocks)
	for _, at := range candidates {
		block := nodes[at]
		current, placed := places[readPlace{typ: block.Type, from: block.From, to: block.To}]
		if !placed || current < 0 {
			continue
		}
		earlier, status := placeEarlier(previous, index.blocks, claims, rowChain(index.blocks, block.ID))
		switch {
		case earlier < 0:
			plan.readings[at] = status
		case then.SameReading(earlier, now, current):
			plan.readings[at] = readingSame
		default:
			plan.readings[at] = readingDifferent
		}
	}
	return plan, nil
}

// StoredVersionBlocks places a rendering's blocks in the bytes its writer stored.
func StoredVersionBlocks(stored, rendering string, blocks []model.ArtifactBlock) ([]model.ArtifactBlock, bool) {
	if stored == rendering || len(blocks) == 0 {
		return blocks, true
	}
	return pmdoc.PlacedIn(stored, rendering, blocks)
}
