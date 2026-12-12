package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AcceptedBlockTypes are the types of the blocks whose nodes the transaction that accepts a
// version states whatever the version's size: a requirement, a check and a plan task.
var AcceptedBlockTypes = []string{"requirement", graphstore.BlockTypeCheck, "plan_task"}

// AuthoredVersion is what the write that accepts a version above the deferral bound hands
// PlanDecisionNodes for the requirements, checks and plan tasks it states beside the decisions
// and readings: what the version's own row says of it (Record), its rendered blocks, its
// `block[]` values (Pointers), and the steps a test hook leaves out of this one write (Omit).
//
// The pass writes nodes and tuples alone, and no document_blocks, document_block_texts or
// block_refs row: those stay the block-index reconciliation's, which indexes the document later
// as it would with none of these nodes. A build before this one decides a document's first
// indexing by whether it holds any document_blocks row, so a row written here would have such a
// build date each new pair of the document's other blocks at the indexed version rather than from
// the document's refs row. The next pass that indexes the document reads the store's statement of
// it while the document owes its block index, so what this pass stated with no row is corrected
// there whichever write indexes the next version (PlanBlocks).
type AuthoredVersion struct {
	Record   IndexedVersion
	Blocks   []model.ArtifactBlock
	Pointers []Pointer
	Omit     AuthoredOmissions
}

// AuthoredOmissions are the steps of the authored pass a test hook leaves out of one write (docs'
// deferred-write faults), so a test can show its assertion failing without the step it names. The
// zero value, which every other write carries, leaves out nothing.
type AuthoredOmissions struct {
	// Ancestors leaves out the blocks the placement of the version's typed blocks climbs through.
	Ancestors bool
	// Removal leaves out everything the pass states of the blocks the version removed.
	Removal bool
	// GonePointers leaves out the retraction of the pointer tuples at each block the version
	// removed (retractGonePointers).
	GonePointers bool
	NodeType     bool
	Rank         bool
	AncestorRank bool
	WrongRank    bool
}

// authoredPass is the authored pass of one version, planned in two halves around the typed-node
// pass's ties: the version's unique blocks and whether each one's address fits the store's key
// (blocks, fits), the blocks it covers (covered), the blocks it states gone (gone) and the blocks
// the version holds whose nodes an earlier pass of this kind wrote (kept, authoredMembers), by id,
// and what it states of them, its nodes, which go in the typed-node pass's one node write, and
// its tuples, the first of which are the memberships of the covered nodes that state none.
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
// (TypedFacts.supertag, which is block on the room path), and its membership of the document
// wherever its node holds no current in_document - one the store holds no node of, or the node the
// typed-node pass wrote for a decision or a reading a later version retyped, which states none -
// dated at the version's time as the write states it; and, unless the test hook leaves the removal
// out, the node of each block an earlier pass of this kind wrote that the version no longer holds
// (authoredMembers), stated gone under the supertag it holds and marked changed, as the block index
// states a block a version drops (planBlockNodes). A gone node keeps its in_document and its
// part_of, as the block index leaves them. Every read is q's, in the write's read phase.
func planAuthoredNodes(ctx context.Context, q store.Queryer, versionAt time.Time, facts TypedFacts, version AuthoredVersion) (authoredPass, error) {
	record := version.Record
	refKey := record.RefKey
	blocks, _, _ := uniqueBlocks(version.Blocks)
	fits, _ := blockFits(refKey, blocks)
	cover := authoredCover(blocks, fits, !version.Omit.Ancestors)
	pass := authoredPass{refKey: refKey, blocks: blocks, fits: fits, covered: map[string]struct{}{}}
	var ids []string
	for position, block := range blocks {
		if cover[position] {
			pass.covered[block.ID] = struct{}{}
			ids = append(ids, block.ID)
		}
	}
	held, err := heldSupertags(ctx, q, refKey, ids)
	if err != nil {
		return authoredPass{}, err
	}
	joined, err := heldMembers(ctx, q, refKey, held)
	if err != nil {
		return authoredPass{}, err
	}
	for position, block := range blocks {
		if !cover[position] {
			continue
		}
		address := blockNodeAddress(refKey, block.ID)
		supertag := facts.supertag(block.ID, block.Type)
		state, holds := held[block.ID]
		if !holds || state.state == graphstore.StateGone || state.supertag != supertag {
			pass.nodes = append(pass.nodes, blockNode(address, record, versionAt, graphstore.StateLive, supertag, !holds))
		}
		if _, member := joined[block.ID]; !member {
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
		for _, member := range members {
			if _, holds := inVersion[member.id]; holds {
				if member.canonical {
					pass.kept = append(pass.kept, member.id)
				}
			} else if !version.Omit.Removal {
				pass.gone = append(pass.gone, member.id)
			}
		}
	}
	for _, id := range pass.gone {
		pass.nodes = append(pass.nodes, blockNode(blockNodeAddress(refKey, id), record, versionAt, graphstore.StateGone, BlockSupertag, true))
	}
	return pass, nil
}

// heldMembers is each block of held, the blocks of the document refKey names whose node the store
// holds, by id, whose node states its membership of the document now (in_document, read the way
// the store reads a current relation through heldBlockLinks), one statement through q. A block
// the store holds no node of states none.
func heldMembers(ctx context.Context, q store.Queryer, refKey string, held map[string]heldBlockState) (map[string]struct{}, error) {
	if len(held) == 0 {
		return nil, nil
	}
	addresses := make([]string, 0, len(held))
	for id := range held {
		addresses = append(addresses, blockNodeAddress(refKey, id))
	}
	links, err := heldBlockLinks(ctx, q, refKey, addresses, []string{TupleInDocument})
	if err != nil {
		return nil, err
	}
	document := Target{Kind: graphstore.KindArtifact, ID: refKey}
	joined := make(map[string]struct{}, len(links))
	for _, link := range links {
		if link.target == document {
			joined[link.block] = struct{}{}
		}
	}
	return joined, nil
}

// authoredCover is, beside each of blocks, the version's unique blocks with fits whether each
// one's address fits the store's key, whether the authored pass covers it: each requirement,
// check and plan task, and, where climb holds, each block the placement of those and of each
// decision climbs through (placeBlocks), from the block that holds it up to the document's top, so
// every part_of the write states names a node the store holds. A requirement, check or plan
// task also needs canonical facts for typed ancestors; the decision-only climb can stop at
// another decision or reading, whose node the existing typed pass owns.
func authoredCover(blocks []model.ArtifactBlock, fits []bool, climb bool) []bool {
	cover := make([]bool, len(blocks))
	var typed, decisions []int
	for position, block := range blocks {
		if !fits[position] {
			continue
		}
		switch {
		case slices.Contains(AcceptedBlockTypes, block.Type):
			cover[position] = true
			typed = append(typed, position)
		case block.Type == decisionType:
			decisions = append(decisions, position)
		}
	}
	if !climb || len(typed)+len(decisions) == 0 {
		return cover
	}
	placed, parents := placeBlocks(blocks, fits)
	parentAt := ParentPositions(len(blocks), placed, parents)
	// Typed chains climb first and reach the top, so a decision's climb may stop at any block they
	// covered; a typed chain climbed after a decision's would stop under that climb's break.
	for _, start := range typed {
		for above := parentAt[start]; above >= 0 && !cover[above]; above = parentAt[above] {
			cover[above] = true
		}
	}
	for _, start := range decisions {
		for above := parentAt[start]; above >= 0 && !cover[above]; above = parentAt[above] {
			if typ := blocks[above].Type; typ == decisionType || typ == readingType {
				break
			}
			cover[above] = true
		}
	}
	return cover
}

type authoredMember struct {
	id        string
	canonical bool
}

// Membership, not a projection row, selects previous nodes, including those an earlier
// binary indexed without canonical facts. Canonical survivors also need pointer cleanup
// when their authored type changes.
func authoredMembers(ctx context.Context, q store.Queryer, refKey string) ([]authoredMember, error) {
	rows, err := q.Query(ctx, `
		select substr(member.from_id, length($1) + 2), coalesce((
		    select t.asserted from graph_tuples t where t.from_kind = $2 and t.from_id = member.from_id
		      and t.kind = 'node_type' and t.to_kind = 'value' order by t.seq desc limit 1
		  ), false) from (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = 'artifact' and t.to_id = $1 and t.kind = '`+TupleInDocument+`'`)+`) member
		cross join lateral (
			select g.id from graph_nodes g
			where g.kind = $2 and g.id = member.from_id and g.state <> $3 and g.supertag = $4
			offset 0
		) node
		where member.asserted and member.from_kind = $2
	`, refKey, BlockNodeKind, graphstore.StateGone, BlockSupertag)
	if err != nil {
		return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
	}
	defer rows.Close()
	var members []authoredMember
	for rows.Next() {
		var member authoredMember
		if err := rows.Scan(&member.id, &member.canonical); err != nil {
			return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
		}
		if blockIDFits(refKey, member.id) {
			members = append(members, member)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the blocks of %s the authored pass wrote: %w", refKey, err)
	}
	slices.SortFunc(members, func(a, b authoredMember) int { return cmp.Compare(a.id, b.id) })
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
//   - the removal's retractions at each removed block, as the block index states them
//     (goneRetractions): every pointer tuple at it, unless the test hook leaves those out, and
//     the copied_from it states.
//
// The part_of placements are what a later plan of the document in the same transaction reads
// (Held). It writes no row, so the pass that indexes the document next inserts each row of a
// document that holds none afresh and states what that row projects again: a second assertion of
// the same relation, which changes no relation the store holds now. Where the document holds rows
// already, that pass reads the store's statement of it while it owes its block index (PlanBlocks).
func (d *DecisionIndexing) planAuthoredTuples(ctx context.Context, q store.Queryer, pass authoredPass, versionAt time.Time, version AuthoredVersion) error {
	writer := version.Record.Writer
	d.stated.Tuples = append(d.stated.Tuples, pass.tuples...)
	facts, complete, err := planBlockFacts(ctx, q, version.Record, versionAt, version.Blocks, pass.blocks, pass.fits, version.Omit)
	if err != nil {
		return err
	}
	d.stated.Tuples = append(d.stated.Tuples, facts...)
	d.completeFacts = complete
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
	removal, err := goneRetractions(ctx, q, pass.refKey, pass.gone, versionAt, writer)
	if err != nil {
		return fmt.Errorf("state the removal of the typed blocks version %d of %s no longer holds: %w", d.version, d.artifactID, err)
	}
	if version.Omit.GonePointers {
		removal = slices.DeleteFunc(removal, func(tuple graphstore.UncausedTuple) bool { return tuple.Kind != graphstore.TupleCopiedFrom })
	}
	d.stated.Tuples = append(d.stated.Tuples, removal...)
	return nil
}

// pointerLink is one relation out of a block of the document: the block, by id, the relation's
// kind, a pointer's being its attribute's name, and its far end.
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
func (p authoredPass) pointerLinks(ctx context.Context, q store.Queryer, versionAt time.Time, version AuthoredVersion) ([]graphstore.UncausedTuple, error) {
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
	held, err := heldBlockLinks(ctx, q, p.refKey, addresses, kinds)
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

// heldBlockLinks reads, in one statement through q, each relation of kinds the store asserts now
// out of the block nodes at addresses, of the document refKey names, read the way the store reads
// a current relation (graphstore.CurrentTupleRead): the pointers the authored pass reconciles
// (pointerLinks), the memberships it reads (heldMembers), and the links an index pass asserts again
// (unassertedLinks).
func heldBlockLinks(ctx context.Context, q store.Queryer, refKey string, addresses, kinds []string) ([]pointerLink, error) {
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
		return nil, fmt.Errorf("read the tuples of the blocks of %s: %w", refKey, err)
	}
	defer rows.Close()
	var held []pointerLink
	for rows.Next() {
		var link pointerLink
		if err := rows.Scan(&link.block, &link.kind, &link.target.Kind, &link.target.ID); err != nil {
			return nil, fmt.Errorf("read the tuples of the blocks of %s: %w", refKey, err)
		}
		held = append(held, link)
	}
	return held, rows.Err()
}
