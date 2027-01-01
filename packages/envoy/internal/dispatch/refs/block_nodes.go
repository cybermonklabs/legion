package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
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

func (p blockPair) fromFits(refKey string) bool {
	if p.nodeKind != "" && p.nodeKind != BlockNodeKind {
		return graphstore.AddressFits(p.nodeAddress)
	}
	return blockIDFits(refKey, p.blockID)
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
) (map[string][]heldLink, []graphstore.Tuple, error) {
	refKey, versionAt := b.refKey, b.versionAt
	record, typed, writer := version.Record, version.Typed, version.Record.Writer
	blockNodes := make([]graphstore.Node, 0, len(b.ids)+len(b.deleted)+len(texts.nodeless))
	for position, id := range b.ids {
		if !texts.written[position].fits {
			continue
		}
		blockNodes = append(blockNodes, blockNode(blockNodeAddress(refKey, id), record, versionAt, graphstore.StateLive, typed.nodeType(id, b.types[position]), true))
	}
	var statement map[string][]heldLink
	var sinceStated []string
	if stale {
		var err error
		if statement, err = heldDocumentBlocks(ctx, q, refKey); err != nil {
			return nil, nil, err
		}
		sinceStated = goneSinceStated(statement, nodes, b.deleted)
	}
	gone := b.deleted
	if len(sinceStated) > 0 {
		gone = slices.Concat(b.deleted, sinceStated)
	}
	addresses := make([]string, len(gone))
	for position, id := range gone {
		addresses[position] = blockNodeAddress(refKey, id)
	}
	types, err := graphstore.StoredTypes(ctx, q, BlockNodeKind, addresses)
	if err != nil {
		return nil, nil, err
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
		return nil, nil, err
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
		return nil, nil, fmt.Errorf("retract the pointers at the blocks version %d of %s no longer holds: %w", b.version, b.artifactID, err)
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
	return statement, typedTuples, nil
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
	batch.Queue(fmt.Sprintf("project the parents of the blocks of %s", b.artifactID), `
		update document_blocks d
		set node_kind = $3, node_address = $4 || '#' || p.block_id, parent_block_id = p.parent, position = coalesce(p.position, d.position)
		from unnest($2::text[], $5::text[], $6::integer[]) as p (block_id, parent, position)
		where d.artifact_id = $1::uuid and d.block_id = p.block_id
		  and (d.parent_block_id is distinct from p.parent
		       or d.position is distinct from coalesce(p.position, d.position)
		       or d.node_kind is distinct from $3
		       or d.node_address is distinct from $4 || '#' || p.block_id)
	`, b.artifactID, b.placedIDs, BlockNodeKind, b.refKey, b.placedParents, b.placedPositions)
}

func (b *BlockIndexing) planBlockRefs(ctx context.Context, q store.Queryer, index BlockIndex, writer model.Actor) (tuples []graphstore.UncausedTuple, held []indexedLink, err error) {
	defer func() {
		if err == nil {
			err = b.appendReferenceSourceLocks(&b.stated.SourceLocks)
		}
	}()
	written := make(map[blockPairKey]struct{}, len(b.pairs))
	for _, pair := range b.pairs {
		written[pair.key()] = struct{}{}
	}
	indexed := make(map[blockPairKey]indexedLink, len(index.links))
	needsPublicationRead := false
	var kept []indexedLink
	stillHeld := 0
	for _, link := range index.links {
		indexed[link.key()] = link
		if _, still := written[link.key()]; still {
			stillHeld++
			needsPublicationRead = needsPublicationRead || b.publicationSeq != nil && link.named && link.sourceSeq == nil
			continue
		}
		if !b.scope.reaches(link.blockPair) || !b.batch.drops(link.key()) {
			kept = append(kept, link)
			continue
		}
		b.moved = append(b.moved, link.target)
		b.dropped = append(b.dropped, link.blockPair)
		fromKind, address := link.from(b.refKey)
		if !graphstore.AddressFits(address) || !graphstore.AddressFits(link.target.ID) {
			continue
		}
		tuples = append(tuples, retractedLink(fromKind, address, graphstore.WithdrawnLink(link.kind.String()), link.target, b.versionAt, writer))
	}
	var cited map[Target]citedRef
	var heldTargets map[Target]bool
	if (b.firstIndexing || b.publicationSeq != nil) && stillHeld < len(written) {
		var err error
		if cited, err = documentRefs(ctx, q, b.artifactID); err != nil {
			return nil, nil, err
		}
		if b.publicationSeq != nil && len(index.links) > 0 {
			heldTargets = make(map[Target]bool, len(index.links))
			for _, link := range index.links {
				heldTargets[link.target] = true
			}
		}
	}
	textSince, err := b.citingTextSince(ctx, q, indexed, cited, heldTargets)
	if err != nil {
		return nil, nil, err
	}
	var publications map[blockPairKey]blockPublication
	if needsPublicationRead {
		var err error
		if publications, err = blockPublications(ctx, q, b.artifactID); err != nil {
			return nil, nil, err
		}
	}
	links := make([]indexedLink, 0, len(kept)+len(b.pairs))
	links = append(links, kept...)
	b.unchanged = make([]bool, len(b.pairs))
	for position, pair := range b.pairs {
		link, already := indexed[pair.key()]
		link.writer = pair.writer
		if already && b.publicationSeq != nil && link.sourceSeq == nil {
			publication, asserted := publications[link.key()]
			link.sourceSeq = publication.sequence
			if link.sourceSeq != nil && *link.sourceSeq > 0 {
				b.copied = append(b.copied, link)
			}
			if link.sourceSeq == nil {
				link.sourceSeq = b.publicationSeq
				if link.named && asserted {
					reasserted := b.assertedLink(link, writer)
					reasserted.SourceEvent, reasserted.KeepsCause = publication.cause, true
					tuples = append(tuples, reasserted)
				}
			}
		}
		if already {
			var moved []graphstore.UncausedTuple
			link, moved = b.rehome(link, pair, writer)
			tuples = append(tuples, moved...)
		}
		if already && slices.Equal(link.toTypes, pair.toTypes) {
			b.unchanged[position] = link.toTypes == nil || len(pair.toTypes) > 0
			links = append(links, link)
			continue
		}
		b.moved = append(b.moved, pair.target)
		if already {
			link.toTypes = pair.toTypes
			links = append(links, link)
			continue
		}
		_, address := pair.from(b.refKey)
		fits := graphstore.AddressFits(address) && graphstore.AddressFits(pair.target.ID)
		link = indexedLink{blockPair: pair, createdAt: b.versionAt, named: fits}
		// A text newer than the document's reference cites the target at an event after that one. At the older
		// event, a reader of later mentions who was given the reference would never be given this link.
		ref, found := cited[pair.target]
		if found && !heldTargets[pair.target] && !textSince[pair.blockID].After(ref.createdAt) {
			if b.firstIndexing {
				link.createdAt = ref.createdAt
			}
			link.sourceSeq = ref.sourceSeq
		}
		if link.sourceSeq == nil && b.publicationSeq != nil {
			link.sourceSeq = b.publicationSeq
		}
		links = append(links, link)
		if fits {
			tuples = append(tuples, b.assertedLink(link, writer))
		}
	}
	b.planned = links[len(kept):]
	if !b.namesSurvivingRows {
		return tuples, links, nil
	}
	for position, pair := range b.pairs {
		link := &links[len(kept)+position]
		if _, survives := indexed[link.key()]; !survives || link.named {
			continue
		}
		if _, address := pair.from(b.refKey); !graphstore.AddressFits(address) || !graphstore.AddressFits(link.target.ID) {
			continue
		}
		link.nodeKind, link.nodeAddress, link.named = pair.nodeKind, pair.nodeAddress, true
		tuples = append(tuples, b.assertedLink(*link, writer))
	}
	return tuples, links, nil
}

// citingTextSince is since when the text stands of each block whose new link can take the position of the document's
// reference. The plan has no date of a block whose row it does not write, such as one that an earlier batch wrote
// without all of its links: the row of the block has it.
func (b *BlockIndexing) citingTextSince(ctx context.Context, q store.Queryer, indexed map[blockPairKey]indexedLink, cited map[Target]citedRef, held map[Target]bool) (map[string]time.Time, error) {
	since := make(map[string]time.Time, len(b.ids))
	for position, id := range b.ids {
		since[id] = b.sinceAt[position]
	}
	var undated []string
	for _, pair := range b.pairs {
		_, dated := since[pair.blockID]
		_, already := indexed[pair.key()]
		if _, found := cited[pair.target]; found && !dated && !already && !held[pair.target] {
			undated = append(undated, pair.blockID)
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

// rehomes says that the stored link l hangs on another node in the version, which holds it as pair.
func (l indexedLink) rehomes(pair blockPair, refKey string) bool {
	if !l.named {
		return !l.fromFits(refKey) && pair.fromFits(refKey) && graphstore.AddressFits(l.target.ID)
	}
	heldKind, held := l.from(refKey)
	wantedKind, wanted := pair.from(refKey)
	return heldKind != wantedKind || held != wanted
}

func (b *BlockIndexing) rehome(link indexedLink, pair blockPair, writer model.Actor) (indexedLink, []graphstore.UncausedTuple) {
	if !link.rehomes(pair, b.refKey) {
		return link, nil
	}
	var stated []graphstore.UncausedTuple
	named := true
	if link.named {
		heldKind, held := link.from(b.refKey)
		_, wanted := pair.from(b.refKey)
		stated = append(stated, retractedLink(heldKind, held, graphstore.WithdrawnLink(link.kind.String()), link.target, b.versionAt, writer))
		named = graphstore.AddressFits(wanted)
	}
	link.nodeKind, link.nodeAddress, link.named = pair.nodeKind, pair.nodeAddress, named
	if named {
		stated = append(stated, b.assertedLink(link, writer))
	}
	b.rehomed = append(b.rehomed, link)
	b.moved = append(b.moved, link.target)
	return link, stated
}

type blockPublication struct {
	sequence *int64
	cause    int64
}

func blockPublications(ctx context.Context, q store.Queryer, artifactID string) (map[blockPairKey]blockPublication, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, `
		select b.block_id, b.kind, b.to_kind, b.to_id, newest.legacy_source_seq, newest.source_event
		from block_refs b
		cross join lateral (`+graphstore.CurrentTupleRead(
		blockRefTupleRelation,
		`t.legacy_source_seq, t.source_event, t.asserted`,
		blockRefTupleFilter)+`
		) newest
		where b.artifact_id = $1 and b.source_seq is null and b.node_kind is not null and newest.asserted
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the published block mentions of %s: %w", artifactID, err)
	}
	defer rows.Close()
	publications := map[blockPairKey]blockPublication{}
	for rows.Next() {
		var key blockPairKey
		var field string
		var publication blockPublication
		if err := rows.Scan(&key.blockID, &field, &key.target.Kind, &key.target.ID,
			&publication.sequence, &publication.cause); err != nil {
			return nil, fmt.Errorf("scan a published block mention of %s: %w", artifactID, err)
		}
		key.kind = graphstore.SchemaLink(field)
		publications[key] = publication
	}
	return publications, rows.Err()
}

type citedRef struct {
	createdAt time.Time
	sourceSeq *int64
}

func documentRefs(ctx context.Context, q store.Queryer, artifactID string) (map[Target]citedRef, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, `
		select to_kind, to_id, created_at, source_seq from refs
		where from_kind = 'artifact' and from_id = $1::uuid::text
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the references of %s: %w", artifactID, err)
	}
	defer rows.Close()
	cited := map[Target]citedRef{}
	for rows.Next() {
		var target Target
		var ref citedRef
		if err := rows.Scan(&target.Kind, &target.ID, &ref.createdAt, &ref.sourceSeq); err != nil {
			return nil, fmt.Errorf("scan a reference of %s: %w", artifactID, err)
		}
		cited[target] = ref
	}
	return cited, rows.Err()
}

func retractedLink(fromKind, from string, kind graphstore.LinkKind, to Target, at time.Time, writer model.Actor) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{Tuple: graphstore.Tuple{FromKind: fromKind, FromID: from, Kind: kind, ToKind: to.Kind, ToID: to.ID, At: at, Who: writer}, Derived: true}
}

func (b *BlockIndexing) assertedLink(link indexedLink, writer model.Actor) graphstore.UncausedTuple {
	if link.writer != nil {
		writer = *link.writer
	}
	fromKind, address := link.from(b.refKey)
	return graphstore.UncausedTuple{
		Tuple: graphstore.Tuple{
			FromKind: fromKind, FromID: address, Kind: link.kind,
			ToKind: link.target.Kind, ToID: link.target.ID,
			At: link.createdAt, Who: writer, LegacySourceSeq: link.sourceSeq, Asserted: true,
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
		blockIDs[i], kinds[i], toKinds[i], toIDs[i] = pair.blockID, pair.kind.String(), pair.target.Kind, pair.target.ID
	}
	return blockIDs, kinds, toKinds, toIDs
}

func namedLinks(arrays, columns string) string {
	return `with p as materialized (
			select $1::uuid as owner_id, named.*
			from unnest($2::text[], $3::text[], $4::text[], $5::text[]` + arrays + `) as named (block_id, kind, to_kind, to_id` + columns + `)
		)`
}

const isLinkOfItsBlock = `r.block_id = p.block_id
		  and (r.to_kind, r.to_id, r.kind) >= (p.to_kind, p.to_id, p.kind)
		  and (r.to_kind, r.to_id, r.kind) <= (p.to_kind, p.to_id, p.kind)
		  and (r.to_id || '') = p.to_id`

const isNamedLink = `r.artifact_id = p.owner_id and ` + isLinkOfItsBlock

// AppendSourceLocks includes the graph write and every planned, moved or retained citation target.
func (b BlockIndexing) AppendSourceLocks(inputs *store.GraphSourceLockInputs) error {
	return b.stated.AppendSourceLocks(inputs, "")
}

func (b BlockIndexing) appendReferenceSourceLocks(inputs *store.GraphSourceLockInputs) error {
	source, err := uuid.Parse(b.artifactID)
	if err != nil {
		return fmt.Errorf("lock references of document %q: %w", b.artifactID, err)
	}
	add := func(target Target) {
		inputs.DocumentIDs = append(inputs.DocumentIDs, source)
		inputs.DocumentToKinds = append(inputs.DocumentToKinds, target.Kind)
		inputs.DocumentToIDs = append(inputs.DocumentToIDs, target.ID)
	}
	add(Target{})
	for _, pair := range b.pairs {
		add(pair.target)
	}
	for _, target := range b.moved {
		add(target)
	}
	for _, links := range [][]indexedLink{b.rehomed, b.copied, b.planned} {
		for _, link := range links {
			add(link.target)
		}
	}
	return nil
}

func (b BlockIndexing) queueBlockRefs(batch *store.WriteBatch) {
	if len(b.dropped)+len(b.pairs) == 0 {
		return
	}
	var inputs store.GraphSourceLockInputs
	if err := b.appendReferenceSourceLocks(&inputs); err != nil {
		batch.QueueBuilt("", "select 1", func() ([]any, error) { return nil, err })
		return
	}
	store.QueueGraphSourceLocks(batch, inputs)
	store.QueueAsOwner(batch, store.OwnerWritesTextReferences, b.queueOwnBlockRefs)
}

func (b BlockIndexing) queueOwnBlockRefs(batch *store.WriteBatch) {
	if len(b.dropped) > 0 {
		blockIDs, kinds, toKinds, toIDs := pairColumns(b.dropped)
		batch.Queue(fmt.Sprintf("delete the block mentions version %d of %s dropped", b.version, b.artifactID), `
			`+namedLinks("", "")+`
			delete from block_refs r using p where `+isNamedLink+`
		`, b.artifactID, blockIDs, kinds, toKinds, toIDs)
	}
	if len(b.pairs) == 0 {
		return
	}
	b.queueChangedBlockRefs(batch)
	b.queueCopied(batch)
	b.queueRehomed(batch)
	if !b.namesSurvivingRows {
		return
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(b.pairs)
	nodeKinds := make([]*string, len(b.pairs))
	nodeAddresses := make([]*string, len(b.pairs))
	for i, pair := range b.pairs {
		if pair.nodeKind != "" {
			nodeKinds[i], nodeAddresses[i] = &pair.nodeKind, &pair.nodeAddress
		}
	}
	batch.Queue(fmt.Sprintf("name the nodes of the block mentions of %s that name none at version %d", b.artifactID, b.version), `
		`+namedLinks(", $9::text[], $10::text[]", ", node_kind, node_address")+`
		update block_refs r
		set node_kind = coalesce(p.node_kind, $6), node_address = coalesce(p.node_address, $7 || '#' || r.block_id)
		from p
		where `+isNamedLink+` and num_nulls(r.node_kind, p.block_id) = 1
		  and (p.node_kind is not null or octet_length($7 || '#' || r.block_id) <= $8)
		  and octet_length(r.to_id) <= $8
	`, b.artifactID, blockIDs, kinds, toKinds, toIDs, BlockNodeKind, b.refKey, MaxBlockNodeBytes, nodeKinds, nodeAddresses)
}

func (b BlockIndexing) queueChangedBlockRefs(batch *store.WriteBatch) {
	pairs := make([]blockPair, 0, len(b.pairs))
	createdAts := make([]time.Time, 0, len(b.pairs))
	sourceSeqs := make([]*int64, 0, len(b.pairs))
	for position, pair := range b.pairs {
		if position < len(b.unchanged) && b.unchanged[position] {
			continue
		}
		pairs = append(pairs, pair)
		var createdAt time.Time
		var sourceSeq *int64
		if position < len(b.planned) {
			link := b.planned[position]
			createdAt = link.createdAt
			if link.sourceSeq != nil && *link.sourceSeq > 0 {
				sourceSeq = link.sourceSeq
			}
		}
		createdAts = append(createdAts, createdAt)
		sourceSeqs = append(sourceSeqs, sourceSeq)
	}
	if len(pairs) == 0 {
		return
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(pairs)
	toTypes := make([]*string, len(pairs))
	nodeKinds := make([]*string, len(pairs))
	nodeAddresses := make([]*string, len(pairs))
	for i, pair := range pairs {
		if len(pair.toTypes) > 0 {
			joined := strings.Join(pair.toTypes, " ")
			toTypes[i] = &joined
		}
		if pair.nodeKind != "" {
			nodeKinds[i], nodeAddresses[i] = &pair.nodeKind, &pair.nodeAddress
		}
	}
	batch.Queue(fmt.Sprintf("record the block mentions of version %d of %s", b.version, b.artifactID), `
		insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, to_types, created_version, created_at, source_seq)
		select $1::uuid, p.block_id, a.ref_key || '#' || p.block_id,
		       case when octet_length(p.to_id) > $11 then null
		            when p.node_kind is not null then p.node_kind
		            when octet_length(a.ref_key || '#' || p.block_id) <= $11 then $10 end,
		       case when octet_length(p.to_id) > $11 then null
		            when p.node_kind is not null then p.node_address
		            when octet_length(a.ref_key || '#' || p.block_id) <= $11 then a.ref_key || '#' || p.block_id end,
		       p.to_kind, p.to_id, p.kind, string_to_array(p.to_types, ' '), $6, p.created_at, p.source_seq
		from unnest($2::text[], $3::text[], $4::text[], $5::text[], $9::text[], $12::text[], $13::text[], $7::timestamptz[], $8::bigint[])
		     as p (block_id, kind, to_kind, to_id, to_types, node_kind, node_address, created_at, source_seq)
		cross join (select ref_key from artifacts where id = $1::uuid) a
		on conflict (artifact_id, block_id, to_kind, to_id, kind) do update set to_types = excluded.to_types
		where block_refs.to_types is distinct from excluded.to_types
	`, b.artifactID, blockIDs, kinds, toKinds, toIDs, b.version, createdAts, sourceSeqs, toTypes, BlockNodeKind, MaxBlockNodeBytes,
		nodeKinds, nodeAddresses)
}

func (b BlockIndexing) queueCopied(batch *store.WriteBatch) {
	if len(b.copied) == 0 {
		return
	}
	blockIDs := make([]string, len(b.copied))
	kinds := make([]string, len(b.copied))
	toKinds := make([]string, len(b.copied))
	toIDs := make([]string, len(b.copied))
	sourceSeqs := make([]int64, len(b.copied))
	for i, link := range b.copied {
		blockIDs[i], kinds[i], toKinds[i], toIDs[i] = link.blockID, link.kind.String(), link.target.Kind, link.target.ID
		sourceSeqs[i] = *link.sourceSeq
	}
	batch.Queue(fmt.Sprintf("copy published block mention positions of %s", b.artifactID), `
		`+namedLinks(", $6::bigint[]", ", source_seq")+`
		update block_refs r set source_seq = p.source_seq
		from p
		where `+isNamedLink+` and num_nulls(r.source_seq, p.block_id) = 1
	`, b.artifactID, blockIDs, kinds, toKinds, toIDs, sourceSeqs)
}

func (b BlockIndexing) queueRehomed(batch *store.WriteBatch) {
	if len(b.rehomed) == 0 {
		return
	}
	blockIDs := make([]string, len(b.rehomed))
	kinds := make([]string, len(b.rehomed))
	toKinds := make([]string, len(b.rehomed))
	toIDs := make([]string, len(b.rehomed))
	nodeKinds := make([]*string, len(b.rehomed))
	nodeAddresses := make([]*string, len(b.rehomed))
	for i, link := range b.rehomed {
		blockIDs[i], kinds[i], toKinds[i], toIDs[i] = link.blockID, link.kind.String(), link.target.Kind, link.target.ID
		if link.named {
			kind, address := link.from(b.refKey)
			nodeKinds[i], nodeAddresses[i] = &kind, &address
		}
	}
	batch.Queue(fmt.Sprintf("move the block mentions of version %d of %s to the node each hangs on now", b.version, b.artifactID), `
		`+namedLinks(", $6::text[], $7::text[]", ", node_kind, node_address")+`
		update block_refs r
		set node_kind = p.node_kind, node_address = p.node_address
		from p where `+isNamedLink+`
	`, b.artifactID, blockIDs, kinds, toKinds, toIDs, nodeKinds, nodeAddresses)
}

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
