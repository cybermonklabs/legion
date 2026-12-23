// Package censustest holds the columns of each table that projects the node and tuple store that
// the store states (ProjectedColumns). Three readers read it: the code-rule analyzer
// projectionwrites (internal/lint/projectionwrites) holds every write of the module's Go code
// that makes or unmakes a row of one of those tables or sets one of those columns to the store
// writer's call path, api's TestNoProjectionRowIsWrittenWithoutTheStore holds the migrations and
// the schema's stored functions and triggers to write no such row or column, and graphcensus's
// own test (TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds) holds the list to the
// census, so a column the census compares cannot be left out of it. It is an ordinary package
// rather than a _test.go file because Go cannot share test-only code across packages, and it
// imports nothing of graphcensus, so graphcensus's own tests can import it.
package censustest

// ProjectedColumns are the columns of each projected table that the store states, each with
// what states it. A row's existence and these columns are what the row's node and its tuples
// state - the node's address, when and by whom it was made, and each tuple's near end, kind, far
// end, time and legacy_source_seq - so an insert, a delete and an update that sets one of them
// restates the store, and the store writer's call path must hold it. Every other column - a
// comment's body and its resolution, a block's excerpt - restates nothing the store holds, so an
// update of one is listed with the call path it sits in and passes.
//
// The columns are keyed by their table, because one name says two things in two tables: a
// comment's artifact_id is the artifact that owns it, and a block's and a block link's is the
// document the block is a member of.
//
// The list is read off the writers of the tuples the rows project - graphstore.CommentFacts and
// graphstore.AuthorFacts for a comment, refs' membership, parentTuple and assertedLink for a
// block and its links, and graphcensus's backfill of each table - and written out here, since
// those writers build tuples from values and name no column a test could read. The census reads
// the same columns to hold each projection against the store (the row sides of graphcensus's
// projections), and every column of a projected table it reads must stand here (graphcensus's
// TestEveryColumnTheCensusComparesIsOneTheProjectionScanHolds), so a column the census compares
// cannot be left out of this list.
var ProjectedColumns = map[string]map[string]string{
	"comments": {
		"id":           "the comment's node, as its address",
		"node_kind":    "the row's node",
		"node_address": "the row's node",
		"created_at":   "the comment's node, as its made_at, and its tuples, as their time",
		"author":       "the comment's authored_by tuple, and its node, as its made_by",
		"anchor":       "the comment's anchored_to tuple",
		"artifact_id":  "the comment's owned_by tuple",
		"issue_key":    "the comment's tuples, as the event that is their cause",
	},
	"document_blocks": {
		"node_kind":       "the row's node",
		"node_address":    "the row's node",
		"node_id":         "the block's node, as its address",
		"block_id":        "the block's node, as its address",
		"artifact_id":     "the block's node, as its address, and its in_document tuple",
		"parent_block_id": "the block's part_of tuple",
		"created_at":      "the block's in_document tuple, as its time",
		"changed_version": "the block's in_document, visibility and state tuples, as the event that is their cause",
	},
	"block_refs": {
		"node_kind":    "the row's node",
		"node_address": "the row's node",
		"artifact_id":  "the link's tuple, as the block it is out of",
		"block_id":     "the link's tuple, as the block it is out of",
		"from_node":    "the link's tuple, as the block it is out of",
		"kind":         "the link's tuple, as its kind",
		"to_kind":      "the link's tuple, as its far end",
		"to_id":        "the link's tuple, as its far end",
		"created_at":   "the link's tuple, as its time",
		"source_seq":   "the link's tuple, as its legacy_source_seq",
	},
}
