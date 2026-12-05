package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// NodeSearchBlockSQL is the block id of the node a node_search row names, alias the row: the part
// of its address after the first '#', since a ref_key holds none (migration 0121).
func NodeSearchBlockSQL(alias string) string {
	return `substr(` + alias + `.node_address, strpos(` + alias + `.node_address, '#') + 1)`
}

// NodeSearchOwnerSQL is the owner part of the address of node_search row alias: the ref_key before
// the first '#', the room's tree artifact's for a block of an issue room and the document's own
// for a document that is its own room (migration 20261125160000_issue_tree_node_search).
func NodeSearchOwnerSQL(alias string) string {
	return `split_part(` + alias + `.node_address, '#', 1)`
}

// NodeSearchOwnerFilterSQL is true of the artifacts row aliased owner when its ref_key can be
// the owner part of a block node the reader answers: an issue room (model.IssueTreeSQL), or a
// doc that docs, an SQL condition over owner, admits, and not a document converted into its
// issue's room (document_rooms), whose own ref_key is the old owner's address, which this build's
// search reads none of (R17 of the issue-tree spec).
//
// The reader joins each matched node_search row to artifacts on owner.ref_key = NodeSearchOwnerSQL
// through the unique index artifacts_ref_key_key and filters the probed row here, rather than
// materializing every eligible artifact first (which read artifacts whole with no index condition,
// refused by TestEverySearchStatementReadsEachGrowingTableThroughAnIndex). Its document_rooms
// check ends in `offset 0`, as DecisionsQuerySQL's does, so Postgres keeps it a keyed probe of
// document_rooms_pkey rather than hashing the table. docs may narrow the docs by a column of the
// document itself, because a node whose owner is a doc is a block of that doc
// (NodeSearchDocumentSQL), so the reader applies the same condition to the node's document again
// and no row moves. A tree is never narrowed here: its nodes are blocks of the documents of its
// fragments, which only the reader's own test of the document decides.
func NodeSearchOwnerFilterSQL(owner, docs string) string {
	return `((` + model.IssueTreeSQL(owner) + ` or (` + owner + `.kind = 'doc' and (` + docs + `)))
		  and not exists (select 1 from document_rooms moved where moved.artifact_id = ` + owner + `.id offset 0))`
}

// NodeSearchDocumentSQL is the document of node_search row alias whose owner is the artifacts row
// owner that passed NodeSearchOwnerFilterSQL, as SQL text answering a uuid: for a node of an
// issue room (whose stored artifacts.kind is 'file', the only 'file' row NodeSearchOwnerFilterSQL
// admits, since model.IssueTreeSQL already tested issue_trees on it), the document whose fragment
// of the room holds the block (graphstore.RoomBlockRowSQL), and the tree itself for a block of
// the room's own fragment; for a doc owner, the owner. issue_room_blocks keys a row only by a
// tree artifact (migration 20261117045607_issue_tree_rooms: one row per document_blocks row of an
// issue's tree artifact; its writers, refs' queueRoomBlocks and planRoomTypedBlocks, both key by
// the room's tree), so for an owner of another kind RoomBlockRowSQL answers null and the owner is
// the document, which the case answers without the probe and without the block_id_key digest the
// probe computes for every node it reads.
//
// Search uses this to answer the document of a matching block. The related and duplicate checks
// read document rows directly and need no block-owner resolution.
func NodeSearchDocumentSQL(alias, owner string) string {
	return `coalesce(case when ` + owner + `.kind = 'file' then ` +
		graphstore.RoomBlockRowSQL(owner+".id", NodeSearchBlockSQL(alias)) + ` end, ` + owner + `.id)`
}

// SearchVisibilityJoin joins a search candidate's artifact address, then joins only a node that
// the registry hides from the acting credential. The caller keeps candidates with no such row.
// This is VisibleEnd's test over search's non-standing kinds: a missing node or a null visibility
// test never hides a candidate. An anti-join lets Postgres choose between indexed lookups for
// small result sets and filtering many candidates together for a broadly matching query.
func SearchVisibilityJoin(kind, id, param string) string {
	visible := VisibilityMarker + `every kind */` + visibleHeldRow("hidden", authorIsOfRow("hidden", param))
	return `
  left join artifacts visible_artifact on ` + kind + ` = 'document' and visible_artifact.id::text = ` + id + `
  left join graph_nodes hidden
    on hidden.kind = case ` + kind + ` when 'document' then 'artifact' else ` + kind + ` end
   and hidden.id = case ` + kind + ` when 'document' then visible_artifact.ref_key else ` + id + ` end
   and not (` + visible + `)`
}
