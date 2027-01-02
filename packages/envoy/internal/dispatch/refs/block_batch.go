package refs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// IssueTreeBlockTypes are the types whose blocks the issue tree lists one by one. A reader of such
// a list takes it for complete, so a pass writes those blocks in its last batch alone.
var IssueTreeBlockTypes = []string{
	"requirement", "check", "plan_task", "decision", "ask", "criteria", "criterion", "reading",
	"result", "callout", "constraint", "risk", "finding", "lens",
}

// BlockBatch bounds one early batch of a block-index pass. A block, a deletion and a link count one
// each.
type BlockBatch struct {
	Size   int // the full size, from which the tenth that lets a pass end is counted
	Most   int // the most that this batch may write, at most Size
	Newest int // the document's newest version, read under the owner's lock
}

// blockChoice is what one early batch writes: the rows of the blocks in rows, the links in pairs,
// and the deletion of the blocks in deleted and of the links in dropped. nodes are those of the
// whole version, since a block's parent and position depend on the others.
type blockChoice struct {
	nodes   versionNodes
	rows    map[string]struct{}
	pairs   []blockPair
	deleted map[string]struct{}
	dropped map[blockPair]struct{}
}

func (v VersionBlocks) nodes() versionNodes {
	return versionNodes{blocks: v.Blocks, refKey: v.Record.RefKey, repeated: repeatedBlockIDs(v.Blocks)}
}

func (c *blockChoice) writes(blockID string) bool {
	if c == nil {
		return true
	}
	_, chosen := c.rows[blockID]
	return chosen
}

func (c *blockChoice) deletes(blockID string) bool {
	if c == nil {
		return true
	}
	_, chosen := c.deleted[blockID]
	return chosen
}

func (c *blockChoice) drops(link blockPair) bool {
	if c == nil {
		return true
	}
	_, chosen := c.dropped[link]
	return chosen
}

// PlanBlockBatch plans the next early batch of a pass over version, and answers false where none is
// due. For the newest version the caller then plans the rest with PlanBlocks. A pass over an older
// one was overtaken: it only adds blocks that the index lacks, since a later version can hold what
// it dropped, and false then says to prepare the newest version.
//
// An early batch records neither the version the blocks stand at nor the version as indexed, so to
// every reader the index stays owed until the last batch commits.
func PlanBlockBatch(ctx context.Context, q store.Queryer, form versions.Form, index BlockIndex, rule int, now time.Time, version VersionBlocks, batch BlockBatch) (BlockIndexing, bool, error) {
	older := version.Number < batch.Newest
	// Each new version clears the version the blocks stand at, and the fence then admits any.
	indexedLater := index.stand.latestIndexed != nil && *index.stand.latestIndexed > version.Number
	if !index.stand.admits(version.Number, rule) || older && indexedLater {
		return BlockIndexing{}, false, nil
	}
	whole, err := wholeTextLinks(ctx, q, version.ArtifactID)
	if err != nil {
		return BlockIndexing{}, false, err
	}
	var recorded map[string]int
	if older {
		var missing []string
		nodes := version.nodes()
		for position, node := range nodes.blocks {
			if _, held := index.blocks[node.ID]; !held && nodes.node(position) {
				missing = append(missing, node.ID)
			}
		}
		if recorded, err = newestRecordedTexts(ctx, q, version.ArtifactID, missing); err != nil {
			return BlockIndexing{}, false, err
		}
		typed, err := liveTypedBlocks(ctx, q, version.Record.RefKey, missing)
		if err != nil {
			return BlockIndexing{}, false, err
		}
		for _, id := range typed {
			recorded[id] = batch.Newest
		}
	}
	choice, due := chooseBatch(index, version, whole, recorded, batch)
	if !due {
		return BlockIndexing{}, false, nil
	}

	indexing := BlockIndexing{
		artifactID: version.ArtifactID, refKey: version.Record.RefKey, version: version.Number, versionAt: version.At,
		form: form, rule: rule, publicationSeq: version.PublicationSeq,
		won: true, part: true, batch: &choice,
	}
	texts := indexing.planBlockTexts(index, version.Markdown, version.Origins, choice.nodes, now)
	if err := indexing.planTextSince(ctx, q, index, version.Ages); err != nil {
		return BlockIndexing{}, false, err
	}
	indexing.candidates = aloneCandidates(version.Blocks, indexing.candidates)
	// What the typed-node pass read and what the caller states beside the pass are of blocks that
	// wait, or of the whole version.
	alone := version
	alone.Typed, alone.Beside = TypedFacts{}, graphstore.Uncaused{}
	if _, err := indexing.planBlockNodes(ctx, q, false, choice.nodes, texts, alone, now); err != nil {
		return BlockIndexing{}, false, err
	}
	writer := version.Record.Writer
	parents, placed, err := indexing.planBlockParents(ctx, q, index, choice.nodes, version.Typed.askParents, choice.rows, writer)
	if err != nil {
		return BlockIndexing{}, false, err
	}
	indexing.stated.Tuples = append(indexing.stated.Tuples, parents...)
	indexing.pairs = choice.pairs
	links, err := indexing.planLinks(ctx, q, index, texts.changed, writer)
	if err != nil {
		return BlockIndexing{}, false, err
	}
	indexing.numberHeld(texts.held)
	indexing.held = BlockIndex{blocks: texts.held, respellable: texts.respellable, links: links, stand: index.stand, placed: placed}
	return indexing, true, nil
}

// chooseBatch chooses what the next early batch of version writes, and answers false where none is
// due. It reads nothing. whole is the links that the text holds and no block of it yet (wholeTextLinks), and recorded
// the newest version that states each missing block, by its text or by its node, for a version older than the newest.
//
// The last batch alone writes:
//   - each block that the issue tree lists, by its stored or its new type, with its links;
//   - a block that only moved. One statement moves all of them, and an edit at the top of a
//     document would owe every block again;
//   - a link to a target that the text does not hold yet, or holds with no position;
//   - one old link to each target that only a waiting link will hold, since the text holds the target all
//     the time.
func chooseBatch(index BlockIndex, version VersionBlocks, whole map[Target]indexedLink, recorded map[string]int, batch BlockBatch) (blockChoice, bool) {
	older := version.Number < batch.Newest
	nodes := version.nodes()
	choice := blockChoice{
		nodes: nodes,
		rows:  map[string]struct{}{}, deleted: map[string]struct{}{}, dropped: map[blockPair]struct{}{},
	}
	types := make(map[string]string, len(nodes.blocks))
	for position, node := range nodes.blocks {
		if nodes.node(position) {
			types[node.ID] = node.Type
		}
	}
	listed := func(blockID string) bool {
		return slices.Contains(IssueTreeBlockTypes, types[blockID]) ||
			slices.Contains(IssueTreeBlockTypes, index.blocks[blockID].typ)
	}
	pairs := version.Typed.pairs(blockPairs(nodes, version.Located, version.Typed.withTies(version.Pointers)))
	links := chooseLinks(index, pairs, whole, listed)

	// all counts every write that the pass still owes, and early those that an early batch may make.
	all, early := links.owed, 0
	room := max(batch.Most, 1)
	parents := storedParents(nodes)
	for position, node := range nodes.blocks {
		if !nodes.node(position) {
			continue
		}
		row := index.blocks[node.ID].differs(node, version.Markdown, nodes.fits(position), parents[position])
		if row {
			all++
		}
		_, held := index.blocks[node.ID]
		if listed(node.ID) || older && (held || recorded[node.ID] > version.Number) {
			continue
		}
		written := links.early[node.ID]
		early += len(written)
		if row {
			early++
			if room == 0 {
				continue
			}
			choice.rows[node.ID] = struct{}{}
			room--
		}
		taken := min(room, len(written))
		choice.pairs = append(choice.pairs, written[:taken]...)
		room -= taken
	}
	if older {
		return choice, len(choice.rows) > 0
	}

	added := early == len(choice.rows)+len(choice.pairs)
	dropped, owed := droppedByBlock(index, types, links, listed)
	all += owed
	for _, block := range dropped {
		if listed(block.id) {
			continue
		}
		early += len(block.links)
		if block.gone {
			early++
		}
		if !added || room == 0 {
			continue
		}
		taken := min(room, len(block.links))
		for _, link := range block.links[:taken] {
			choice.dropped[link] = struct{}{}
		}
		room -= taken
		// The row goes last, since a block's links are read through it.
		if block.gone && taken == len(block.links) && room > 0 {
			choice.deleted[block.id] = struct{}{}
			room--
		}
	}
	return choice, all > batch.Most && early > batch.Size/10
}

// differs says that a pass writes the row of node: the index lacks it, its text or its parent is
// another one, or it names no node although its address fits.
func (s storedBlock) differs(node pmdoc.BlockOffset, markdown string, fits bool, parent string) bool {
	if s.sum == "" || fits && (s.node == "" || s.parent != parent) {
		return true
	}
	return !HoldsBlockText(s.sum, markdown, node)
}

// storedParents is the parent that the index of this version holds for each of nodes.blocks, "" for none.
func storedParents(nodes versionNodes) []string {
	stored := make([]string, len(nodes.blocks))
	placed, parents := placeBlocks(nodes)
	for position, block := range placed {
		if parents[position] >= 0 {
			stored[block] = nodes.id(parents[position])
		}
	}
	return stored
}

// linkChoice is what a version's links leave to write: owed counts them all, and early has, by
// block, those that an early batch may write. held are the version's links. last are the targets of
// new links that wait for the last batch and that no other link of the version holds before it.
type linkChoice struct {
	owed  int
	early map[string][]blockPair
	held  map[blockPair]struct{}
	last  map[Target]struct{}
}

func chooseLinks(index BlockIndex, pairs []blockPair, whole map[Target]indexedLink, listed func(string) bool) linkChoice {
	stored := make(map[blockPair]struct{}, len(index.links))
	placed := make(map[Target]struct{}, len(whole)+len(index.links))
	for _, link := range index.links {
		stored[link.blockPair] = struct{}{}
		if link.sourceSeq != nil {
			placed[link.target] = struct{}{}
		}
	}
	for target, link := range whole {
		if link.sourceSeq != nil {
			placed[target] = struct{}{}
		}
	}
	links := linkChoice{early: map[string][]blockPair{}, held: make(map[blockPair]struct{}, len(pairs)), last: map[Target]struct{}{}}
	standing := map[Target]struct{}{}
	for _, pair := range pairs {
		links.held[pair] = struct{}{}
		if _, survives := stored[pair]; survives {
			standing[pair.target] = struct{}{}
			continue
		}
		links.owed++
		if _, known := placed[pair.target]; !known || listed(pair.blockID) {
			links.last[pair.target] = struct{}{}
			continue
		}
		links.early[pair.blockID] = append(links.early[pair.blockID], pair)
		standing[pair.target] = struct{}{}
	}
	maps.DeleteFunc(links.last, func(target Target, _ struct{}) bool {
		_, stands := standing[target]
		return stands
	})
	return links
}

// droppedBlock is what a version drops of one block: links, and the block itself where it is gone.
type droppedBlock struct {
	id    string
	gone  bool
	links []blockPair
}

// droppedByBlock is what the version drops, by block in the order of their ids, and the number of
// all its rows. It leaves out the links that must stay until the last batch, each with its block.
func droppedByBlock(index BlockIndex, types map[string]string, links linkChoice, listed func(string) bool) ([]droppedBlock, int) {
	owed := 0
	byBlock := map[string]*droppedBlock{}
	of := func(id string) *droppedBlock {
		if byBlock[id] == nil {
			byBlock[id] = &droppedBlock{id: id}
		}
		return byBlock[id]
	}
	for id := range index.blocks {
		if _, held := types[id]; !held {
			of(id).gone = true
			owed++
		}
	}
	stays := map[Target]blockPair{}
	for _, link := range index.links {
		key := link.blockPair
		if _, held := links.held[key]; held {
			continue
		}
		owed++
		of(link.blockID).links = append(of(link.blockID).links, key)
		if _, last := links.last[link.target]; !last {
			continue
		}
		// A link on a listed block stays in any case. Of the others it is the first by its key, so
		// that each batch keeps the same one.
		kept, found := stays[link.target]
		if !found || listed(key.blockID) && !listed(kept.blockID) ||
			listed(key.blockID) == listed(kept.blockID) && compareLinks(key, kept) < 0 {
			stays[link.target] = key
		}
	}
	for _, key := range stays {
		block := of(key.blockID)
		block.gone = false
		block.links = slices.DeleteFunc(block.links, func(link blockPair) bool { return link == key })
	}
	dropped := make([]droppedBlock, 0, len(byBlock))
	for _, id := range slices.Sorted(maps.Keys(byBlock)) {
		slices.SortFunc(byBlock[id].links, compareLinks)
		dropped = append(dropped, *byBlock[id])
	}
	return dropped, owed
}

func compareLinks(a, b blockPair) int {
	return cmp.Or(cmp.Compare(a.blockID, b.blockID), cmp.Compare(a.kind.String(), b.kind.String()),
		cmp.Compare(a.target.Kind, b.target.Kind), cmp.Compare(a.target.ID, b.target.ID))
}

// newestRecordedTexts is the newest version at which a text of each of blocks is recorded, or its
// deletion. A block with no such record is left out.
func newestRecordedTexts(ctx context.Context, q store.Queryer, artifactID string, blocks []string) (map[string]int, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select b.id, newest.version
		from unnest($2::text[]) as b (id)
		cross join lateral (
			select t.version from document_block_history t
			where t.artifact_id = $1::uuid and t.block_id = b.id
			order by t.version desc
			limit 1
		) newest
	`, artifactID, blocks)
	if err != nil {
		return nil, fmt.Errorf("read the newest recorded text of blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	recorded := make(map[string]int, len(blocks))
	for rows.Next() {
		var id string
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			return nil, fmt.Errorf("scan the newest recorded text of a block of %s: %w", artifactID, err)
		}
		recorded[id] = version
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the newest recorded text of blocks of %s: %w", artifactID, err)
	}
	return recorded, nil
}

// liveTypedBlocks is which of blocks the store holds as a decision or a reading that is not gone. A
// write that leaves the index to a pass states these by their node alone, with no row and no text.
// The lowest and the highest address bound the read, since no bound made of the document's own address
// is right in every collation.
func liveTypedBlocks(ctx context.Context, q store.Queryer, refKey string, blocks []string) ([]string, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		with span as (
			select min($2::text || '#' || b.id) as low, max($2::text || '#' || b.id) as high from unnest($1::text[]) as b (id)
		)
		select node.id from span
		cross join unnest($3::text[]) as typed (supertag)
		cross join lateral (
			select g.id from graph_nodes g
			where g.supertag = typed.supertag and g.kind = $4 and g.id between span.low and span.high and g.state <> $5
			offset 0
		) node
	`, blocks, refKey, []string{DecisionSupertag, ReadingSupertag}, BlockNodeKind, graphstore.StateGone)
	if err != nil {
		return nil, fmt.Errorf("read the decisions and readings among the blocks of %s: %w", refKey, err)
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the decisions and readings among the blocks of %s: %w", refKey, err)
	}
	var typed []string
	for _, address := range addresses {
		if id, own := strings.CutPrefix(address, refKey+"#"); own {
			typed = append(typed, id)
		}
	}
	return typed, nil
}

// Unpositioned says that a link the indexing adds has no position yet: it takes that of the event
// that the caller appends.
func (b BlockIndexing) Unpositioned() bool {
	return len(b.unpositioned()) > 0
}

func (b BlockIndexing) unpositioned() []blockPair {
	var waiting []blockPair
	for _, link := range b.added {
		if link.sourceSeq == nil && !link.isDecision() {
			waiting = append(waiting, link.blockPair)
		}
	}
	return waiting
}

// QueueStampPlanned gives the links that the indexing adds with no position that of the latest event of the
// transaction. An early batch uses it instead of QueueStamp, which reads every link of the document.
func (b BlockIndexing) QueueStampPlanned(batch *store.WriteBatch) {
	store.QueueAsOwner(batch, store.OwnerWritesTextReferences, func(batch *store.WriteBatch) {
		queueNamedTextLinksStamp(batch, "artifact", b.artifactID, b.unpositioned())
	})
}
