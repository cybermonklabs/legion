package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type indexedBlock struct {
	id, typ, sum string
}

func indexedBlocks(ctx context.Context, tx pgx.Tx, artifactID string) ([]indexedBlock, error) {
	rows, err := tx.Query(ctx, `
		select block_id, type, text_sha256 from document_blocks where artifact_id = $1 order by block_id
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

func heldVersionBlocks(
	ctx context.Context,
	logger *slog.Logger,
	tx pgx.Tx,
	schema pmdoc.SchemaContext,
	artifactID, stored, live string,
	liveBlocks []pmdoc.BlockOffset,
	warning string,
) (string, []pmdoc.BlockOffset, error) {
	indexRows, err := indexedBlocks(ctx, tx, artifactID)
	if err != nil {
		return "", nil, err
	}
	held, heldBlocks, err := closedVersionBlocks(schema, stored, live, liveBlocks, indexRows)
	if newer := documentSchemaError(err); errors.Is(newer, ErrDocNewerContent) {
		return "", nil, newer
	}
	if err != nil {
		logTo(logger).Warn(warning, "artifact", artifactID, "error", LoggedError(err))
		return stored, nil, nil
	}
	return held, heldBlocks, nil
}

func closedVersionBlocks(schema pmdoc.SchemaContext, stored, live string, liveBlocks []pmdoc.BlockOffset, indexed []indexedBlock) (string, []pmdoc.BlockOffset, error) {
	tree, err := schema.ParseRendering(stored)
	if err != nil {
		return "", nil, err
	}
	markdown, offsets, err := documentMarkdownForSchema(schema, tree)
	if err != nil {
		return "", nil, err
	}
	match := newVersionMatch(schema, markdown, offsets, liveBlocks, indexed)
	match.readLive(live, match.matchTypedBlocks())
	anchors := match.alignRows()
	match.claimRows(indexed)
	match.alignGaps(anchors)
	match.pairLeftovers()
	return markdown, match.blocks(), nil
}

type versionMatch struct {
	schema         pmdoc.SchemaContext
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

func newVersionMatch(schema pmdoc.SchemaContext, markdown string, offsets []pmdoc.BlockOffset, liveBlocks []pmdoc.BlockOffset, indexed []indexedBlock) *versionMatch {
	match := &versionMatch{
		schema:      schema,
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
		match.sums[index] = offset.Type + "\x00" + refs.BlockTextSum(body)
		if !schema.IsTypedBlock(offset.Type) {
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

func (m *versionMatch) matchTypedBlocks() map[string]string {
	typedTexts := map[string]string{}
	for index, offset := range m.offsets {
		if !m.schema.IsTypedBlock(offset.Type) {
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
		if m.schema.IsTypedBlock(block.Type) || m.firstHolder[block.ID] != index {
			continue
		}
		m.liveUntyped = append(m.liveUntyped, index)
		m.liveKeys = append(m.liveKeys, block.Type+"\x00"+versionText(m.schema, live, m.liveBlocks, index, typedTexts))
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
	for _, match := range difflib.NewMatcherWithJunk(versionSums, liveSums, false, nil).GetMatchingBlocks() {
		for step := range match.Size {
			anchor := [2]int{match.A + step, liveIndexed[match.B+step]}
			if !m.take(m.versionUntyped[anchor[0]], m.liveBlocks[m.liveUntyped[anchor[1]]].ID) {
				continue
			}
			anchors = append(anchors, anchor)
		}
	}
	return anchors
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
		for _, id := range holders[m.sums[index]] {
			if (!m.schema.IsTypedBlock(offset.Type) || id == offset.ID) && m.take(index, id) {
				break
			}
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
			for _, match := range difflib.NewMatcherWithJunk(gapVersion, gapLive, false, nil).GetMatchingBlocks() {
				for step := range match.Size {
					m.take(gapVersionAt[match.A+step], m.liveBlocks[gapLiveAt[match.B+step]].ID)
				}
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

func (m *versionMatch) blocks() []pmdoc.BlockOffset {
	blocks := make([]pmdoc.BlockOffset, 0, len(m.offsets))
	for index, offset := range m.offsets {
		if m.ids[index] != "" {
			blocks = append(blocks, pmdoc.BlockOffset{ID: m.ids[index], Type: offset.Type, From: offset.From, To: offset.To})
		}
	}
	return blocks
}

func versionText(schema pmdoc.SchemaContext, live string, blocks []pmdoc.BlockOffset, index int, typedTexts map[string]string) string {
	outer := blocks[index]
	var text strings.Builder
	at := outer.From
	for _, inner := range blocks[index+1:] {
		if inner.From >= outer.To {
			break
		}
		held, typed := typedTexts[inner.ID]
		if inner.From < at || !typed || !schema.IsTypedBlock(inner.Type) {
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
