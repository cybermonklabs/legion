package refs

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// DocumentBandSQL is the band of the artifacts row aliased alias as one character of SQL text, the
// one statement of which document plays which part that the block index ranks by and the census
// reads the ranks back against: an issue's tree artifact is the issue room's own fragment; an
// issue's primary document is its spec; an issue's markdown document whose role is Verification or
// plan, or that holds no role and carries that role's slug (a row a rolling deploy left with none,
// or one the issue room's conversion cleared), is that document; and every other document - an
// upload, a project's document - stands in the last band. DocumentBand is the same rule over the
// fields of a row a transaction has queued and not written, which no statement reads yet.
func DocumentBandSQL(alias string) string {
	a := alias + "."
	role := func(role, slug string) string {
		return `(` + a + `role = '` + role + `' or (` + a + `role is null and ` + a + `slug = '` + slug + `'))`
	}
	return `(case when ` + a + `issue_key is not null and ` + model.IssueTreeSQL(alias) + ` then '` + string(RankBandTree) + `'
		when ` + a + `issue_key is null or ` + a + `kind <> 'doc' then '` + string(RankBandOther) + `'
		when ` + a + `is_primary then '` + string(RankBandSpec) + `'
		when ` + role(model.ArtifactRoleVerification, model.ArtifactSlugVerification) + ` then '` + string(RankBandVerification) + `'
		when ` + role(model.ArtifactRolePlan, model.ArtifactSlugPlan) + ` then '` + string(RankBandPlan) + `'
		else '` + string(RankBandOther) + `' end)`
}

// DocumentBand is DocumentBandSQL over an artifacts row's issue_key, kind, is_primary, role and
// slug, nil for a null issue_key or role: the band of a document whose row the writing transaction
// has queued (docs' indexedVersionOf, refs.DocumentAddress's Band).
func DocumentBand(issueKey *string, kind string, primary bool, role *string, slug string) byte {
	holds := func(want, wantSlug string) bool {
		return role != nil && *role == want || role == nil && slug == wantSlug
	}
	switch {
	case issueKey != nil && kind == "tree":
		return RankBandTree
	case issueKey == nil || kind != "doc":
		return RankBandOther
	case primary:
		return RankBandSpec
	case holds(model.ArtifactRoleVerification, model.ArtifactSlugVerification):
		return RankBandVerification
	case holds(model.ArtifactRolePlan, model.ArtifactSlugPlan):
		return RankBandPlan
	}
	return RankBandOther
}

// DocumentTopSQL is the far end a top-level block of the document of the artifacts row aliased
// alias hangs under, written kind:id as the census writes a link (IndexedVersion.top): the
// issue's node for a document of a band other than RankBandOther, which only an issue's document
// takes, and the document's own node for every other.
func DocumentTopSQL(alias string) string {
	return `(case when ` + DocumentBandSQL(alias) + ` <> '` + string(RankBandOther) + `' then '` + graphstore.KindIssue + `:' || ` +
		alias + `.issue_key else '` + graphstore.KindArtifact + `:' || ` + alias + `.ref_key end)`
}

// BlockDocumentSQL is the document the document_blocks row aliased alias is a block of, as SQL
// text answering a uuid: the document its issue_room_blocks row names, for a block of an issue room
// (a row keyed by the room's tree artifact, whose fragment's document that row records: T12a of
// the issue-tree plan), else the row's own artifact_id. Every reader that takes a row's
// artifact as the block's document - to find its role, issue, slug or live blocks, or to map the
// version it records to that document's versions, their times and events, its indexed versions
// or its keeps - takes it from here, and keys a version by this document and the number: a
// room's rows carry each document's own version numbers under one key. A block's node address,
// and every pointer at it, keep the row's own artifact.
func BlockDocumentSQL(alias string) string {
	return BlockDocumentOrSQL(alias, alias+".artifact_id")
}

// BlockDocumentOrSQL is BlockDocumentSQL with fallback, SQL text answering a uuid, in place of the
// row's own artifact where no issue_room_blocks row names the block (graphstore.RoomBlockRowSQL):
// a reader that found a block's node in a document of an issue room before the room's block index
// reached it - a document that owes that index, whose typed nodes the typed-node pass placed in it
// (PlanDecisionNodes) - passes that document, which is the only record of it, and the row's own
// artifact after it.
func BlockDocumentOrSQL(alias, fallback string) string {
	return `coalesce(` + graphstore.RoomBlockRowSQL(alias+".artifact_id", alias+".block_id") + `, ` + fallback + `)`
}

// retiredDocumentSQL is true while the document the uuid SQL expression document names is retired
// (artifact_retirements), and false for a null document. Over the document of a block of an issue
// room (graphstore.RoomBlockRowSQL, RoomBlockDocumentSQL), which is null for a block of no room, it
// is true of a block of a retired document of the room: that document's fragment leaves the room's
// layout (docs' roomLayoutSQL), and the room's passes keep its blocks as its retirement left them
// (BlockIndexing.retained).
func retiredDocumentSQL(document string) string {
	return `exists (select 1 from artifact_retirements retired where retired.artifact_id = ` + document + `)`
}

// RoomBlockDocumentSQL is the document whose fragment of the issue room under the tree artifact
// tree (SQL text answering a uuid) holds, or last held, the block block (SQL text), as SQL text
// answering a uuid, null where none is on record: the document its issue_room_blocks row names
// (graphstore.RoomBlockRowSQL) while the room holds the block, else, for a block a version dropped
// from the room, whose row went with it, the document the last asserted in_document of its node,
// `<tree ref_key>#<block>`, names, since the block index states a block's membership of each
// document it moves into and retracts none when the block is dropped. An artifact that is no
// issue's tree holds no record here. Every reader that takes the document of a room's block that
// may have left the room - an ask's block (AskBlockDocumentSQL), a block a write's event names
// (CountedChanges) - takes it from here.
func RoomBlockDocumentSQL(tree, block string) string {
	// The node's address is read first, behind a fence, and the tuples are read in a lateral keyed
	// on it, so they are probed on the node (from_id) and never scanned by kind. An in_document
	// always runs to an artifact (the join below reads it), so the probe names no to_kind, which
	// would lead the planner to the inbound indexes. The newest tuple is the latest by at, then by
	// seq, the order the store reads a node's standing tuples by (graphstore's heads, the as-of
	// reads): graph_tuples_as_of_out serves it on the node's key with no sort, where an order by
	// seq alone has no index of a relation's tuples on that key to read.
	return `coalesce(` + graphstore.RoomBlockRowSQL(tree, block) + `,
		(select stood.id
		 from (select room_tree.ref_key || '#' || ` + block + ` as address from artifacts room_tree
		       where room_tree.id = ` + tree + ` and ` + model.IssueTreeSQL("room_tree") + ` offset 0) node
		 cross join lateral (
		   select stood_in.to_id from graph_tuples stood_in
		   where stood_in.from_kind = '` + BlockNodeKind + `' and stood_in.from_id = node.address
		     and stood_in.kind = '` + TupleInDocument + `' and stood_in.asserted
		   order by stood_in.at desc, stood_in.seq desc limit 1
		 ) stood_in
		 join artifacts stood on stood.ref_key = stood_in.to_id))`
}

// DocumentRoomBlocksSQL is true of the document_blocks row aliased alias while it is a block of
// the document whose uuid the SQL expression document names, read where the block index keys it:
// a row of the room that document is edited in (DocumentRoomSQL) whose document is that one
// (BlockDocumentSQL), the document's own rows where it is its own room. Every reader that takes a
// document's id and reads its block rows reads them through it, never by the document's own id:
// an issue born converted keeps its documents' rows under its tree artifact.
func DocumentRoomBlocksSQL(alias, document string) string {
	return alias + `.artifact_id = ` + DocumentRoomSQL(document) + ` and ` + BlockDocumentSQL(alias) + ` = ` + document
}

// AskBlockDocumentSQL is the document holding the block of the ask aliased alias, as SQL text
// answering a uuid: an ask of an issue room is keyed by the room's tree artifact (its
// block_artifact_id), and its block is in the document whose fragment the room records it in
// (RoomBlockDocumentSQL: its issue_room_blocks row, a block past text.MaxBlockIDBytes included, or
// for a block gone from the room its node's last in_document); every other ask's block is in its
// block_artifact_id. Every reader that takes an ask's block document - to show it, to look a
// document's asks up, or to write into the fragment holding the block - takes it from here, and
// looks a document's asks up under that document's room (DocumentRoomSQL).
func AskBlockDocumentSQL(alias string) string {
	return `coalesce(` + RoomBlockDocumentSQL(alias+".block_artifact_id", alias+".block_id") + `, ` + alias + `.block_artifact_id)`
}

// AskBlockDocumentAtCutSQL is AskBlockDocumentSQL in a statement bound at a cut (asof.Bind), as
// SQL text answering a uuid: the block_artifact_id the asks shadow gives the ask aliased alias,
// and null for an ask keyed by an issue room's tree artifact, the tree's row in the artifacts
// shadow marked by its issue_trees row (model.IssueTreeSQL). Which document of the room held such
// an ask's block at the cut no record gives: the room's block index (issue_room_blocks) records
// only where the block stands now, and the in_document tuples are the store's now. So a read at a
// cut names no document for such an ask (api's askFieldsAtTheCut leaves block_artifact out), and
// it reads no issue_room_blocks row. Every other ask's block is in its block_artifact_id, which a
// payload that hydrated it gives as its writer read it, as AskBlockDocumentSQL answers it there.
func AskBlockDocumentAtCutSQL(alias string) string {
	return `(case when exists (select 1 from artifacts room_tree where room_tree.id = ` + alias + `.block_artifact_id and ` +
		model.IssueTreeSQL("room_tree") + `) then null else ` + alias + `.block_artifact_id end)`
}

// AsksOfDocumentSQL is true of the ask aliased alias while its block is in the document the uuid
// SQL expression document names: an ask keyed by the room that document is edited in
// (DocumentRoomSQL) whose block that document holds (AskBlockDocumentSQL). Every read of a
// document's asks by the document's id reads them so, for a document of an issue room and for one
// that is its own room alike; a room's settlement, which reconciles every fragment at once, reads
// its room's asks by the room's key.
func AsksOfDocumentSQL(alias, document string) string {
	return `(` + alias + `.block_artifact_id = ` + DocumentRoomSQL(document) + ` and ` + AskBlockDocumentSQL(alias) + ` = ` + document + `)`
}

// CheckResultsOfDocumentSQL is true of the check_results row aliased alias while it is a result of
// a check of the document the uuid SQL expression document names: a row keyed by that document,
// which a document that is its own room, and every result recorded before the issue room, holds;
// or a row keyed by the room that document is edited in (DocumentRoomSQL), the tree artifact of an
// issue room, whose block that document holds or last held (RoomBlockDocumentSQL). A result's row
// is keyed by the artifact its check's document_blocks row is keyed by (T11 of the issue-tree plan),
// so every read of a document's results by the document's id reads them so, never by the row's key
// alone.
func CheckResultsOfDocumentSQL(alias, document string) string {
	return `(` + alias + `.check_artifact_id = ` + document + ` or (` + alias + `.check_artifact_id = ` + DocumentRoomSQL(document) +
		` and ` + RoomBlockDocumentSQL(alias+".check_artifact_id", alias+".check_block_id") + ` = ` + document + `))`
}

// CheckResultsOfDocumentAtCutSQL is CheckResultsOfDocumentSQL in a statement bound at a cut
// (asof.Bind): a row keyed by the document the uuid SQL expression document names, or by the room
// that document is edited in at the cut (DocumentRoomSQL, whose room the artifacts shadow gives),
// whichever document of the room holds the row's check block. Which document of the room held a
// block at the cut no record gives (the room's block index records only where a block stands
// now), so the read selects the room's results by no placement and reads no issue_room_blocks
// row. Its reader keeps the results of the checks of the document's version at the cut alone, by
// their block ids, which are unique across a room (api's readIssueChecks): a check block that
// version holds was in the document at the cut, wherever it stands now.
func CheckResultsOfDocumentAtCutSQL(alias, document string) string {
	return `(` + alias + `.check_artifact_id = ` + document + ` or ` + alias + `.check_artifact_id = ` + DocumentRoomSQL(document) + `)`
}

// DocumentRoomTextsAtCutSQL is DocumentRoomTextsSQL in a statement bound at a cut (asof.Bind):
// a document_block_texts row aliased alias under the document document names or under the room it
// is edited in at the cut (blockTextOwners), whichever document of the room holds the row's block.
// Which document of the room held a block at the cut no record gives, so the read tests no
// placement and reads no issue_room_blocks row. Its reader names the blocks by id, the blocks a
// window of the document covers (api's searchPageAndTailReading), and block ids are unique across
// a room, so a row under the room of a block that the reader names is that block's.
func DocumentRoomTextsAtCutSQL(alias, document string) string {
	return alias + `.artifact_id = any(` + blockTextOwners(document) + `)`
}

// AsksOfFragmentBlocksSQL is true of the ask aliased alias while it is the ask of one of the
// blocks under the ids the text[] SQL expression blocks names, read off the document's own
// fragment (its live tree or one of its versions), in the room the document the uuid SQL
// expression document names is edited in (DocumentRoomSQL). Block ids are unique across a room,
// so the room and the fragment's own ids name the document's asks whether or not the room's index
// holds those blocks yet, which AsksOfDocumentSQL reads.
func AsksOfFragmentBlocksSQL(alias, document, blocks string) string {
	return `(` + alias + `.block_artifact_id = ` + DocumentRoomSQL(document) + ` and ` + alias + `.block_id = any(` + blocks + `))`
}

// DocumentRoomSQL is the room the document whose id the uuid SQL expression document names is
// edited in, as SQL text answering a uuid: its document_rooms row's room, for a document converted
// into its issue's room, else the document itself. It is the one SQL of that resolution: docs'
// roomOf (DocumentRoomOfStatement) reads it, as every statement that needs a document's room
// beside its other work does. The row is read beside its room's artifacts row: the room's foreign
// key holds that row whenever the document_rooms row stands, so a read of the present answers what
// the row alone answers, and a read at a cut, whose artifacts are the shadow, reads the row only
// where the room, the issue's tree artifact, stood at the cut. A conversion after the cut writes
// the tree and the rows of the documents it joins in one transaction (docs' writeTree and
// joinDocuments), so a document converted after the cut is its own room at the cut, as it was then
// (asof.CutReadTables, document_rooms).
func DocumentRoomSQL(document string) string {
	return `coalesce((select moved.room from document_rooms moved join artifacts moved_room on moved_room.id = moved.room where moved.artifact_id = ` +
		document + `), ` + document + `)`
}

// DecisionsQuerySQL is true of the artifacts row aliased alias while it is its issue's decisions
// query node (docs' PlanDecisionsQuery): a document whose node is a
// query node of query `decisions` (graphstore.QueryNode) and which no document_rooms row joins to
// an issue room, whose versions render that query. No fragment of any room holds it, so no socket
// opens on it (docs.Service.ServeHTTP), no upload or edit writes it (api's decisionsQueryRefusal),
// and it is no backlink of its issue (IssueOwnArtifactSQL). It is the one SQL of that test, kept in
// refs, which docs and api both import, so that every reader of it reads this one. Its probe of
// document_rooms ends in `offset 0`, which keeps it a probe of that table's key per row: without
// it Postgres may read the probe as a hashed subplan over the whole table, as the issue's backlink
// count did under its generic plan once its attached_to arms bound no predicate of their own
// (TestBacklinkCountStatementReadsEveryArmThroughAnIndex).
func DecisionsQuerySQL(alias string) string {
	return `(` + alias + `.kind = 'doc' and not exists (select 1 from document_rooms moved where moved.artifact_id = ` + alias + `.id offset 0)
		and exists (select 1 from graph_nodes node where ` + graphstore.QueryNodeSQL(`node`, alias) + `
		            and node.attributes->>'` + graphstore.AttributeQuery + `' = '` + graphstore.QueryDecisions + `'))`
}

// ResolvedBlockSQL is the node a block far end of a reference resolves to, as SQL text answering a
// node id, null where it resolves to none; address is the far end, a text SQL expression holding
// a node id (text.TargetID). The one resolution is block_moved_to's (migration
// 20261118165901_issue_tree_block_moved_to_room, T17 of the issue-tree plan): the address's current
// moved_to tuple first, followed hop by hop, then the room its document's document_rooms row
// names, then the address itself. A probe in front of it answers an address a document_blocks row
// holds where no moved_to tuple runs from it and its document has no room, which is what the
// function answers there, so a block that stands in a document that is its own room costs three
// index probes and no call of the function, and a statement reading it reaches document_blocks
// through document_blocks_node_id. Every statement that resolves a far end reads it from here
// (BlockLinks, Closure, BlockTargets, ResolveFarEnds), and graphstore.MovedTo calls the function
// alone.
func ResolvedBlockSQL(address string) string {
	return `coalesce((select held.node_id from document_blocks held
		where held.node_id = ` + address + `
		  and not exists (select 1 from document_rooms room where room.artifact_id = held.artifact_id)
		  and not exists (select 1 from graph_tuples moved where moved.from_kind = '` + BlockNodeKind + `'
		    and moved.from_id = ` + address + ` and moved.kind = '` + graphstore.TupleMovedTo + `')
		limit 1), block_moved_to(` + address + `))`
}

// UnheldBlockSQL is the node address a block far end names without asking for a row, as SQL text
// answering a node id, null where its moved_to tuples run in a cycle or past their bound: the
// address its current moved_to tuples reach (block_address_walk), the same block id in the room
// its document's document_rooms row names where the document has one (block_room_address), the
// two steps ResolvedBlockSQL takes before it asks for a document_blocks row. It is where a far end
// whose block a version deleted stood: the block index's writer keeps a pointer at such a block
// there (resolvePointerPairs), and a reader naming the node of a block no current version holds
// reads it through NamedBlockSQL.
func UnheldBlockSQL(address string) string {
	return `(select coalesce(block_room_address(walked.reached), walked.reached)
		from (select block_address_walk(` + address + `) as reached) walked)`
}

// NamedBlockSQL is the node a block far end names whether or not a block stands there, as SQL
// text answering a node id: the node it resolves to (ResolvedBlockSQL) where one does, else the
// address the resolution's two steps name without asking for a row (UnheldBlockSQL), else the far
// end itself. So the address of a block a version deleted from a document converted into its
// issue's room names the room's node the block stood at, whose state and facts the store still
// holds, as the address of such a block of a document that is its own room names its own node.
func NamedBlockSQL(address string) string {
	return `coalesce(` + ResolvedBlockSQL(address) + `, ` + UnheldBlockSQL(address) + `, ` + address + `)`
}

// NamedBlock is the node one block far end names (NamedBlockSQL), read in one statement that
// calls block_moved_to alone where NamedBlockSQL probes document_blocks first, as
// graphstore.MovedTo reads one address: the probe answers what the function answers, and is
// there for a statement over many far ends.
func NamedBlock(ctx context.Context, q Queryer, address string) (string, error) {
	var node string
	if err := q.QueryRow(ctx, `select coalesce(block_moved_to($1::text), `+UnheldBlockSQL("$1::text")+`, $1::text)`,
		address).Scan(&node); err != nil {
		return "", fmt.Errorf("read the node %s names: %w", address, err)
	}
	return node, nil
}

// ResolveFarEnds reads, in one statement, the node each of addresses (block far ends, node ids)
// resolves to (ResolvedBlockSQL), keyed by the address, for each that resolves to another node
// than itself: an address that resolves to itself or to no block is absent. It answers no reader:
// a read whose answer a reader is shown resolves through ReadableFarEnds.
func ResolveFarEnds(ctx context.Context, q Queryer, addresses []string) (map[string]string, error) {
	return resolveFarEnds(ctx, q, nil, addresses)
}

// ReadableFarEnds is ResolveFarEnds for the reader who: an address resolves only to a node who may
// see, its statement binding the block predicate of the registry's (VisibleKind) over the node it
// resolves to, so a block the reader may not see is not reached through an address that moved to
// it or through its document's room, and the address stays as written, naming what it names for
// that reader.
func ReadableFarEnds(ctx context.Context, q Queryer, who model.Actor, addresses []string) (map[string]string, error) {
	return resolveFarEnds(ctx, q, &who, addresses)
}

// resolveFarEnds is ResolveFarEnds for who, or for no reader where who is nil.
func resolveFarEnds(ctx context.Context, q Queryer, who *model.Actor, addresses []string) (map[string]string, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	var args queryArgs
	list := args.param(addresses)
	query := `
		select p.address, resolved.node_id
		from unnest(` + list + `::text[]) as p (address)
		cross join lateral (select ` + ResolvedBlockSQL("p.address") + ` as node_id) resolved
		where resolved.node_id <> p.address` + args.andVisible(who, BlockNodeKind, "resolved.node_id")
	rows, err := q.Query(ctx, query, args.values...)
	if err != nil {
		return nil, fmt.Errorf("resolve the far ends %v: %w", addresses, err)
	}
	defer rows.Close()
	resolved := make(map[string]string)
	for rows.Next() {
		var address, node string
		if err := rows.Scan(&address, &node); err != nil {
			return nil, fmt.Errorf("scan a resolved far end: %w", err)
		}
		resolved[address] = node
	}
	return resolved, rows.Err()
}

// MovedRoomBlockSQL is true of the block block (SQL text) of the artifact artifact (SQL text
// answering a uuid) while that artifact is an issue's tree and the block's node has stood in more
// than one document of its room: its in_document tuples, asserted at any time, name more than one
// (a block cut from one fragment and pasted into another, T12a of the issue-tree plan).
// Such a block's document_block_texts rows are keyed by the tree and each records a version of
// the document that held the block when its pass wrote it, and no row names that document, so
// which document's version a row records is known of no row: the version that first held the
// block cannot be read off them (blockFirstVersion). A block of any other artifact never changes
// document and is never one.
func MovedRoomBlockSQL(artifact, block string) string {
	return `(select count(distinct moved.to_id) > 1 from artifacts moved_tree
		join graph_tuples moved on moved.from_kind = '` + BlockNodeKind + `' and moved.from_id = moved_tree.ref_key || '#' || ` + block + `
		  and moved.kind = '` + TupleInDocument + `' and moved.asserted
		where moved_tree.id = ` + artifact + ` and ` + model.IssueTreeSQL("moved_tree") + `)`
}
