package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// CarriedRows places the unchanged indexed rows in a version whose writer recorded no block IDs.
// An absent row has no established continuity to the version this listing describes.
type CarriedRows struct {
	Version int
	Stored  versions.Stored
	Blocks  []model.ArtifactBlock
	source  *indexedSource
}

func (c *CarriedRows) positions() (*pmdoc.VersionRead, map[string]int) {
	if c.Stored.File || c.Stored.Admit() != nil {
		return nil, nil
	}
	source := c.source
	if source == nil {
		source = newIndexedSource(c.Version, c.Stored.Text, nil)
	}
	read := source.whole()
	if read == nil {
		return nil, nil
	}
	places := blocksByPlace(read)
	byID := make(map[string]int, len(c.Blocks))
	for _, block := range c.Blocks {
		if position, found := places[readPlace{typ: block.Type, from: block.From, to: block.To}]; found && position >= 0 {
			byID[block.ID] = position
		}
	}
	return read, byID
}

// carryRows recovers typed IDs from the Markdown and places unchanged native IDs
// only where their reading and sibling multiplicity both survive.
func carryRows(ctx context.Context, q store.Queryer, index BlockIndex, artifactID string, number int,
	stored versions.Stored, previous *CarriedRows, now *pmdoc.VersionRead) (CarriedRows, error) {
	carried := CarriedRows{Version: number, Stored: stored}
	typed := make(map[string]int)
	for at, block := range now.Blocks {
		if id := now.TypedID(at); id != "" && block.From >= 0 {
			if _, duplicate := typed[id]; duplicate {
				typed[id] = -1
			} else {
				typed[id] = at
			}
		}
	}
	var then *pmdoc.VersionRead
	var before map[string]int
	switch {
	case previous != nil && previous.Version == number-1:
		then, before = previous.positions()
	case len(index.blocks) != 0 && index.stand.latestIndexed != nil && *index.stand.latestIndexed == number-1:
		source := index.source
		if source == nil || source.version != number-1 {
			older, err := versions.Text(ctx, q, artifactID, number-1)
			if err != nil {
				return carried, err
			}
			if older.File || older.Admit() != nil {
				return carried, nil
			}
			source = newIndexedSource(number-1, older.Text, nil)
		}
		then = source.whole()
		if then != nil {
			before = replayIndexedPositions(source, index.blocks)
		}
	}
	var earlier, later readingGroups
	if len(before) != 0 {
		earlier, later = nodeReadingGroups(then), nodeReadingGroups(now)
	}
	after := make(map[string]int, len(before))
	var place func(string) int
	place = func(id string) int {
		if position, done := after[id]; done {
			return position
		}
		after[id] = -1
		if current, written := typed[id]; written {
			after[id] = current
			return current
		}
		old, found := before[id]
		if !found {
			return -1
		}
		oldParent, newParent := -1, -1
		if parent := index.blocks[id].parent; parent != "" {
			var parentHeld bool
			oldParent, parentHeld = before[parent]
			if !parentHeld {
				return -1
			}
			newParent = place(parent)
			if newParent < 0 {
				return -1
			}
		}
		if then.Blocks[old].Parent != oldParent {
			return -1
		}
		digest := earlier.digests[old]
		oldGroup := earlier.match(oldParent, digest, then, old)
		newGroup := later.match(newParent, digest, then, old)
		if len(oldGroup.members) == 0 || len(oldGroup.members) != len(newGroup.members) {
			return -1
		}
		position := newGroup.members[earlier.ordinal[old]]
		after[id] = position
		return position
	}
	for id := range before {
		place(id)
	}
	for id, at := range typed {
		after[id] = at
	}
	for id, at := range after {
		if at >= 0 {
			block := now.Blocks[at]
			carried.Blocks = append(carried.Blocks, model.ArtifactBlock{ID: id, Type: block.Type, From: block.From, To: block.To})
		}
	}
	slices.SortFunc(carried.Blocks, func(a, b model.ArtifactBlock) int {
		if a.From != b.From {
			return a.From - b.From
		}
		if a.To != b.To {
			return b.To - a.To
		}
		return strings.Compare(a.ID, b.ID)
	})
	return carried, nil
}

// replayIndexedPositions uses the saved document order to distinguish earlier siblings
// only after their parent, reading and multiplicity agree.
func replayIndexedPositions(source *indexedSource, blocks map[string]storedBlock) map[string]int {
	read := source.read
	children := make(map[earlierPlace][]int)
	for i, block := range read.Blocks {
		if block.From >= 0 && block.To >= block.From && block.To <= len(source.markdown) {
			key := earlierPlace{parent: block.Parent, sum: BlockTextSum(source.markdown[block.From:block.To])}
			children[key] = append(children[key], i)
		}
	}
	claims := make(map[rowPlace][]string)
	for id, row := range blocks {
		key := rowPlace{parent: row.parent, sum: row.sum}
		claims[key] = append(claims[key], id)
	}
	ordinal := make(map[string]int)
	for _, ids := range claims {
		if len(ids) != 1 {
			if slices.ContainsFunc(ids, func(id string) bool { return blocks[id].position == nil }) {
				continue
			}
			slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(*blocks[a].position, *blocks[b].position) })
			if len(slices.CompactFunc(slices.Clone(ids), func(a, b string) bool {
				return *blocks[a].position == *blocks[b].position
			})) != len(ids) {
				continue
			}
		}
		for i, id := range ids {
			ordinal[id] = i
		}
	}
	positions := make(map[string]int, len(blocks))
	var place func(string) int
	place = func(id string) int {
		if position, found := positions[id]; found {
			return position
		}
		positions[id] = -1
		row := blocks[id]
		if row.node == "" {
			return -1
		}
		if pmdoc.IsTypedBlock(row.typ) {
			position, _ := source.typedPlace(id, row)
			positions[id] = position
			return position
		}
		parent := -1
		if row.parent != "" {
			parent = place(row.parent)
			if parent < 0 {
				return -1
			}
		}
		members := children[earlierPlace{parent: parent, sum: row.sum}]
		slot, found := ordinal[id]
		if !found || len(members) != len(claims[rowPlace{parent: row.parent, sum: row.sum}]) ||
			!source.childrenOf(parent, row.sum).same {
			return -1
		}
		positions[id] = members[slot]
		return members[slot]
	}
	for id := range blocks {
		place(id)
	}
	maps.DeleteFunc(positions, func(_ string, position int) bool { return position < 0 })
	return positions
}

type readingGroupKey struct {
	parent int
	digest uint64
}

type readingClass struct {
	members []int
}

type readingGroups struct {
	read    *pmdoc.VersionRead
	digests []uint64
	ordinal []int
	classes map[readingGroupKey][]readingClass
}

func nodeReadingGroups(read *pmdoc.VersionRead) readingGroups {
	groups := readingGroups{read: read, digests: read.ReadingDigests(), ordinal: make([]int, len(read.Blocks)), classes: make(map[readingGroupKey][]readingClass)}
	for position, block := range read.Blocks {
		if block.From < 0 {
			continue
		}
		key := readingGroupKey{parent: block.Parent, digest: groups.digests[position]}
		classes := groups.classes[key]
		index := slices.IndexFunc(classes, func(c readingClass) bool { return read.SameReading(c.members[0], read, position) })
		if index < 0 {
			classes = append(classes, readingClass{members: []int{position}})
		} else {
			groups.ordinal[position] = len(classes[index].members)
			classes[index].members = append(classes[index].members, position)
		}
		groups.classes[key] = classes
	}
	return groups
}

func (g readingGroups) match(parent int, digest uint64, read *pmdoc.VersionRead, position int) readingClass {
	for _, class := range g.classes[readingGroupKey{parent: parent, digest: digest}] {
		if read.SameReading(position, g.read, class.members[0]) {
			return class
		}
	}
	return readingClass{}
}

// BlockReplay holds the result of comparing one stored version under its owner's lock.
// Only the final index transaction can publish a replay's texts and indexed versions.
type BlockReplay struct {
	Version int `json:"-"`
	Base    int `json:"-"`
	Blocks  []replayBlock
	Other   bool
	// Unplaced remembers membership for removals only. It proves no text continuity.
	Unplaced map[string]string
	source   *indexedSource
}

type replayBlock struct {
	ID, Type, Sum, Parent string
	From, To              int
	ChangedVersion        int
	ChangedAt             time.Time
}

// ReadBlockReplay returns the latest private step following the currently published base.
func ReadBlockReplay(ctx context.Context, q store.Queryer, artifactID string, base, before int) (*BlockReplay, error) {
	step := BlockReplay{Base: base}
	var data []byte
	err := q.QueryRow(ctx, `
		select version, blocks from document_block_replay
		where artifact_id = $1 and base_version = $2 and version < $3 order by version desc limit 1`,
		artifactID, base, before).Scan(&step.Version, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read private block replay for %s: %w", artifactID, err)
	}
	if err := json.Unmarshal(data, &step); err != nil {
		return nil, fmt.Errorf("decode private block replay of %s at version %d: %w", artifactID, step.Version, err)
	}
	return &step, nil
}

func (r *BlockReplay) index(refKey string) BlockIndex {
	blocks := make(map[string]storedBlock, len(r.Blocks))
	for _, block := range r.Blocks {
		blocks[block.ID] = storedBlock{sum: block.Sum, parent: block.Parent, typ: block.Type,
			node:           namedNode(refKey, block.ID, blockIDFits(refKey, block.ID)),
			changedVersion: block.ChangedVersion, changedAt: block.ChangedAt}
	}
	return BlockIndex{blocks: blocks, source: r.source, stand: blockStand{latestIndexed: &r.Version, latestOther: r.Other}}
}

func planReplayTexts(ctx context.Context, q store.Queryer, index BlockIndex, earlier *BlockReplay, version VersionBlocks,
	nodes []model.ArtifactBlock, fits []bool, source *indexedSource) (plannedBlockReadings, BlockIndexing, error) {
	if earlier != nil {
		index = earlier.index(version.Record.RefKey)
	}
	step := BlockIndexing{artifactID: version.ArtifactID, refKey: version.Record.RefKey, version: version.Number,
		form: versions.HeadForm}
	comparison, err := step.planReadings(ctx, q, index, source, nil, nil, nodes, fits)
	if err != nil {
		return plannedBlockReadings{}, BlockIndexing{}, err
	}
	step.readings = countReadings(comparison.readings)
	// No history scan here: this snapshot compares only one version to its predecessor.
	step.held.blocks = step.planBlockTexts(index, version.Markdown, text.Origins{}, nodes, fits, comparison, version.At, nil).held
	for _, id := range step.ids {
		row := step.held.blocks[id]
		row.changedVersion, row.changedAt = version.Number, version.At
		step.held.blocks[id] = row
	}
	step.textVersions = make([]int32, len(step.textIDs))
	for i := range step.textVersions {
		step.textVersions[i] = int32(version.Number)
	}
	return comparison, step, nil
}

// QueueBlockReplay plans only text changes and exact placements for one historical version.
// A missing or unreadable version records the gap, so a later equal spelling cannot bridge it.
func QueueBlockReplay(ctx context.Context, q store.Queryer, index BlockIndex, earlier *BlockReplay,
	base int, record IndexedVersion, artifactID string, number int, at time.Time,
	stored versions.Stored, blocks []model.ArtifactBlock, listed bool) (func(*store.WriteBatch), error) {
	replay := BlockReplay{Base: base, Version: number, Other: pmdoc.OtherRenderer(stored.RendererVersion)}
	var changeIDs, spellingIDs, spellings []string
	var texts []*string
	possible := make(map[string]string)
	if earlier == nil {
		for id, row := range index.blocks {
			possible[id] = row.typ
		}
	} else {
		maps.Copy(possible, earlier.Unplaced)
		for _, block := range earlier.Blocks {
			possible[block.ID] = block.Type
		}
	}
	readable := stored.Number == number && !stored.File && stored.Admit() == nil
	var read *pmdoc.VersionRead
	if readable && !listed {
		var err error
		read, blocks, err = replayUnlistedBlocks(ctx, q, index, earlier, record.RefKey, artifactID, stored)
		if err != nil {
			return nil, err
		}
		readable = read != nil
	}
	if readable {
		for _, block := range blocks {
			if block.From < 0 || block.To < block.From || block.To > len(stored.Text) {
				return nil, fmt.Errorf("invalid historical block range of %s at version %d", artifactID, number)
			}
		}
		version := VersionBlocks{ArtifactID: artifactID, Record: record, Number: number, At: at, Markdown: stored.Text}
		placement := BlockIndexing{artifactID: artifactID, refKey: record.RefKey, version: number}
		nodes, fits := placement.indexedNodes(blocks)
		_, planned, err := planReplayTexts(ctx, q, index, earlier, version, nodes, fits, newIndexedSource(number, stored.Text, read))
		if err != nil {
			return nil, err
		}
		for _, block := range nodes {
			row := planned.held.blocks[block.ID]
			replay.Blocks = append(replay.Blocks, replayBlock{ID: block.ID, Type: block.Type, Sum: row.sum, Parent: row.parent,
				From: block.From, To: block.To, ChangedVersion: row.changedVersion, ChangedAt: row.changedAt})
			delete(possible, block.ID)
		}
		for i, id := range planned.textIDs {
			if planned.texts[i] != nil {
				changeIDs = append(changeIDs, id)
				texts = append(texts, planned.texts[i])
			}
		}
		spellingIDs, spellings = planned.spellingIDs, planned.spellings
		var presentTyped map[string]struct{}
		if !listed {
			presentTyped = make(map[string]struct{})
			for at := range read.Blocks {
				if id := read.TypedID(at); id != "" {
					presentTyped[id] = struct{}{}
				}
			}
		}
		for _, id := range slices.Sorted(maps.Keys(possible)) {
			_, present := presentTyped[id]
			if listed || pmdoc.IsTypedBlock(possible[id]) && !present {
				changeIDs = append(changeIDs, id)
				texts = append(texts, nil)
				delete(possible, id)
			}
		}
	}
	replay.Unplaced = possible
	blocksJSON, err := json.Marshal(replay)
	if err != nil {
		return nil, err
	}
	return func(batch *store.WriteBatch) {
		batch.Queue(fmt.Sprintf("record private block replay of %s at version %d", artifactID, number), `
			insert into document_block_replay (artifact_id, version, base_version, indexed, blocks, change_ids, texts, spelling_ids, spellings)
			values ($1, $2, $3, $4, $5,
			        coalesce($6::text[], '{}'), coalesce($7::text[], '{}'), coalesce($8::text[], '{}'), coalesce($9::text[], '{}'))`,
			artifactID, number, base, readable && listed, blocksJSON, changeIDs, texts, spellingIDs, spellings)
	}, nil
}

func replayUnlistedBlocks(ctx context.Context, q store.Queryer, index BlockIndex, earlier *BlockReplay,
	refKey, artifactID string, stored versions.Stored) (*pmdoc.VersionRead, []model.ArtifactBlock, error) {
	read := newIndexedSource(stored.Number, stored.Text, nil).whole()
	if read == nil {
		return nil, nil, nil
	}
	var previous *CarriedRows
	if earlier != nil {
		index = earlier.index(refKey)
		if len(earlier.Blocks) != 0 {
			before, err := versions.Text(ctx, q, artifactID, earlier.Version)
			if err != nil {
				return nil, nil, err
			}
			if !before.File && before.Admit() == nil {
				earlier.source = newIndexedSource(earlier.Version, before.Text, nil)
			}
			previous = &CarriedRows{Version: earlier.Version, Stored: before, source: earlier.source}
			for _, block := range earlier.Blocks {
				previous.Blocks = append(previous.Blocks, model.ArtifactBlock{ID: block.ID, Type: block.Type, From: block.From, To: block.To})
			}
		}
	}
	carried, err := carryRows(ctx, q, index, artifactID, stored.Number, stored, previous, read)
	if err != nil {
		return nil, nil, err
	}
	return read, carried.Blocks, nil
}

// queuePublishBlockReplay promotes the history alongside the latest revision fence.
func (b BlockIndexing) queuePublishBlockReplay(batch *store.WriteBatch) {
	artifactID, replay := b.artifactID, b.replay
	const replayed = `where r.artifact_id = $1 and r.base_version = $2 and r.version < $3`
	batch.Queue("publish replayed block text history", `
		insert into document_block_texts (artifact_id, block_id, version, text)
		select r.artifact_id, t.id, r.version, t.text
		from document_block_replay r cross join lateral unnest(r.change_ids, r.texts) as t(id, text) `+replayed+`
		order by t.id, r.version
		on conflict (artifact_id, block_id, version) do update set text = excluded.text`, artifactID, replay.Base, b.version)
	batch.Queue("publish replayed block spelling history", `
		insert into document_block_spellings (artifact_id, block_id, version, text)
		select r.artifact_id, t.id, r.version, t.text
		from document_block_replay r cross join lateral unnest(r.spelling_ids, r.spellings) as t(id, text) `+replayed+`
		order by t.id, r.version
		on conflict (artifact_id, block_id, version) do update set text = excluded.text`, artifactID, replay.Base, b.version)
	if len(b.deleted) != 0 {
		// A gap can erase the private predecessor's knowledge of a block that the old
		// public index still holds. Its removal is certain only at the version that drops it.
		batch.Queue("record latest block removals after a history gap", `
			insert into document_block_texts (artifact_id, block_id, version, text)
			select $1, gone.id, $2, null
			from unnest($3::text[]) gone(id)
			left join lateral (
			    select text is null as removed from document_block_texts t
			    where t.artifact_id = $1 and t.block_id = gone.id
			    order by t.version desc limit 1
			) previous on true
			where not coalesce(previous.removed, false)
			on conflict (artifact_id, block_id, version) do nothing`, artifactID, b.version, b.deleted)
	}
	batch.Queue("publish replayed indexed versions", `
		insert into document_indexed_versions (artifact_id, version)
		select artifact_id, version from document_block_replay
		where artifact_id = $1 and base_version = $2 and version < $3 and indexed
		on conflict (artifact_id, version) do nothing`, artifactID, replay.Base, b.version)
	batch.Queue("remove promoted private block replay",
		`delete from document_block_replay where artifact_id = $1 and version <= $2`, artifactID, b.version)
}
