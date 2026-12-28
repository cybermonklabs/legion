package refs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type Pointer struct {
	Block, BlockType, Kind string
	Target                 text.Ref
	Targets                []string
}

const (
	BlockNodeKind = "block"
	BlockSupertag = "block"
)

const TupleInDocument = "in_document"

const BlockRefKindsSQL = `select 'mentions'
		union select attribute.attributes->>'name' from graph_nodes attribute
		where attribute.kind = 'attribute' and attribute.attributes->>'kind' = '` + string(pmdoc.BlockAttributeBlockList) + `'`

func BlockRefKinds(ctx context.Context, q store.Queryer) ([]string, error) {
	var kinds []string
	if err := q.QueryRow(ctx, `select array_agg(linked.kind) from (`+BlockRefKindsSQL+`) linked (kind)
		where linked.kind is not null`).Scan(&kinds); err != nil {
		return nil, fmt.Errorf("read the kinds block_refs projects: %w", err)
	}
	return kinds, nil
}

type BlockIndex struct {
	blocks      map[string]storedBlock
	respellable map[string]int
	links       []indexedLink
	stand       blockStand
	placed      map[string]blockFarEnd
}

type indexedLink struct {
	blockPair
	createdAt time.Time
	sourceSeq *int64
	named     bool
}

func ReadBlockIndex(ctx context.Context, q store.Queryer, artifactID string) (BlockIndex, error) {
	blocks, respellable, err := storedBlocks(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	rows, err := q.Query(ctx, `
		select block_id, kind, to_kind, to_id, to_types, created_at, source_seq, node_kind, node_address
		from block_refs where artifact_id = $1
	`, artifactID)
	if err != nil {
		return BlockIndex{}, fmt.Errorf("read the block mentions of %s: %w", artifactID, err)
	}
	defer rows.Close()
	var links []indexedLink
	for rows.Next() {
		var link indexedLink
		var nodeKind, nodeAddress *string
		if err := rows.Scan(&link.blockID, &link.kind, &link.target.Kind, &link.target.ID, &link.toTypes,
			&link.createdAt, &link.sourceSeq, &nodeKind, &nodeAddress); err != nil {
			return BlockIndex{}, fmt.Errorf("scan a block mention of %s: %w", artifactID, err)
		}
		link.named = nodeKind != nil && nodeAddress != nil
		if link.named && *nodeKind != BlockNodeKind {
			link.nodeKind, link.nodeAddress = *nodeKind, *nodeAddress
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return BlockIndex{}, fmt.Errorf("read the block mentions of %s: %w", artifactID, err)
	}
	stand, err := readBlockStand(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	return BlockIndex{blocks: blocks, respellable: respellable, links: links, stand: stand}, nil
}

func indexedBefore(ctx context.Context, q store.Queryer, artifactID string, version int, stand blockStand) (int, error) {
	if stand.latestIndexed == nil {
		return 0, nil
	}
	if *stand.latestIndexed < version {
		return *stand.latestIndexed, nil
	}
	var before int
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0) from document_indexed_versions
		where artifact_id = $1 and version < $2
	`, artifactID, version).Scan(&before); err != nil {
		return 0, fmt.Errorf("read the latest version of %s indexed before %d: %w", artifactID, version, err)
	}
	return before, nil
}

func textSince(ctx context.Context, q store.Queryer, form versions.Form, artifactID string, version int, versionAt time.Time, indexedBefore int, bodies []*string) ([]int32, []time.Time, error) {
	since := make([]int32, len(bodies))
	at := make([]time.Time, len(bodies))
	pending := make([]int, len(bodies))
	for index := range bodies {
		since[index], at[index], pending[index] = int32(version), versionAt, index
	}
	if indexedBefore >= version-1 {
		return since, at, nil
	}
	rows, err := q.Query(ctx, `
		select v.number, `+form.TextOf("v")+`, coalesce(`+form.SchemaVersionOf("v")+`, 0), v.created_at
		from artifact_versions v
		where v.artifact_id = $1::uuid and v.number > $2 and v.number < $3 and `+form.IsDocument("v")+`
		order by v.number desc
	`, artifactID, indexedBefore, version)
	if err != nil {
		return nil, nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", artifactID, version, err)
	}
	defer rows.Close()
	for len(pending) > 0 && rows.Next() {
		var number int32
		var stored versions.Stored
		var created time.Time
		if err := rows.Scan(&number, &stored.Text, &stored.SchemaVersion, &created); err != nil {
			return nil, nil, fmt.Errorf("read a version of %s no pass indexed: %w", artifactID, err)
		}
		held := versionBlockTexts(stored)
		standing := pending[:0]
		for _, index := range pending {
			if _, holds := held[*bodies[index]]; holds {
				since[index], at[index] = number, created
				standing = append(standing, index)
			}
		}
		pending = standing
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", artifactID, version, err)
	}
	return since, at, nil
}

func versionBlockTexts(stored versions.Stored) map[string]struct{} {
	rendered, offsets, read := versionBlockOffsets(stored)
	if !read {
		return nil
	}
	texts := make(map[string]struct{}, len(offsets))
	for _, offset := range offsets {
		texts[rendered[offset.From:offset.To]] = struct{}{}
	}
	return texts
}

func versionBlockOffsets(stored versions.Stored) (string, []pmdoc.BlockOffset, bool) {
	if stored.File {
		return "", nil, false
	}
	tree, err := stored.Tree()
	if err != nil {
		return "", nil, false
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, false
	}
	return rendered, offsets, true
}

type IndexedVersion struct {
	RefKey  string
	Writer  model.Actor
	Project string
	Parties []string
	Issue   string
}

type VersionBlocks struct {
	ArtifactID     string
	Record         IndexedVersion
	Number         int
	At             time.Time
	Markdown       string
	Blocks         []model.ArtifactBlock
	Located        []text.Located
	Pointers       []Pointer
	Origins        text.Origins
	Typed          TypedFacts
	Beside         graphstore.Uncaused
	PublicationSeq *int64
}

type BlockIndexing struct {
	artifactID                                     string
	refKey                                         string
	version                                        int
	versionAt                                      time.Time
	firstIndexing                                  bool
	publicationSeq                                 *int64
	won                                            bool
	part                                           bool
	form                                           versions.Form
	rule                                           int
	namesSurvivingRows                             bool
	deleted, ids, types, sums, excerpts, textIDs   []string
	texts                                          []*string
	since, textVersions                            []int32
	sinceAt                                        []time.Time
	candidates                                     []respellCandidate
	respelledIDs, respelledSums, respelledExcerpts []string
	pairs                                          []blockPair
	scope                                          *pairScope
	placedIDs                                      []string
	placedParents                                  []*string
	placedPositions                                []int32
	moved                                          []Target
	linkMoves                                      int
	rehomed                                        []indexedLink
	copied                                         []indexedLink
	planned                                        []indexedLink
	held                                           BlockIndex
	stated                                         graphstore.Uncaused
}

func PlanBlocks(ctx context.Context, q store.Queryer, form versions.Form, index BlockIndex, rule int, now time.Time, version VersionBlocks) (BlockIndexing, error) {
	indexing := BlockIndexing{artifactID: version.ArtifactID, refKey: version.Record.RefKey, version: version.Number, versionAt: version.At, form: form, rule: rule, held: index, publicationSeq: version.PublicationSeq}
	beside := version.Beside
	if !index.stand.admits(version.Number, rule) {
		if len(beside.Nodes) > 0 || len(beside.Tuples) > 0 {
			indexing.stated = graphstore.PlanUncaused(beside.Nodes, nil)
			indexing.stated.Tuples = append(indexing.stated.Tuples, beside.Tuples...)
		}
		return indexing, nil
	}
	stale := index.stand.stale()
	indexing.won, indexing.namesSurvivingRows = true, index.stand.owed || stale
	writer := version.Record.Writer
	nodes, fits := indexing.indexedNodes(version.Blocks)
	texts := indexing.planBlockTexts(index, version.Markdown, version.Origins, nodes, fits, now)
	if err := indexing.planTextSince(ctx, q, index); err != nil {
		return BlockIndexing{}, err
	}
	indexing.candidates = aloneCandidates(version.Blocks, indexing.candidates)
	statement, typedTuples, err := indexing.planBlockNodes(ctx, q, stale, nodes, texts, version, now)
	if err != nil {
		return BlockIndexing{}, err
	}
	parents, placed, err := indexing.planBlockParents(ctx, q, index, nodes, fits, version.Typed.askParents, nil, writer)
	if err != nil {
		return BlockIndexing{}, err
	}
	indexing.stated.Tuples = append(indexing.stated.Tuples, parents...)
	indexing.pairs = version.Typed.pairs(blockPairs(nodes, version.Located, version.Typed.withTies(version.Pointers)))
	heldLinks, err := indexing.planLinks(ctx, q, index, statement, texts.changed, writer)
	if err != nil {
		return BlockIndexing{}, err
	}
	for _, tuple := range typedTuples {
		indexing.stated.Tuples = append(indexing.stated.Tuples, graphstore.UncausedTuple{Tuple: tuple})
	}
	indexing.stated.Tuples = append(indexing.stated.Tuples, beside.Tuples...)
	indexing.held = BlockIndex{blocks: texts.held, respellable: texts.respellable, links: heldLinks, stand: index.stand.indexedAt(version.Number, rule), placed: placed}
	return indexing, nil
}

func (b *BlockIndexing) indexedNodes(blocks []model.ArtifactBlock) ([]model.ArtifactBlock, []bool) {
	artifactID, version, refKey := b.artifactID, b.version, b.refKey
	nodes, long, longest := uniqueBlocks(blocks)
	if long > 0 {
		slog.Warn("dispatch: block ids past the bound are not graph nodes; a mention inside one of their blocks starts at the block holding it",
			"artifact", artifactID, "version", version, "blocks", long, "longest_bytes", longest, "bound_bytes", text.MaxBlockIDBytes)
	}
	fits, unaddressable := blockFits(refKey, nodes)
	if unaddressable > 0 {
		slog.Warn("dispatch: block addresses past the bound are no nodes of the store; their rows carry no node address and the pass states no fact about them",
			"artifact", artifactID, "version", version, "blocks", unaddressable, "ref_key_bytes", len(refKey), "bound_bytes", MaxBlockNodeBytes)
	}
	return nodes, fits
}

func (b *BlockIndexing) planBlockTexts(index BlockIndex, markdown string, origins text.Origins, nodes []model.ArtifactBlock, fits []bool, now time.Time) blockTexts {
	stored, refKey := maps.Clone(index.blocks), b.refKey
	b.firstIndexing = index.unindexed()
	held := make(map[string]storedBlock, len(nodes))
	respellable := maps.Clone(index.respellable)
	var nodeless []nodelessBlock
	var written []writtenBlock
	var sum blockSumHex
	for position, block := range nodes {
		body := markdown[block.From:block.To]
		blockTextSum(&sum, body)
		previous, kept := stored[block.ID]
		delete(stored, block.ID)
		if kept && previous.node == "" {
			nodeless = append(nodeless, nodelessBlock{id: block.ID, typ: block.Type, joined: previous.joined, fits: fits[position]})
		}
		if kept && previous.sum == string(sum[:]) {
			held[block.ID] = storedBlock{sum: previous.sum, joined: previous.joined, node: namedNode(refKey, block.ID, fits[position])}
			continue
		}
		hexSum := string(sum[:])
		joined := now
		if kept {
			joined = previous.joined
		}
		held[block.ID] = storedBlock{sum: hexSum, joined: joined, node: namedNode(refKey, block.ID, fits[position])}
		excerpt := BlockExcerpt(body, origins)
		if storedAt, other := respellable[block.ID]; other {
			b.candidates = append(b.candidates, respellCandidate{block: block, body: body, sum: hexSum, excerpt: excerpt, storedAt: storedAt})
			delete(respellable, block.ID)
		}
		b.ids, b.types, b.sums = append(b.ids, block.ID), append(b.types, block.Type), append(b.sums, hexSum)
		b.excerpts = append(b.excerpts, excerpt)
		b.textIDs, b.texts = append(b.textIDs, block.ID), append(b.texts, &body)
		written = append(written, writtenBlock{fits: fits[position], inserted: !kept})
	}
	b.deleted = slices.Sorted(maps.Keys(stored))
	for _, id := range b.deleted {
		b.textIDs, b.texts = append(b.textIDs, id), append(b.texts, nil)
		delete(respellable, id)
	}
	changed := make(map[string]struct{}, len(b.ids))
	for _, id := range b.ids {
		changed[id] = struct{}{}
	}
	return blockTexts{held: held, respellable: respellable, nodeless: nodeless, written: written, changed: changed}
}

func KeepUnchangedVersion(ctx context.Context, q store.Queryer, node *model.GraphNode) error {
	var sum string
	var changed int
	var changedAt time.Time
	var authors []byte
	err := q.QueryRow(ctx, `
		select b.text_sha256, b.changed_version, b.changed_at, v.authors
		from document_blocks b
		left join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1::uuid and b.block_id = $2`, node.Parent.ID, node.BlockID).Scan(&sum, &changed, &changedAt, &authors)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the indexed row of block %s: %w", node.ID, err)
	}
	if sum != BlockTextSum(node.Text) {
		return nil
	}
	changers, err := storedActors(authors)
	if err != nil {
		return fmt.Errorf("decode the authors of version %d of block %s: %w", changed, node.ID, err)
	}
	node.ChangedVersion, node.ChangedAt, node.ChangedBy, node.ParentVersion = changed, &changedAt, changers, &changed
	return nil
}

func (b *BlockIndexing) planTextSince(ctx context.Context, q store.Queryer, index BlockIndex) error {
	b.textVersions = make([]int32, len(b.textIDs))
	for position := range b.textVersions {
		b.textVersions[position] = int32(b.version)
	}
	if len(b.ids) == 0 {
		return nil
	}
	before, err := indexedBefore(ctx, q, b.artifactID, b.version, index.stand)
	if err != nil {
		return err
	}
	if b.since, b.sinceAt, err = textSince(ctx, q, b.form, b.artifactID, b.version, b.versionAt, before, b.texts[:len(b.ids)]); err != nil {
		return err
	}
	copy(b.textVersions, b.since)
	return nil
}

type blockTexts struct {
	held        map[string]storedBlock
	respellable map[string]int
	nodeless    []nodelessBlock
	written     []writtenBlock
	changed     map[string]struct{}
}

type writtenBlock struct {
	fits, inserted bool
}

func (b *BlockIndexing) planLinks(
	ctx context.Context,
	q store.Queryer,
	index BlockIndex,
	statement map[string][]heldLink,
	changed map[string]struct{},
	writer model.Actor,
) ([]indexedLink, error) {
	links, heldLinks, err := b.planBlockRefs(ctx, q, index, writer)
	if err != nil {
		return nil, err
	}
	b.stated.Tuples = append(b.stated.Tuples, links...)
	b.stated.Tuples = append(b.stated.Tuples, unheldLinks(statement, b.refKey, b.pairs, links, b.versionAt, writer)...)
	b.linkMoves = len(b.moved)
	b.moveChangedBlockLinks(changed)
	return heldLinks, nil
}

func (b *BlockIndexing) moveChangedBlockLinks(changed map[string]struct{}) {
	b.moved = b.moved[:b.linkMoves]
	for _, pair := range b.pairs {
		if _, wrote := changed[pair.blockID]; wrote {
			b.moved = append(b.moved, pair.target)
		}
	}
}

func (b *BlockIndexing) KeepRespelled(ctx context.Context, q store.Queryer) error {
	kept, err := respelledBlocks(ctx, q, b.form, b.artifactID, b.candidates)
	b.candidates = nil
	if err != nil || len(kept) == 0 {
		return err
	}
	keep := make(map[string]struct{}, len(kept))
	for _, candidate := range kept {
		keep[candidate.block.ID] = struct{}{}
		b.respelledIDs, b.respelledSums = append(b.respelledIDs, candidate.block.ID), append(b.respelledSums, candidate.sum)
		b.respelledExcerpts = append(b.respelledExcerpts, candidate.excerpt)
		b.held.respellable[candidate.block.ID] = candidate.storedAt
	}
	changed := make(map[string]struct{}, len(b.ids))
	for index, id := range b.ids {
		if _, respelled := keep[id]; respelled {
			continue
		}
		at := len(changed)
		b.ids[at], b.types[at], b.sums[at], b.excerpts[at] = id, b.types[index], b.sums[index], b.excerpts[index]
		b.since[at], b.sinceAt[at] = b.since[index], b.sinceAt[index]
		changed[id] = struct{}{}
	}
	b.ids, b.types, b.sums, b.excerpts = b.ids[:len(changed)], b.types[:len(changed)], b.sums[:len(changed)], b.excerpts[:len(changed)]
	b.since, b.sinceAt = b.since[:len(changed)], b.sinceAt[:len(changed)]
	recorded := 0
	for index, id := range b.textIDs {
		if _, respelled := keep[id]; !respelled {
			b.textIDs[recorded], b.texts[recorded], b.textVersions[recorded] = id, b.texts[index], b.textVersions[index]
			recorded++
		}
	}
	b.textIDs, b.texts, b.textVersions = b.textIDs[:recorded], b.texts[:recorded], b.textVersions[:recorded]
	b.moveChangedBlockLinks(changed)
	return nil
}

func (b BlockIndexing) Moved() []Target {
	return b.moved
}

func (b BlockIndexing) Won() bool {
	return b.won
}

func (b BlockIndexing) Stated() graphstore.Uncaused {
	return b.stated
}

func (b BlockIndexing) Cited(ctx context.Context, q store.Queryer) ([]Target, error) {
	return citedBlocks(ctx, q, b.artifactID, b.textIDs)
}

func (b BlockIndexing) Held() BlockIndex {
	return b.held
}

func (b BlockIndexing) Queue(batch *store.WriteBatch) {
	if !b.won {
		graphstore.QueueNodes(batch, b.stated)
		return
	}
	artifactID, version := b.artifactID, b.version
	if !b.part {
		b.queueStand(batch)
	}
	graphstore.QueueNodes(batch, b.stated)
	if len(b.respelledIDs) > 0 {
		batch.Queue(fmt.Sprintf("record the blocks version %d of %s holds respelled", version, artifactID), `
			update document_blocks d set text_sha256 = r.sum, excerpt = r.excerpt
			from unnest($2::text[], $3::text[], $4::text[]) as r (id, sum, excerpt)
			where d.artifact_id = $1 and d.block_id = r.id
		`, artifactID, b.respelledIDs, b.respelledSums, b.respelledExcerpts)
	}
	if len(b.deleted) > 0 {
		batch.Queue(fmt.Sprintf("delete the blocks version %d of %s no longer holds", version, artifactID), `
			delete from document_blocks where artifact_id = $1 and block_id = any($2)
		`, artifactID, b.deleted)
	}
	if len(b.ids) > 0 {
		parents, positions := b.takeUpsertPlacements()
		batch.Queue(fmt.Sprintf("record the blocks version %d of %s changed", version, artifactID), `
			insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at, parent_block_id, position)
			select $1::uuid, b.id, a.ref_key || '#' || b.id,
			       case when b.position is not null or octet_length(a.ref_key || '#' || b.id) <= $9 then $8 end,
			       case when b.position is not null then $12::text || '#' || b.id
			            when octet_length(a.ref_key || '#' || b.id) <= $9 then a.ref_key || '#' || b.id end,
			       b.type, b.sum, b.excerpt, b.since, b.since_at, b.parent, b.position
			from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::int[], $7::timestamptz[], $10::text[], $11::int[])
			     as b (id, type, sum, excerpt, since, since_at, parent, position)
			cross join (select ref_key from artifacts where id = $1::uuid) a
			on conflict (artifact_id, block_id) do update set
				type = excluded.type,
				text_sha256 = excluded.text_sha256,
				excerpt = excluded.excerpt,
				changed_version = excluded.changed_version,
				changed_at = excluded.changed_at,
				node_kind = case when excluded.position is not null then excluded.node_kind else document_blocks.node_kind end,
				node_address = case when excluded.position is not null then excluded.node_address else document_blocks.node_address end,
				parent_block_id = case when excluded.position is not null then excluded.parent_block_id else document_blocks.parent_block_id end,
				position = coalesce(excluded.position, document_blocks.position)
		`, artifactID, b.ids, b.types, b.sums, b.excerpts, b.since, b.sinceAt, BlockNodeKind, MaxBlockNodeBytes, parents, positions, b.refKey)
	}
	if len(b.textIDs) > 0 {
		batch.Queue(fmt.Sprintf("record the block texts of version %d of %s", version, artifactID), `
			insert into document_block_texts (artifact_id, block_id, version, text)
			select $1::uuid, t.id, t.version, t.text from unnest($2::text[], $3::text[], $4::int[]) as t (id, text, version)
			on conflict (artifact_id, block_id, version) do update set text = excluded.text
		`, artifactID, b.textIDs, b.texts, b.textVersions)
	}
	b.queueBlockParents(batch)
	b.queueBlockRefs(batch)
	if b.part {
		return
	}
	batch.Queue(fmt.Sprintf("record version %d of %s indexed", version, artifactID), `
		insert into document_indexed_versions (artifact_id, version) values ($1, $2)
		on conflict (artifact_id, version) do nothing
	`, artifactID, version)
}

func IndexBlocks(
	ctx context.Context,
	tx pgx.Tx,
	form versions.Form,
	artifactID string,
	version int,
	versionAt time.Time,
	markdown string,
	blocks []model.ArtifactBlock,
	located []text.Located,
	pointers []Pointer,
	origins text.Origins,
	typed TypedFacts,
) ([]Target, bool, graphstore.Uncaused, error) {
	index, err := ReadBlockIndex(ctx, tx, artifactID)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	record, err := ReadIndexedVersion(ctx, tx, artifactID, version)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return nil, false, graphstore.Uncaused{}, fmt.Errorf("read the transaction's time: %w", err)
	}
	indexing, err := PlanBlocks(ctx, tx, form, index, BlockIndexMarkingRule, now, VersionBlocks{
		ArtifactID: artifactID, Record: record, Number: version, At: versionAt,
		Markdown: markdown, Blocks: blocks, Located: located, Pointers: pointers, Origins: origins, Typed: typed,
	})
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return nil, false, graphstore.Uncaused{}, err
	}
	return slices.Concat(indexing.Moved(), cited), indexing.Won(), indexing.Stated(), nil
}

func CurrentPreventionsSQL(columns, blocks string) string {
	return `select ` + columns + `
		from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id, t.kind, t.from_kind, t.from_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = '`+BlockNodeKind+`' and t.to_id = any(`+blocks+`) and t.kind = '`+graphstore.TuplePreventedBy+`'`) + `
		) checked
		where checked.asserted`
}

func PreventionRetractions(ctx context.Context, q store.Queryer, blocks string, args []any, at time.Time, writer model.Actor) ([]graphstore.Tuple, error) {
	rows, err := q.Query(ctx, CurrentPreventionsSQL(`checked.from_kind, checked.from_id, checked.to_id`, blocks)+`
		order by checked.to_id, checked.from_kind, checked.from_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the prevented_by tuples at the checks: %w", err)
	}
	retracted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
		tuple := graphstore.Tuple{
			Kind: graphstore.TuplePreventedBy, ToKind: BlockNodeKind,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: false,
		}
		err := row.Scan(&tuple.FromKind, &tuple.FromID, &tuple.ToID)
		return tuple, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the prevented_by tuples at the checks: %w", err)
	}
	return retracted, nil
}

func retractGonePointers(ctx context.Context, q store.Queryer, addresses []string, at time.Time, writer model.Actor) ([]graphstore.UncausedTuple, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	prevented, err := PreventionRetractions(ctx, q, `$1`, []any{addresses}, at, writer)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select held.from_kind, held.from_id, held.to_kind, held.to_id
		from (
			`+graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_kind, t.from_id, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = any($1) and t.kind = '`+graphstore.TupleConstrainedBy+`'
				and t.to_kind <> '`+graphstore.KindValue+`'`)+`
		) held
		where held.asserted
	`, addresses)
	if err != nil {
		return nil, err
	}
	constrained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
		tuple := graphstore.Tuple{Kind: graphstore.TupleConstrainedBy, At: at, Who: writer, Asserted: false}
		err := row.Scan(&tuple.FromKind, &tuple.FromID, &tuple.ToKind, &tuple.ToID)
		return tuple, err
	})
	if err != nil {
		return nil, err
	}
	retracted := make([]graphstore.UncausedTuple, 0, len(prevented)+len(constrained))
	perBlock := map[string]int{}
	for _, tuple := range prevented {
		retracted = append(retracted, graphstore.UncausedTuple{Tuple: tuple})
		perBlock[tuple.ToID]++
	}
	for _, tuple := range constrained {
		retracted = append(retracted, graphstore.UncausedTuple{Tuple: tuple})
		perBlock[tuple.FromID]++
	}
	for _, block := range slices.Sorted(maps.Keys(perBlock)) {
		slog.Info("dispatch: a block the version no longer holds takes its pointers with it",
			"block", block, "retracted", perBlock[block])
	}
	return retracted, nil
}

const DocumentWindowKind = "document_block"

const WindowKinds = `('document_block', 'comment_block', 'message_block', 'ask_part')`

const blockEmbeddingStatesStatement = `
		select covered.block_id, bool_and(e.embedded_hash is not distinct from e.content_hash)
		from embeddings e cross join unnest(e.covers) as covered(block_id)
		where e.kind = $1 and e.kind in ` + WindowKinds + `
		  and split_part(e.id, '#', 1) = $2
		group by covered.block_id
	`

func BlockEmbeddingStates(ctx context.Context, q store.Queryer, kind, ownerKey string) (map[string]string, error) {
	rows, err := q.Query(ctx, blockEmbeddingStatesStatement, kind, ownerKey)
	if err != nil {
		return nil, fmt.Errorf("read the embedding state of the blocks of %s %s: %w", kind, ownerKey, err)
	}
	return scanBlockEmbeddingStates(rows, kind, ownerKey)
}

func QueueBlockEmbeddingStates(b *pgx.Batch, kind, ownerKey string, states *map[string]string) {
	b.Queue(blockEmbeddingStatesStatement, kind, ownerKey).Query(func(rows pgx.Rows) error {
		read, err := scanBlockEmbeddingStates(rows, kind, ownerKey)
		*states = read
		return err
	})
}

func scanBlockEmbeddingStates(rows pgx.Rows, kind, ownerKey string) (map[string]string, error) {
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var blockID string
		var current bool
		if err := rows.Scan(&blockID, &current); err != nil {
			return nil, fmt.Errorf("scan the embedding state of a block of %s %s: %w", kind, ownerKey, err)
		}
		states[blockID] = model.BlockEmbeddingPending
		if current {
			states[blockID] = model.BlockEmbedded
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the embedding state of the blocks of %s %s: %w", kind, ownerKey, err)
	}
	return states, nil
}

const EmbeddedTextVersion = 1

func WriteDocumentWindows(ctx context.Context, tx pgx.Tx, artifactID, markdown string, blocks []model.ArtifactBlock) error {
	title, err := documentTitle(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	return writeWindows(ctx, tx, DocumentWindowKind, artifactID,
		DocumentWindows(title, markdown, blocks), blockState{
			query: `update document_block_versions v set windows_owed_at = null
			          where v.artifact_id = $5::uuid returning ` + documentBlockState + ` as block_state`,
			args: []any{artifactID},
		})
}

func SettleUnindexedDocumentWindows(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	var unindexed bool
	if err := tx.QueryRow(ctx, settleUnindexedDocumentWindowsStatement, artifactID).Scan(&unindexed); err != nil {
		return false, fmt.Errorf("settle the window marker of %s, which holds no block index: %w", artifactID, err)
	}
	return unindexed, nil
}

const settleUnindexedDocumentWindowsStatement = `
	with unindexed as (
		select v.artifact_id, v.windows_owed_at from document_block_versions v
		where v.artifact_id = $1::uuid and v.version is null
		  and not exists (select 1 from document_blocks b where b.artifact_id = v.artifact_id)
	),
	settled as (
		update document_block_versions v set windows_owed_at = null
		from unindexed u
		where v.artifact_id = u.artifact_id and u.windows_owed_at is not null
	)
	select exists (select 1 from unindexed)`

func DocumentWindows(title, markdown string, blocks []model.ArtifactBlock) []itemblocks.Window {
	nodes, _, _ := uniqueBlocks(blocks)
	return itemblocks.DocumentWindows(title, documentBlockTexts(markdown, nodes))
}

func documentTitle(ctx context.Context, q store.Queryer, artifactID string) (string, error) {
	var title string
	if err := q.QueryRow(ctx, `select name from artifacts where id = $1::uuid`, artifactID).Scan(&title); err != nil {
		return "", fmt.Errorf("read the title of %s for its windows: %w", artifactID, err)
	}
	return title, nil
}

func documentBlockTexts(markdown string, nodes []model.ArtifactBlock) []itemblocks.WindowBlock {
	blocks := make([]itemblocks.WindowBlock, 0, len(nodes))
	end := 0
	for _, node := range nodes {
		if node.To <= node.From || node.From < end {
			continue
		}
		end = node.To
		blocks = append(blocks, itemblocks.WindowBlock{ID: node.ID, Type: node.Type, Text: markdown[node.From:node.To]})
	}
	return blocks
}

type blockState struct {
	query string
	args  []any
}

func writeWindows(ctx context.Context, tx pgx.Tx, kind, ownerKey string, windows []itemblocks.Window, state blockState) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return queueWindowsBounded(b, kind, ownerKey, windows, state, windowsStatementTimeout)
	})
}

const windowsStatementTimeout = 150 * time.Second

func queueWindows(b *store.WriteBatch, kind, ownerKey string, windows []itemblocks.Window, state blockState) error {
	return queueWindowsBounded(b, kind, ownerKey, windows, state, 0)
}

func queueWindowsBounded(b *store.WriteBatch, kind, ownerKey string, windows []itemblocks.Window, state blockState, bound time.Duration) error {
	statement, args, ids, err := windowsStatement(kind, ownerKey, windows, state)
	if err != nil {
		return err
	}
	b.QueueLockWait("lock the window input tables", `lock table issues, embeddings in access share mode`)
	restore := func() {}
	if bound > 0 {
		restore = b.QueueStatementTimeout(bound)
	}
	b.Queue(fmt.Sprintf("write the windows of %s %s", kind, ownerKey), statement, args...)
	restore()
	b.Queue(fmt.Sprintf("delete the dropped queued windows of %s %s", kind, ownerKey), `
		delete from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2 and id <> all($3::text[])
	`, kind, ownerKey, ids)
	return nil
}

func windowsStatement(kind, ownerKey string, windows []itemblocks.Window, state blockState) (string, []any, []string, error) {
	type row struct {
		Suffix string   `json:"suffix"`
		Text   string   `json:"text"`
		Covers []string `json:"covers"`
	}
	rows := make([]row, len(windows))
	ids := make([]string, len(windows))
	for i, window := range windows {
		rows[i] = row{Suffix: window.IDSuffix, Text: window.Text, Covers: window.Covers}
		ids[i] = ownerKey + "#" + window.IDSuffix
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return "", nil, nil, fmt.Errorf("encode the windows of %s %s: %w", kind, ownerKey, err)
	}
	return `
		with state as (
			` + state.query + `
		),
		stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			select $1::text, $2::text, state.block_state, now() from state
			on conflict (kind, owner_key) do update
			  set block_state = excluded.block_state, written_at = excluded.written_at
		),
		dropped as (
			delete from embeddings
			where kind = $1 and kind in ` + WindowKinds + `
			  and split_part(id, '#', 1) = $2 and id <> all($4::text[])
		)
		select embedding_windows_enqueue($1, $2, $3::jsonb)
	`, append([]any{kind, ownerKey, payload, ids}, state.args...), ids, nil
}

const documentBlockState = `coalesce(v.version::text, '')`

func DocumentsOwedWindows(ctx context.Context, q store.Queryer, after string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, documentsOwedWindowsQuery, uuidAfter(after), limit)
	if err != nil {
		return nil, fmt.Errorf("list the documents whose windows do not stand for their blocks: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the documents whose windows do not stand for their blocks: %w", err)
	}
	return documents, nil
}

const documentsOwedWindowsQuery = `
	select v.artifact_id::text from document_block_versions v
	left join lateral (
		select 1 from document_blocks b where b.artifact_id = v.artifact_id limit 1
	) held (block) on true
	left join lateral (
		select 1 from artifact_retirements r where r.artifact_id = v.artifact_id limit 1
	) retired (retirement) on true
	where v.windows_owed_at is not null
	  and v.artifact_id > $1::uuid
	  and (v.version is not null or held.block is not null or retired.retirement is not null)
	order by v.artifact_id limit $2`

func uuidAfter(after string) string {
	if after == "" {
		return "00000000-0000-0000-0000-000000000000"
	}
	return after
}

func citedBlocks(ctx context.Context, q store.Queryer, artifactID string, ids []string) ([]Target, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	cited, err := scanTargets(q.Query(ctx, `
		select 'block', b.node_id
		from (
			select a.ref_key || '#' || t.id as node_id
			from unnest($2::text[]) as t (id)
			cross join (select ref_key from artifacts where id = $1::uuid) a
		) b
		where exists (select 1 from refs r where r.to_kind = 'block' and r.to_id = b.node_id)
		   or exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = b.node_id)
	`, artifactID, ids))
	if err != nil {
		return nil, fmt.Errorf("read the cited blocks of %s: %w", artifactID, err)
	}
	return cited, nil
}

type blockSumHex [2 * sha256.Size]byte

func blockTextSum(sum *blockSumHex, body string) {
	hashed := sha256.Sum256([]byte(body))
	hex.Encode(sum[:], hashed[:])
}

func BlockTextSum(body string) string {
	var sum blockSumHex
	blockTextSum(&sum, body)
	return string(sum[:])
}

type storedBlock struct {
	sum    string
	joined time.Time
	node   string
}

func namedNode(refKey, blockID string, fits bool) string {
	if !fits {
		return ""
	}
	return blockNodeAddress(refKey, blockID)
}

func (i BlockIndex) unindexed() bool {
	return len(i.blocks) == 0 ||
		i.stand.held && i.stand.version == nil && i.stand.storeVersion == nil && i.stand.latestIndexed == nil
}

func (i BlockIndex) NodeOf(blockID string) (string, bool) {
	block, held := i.blocks[blockID]
	return block.node, held && block.node != ""
}

func heldSupertags(ctx context.Context, q store.Queryer, refKey string, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select substr(n.id, length($2) + 2), n.supertag
		from graph_nodes n
		where n.kind = $1 and n.id = any(select $2 || '#' || id from unnest($3::text[]) as deleted (id))
	`, BlockNodeKind, refKey, ids)
	if err != nil {
		return nil, fmt.Errorf("read the supertags of the blocks of %s a version deletes: %w", refKey, err)
	}
	defer rows.Close()
	held := make(map[string]string, len(ids))
	for rows.Next() {
		var id, supertag string
		if err := rows.Scan(&id, &supertag); err != nil {
			return nil, fmt.Errorf("scan the supertag of a block of %s: %w", refKey, err)
		}
		held[id] = supertag
	}
	return held, rows.Err()
}

func storedBlocks(ctx context.Context, q store.Queryer, artifactID string) (map[string]storedBlock, map[string]int, error) {
	rows, err := q.Query(ctx, `
		select b.block_id, b.text_sha256, b.created_at,
		       case when b.node_kind is not null then coalesce(b.node_address, '') else '' end,
		       b.changed_version, v.renderer_version
		from document_blocks b
		left join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1
	`, artifactID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	stored := make(map[string]storedBlock)
	var respellable map[string]int
	for rows.Next() {
		var id string
		var held storedBlock
		var changedVersion int
		var stamp *int
		if err := rows.Scan(&id, &held.sum, &held.joined, &held.node, &changedVersion, &stamp); err != nil {
			return nil, nil, fmt.Errorf("scan a block of %s: %w", artifactID, err)
		}
		stored[id] = held
		if pmdoc.OtherRenderer(stamp) {
			if respellable == nil {
				respellable = make(map[string]int)
			}
			respellable[id] = changedVersion
		}
	}
	return stored, respellable, rows.Err()
}

type blockPair struct {
	blockID     string
	kind        string
	target      Target
	toTypes     []string
	nodeKind    string
	nodeAddress string
}

func (p blockPair) from(refKey string) (kind, address string) {
	if p.nodeKind != "" && p.nodeKind != BlockNodeKind {
		return p.nodeKind, p.nodeAddress
	}
	return BlockNodeKind, blockNodeAddress(refKey, p.blockID)
}

type blockPairKey struct {
	blockID string
	kind    string
	target  Target
}

func (p blockPair) key() blockPairKey {
	return blockPairKey{blockID: p.blockID, kind: p.kind, target: p.target}
}

type pairScope struct {
	kinds, blocks []string
}

func (s *pairScope) reaches(pair blockPair) bool {
	if s == nil {
		return true
	}
	_, held := slices.BinarySearch(s.blocks, pair.blockID)
	return held && slices.Contains(s.kinds, pair.kind)
}

type heldTarget struct {
	blockID string
	target  Target
}

func blockPairs(nodes []model.ArtifactBlock, located []text.Located, pointers []Pointer) []blockPair {
	pairs, pointed := pointerPairs(nodes, pointers)
	pairs = slices.Grow(pairs, len(located))

	starts := make([]int, len(located))
	for i, mention := range located {
		starts[i] = mention.Offset
	}
	holders := innermostBlocks(nodes, starts)
	mentions := make([]heldTarget, 0, len(located))
	counts := make(map[heldTarget]int, len(located))
	for i, mention := range located {
		if holders[i] < 0 {
			continue
		}
		target, ok := TargetOf(mention.Ref)
		if !ok {
			continue
		}
		held := heldTarget{blockID: nodes[holders[i]].ID, target: target}
		if counts[held] == 0 {
			mentions = append(mentions, held)
		}
		counts[held]++
	}
	for _, held := range mentions {
		if counts[held] > pointed[held] {
			pairs = append(pairs, blockPair{blockID: held.blockID, kind: "mentions", target: held.target})
		}
	}
	return pairs
}

func pointerPairs(nodes []model.ArtifactBlock, pointers []Pointer) ([]blockPair, map[heldTarget]int) {
	if len(pointers) == 0 {
		return nil, nil
	}
	type pointerKey struct {
		held heldTarget
		kind string
	}
	written := make(map[pointerKey]struct{}, len(pointers))
	nodeTypes := make(map[string]string, len(nodes))
	for _, node := range nodes {
		nodeTypes[node.ID] = node.Type
	}
	pairs := make([]blockPair, 0, len(pointers))
	pointed := make(map[heldTarget]int, len(pointers))
	for _, pointer := range pointers {
		if typ, ok := nodeTypes[pointer.Block]; !ok || typ != pointer.BlockType {
			continue
		}
		target, _ := TargetOf(pointer.Target)
		held := heldTarget{blockID: pointer.Block, target: target}
		pointed[held]++
		key := pointerKey{held: held, kind: pointer.Kind}
		if _, dup := written[key]; dup {
			continue
		}
		written[key] = struct{}{}
		pairs = append(pairs, blockPair{blockID: pointer.Block, kind: pointer.Kind, target: target, toTypes: pointer.Targets})
	}
	return pairs, pointed
}

func BlockLinks(ctx context.Context, q store.Queryer, who model.Actor, fromArtifact, toArtifact string) ([]model.BlockLink, error) {
	rows, err := q.Query(ctx, `
		select r.kind, r.from_node, coalesce(t.node_id, k.id::text), case when t.node_id is null then '`+graphstore.KindAsk+`' else 'block' end,
		       r.created_at, r.created_version
		from block_refs r
		join document_blocks f on f.artifact_id = r.artifact_id and f.block_id = r.block_id
		cross join lateral (`+movedTarget(`r.to_id`)+`
		) target
		left join document_blocks t on t.node_id = target.node_id and t.artifact_id = $2::uuid
		left join asks k on k.id = case when target.ask_id is not null then target.ask_id::uuid end and k.block_artifact_id = $2::uuid
		where r.artifact_id = $1::uuid and r.to_kind = 'block'
		  and (t.node_id is not null and `+blockRefListed("r", "t.node_id")+` or k.id is not null and r.kind = 'mentions')
		order by r.created_at desc, r.from_node, coalesce(t.node_id, k.id::text)`, fromArtifact, toArtifact)
	if err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	type linkRow struct {
		kind, from, to, toKind string
		createdAt              time.Time
		createdVersion         int
	}
	var links []linkRow
	var ends []edgeRow
	for rows.Next() {
		var link linkRow
		if err := rows.Scan(&link.kind, &link.from, &link.to, &link.toKind, &link.createdAt, &link.createdVersion); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a block link: %w", err)
		}
		links = append(links, link)
		ends = append(ends, edgeRow{otherKind: "block", otherID: link.from}, edgeRow{otherKind: link.toKind, otherID: link.to})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, ends)
	if err != nil {
		return nil, err
	}
	result := make([]model.BlockLink, 0, len(links))
	for _, link := range links {
		from, fromFound := nodes[[2]string{"block", link.from}]
		to, toFound := nodes[[2]string{link.toKind, link.to}]
		if !fromFound || !toFound {
			continue
		}
		result = append(result, model.BlockLink{
			Kind:           link.kind,
			From:           from.GraphNode,
			To:             to.GraphNode,
			CreatedAt:      link.createdAt,
			CreatedVersion: link.createdVersion,
		})
	}
	return result, nil
}

type BlockChange struct {
	Version int
	At      time.Time
}

func BlockChanges(ctx context.Context, q store.Queryer, artifactID string) (map[string]BlockChange, error) {
	rows, err := q.Query(ctx, `
		select block_id, changed_version, changed_at from document_blocks where artifact_id = $1::uuid
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("list the block changes of %s: %w", artifactID, err)
	}
	defer rows.Close()
	changes := map[string]BlockChange{}
	for rows.Next() {
		var blockID string
		var change BlockChange
		if err := rows.Scan(&blockID, &change.Version, &change.At); err != nil {
			return nil, fmt.Errorf("scan a block change of %s: %w", artifactID, err)
		}
		changes[blockID] = change
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the block changes of %s: %w", artifactID, err)
	}
	return changes, nil
}

type DocumentAddress struct {
	RefKey           string
	IssueKey         string
	Ref              string
	PendingParent    string
	Project, Session string
}

func BlockTargets(
	ctx context.Context,
	q store.Queryer,
	artifactID string,
	address DocumentAddress,
	written []model.ArtifactBlock,
	pointers []pmdoc.BlockPointer,
	actor model.Actor,
) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
	writing := pmdoc.BlockWriting{Document: address.RefKey, Issue: address.IssueKey}
	nodes, _, _ := uniqueBlocks(written)
	own := make(map[string]string, len(nodes))
	for _, node := range nodes {
		own[node.ID] = node.Type
	}
	found := make(map[string]pmdoc.BlockTarget, len(pointers))
	var elsewhere, qualified []string
	for _, pointer := range pointers {
		target := pointer.Target
		nodeID := text.TargetID(target)
		if document, _, _ := strings.Cut(nodeID, "#"); document != writing.Document {
			elsewhere = append(elsewhere, nodeID)
			if pointer.ChecksIssueTree(writing.Issue) {
				qualified = append(qualified, nodeID)
			}
		} else if typ, ok := own[target.Block]; ok {
			found[nodeID] = pmdoc.BlockTarget{Types: []string{typ}, Document: writing.Document, Issue: writing.Issue}
		}
	}
	if len(elsewhere) == 0 {
		return writing, found, nil
	}
	above := writing.Issue
	if address.PendingParent != "" {
		above = address.PendingParent
		writing.Ancestors = append(writing.Ancestors, address.PendingParent)
	}
	ancestors, err := IssueAncestors(ctx, q, above)
	if err != nil {
		return pmdoc.BlockWriting{}, nil, err
	}
	writing.Ancestors = append(writing.Ancestors, ancestors...)

	const ordinaryTargets = `
		select d.node_id, d.type, a.ref_key, coalesce(a.issue_key, ''), false
		from document_blocks d join artifacts a on a.id = d.artifact_id
		where d.node_id = any($1)`
	statement, args := ordinaryTargets, []any{elsewhere}
	switch {
	case len(qualified) > 0 && actor.Credential == nil:
		statement, args = ordinaryTargets+` and not (d.node_id = any($2))`, []any{elsewhere, qualified}
	case len(qualified) > 0:
		viewer, err := access.Resolve(ctx, q, actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		statement = `
			with targets as materialized (
				select d.node_id, d.type, a.ref_key, a.issue_key, i.parent_key
				from document_blocks d join artifacts a on a.id = d.artifact_id
				left join issues i on i.key = a.issue_key
				where d.node_id = any($1) and (not (d.node_id = any($2)) or (` +
			access.DocumentClause("a", "$3") + ` and ` +
			VisibleKind("issue", "i.key", "$4") + ` and ` +
			VisibleKind("artifact", "a.ref_key", "$4") + ` and ` +
			VisibleKind("block", "d.node_id", "$4") + `
					and not exists (select from artifact_deletions where artifact_id = a.id and deleted_at is not null)
					and not ` + DocumentRetired("a.id") + `))
			), membership as materialized (
				select k.issue_key, k.issue_key = any($5) or ` + IssueAncestorsTerm("k.parent_key") + ` && $5::text[] as in_tree
				from (select distinct issue_key, parent_key from targets
				      where node_id = any($2) and issue_key is not null) k
			)
			select t.node_id, t.type, t.ref_key, coalesce(t.issue_key, ''), coalesce(m.in_tree, false)
			from targets t left join membership m on m.issue_key = t.issue_key and t.node_id = any($2)`
		args = []any{elsewhere, qualified, access.VisibilityArgument(viewer), VisibilityArg(actor), slices.Concat([]string{writing.Issue}, writing.Ancestors)}
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return pmdoc.BlockWriting{}, nil, fmt.Errorf("read the blocks %s points at: %w", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, typ, document, issue string
		var sharesTree bool
		if err := rows.Scan(&nodeID, &typ, &document, &issue, &sharesTree); err != nil {
			return pmdoc.BlockWriting{}, nil, fmt.Errorf("scan a block %s points at: %w", artifactID, err)
		}
		target := found[nodeID]
		target.Types = append(target.Types, typ)
		target.Document, target.Issue = document, issue
		target.InIssueTree = sharesTree
		found[nodeID] = target
	}
	if err := rows.Err(); err != nil {
		return pmdoc.BlockWriting{}, nil, err
	}
	return writing, found, nil
}

func blockFirstVersion(alias, artifact, block string) string {
	return `left join lateral (
		select t.version, ` + madeThereSQL("t.artifact_id", "t.version") + ` as known,
		       v.authors, v.created_at
		from document_block_texts t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = ` + artifact + ` and t.block_id = ` + block + ` and t.text is not null
		order by t.version limit 1
	) ` + alias + ` on true`
}

func madeThereSQL(artifact, version string) string {
	return `(` + version + ` = 1 or exists (
		select 1 from document_indexed_versions i where i.artifact_id = ` + artifact + ` and i.version = ` + version + ` - 1
	))`
}

func blockFirstColumns(alias string) string {
	return alias + `.version, ` + alias + `.known, ` + alias + `.authors, ` + alias + `.created_at`
}

type blockFirst struct {
	version   *int
	known     *bool
	authors   []byte
	createdAt *time.Time
}

func (f *blockFirst) targets() []any {
	return []any{&f.version, &f.known, &f.authors, &f.createdAt}
}

func (f blockFirst) maker() ([]model.Actor, *time.Time, error) {
	if f.known == nil || !*f.known {
		return []model.Actor{}, nil, nil
	}
	authors, err := storedActors(f.authors)
	if err != nil {
		return nil, nil, err
	}
	return authors, f.createdAt, nil
}

func RemovedBlockNode(ctx context.Context, q store.Queryer, document model.GraphNode, nodeID, blockID string, removedVersion int) (model.GraphNode, error) {
	var first blockFirst
	var removedBy []byte
	var removedAt *time.Time
	var held *int
	var stored StoredNode
	documentID := document.ID
	storedJoin, storedColumns := storedNode(BlockNodeKind, "$4")
	if err := q.QueryRow(ctx, `
		select `+blockFirstColumns("first")+`, removed.authors, removed.created_at,
		       `+indexedBelowSQL("b.artifact_id", "$3")+`,
		       `+storedColumns+`
		from (select $1::uuid as artifact_id, $2::text as block_id) b
		`+blockFirstVersion("first", "b.artifact_id", "b.block_id")+`
		left join artifact_versions removed on removed.artifact_id = b.artifact_id and removed.number = $3
		`+storedJoin+`
	`, documentID, blockID, removedVersion, nodeID).Scan(append(first.targets(), &removedBy, &removedAt, &held, &stored.State, &stored.Visibility)...); err != nil {
		return model.GraphNode{}, fmt.Errorf("read the facts of removed block %q of %s: %w", blockID, documentID, err)
	}
	madeBy, madeAt, err := first.maker()
	if err != nil {
		return model.GraphNode{}, fmt.Errorf("decode the maker of removed block %q of %s: %w", blockID, documentID, err)
	}
	changedBy, err := storedActors(removedBy)
	if err != nil {
		return model.GraphNode{}, fmt.Errorf("decode the last change of removed block %q of %s: %w", blockID, documentID, err)
	}
	node := model.GraphNode{
		Kind:          "block",
		ID:            nodeID,
		BlockID:       blockID,
		IssueKey:      document.IssueKey,
		Project:       document.Project,
		Ref:           BlockRef(document.Ref, blockID),
		Document:      document.Ref,
		MadeBy:        madeBy,
		MadeAt:        madeAt,
		ChangedBy:     changedBy,
		ChangedAt:     removedAt,
		Parent:        &model.NodeParent{Kind: "artifact", ID: documentID, Ref: document.Ref, NamedDocument: documentParentNamed(documentID)},
		ParentVersion: held,
	}
	setStored(&node, stored)
	return node, nil
}

type OwedBlock struct {
	// Seen is whether the reader may see the document, by its kind's predicate (VisibleKind) and,
	// where the reader's viewer does not see every row, its access rule (nodeKind.access).
	// Nothing else is read of a document the reader may not see, and every other field is then
	// empty.
	Seen bool
	// Version is the owed version: the document's newest document version (versions.IsDocument),
	// the one the block-index reconciliation indexes (owedVersionJoin).
	Version int
	Stated  bool
	Node    model.GraphNode
}

func OwedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, nodeID string) (block OwedBlock, owed bool, err error) {
	refKey, blockID, addressed := strings.Cut(nodeID, "#")
	args := []any{nodeID, refKey, VisibilityArg(who), blockID}
	readable, err := heldAccess(&args, who, graphstore.KindArtifact, "a.ref_key", true)
	if err != nil {
		return OwedBlock{}, false, err
	}
	if !addressed {
		return OwedBlock{}, false, nil
	}
	var document documentParent
	var seen, known, stated bool
	var version int
	var versionAt time.Time
	var authors []byte
	var first blockFirst
	var stored StoredNode
	targets := append(document.targets(), &seen, &version, &versionAt, &authors, &known)
	targets = append(append(targets, first.targets()...), &stated, &stored.State, &stored.Visibility)
	err = q.QueryRow(ctx, `
		select `+documentColumns("a")+`,
		       `+VisibleKind(graphstore.KindArtifact, "a.ref_key", "$3")+readable+`,
		       owed.number, owed.created_at, owed.authors, `+madeThereSQL("a.id", "owed.number")+`,
		       `+blockFirstColumns("first")+`,
		       coalesce(stated.held, false), `+StoredColumnsOf("stated")+`
		from artifacts a
		`+owedVersionJoin("owed", "a")+`
		`+blockFirstVersion("first", "a.id", "$4")+`
		left join lateral (
			select true as held, `+StoredRowOf("n")+`
			from graph_nodes n
			where n.kind = '`+BlockNodeKind+`' and n.id = $1 and `+writeStatedBlock("n")+` and `+VisibleKind(BlockNodeKind, "$1", "$3")+`
		) stated on true
		where a.ref_key = $2 and `+blockIndexOwedSQL("a", "owed.number"),
		args...).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwedBlock{}, false, nil
	}
	if err != nil {
		return OwedBlock{}, false, fmt.Errorf("read whether the block index of %s is owed: %w", refKey, err)
	}
	if !seen {
		return OwedBlock{}, true, nil
	}
	parent := document.parent()
	block = OwedBlock{Seen: true, Version: version, Stated: stated, Node: model.GraphNode{
		Kind: BlockNodeKind, ID: nodeID, BlockID: blockID, IssueKey: document.issueKey, Project: document.project,
		Ref: BlockRef(parent.Ref, blockID), Document: parent.Ref, Parent: parent,
	}}
	if !stated {
		return block, true, nil
	}
	if first.version == nil {
		first = blockFirst{version: &version, known: &known, authors: authors, createdAt: &versionAt}
	}
	node := &block.Node
	if node.MadeBy, node.MadeAt, err = first.maker(); err != nil {
		return OwedBlock{}, true, fmt.Errorf("decode the maker of block %s: %w", nodeID, err)
	}
	if node.ChangedBy, err = storedActors(authors); err != nil {
		return OwedBlock{}, true, fmt.Errorf("decode the authors of version %d of %s: %w", version, refKey, err)
	}
	node.ChangedVersion, node.ChangedAt, node.ParentVersion = version, &versionAt, &version
	setStored(node, stored)
	return block, true, nil
}

func OwedDocuments(ctx context.Context, q store.Queryer, documents []string) ([]string, error) {
	rows, err := q.Query(ctx, `select a.ref_key from artifacts a `+owedVersionJoin("owed", "a")+`
		where a.ref_key = any($1) and `+blockIndexOwedSQL("a", "owed.number"), documents)
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	owing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	return owing, nil
}

func owedVersionJoin(alias, document string) string {
	return `cross join lateral (
		select v.number, v.created_at, v.authors
		from artifact_versions v
		where v.artifact_id = ` + document + `.id and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	) ` + alias
}

func blockIndexOwedSQL(document, version string) string {
	return `not exists (select 1 from document_block_versions b where b.artifact_id = ` + document + `.id and b.version is not null)
		and not exists (select 1 from document_indexed_versions i where i.artifact_id = ` + document + `.id and i.version = ` + version + `)`
}

func writeStatedBlock(alias string) string {
	return alias + `.supertag in ('` + DecisionSupertag + `', '` + ReadingSupertag + `') and ` +
		alias + `.state <> '` + graphstore.StateGone + `'`
}

func indexedBelowSQL(artifact, version string) string {
	return `(select max(indexed.version) from document_indexed_versions indexed
		where indexed.artifact_id = ` + artifact + ` and indexed.version < ` + version + `)`
}

func uniqueBlocks(blocks []model.ArtifactBlock) (nodes []model.ArtifactBlock, long, longest int) {
	nodes = make([]model.ArtifactBlock, 0, len(blocks))
	seen := make(map[string]struct{}, len(blocks))
	for _, block := range blocks {
		if block.ID == "" || !text.Storable(block.ID) {
			continue
		}
		if len(block.ID) > text.MaxBlockIDBytes {
			long, longest = long+1, max(longest, len(block.ID))
			continue
		}
		if _, dup := seen[block.ID]; dup {
			continue
		}
		seen[block.ID] = struct{}{}
		nodes = append(nodes, block)
	}
	return nodes, long, longest
}

func innermostBlocks(blocks []model.ArtifactBlock, starts []int) []int {
	holders := make([]int, len(starts))
	stack := make([]int, 0, 8)
	next := 0
	for i, start := range starts {
		for next < len(blocks) && blocks[next].From <= start {
			for len(stack) > 0 && blocks[stack[len(stack)-1]].To <= blocks[next].From {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, next)
			next++
		}
		for len(stack) > 0 && blocks[stack[len(stack)-1]].To <= start {
			stack = stack[:len(stack)-1]
		}
		holders[i] = -1
		if len(stack) > 0 {
			holders[i] = stack[len(stack)-1]
		}
	}
	return holders
}
