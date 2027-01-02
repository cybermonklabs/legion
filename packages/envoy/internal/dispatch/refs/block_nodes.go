package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func blockNodeAddress(refKey, blockID string) string { return refKey + "#" + blockID }

func BlockAddress(refKey, blockID string) string {
	return blockNodeAddress(refKey, storedBlockID(blockID))
}

func storedBlockID(blockID string) string { return strings.ReplaceAll(blockID, "\x00", "\uFFFD") }

const MaxBlockNodeBytes = graphstore.MaxAddressBytes

func blockIDFits(refKey, blockID string) bool {
	return len(refKey)+len("#")+len(blockID) <= MaxBlockNodeBytes
}

func blockNode(address string, record IndexedVersion, at time.Time, state string, nodeType graphstore.NodeType, changed bool) graphstore.Node {
	return graphstore.Node{
		Type: nodeType, ID: address,
		Visibility: graphstore.VisibilityProject, State: state,
		Project: record.Project, Parties: record.Parties,
		MadeAt: at, MadeBy: record.Writer, SourceEvent: graphstore.NoEvent,
		Restates: true, Changed: changed,
	}
}

func membership(address, refKey string, joined time.Time, writer model.Actor) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{Tuple: graphstore.Tuple{
		FromKind: BlockNodeKind, FromID: address, Kind: graphstore.LinkInDocument,
		ToKind: "artifact", ToID: refKey,
		At: joined, Who: writer, Asserted: true,
	}}
}

func unwritten(nodes, written []graphstore.Node) []graphstore.Node {
	if len(nodes) == 0 {
		return nil
	}
	held := make(map[[2]string]struct{}, len(written)+len(nodes))
	for _, node := range written {
		held[[2]string{node.Type.Kind(), node.ID}] = struct{}{}
	}
	kept := make([]graphstore.Node, 0, len(nodes))
	for _, node := range nodes {
		key := [2]string{node.Type.Kind(), node.ID}
		if _, already := held[key]; already {
			continue
		}
		held[key] = struct{}{}
		kept = append(kept, node)
	}
	return kept
}

func BlockInDocument(record IndexedVersion, blockID string, at time.Time, event int64) (node graphstore.Node, member graphstore.Tuple, fits bool) {
	if !blockIDFits(record.RefKey, blockID) {
		return graphstore.Node{}, graphstore.Tuple{}, false
	}
	address := blockNodeAddress(record.RefKey, blockID)
	node = blockNode(address, record, at, graphstore.StateLive, graphstore.TypeBlock, false)
	node.SourceEvent = event
	member = membership(address, record.RefKey, at, record.Writer).Tuple
	member.SourceEvent = event
	return node, member, true
}

func ReadIndexedVersion(ctx context.Context, q store.Queryer, artifactID string, version int) (IndexedVersion, error) {
	var record IndexedVersion
	var project, session, issue *string
	var authors []byte
	if err := q.QueryRow(ctx, `
		select a.ref_key, a.project_key, a.session_id, a.issue_key, v.authors
		from artifacts a
		left join artifact_versions v on v.artifact_id = a.id and v.number = $2
		where a.id = $1::uuid
	`, artifactID, version).Scan(&record.RefKey, &project, &session, &issue, &authors); err != nil {
		return IndexedVersion{}, fmt.Errorf("read version %d of %s for its block index: %w", version, artifactID, err)
	}
	var projectKey, conversation string
	if project != nil {
		projectKey = *project
	}
	if session != nil {
		conversation = *session
	}
	record.Project, record.Parties = graphstore.SessionScope(projectKey, conversation)
	if issue != nil {
		record.Issue = *issue
	}
	writers, err := storedActors(authors)
	if err != nil {
		return IndexedVersion{}, fmt.Errorf("decode the authors of version %d of %s: %w", version, artifactID, err)
	}
	if len(writers) > 0 {
		record.Writer = writers[0]
	}
	return record, nil
}

type nodelessBlock struct {
	id, typ string
	joined  time.Time
	fits    bool
}

func (b *BlockIndexing) planBlockNodes(
	ctx context.Context,
	q store.Queryer,
	stale bool,
	nodes versionNodes,
	texts blockTexts,
	version VersionBlocks,
	now time.Time,
) ([]graphstore.Tuple, error) {
	refKey, versionAt := b.refKey, b.versionAt
	record, typed, writer := version.Record, version.Typed, version.Record.Writer
	blockNodes := make([]graphstore.Node, 0, len(b.ids)+len(b.deleted)+len(texts.nodeless))
	for position, id := range b.ids {
		if !texts.written[position].fits {
			continue
		}
		blockNodes = append(blockNodes, blockNode(blockNodeAddress(refKey, id), record, versionAt, graphstore.StateLive, typed.nodeType(id, b.types[position]), true))
	}
	gone := b.deleted
	if stale {
		stated, err := heldDocumentBlocks(ctx, q, refKey)
		if err != nil {
			return nil, err
		}
		gone = slices.Concat(b.deleted, goneSinceStated(stated, nodes, b.deleted))
	}
	addresses := make([]string, len(gone))
	for position, id := range gone {
		addresses[position] = blockNodeAddress(refKey, id)
	}
	types, err := graphstore.StoredTypes(ctx, q, BlockNodeKind, addresses)
	if err != nil {
		return nil, err
	}
	goneNodes := make([]string, 0, len(gone))
	for position, id := range gone {
		if !blockIDFits(refKey, id) {
			continue
		}
		address := addresses[position]
		nodeType, stored := types[address]
		if !stored {
			nodeType = graphstore.TypeBlock
		}
		goneNodes = append(goneNodes, address)
		blockNodes = append(blockNodes, blockNode(address, record, versionAt, graphstore.StateGone, nodeType, position < len(b.deleted)))
	}
	copies, err := heldCopiedFrom(ctx, q, refKey, gone)
	if err != nil {
		return nil, err
	}
	var memberships []graphstore.UncausedTuple
	for _, block := range texts.nodeless {
		if !block.fits {
			continue
		}
		address := blockNodeAddress(refKey, block.id)
		if _, stated := texts.changed[block.id]; !stated {
			blockNodes = append(blockNodes, blockNode(address, record, versionAt, graphstore.StateLive, typed.nodeType(block.id, block.typ), false))
		}
		memberships = append(memberships, membership(address, refKey, block.joined, writer))
	}
	typedNodes, typedTuples := typed.indexedFacts(versionAt, blockNodes)
	indexed := slices.Concat(blockNodes, typedNodes)
	b.stated = graphstore.PlanUncaused(append(indexed, unwritten(version.Beside.Nodes, indexed)...), nil)
	b.stated.Tuples = append(b.stated.Tuples, memberships...)
	retracted, err := retractGonePointers(ctx, q, goneNodes, versionAt, writer)
	if err != nil {
		return nil, fmt.Errorf("retract the pointers at the blocks version %d of %s no longer holds: %w", b.version, b.artifactID, err)
	}
	b.stated.Tuples = append(b.stated.Tuples, retracted...)
	for position, id := range b.ids {
		if written := texts.written[position]; !written.inserted || !written.fits {
			continue
		}
		b.stated.Tuples = append(b.stated.Tuples, membership(blockNodeAddress(refKey, id), refKey, now, writer))
	}
	for _, id := range gone {
		for _, ask := range copies[id] {
			b.stated.Tuples = append(b.stated.Tuples, retractedLink(BlockNodeKind, blockNodeAddress(refKey, id), graphstore.LinkCopiedFrom,
				Target{Kind: graphstore.KindAsk, ID: ask}, versionAt, writer))
		}
	}
	return typedTuples, nil
}

type blockFarEnd struct{ kind, id string }

func (b *BlockIndexing) planBlockParents(
	ctx context.Context,
	q store.Queryer,
	index BlockIndex,
	nodes versionNodes,
	askParents map[string]string,
	only map[string]struct{},
	writer model.Actor,
) ([]graphstore.UncausedTuple, map[string]blockFarEnd, error) {
	placement := maps.Clone(index.placed)
	if len(nodes.blocks) == 0 {
		return nil, placement, nil
	}
	placed, parents := placeBlocks(nodes)
	// The blocks of a partial index have no number in it, and their rows keep theirs until the pass that reads them.
	numbers := make([]*int32, len(placed))
	if !index.partial {
		stored := make([]storedNumber, len(placed))
		for position, block := range placed {
			held := index.blocks[nodes.id(block)]
			stored[position] = storedNumber{number: held.number, joined: held.joined}
		}
		given := numberBlocks(stored, only == nil)
		for position := range given {
			numbers[position] = &given[position]
		}
	}
	if only != nil {
		kept := 0
		for position, block := range placed {
			if _, own := only[nodes.id(block)]; own {
				placed[kept], parents[kept], numbers[kept] = block, parents[position], numbers[position]
				kept++
			}
		}
		placed, parents, numbers = placed[:kept], parents[:kept], numbers[:kept]
	}
	if len(placed) == 0 {
		return nil, placement, nil
	}
	if placement == nil {
		placement = make(map[string]blockFarEnd, len(placed))
	}
	refKey := b.refKey
	b.placedIDs = make([]string, len(placed))
	b.placedParents = make([]*string, len(placed))
	b.placedPositions = numbers
	wanted := make([]blockFarEnd, len(placed))
	var asks []*string
	if len(askParents) > 0 {
		asks = make([]*string, len(placed))
	}
	for position, block := range placed {
		b.placedIDs[position] = nodes.id(block)
		wanted[position] = blockFarEnd{kind: "artifact", id: refKey}
		if parent := parents[position]; parent >= 0 {
			b.placedParents[position] = &nodes.blocks[parent].ID
			wanted[position] = blockFarEnd{kind: BlockNodeKind, id: blockNodeAddress(refKey, nodes.id(parent))}
		}
		if ask, held := askParents[nodes.id(block)]; held {
			asks[position] = &ask
			wanted[position] = blockFarEnd{kind: graphstore.KindAsk, id: ask}
		}
	}
	differences := make([]*blockParentDifference, len(placed))
	var readIDs []string
	var readParents, readAsks []*string
	var readAt []int
	projected, prefix := index.stand.projectsTheStore(), refKey+"#"
	for position, id := range b.placedIDs {
		far, known := index.placed[id]
		if !known {
			underAsk := asks != nil && asks[position] != nil
			if projected && !underAsk && index.blocks[id].projectsParent(prefix, id, b.placedParents[position]) {
				continue
			}
			readIDs, readParents, readAt = append(readIDs, id), append(readParents, b.placedParents[position]), append(readAt, position)
			if asks != nil {
				readAsks = append(readAsks, asks[position])
			}
			continue
		}
		if far != wanted[position] {
			differences[position] = &blockParentDifference{block: position, retract: []blockFarEnd{far}}
		}
	}
	if len(readIDs) > 0 {
		read, err := heldBlockParentDifferences(ctx, q, refKey, readIDs, readParents, readAsks)
		if err != nil {
			return nil, nil, fmt.Errorf("read the parents the blocks of %s hold: %w", b.artifactID, err)
		}
		for _, difference := range read {
			difference.block = readAt[difference.block]
			differences[difference.block] = &difference
		}
	}
	var tuples []graphstore.UncausedTuple
	for position, difference := range differences {
		placement[b.placedIDs[position]] = wanted[position]
		if difference == nil {
			continue
		}
		address := blockNodeAddress(refKey, b.placedIDs[position])
		for _, far := range difference.retract {
			tuples = append(tuples, parentTuple(address, far.kind, far.id, b.versionAt, writer, false))
		}
		if difference.holds {
			continue
		}
		tuples = append(tuples, parentTuple(address, wanted[position].kind, wanted[position].id, b.versionAt, writer, true))
	}
	return tuples, placement, nil
}

func (b *BlockIndexing) takeUpsertPlacements() ([]*string, []*int32) {
	if len(b.ids) == 0 || len(b.placedIDs) == 0 {
		return nil, nil
	}
	parents := make([]*string, len(b.ids))
	positions := make([]*int32, len(b.ids))
	var remainingIDs []string
	var remainingParents []*string
	var remainingPositions []*int32
	placed := 0
	for i, id := range b.ids {
		if placed == len(b.placedIDs) {
			break
		}
		if b.placedIDs[placed] != id && b.held.blocks[id].node == "" {
			continue
		}
		for b.placedIDs[placed] != id {
			remainingIDs = append(remainingIDs, b.placedIDs[placed])
			remainingParents = append(remainingParents, b.placedParents[placed])
			remainingPositions = append(remainingPositions, b.placedPositions[placed])
			placed++
		}
		parents[i], positions[i] = b.placedParents[placed], b.placedPositions[placed]
		placed++
	}
	b.placedIDs = b.placedIDs[placed:]
	b.placedParents = b.placedParents[placed:]
	b.placedPositions = b.placedPositions[placed:]
	if len(remainingIDs) > 0 {
		b.placedIDs = append(remainingIDs, b.placedIDs...)
		b.placedParents = append(remainingParents, b.placedParents...)
		b.placedPositions = append(remainingPositions, b.placedPositions...)
	}
	return parents, positions
}

// numberHeld gives the rows of held the numbers that the plan writes.
func (b *BlockIndexing) numberHeld(held map[string]storedBlock) {
	for position, id := range b.placedIDs {
		if row, stored := held[id]; stored && b.placedPositions[position] != nil {
			row.number = b.placedPositions[position]
			held[id] = row
		}
	}
}

func (s storedBlock) projectsParent(prefix, id string, parent *string) bool {
	named, own := strings.CutPrefix(s.node, prefix)
	if !own || named != id || s.typ == readingType {
		return false
	}
	if parent == nil {
		return s.parent == ""
	}
	return s.parent == *parent
}

func (b BlockIndexing) queueBlockParents(batch *store.WriteBatch) {
	if len(b.placedIDs) == 0 {
		return
	}
	batch.QueueList(len(b.placedIDs), fmt.Sprintf("project the parents of the blocks of %s", b.artifactID), `
		update document_blocks d
		set node_kind = $3, node_address = $4 || '#' || p.block_id, parent_block_id = p.parent, position = coalesce(p.position, d.position)
		from unnest($2::text[], $5::text[], $6::integer[]) as p (block_id, parent, position)
		where d.artifact_id = $1::uuid and d.block_id = p.block_id
		  and (d.parent_block_id is distinct from p.parent
		       or d.position is distinct from coalesce(p.position, d.position)
		       or d.node_kind is distinct from $3
		       or d.node_address is distinct from $4 || '#' || p.block_id)`+store.EndListPlan(len(b.placedIDs))+`
	`, b.artifactID, b.placedIDs, BlockNodeKind, b.refKey, b.placedParents, b.placedPositions)
}

// planBlockRefs plans the links of the version's blocks against those that index holds. It answers what the graph is
// told, which is who decided each decision, and the links that the document holds once the indexing is written.
func (b *BlockIndexing) planBlockRefs(ctx context.Context, q store.Queryer, index BlockIndex, writer model.Actor) ([]graphstore.UncausedTuple, []indexedLink, error) {
	written := make(map[blockPair]struct{}, len(b.pairs))
	for _, pair := range b.pairs {
		written[pair] = struct{}{}
	}
	stands := make(map[blockPair]struct{}, len(index.links))
	held := make([]indexedLink, 0, len(index.links)+len(b.pairs))
	var decided []graphstore.UncausedTuple
	for _, link := range index.links {
		stands[link.blockPair] = struct{}{}
		if _, still := written[link.blockPair]; still || !b.scope.reaches(link.blockPair) || !b.batch.drops(link.blockPair) {
			held = append(held, link)
			continue
		}
		b.moved = append(b.moved, link.target)
		b.dropped = append(b.dropped, link.blockPair)
		if link.isDecision() {
			decided = append(decided, retractedLink(BlockNodeKind, blockNodeAddress(b.refKey, link.blockID), link.kind, link.target, b.versionAt, writer))
		}
	}
	for _, pair := range b.pairs {
		if _, already := stands[pair]; !already {
			b.added = append(b.added, indexedLink{blockPair: pair, createdAt: b.versionAt})
		}
	}
	if (b.firstIndexing || b.publicationSeq != nil) && len(b.added) > 0 {
		if err := b.takeWholeTextEvents(ctx, q); err != nil {
			return nil, nil, err
		}
	}
	for _, link := range b.added {
		b.moved = append(b.moved, link.target)
		if link.isDecision() {
			decided = append(decided, b.decidedLink(link, writer))
		}
	}
	return decided, append(held, b.added...), nil
}

// takeWholeTextEvents gives a new link the position that the whole text has for its target, and on a first indexing
// its time. A block whose text is newer than that cites the target at an event after it: at the older event, a reader of
// later mentions who was given the reference would never be given this link.
func (b *BlockIndexing) takeWholeTextEvents(ctx context.Context, q store.Queryer) error {
	whole, err := wholeTextLinks(ctx, q, b.artifactID)
	if err != nil || len(whole) == 0 {
		return err
	}
	since, err := b.citingTextSince(ctx, q, whole)
	if err != nil {
		return err
	}
	for position := range b.added {
		link := &b.added[position]
		ref, found := whole[link.target]
		if !found || since[link.blockID].After(ref.createdAt) {
			continue
		}
		if b.firstIndexing {
			link.createdAt = ref.createdAt
		}
		link.sourceSeq, link.sourceEvent = ref.sourceSeq, ref.sourceEvent
	}
	return nil
}

// citingTextSince is since when the text stands of each block whose new link can take the position of the whole text.
// The plan has no date of a block whose row it does not write, such as one that an earlier batch wrote without all of
// its links: the row of the block has it.
func (b *BlockIndexing) citingTextSince(ctx context.Context, q store.Queryer, whole map[Target]indexedLink) (map[string]time.Time, error) {
	since := make(map[string]time.Time, len(b.ids))
	for position, id := range b.ids {
		since[id] = b.sinceAt[position]
	}
	var undated []string
	for _, link := range b.added {
		_, dated := since[link.blockID]
		if _, found := whole[link.target]; found && !dated {
			undated = append(undated, link.blockID)
		}
	}
	if len(undated) == 0 {
		return since, nil
	}
	rows, err := q.Query(ctx, `
		select block_id, changed_at from document_blocks where artifact_id = $1::uuid and block_id = any($2::text[])
	`, b.artifactID, undated)
	if err != nil {
		return nil, fmt.Errorf("read since when the citing blocks of %s hold their texts: %w", b.artifactID, err)
	}
	var id string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error {
		since[id] = at
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read since when the citing blocks of %s hold their texts: %w", b.artifactID, err)
	}
	return since, nil
}

// wholeTextLinks is the links of the document that no block of it holds yet.
func wholeTextLinks(ctx context.Context, q store.Queryer, artifactID string) (map[Target]indexedLink, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, `
		select `+linkTargetKind+`, l.to_id, l.created_at, l.source_seq, l.source_event from text_links l
		where l.from_kind = 'artifact' and l.from_id = $1::uuid and l.block_id = ''
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the links of the whole text of %s: %w", artifactID, err)
	}
	whole := map[Target]indexedLink{}
	var link indexedLink
	if _, err := pgx.ForEachRow(rows, []any{&link.target.Kind, &link.target.ID, &link.createdAt, &link.sourceSeq, &link.sourceEvent}, func() error {
		whole[link.target] = link
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the links of the whole text of %s: %w", artifactID, err)
	}
	return whole, nil
}

func retractedLink(fromKind, from string, kind graphstore.LinkKind, to Target, at time.Time, writer model.Actor) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{Tuple: graphstore.Tuple{FromKind: fromKind, FromID: from, Kind: kind, ToKind: to.Kind, ToID: to.ID, At: at, Who: writer}, Derived: true}
}

func (b *BlockIndexing) decidedLink(link indexedLink, writer model.Actor) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{
		Tuple: graphstore.Tuple{
			FromKind: BlockNodeKind, FromID: blockNodeAddress(b.refKey, link.blockID), Kind: link.kind,
			ToKind: link.target.Kind, ToID: link.target.ID,
			At: link.createdAt, Who: writer, LegacySourceSeq: b.publicationSeq, Asserted: true,
		},
		LegacyFromCause: b.publicationSeq == nil,
		Derived:         true,
	}
}

func pairColumns(pairs []blockPair) (blockIDs, kinds, toKinds, toIDs []string) {
	blockIDs = make([]string, len(pairs))
	kinds = make([]string, len(pairs))
	toKinds = make([]string, len(pairs))
	toIDs = make([]string, len(pairs))
	for i, pair := range pairs {
		blockIDs[i], kinds[i], toKinds[i], toIDs[i] = pair.blockID, pair.kind.String(), graphstore.StoredLinkKind(pair.target.Kind), pair.target.ID
	}
	return blockIDs, kinds, toKinds, toIDs
}

func (b BlockIndexing) queueBlockRefs(batch *store.WriteBatch) {
	store.QueueAsOwner(batch, store.OwnerWritesTextReferences, func(batch *store.WriteBatch) {
		queueDroppedTextLinks(batch, "artifact", b.artifactID, slices.DeleteFunc(slices.Clone(b.dropped), blockPair.isDecision))
		queueTextLinks(batch, "artifact", b.artifactID, &b.version, slices.DeleteFunc(slices.Clone(b.added), func(link indexedLink) bool { return link.isDecision() }), false)
	})
}

// isDecision says that the link says who decided a decision. No text says that, so the graph alone has it.
func (p blockPair) isDecision() bool { return p.kind == graphstore.LinkDecidedBy }

func placeBlocks(nodes versionNodes) (placed, parents []int) {
	held := blockParents(nodes)
	placed = make([]int, 0, len(nodes.blocks))
	parents = make([]int, 0, len(nodes.blocks))
	for position := range nodes.blocks {
		if !nodes.node(position) || !nodes.fits(position) {
			continue
		}
		parent := -1
		for above := held[position]; above >= 0; above = held[above] {
			if nodes.fits(above) {
				parent = above
				break
			}
		}
		placed = append(placed, position)
		parents = append(parents, parent)
	}
	return placed, parents
}

func parentTuple(address, toKind, toID string, at time.Time, writer model.Actor, asserted bool) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{Tuple: graphstore.Tuple{
		FromKind: BlockNodeKind, FromID: address, Kind: graphstore.LinkPartOf,
		ToKind: toKind, ToID: toID,
		At: at, Who: writer, Asserted: asserted,
	}}
}

func blockParents(nodes versionNodes) []int {
	parents := make([]int, len(nodes.blocks))
	stack := make([]int, 0, 8)
	for position, block := range nodes.blocks {
		parents[position] = -1
		if !nodes.node(position) {
			continue
		}
		for len(stack) > 0 && nodes.blocks[stack[len(stack)-1]].To <= block.From {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 {
			parents[position] = stack[len(stack)-1]
		}
		stack = append(stack, position)
	}
	return parents
}
