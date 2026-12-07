package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AcceptedBlockTypes are the types of the blocks whose nodes the transaction that accepts a
// version states whatever the version's size: a requirement, a check and a plan task (R12).
var AcceptedBlockTypes = []string{"requirement", graphstore.BlockTypeCheck, "plan_task"}

// AuthoredVersion is what the write that accepts a version above the deferral bound hands
// PlanDecisionNodes for the requirements, checks and plan tasks it states beside the decisions
// and readings: what the version's own row says of it (Record), its rendered blocks, its
// `block[]` values (Pointers), and the steps a test hook leaves out of this one write (Omit).
//
// The pass writes nodes and tuples alone, and no document_blocks, document_block_texts or
// block_refs row: those stay the block-index reconciliation's, which indexes the document later
// as it would with none of these nodes (spec R16, "Earlier builds"). A build before this one
// decides a document's first indexing by whether it holds any document_blocks row, so a row
// written here would have such a build date each new pair of the document's other blocks at the
// indexed version rather than from the document's refs row.
type AuthoredVersion struct {
	Record   IndexedVersion
	Blocks   []model.ArtifactBlock
	Pointers []Pointer
	Omit     AuthoredOmissions
}

// AuthoredOmissions are the steps of the authored pass a test hook leaves out of one write (docs'
// deferred-write faults), so each control of c-deferred-typed-nodes shows its assertion failing
// without the step it names. The zero value, which every other write carries, leaves out nothing.
type AuthoredOmissions struct {
	// Ancestors leaves out the blocks the placement of the version's typed blocks climbs through.
	Ancestors bool
	// Removal leaves out everything the pass states of the blocks the version removed.
	Removal bool
	// GonePointers leaves out the retraction of the pointer tuples at each block the version
	// removed (retractGonePointers).
	GonePointers bool
}

// authoredPass is the authored pass of one version, planned in two halves around the typed-node
// pass's ties: the version's unique blocks and whether each one's address fits the store's key
// (blocks, fits), the blocks it covers (covered), the blocks it states gone (gone) and the blocks
// the version holds whose nodes an earlier pass of this kind wrote (kept, authoredMembers), by id,
// and what it states of them, its nodes, which go in the typed-node pass's one node write, and
// its tuples, the first of which are the memberships of the nodes it writes afresh.
type authoredPass struct {
	refKey  string
	blocks  []model.ArtifactBlock
	fits    []bool
	covered map[string]struct{}
	gone    []string
	kept    []string
	nodes   []graphstore.Node
	tuples  []graphstore.UncausedTuple
}

// planAuthoredNodes plans the first half of the authored pass: the node of each block it covers
// (authoredCover) that the store does not hold live under the supertag the version gives it
// (TypedFacts.supertag, which is block on the room path), with its membership of the document
// where the store holds no node of it at all, dated at the version's time as the write states it;
// and, unless the test hook leaves the removal out, the node of each block an earlier pass of this
// kind wrote that the version no longer holds (authoredMembers), stated gone under the supertag it
// holds and marked changed, as the block index states a block a version drops (planBlockNodes). A
// gone node keeps its in_document and its part_of, as the block index leaves them. Every read is
// q's, in the write's read phase.
func planAuthoredNodes(ctx context.Context, q Queryer, versionAt time.Time, facts TypedFacts, version AuthoredVersion) (authoredPass, error) {
	record := version.Record
	refKey := record.RefKey
	blocks, _, _ := uniqueBlocks(version.Blocks)
	fits, _ := blockFits(refKey, blocks)
	cover := authoredCover(blocks, fits, !version.Omit.Ancestors)
	pass := authoredPass{refKey: refKey, blocks: blocks, fits: fits, covered: map[string]struct{}{}}
	var addresses []string
	for position, block := range blocks {
		if cover[position] {
			pass.covered[block.ID] = struct{}{}
			addresses = append(addresses, blockNodeAddress(refKey, block.ID))
		}
	}
	held, err := heldBlockStates(ctx, q, addresses)
	if err != nil {
		return authoredPass{}, err
	}
	addressAt := 0
	for position, block := range blocks {
		if !cover[position] {
			continue
		}
		address := addresses[addressAt]
		addressAt++
		supertag := facts.supertag(block.ID, block.Type)
		state, holds := held[address]
		if holds && state.state != graphstore.StateGone && state.supertag == supertag {
			continue
		}
		pass.nodes = append(pass.nodes, blockNode(address, record, versionAt, graphstore.StateLive, supertag, !holds))
		if !holds {
			pass.tuples = append(pass.tuples, membership(address, refKey, versionAt, record.Writer))
		}
	}
	members, err := authoredMembers(ctx, q, refKey)
	if err != nil {
		return authoredPass{}, err
	}
	if len(members) > 0 {
		inVersion := make(map[string]struct{}, len(blocks))
		for _, block := range blocks {
			inVersion[block.ID] = struct{}{}
		}
		for _, id := range members {
			if _, holds := inVersion[id]; holds {
				pass.kept = append(pass.kept, id)
			} else if !version.Omit.Removal {
				pass.gone = append(pass.gone, id)
			}
		}
	}
	for _, id := range pass.gone {
		pass.nodes = append(pass.nodes, blockNode(blockNodeAddress(refKey, id), record, versionAt, graphstore.StateGone, BlockSupertag, true))
	}
	return pass, nil
}

// authoredCover is, beside each of blocks, the version's unique blocks with fits whether each
// one's address fits the store's key, whether the authored pass covers it: each requirement,
// check and plan task, and, where climb holds, each block the placement of those and of each
// decision climbs through (placeBlocks), from the block that holds it up to the document's top, so
// every part_of the write states names a node the store holds. The climb stops at a decision or a
// reading, which is the typed-node pass's own node; the climb from a decision itself goes on from
// that decision's own parent.
func authoredCover(blocks []model.ArtifactBlock, fits []bool, climb bool) []bool {
	cover := make([]bool, len(blocks))
	var starts []int
	for position, block := range blocks {
		if !fits[position] {
			continue
		}
		typed := slices.Contains(AcceptedBlockTypes, block.Type)
		if typed {
			cover[position] = true
		}
		if typed || block.Type == decisionType {
			starts = append(starts, position)
		}
	}
	if !climb || len(starts) == 0 {
		return cover
	}
	placed, parents := placeBlocks(blocks, fits)
	parentAt := make([]int, len(blocks))
	for position := range parentAt {
		parentAt[position] = -1
	}
	for at, position := range placed {
		parentAt[position] = parents[at]
	}
	for _, start := range starts {
		for above := parentAt[start]; above >= 0 && !cover[above]; above = parentAt[above] {
			if typ := blocks[above].Type; typ == decisionType || typ == readingType {
				break
			}
			cover[above] = true
		}
	}
	return cover
}

// heldBlockState is what the store holds of one block node: its supertag and its state.
type heldBlockState struct{ supertag, state string }

// heldBlockStates reads, in one statement through q, the supertag and the state of each block node
// at addresses the store holds, by address.
func heldBlockStates(ctx context.Context, q Queryer, addresses []string) (map[string]heldBlockState, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select id, supertag, state from graph_nodes where kind = $1 and id = any($2::text[])`, BlockNodeKind, addresses)
	if err != nil {
		return nil, fmt.Errorf("read the block nodes the authored pass covers: %w", err)
	}
	defer rows.Close()
	held := make(map[string]heldBlockState, len(addresses))
	for rows.Next() {
		var address string
		var state heldBlockState
		if err := rows.Scan(&address, &state.supertag, &state.state); err != nil {
			return nil, fmt.Errorf("read the block nodes the authored pass covers: %w", err)
		}
		held[address] = state
	}
	return held, rows.Err()
}

// authoredMembers is, in block id order, each block whose node the store holds live as a member of
// the document refKey names (in_document, read the way the store reads a current relation) under
// the supertag block, and which a pass of this kind may have written: one whose document_blocks
// row is a requirement's, a check's or a plan task's, or one that has no row at all, a node only
// this pass writes, since the block index writes a row beside every node it writes and the
// typed-node pass's own nodes carry another supertag. So a block of any other type keeps its node
// until the block-index reconciliation drops its row and states it gone, as it would without this
// pass. A block whose address is past the store's bound is no node. The read is q's, one
// statement.
func authoredMembers(ctx context.Context, q Queryer, refKey string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select substr(member.from_id, length($1) + 2) from (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = 'artifact' and t.to_id = $1 and t.kind = '`+TupleInDocument+`'`)+`) member
		cross join lateral (
			select g.id from graph_nodes g
			where g.kind = $2 and g.id = member.from_id and g.state <> $3 and g.supertag = $4
			offset 0
		) node
		where member.asserted and member.from_kind = $2
		  and not exists (select 1 from document_blocks d where d.node_id = member.from_id and not (d.type = any($5::text[])))
	`, refKey, BlockNodeKind, graphstore.StateGone, BlockSupertag, AcceptedBlockTypes)
	if err != nil {
		return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
	}
	defer rows.Close()
	var members []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
		}
		if blockIDFits(refKey, id) {
			members = append(members, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
	}
	slices.Sort(members)
	return members, nil
}

// planAuthoredTuples plans the second half of the authored pass, against the index the typed-node
// pass's ties leave (DecisionIndexing.held), with what each step states appended to the pass's
// facts after the memberships of the first half:
//   - the part_of of each covered block, placed in the whole version as a pass over every block
//     places it (planBlockParents over only those blocks), where the store places it elsewhere;
//     a pass that covers no block places none and leaves the index's placements as they are;
//   - the reconcile of the pointer tuples (pointerLinks) out of the blocks the pass covers, the
//     blocks it states gone and the blocks an earlier pass of this kind wrote that the version
//     keeps, with the pairs the covered blocks' `block[]` values write (pointerPairs): each such
//     pair the store does not assert is asserted, and each tuple the store asserts that no pair
//     writes is retracted, so a removed block's serves goes with it and a changed serves moves;
//   - the retraction of the pointer tuples at each removed block (retractGonePointers), unless the
//     test hook leaves it out, and of the copied_from each states (heldCopiedFrom).
//
// The part_of placements are what a later plan of the document in the same transaction reads
// (Held). It writes no row, so the reconciliation that indexes the document later inserts each
// row afresh and states what that row projects again: a second assertion of the same relation,
// which changes no relation the store holds now.
func (d *DecisionIndexing) planAuthoredTuples(ctx context.Context, q Queryer, pass authoredPass, versionAt time.Time, version AuthoredVersion) error {
	writer := version.Record.Writer
	d.stated.Tuples = append(d.stated.Tuples, pass.tuples...)
	if len(pass.covered) > 0 {
		placing := BlockIndexing{artifactID: d.artifactID, refKey: pass.refKey, version: d.version, versionAt: versionAt}
		parents, placement, err := placing.planBlockParents(ctx, q, d.held, pass.blocks, pass.fits, nil, pass.covered, writer)
		if err != nil {
			return err
		}
		d.stated.Tuples = append(d.stated.Tuples, parents...)
		d.held.placed = placement
	}
	links, err := pass.pointerLinks(ctx, q, versionAt, version)
	if err != nil {
		return err
	}
	d.stated.Tuples = append(d.stated.Tuples, links...)
	goneNodes := make([]string, len(pass.gone))
	for index, id := range pass.gone {
		goneNodes[index] = blockNodeAddress(pass.refKey, id)
	}
	if !version.Omit.GonePointers {
		retracted, err := retractGonePointers(ctx, q, goneNodes, versionAt, writer)
		if err != nil {
			return fmt.Errorf("retract the pointers at the typed blocks version %d of %s no longer holds: %w", d.version, d.artifactID, err)
		}
		d.stated.Tuples = append(d.stated.Tuples, retracted...)
	}
	copies, err := heldCopiedFrom(ctx, q, pass.refKey, pass.gone)
	if err != nil {
		return err
	}
	for _, id := range pass.gone {
		for _, ask := range copies[id] {
			d.stated.Tuples = append(d.stated.Tuples, graphstore.UncausedTuple{Tuple: graphstore.Tuple{
				FromKind: BlockNodeKind, FromID: blockNodeAddress(pass.refKey, id), Kind: graphstore.TupleCopiedFrom,
				ToKind: graphstore.KindAsk, ToID: ask, At: versionAt, Who: writer, Asserted: false,
			}})
		}
	}
	return nil
}

// pointerLink is one pointer relation out of a block of the document: the block, by id, the
// attribute's name, and its far end.
type pointerLink struct {
	block, kind string
	target      Target
}

// pointerLinks reconciles the pointer tuples out of the blocks the pass reaches with the pairs the
// covered blocks' `block[]` values write (planAuthoredTuples), and answers what it states: an
// assertion dated at the version's time for each pair the store does not assert, and a
// retraction for each tuple it asserts that no pair writes, in block, kind and far-end order. The
// kinds are the `block[]` attributes the store's type nodes declare (BlockRefKinds), but mentions
// and the typed-node pass's own ties (typedKinds). The blocks it reaches are the covered ones, the
// ones it states gone, and the ones an earlier pass of this kind wrote that the version holds as
// another type (authoredPass.kept), whose serves would otherwise stand with no row to drop it. A
// block or a far end past the store's bound is no node, and takes nothing, so a pass that reaches
// no block that fits reads nothing.
func (p authoredPass) pointerLinks(ctx context.Context, q Queryer, versionAt time.Time, version AuthoredVersion) ([]graphstore.UncausedTuple, error) {
	reached := make(map[string]struct{}, len(p.covered)+len(p.gone)+len(p.kept))
	for id := range p.covered {
		reached[id] = struct{}{}
	}
	for _, id := range p.gone {
		reached[id] = struct{}{}
	}
	for _, id := range p.kept {
		reached[id] = struct{}{}
	}
	addresses := make([]string, 0, len(reached))
	for id := range reached {
		if blockIDFits(p.refKey, id) {
			addresses = append(addresses, blockNodeAddress(p.refKey, id))
		}
	}
	if len(addresses) == 0 {
		return nil, nil
	}
	slices.Sort(addresses)
	kinds, err := BlockRefKinds(ctx, q)
	if err != nil {
		return nil, err
	}
	kinds = slices.DeleteFunc(kinds, func(kind string) bool { return kind == "mentions" || slices.Contains(typedKinds, kind) })
	if len(kinds) == 0 {
		return nil, nil
	}
	held, err := heldPointerLinks(ctx, q, p.refKey, addresses, kinds)
	if err != nil {
		return nil, err
	}
	var pairs []blockPair
	if len(p.covered) > 0 {
		pairs, _ = pointerPairs(p.blocks, version.Pointers)
	}
	wanted := map[pointerLink]struct{}{}
	for _, pair := range pairs {
		_, covered := p.covered[pair.blockID]
		if !covered || pair.nodeKind != "" || !slices.Contains(kinds, pair.kind) ||
			!blockIDFits(p.refKey, pair.blockID) || !graphstore.AddressFits(pair.target.ID) {
			continue
		}
		wanted[pointerLink{block: pair.blockID, kind: pair.kind, target: pair.target}] = struct{}{}
	}
	asserted := make(map[pointerLink]struct{}, len(held))
	var stated []pointerLink
	var retracted []pointerLink
	for _, link := range held {
		asserted[link] = struct{}{}
		if _, keeps := wanted[link]; !keeps {
			retracted = append(retracted, link)
		}
	}
	for link := range wanted {
		if _, holds := asserted[link]; !holds {
			stated = append(stated, link)
		}
	}
	order := func(a, b pointerLink) int {
		return cmp.Or(cmp.Compare(a.block, b.block), cmp.Compare(a.kind, b.kind), cmp.Compare(a.target.Kind, b.target.Kind), cmp.Compare(a.target.ID, b.target.ID))
	}
	slices.SortFunc(stated, order)
	slices.SortFunc(retracted, order)
	writer := version.Record.Writer
	tuples := make([]graphstore.UncausedTuple, 0, len(retracted)+len(stated))
	for _, link := range retracted {
		tuples = append(tuples, link.tuple(p.refKey, versionAt, writer, false))
	}
	for _, link := range stated {
		tuples = append(tuples, link.tuple(p.refKey, versionAt, writer, true))
	}
	return tuples, nil
}

// tuple is link's tuple out of its block's node, dated at and signed by writer, asserted or not.
func (l pointerLink) tuple(refKey string, at time.Time, writer model.Actor, asserted bool) graphstore.UncausedTuple {
	return graphstore.UncausedTuple{Tuple: graphstore.Tuple{
		FromKind: BlockNodeKind, FromID: blockNodeAddress(refKey, l.block), Kind: l.kind,
		ToKind: l.target.Kind, ToID: l.target.ID, At: at, Who: writer, Asserted: asserted,
	}}
}

// heldPointerLinks reads, in one statement through q, each pointer relation of kinds the store
// asserts now out of the block nodes at addresses, of the document refKey names, read the way the
// store reads a current relation (graphstore.CurrentTupleRead).
func heldPointerLinks(ctx context.Context, q Queryer, refKey string, addresses, kinds []string) ([]pointerLink, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select substr(held.from_id, length($1) + 2), held.kind, held.to_kind, held.to_id from (`+graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`,
		`t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = any($2::text[]) and t.kind = any($3::text[])`)+`
		) held
		where held.asserted
	`, refKey, addresses, kinds)
	if err != nil {
		return nil, fmt.Errorf("read the pointer tuples of the blocks of %s: %w", refKey, err)
	}
	defer rows.Close()
	var held []pointerLink
	for rows.Next() {
		var link pointerLink
		if err := rows.Scan(&link.block, &link.kind, &link.target.Kind, &link.target.ID); err != nil {
			return nil, fmt.Errorf("read the pointer tuples of the blocks of %s: %w", refKey, err)
		}
		held = append(held, link)
	}
	return held, rows.Err()
}
