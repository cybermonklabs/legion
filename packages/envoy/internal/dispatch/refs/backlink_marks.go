package refs

import (
	"slices"
	"strings"
)

// The issue's backlink count is kept in the background: each statement that writes a relation the
// count reads (backlinkCountSQL for an issue) leaves a mark in its own transaction, and a worker
// counts again each issue a mark names, after the write has committed. Migrations
// 20261221090001 to 20261221090014, one for each relation of backlinkCountedRelations, make the
// marks with the functions of 20261221090000_issue_backlink_counts: on each relation, one
// statement trigger after each of insert, update and delete, which reads the statement's own
// transition rows alone and inserts at most one issue_backlink_marks row naming what those rows
// name, and one before truncate, which names every issue. A write so takes no lock a worker takes
// and waits for no count.
//
// A mark names the issues a changed row names itself, before and after the change, and the nodes
// it names that are no issue: a block that cites, a node whose visibility changed. The worker
// turns a node into the issues that cite it in its own snapshot, after the write committed, so a
// link another transaction adds at the same moment is never missed, as a lookup inside the
// writer's transaction could miss it.

// backlinkCountedRelation is one relation the issue's count reads: its name and the columns the
// count reads of it, sorted (counted). An update of the relation marks only the rows whose counted
// columns changed: a row whose old and new values of every counted column are the same names
// nothing, so an update of an issue's title or of a node's made_at leaves no mark, while a change
// of any counted column marks what both the old and the new row name.
type backlinkCountedRelation struct {
	name    string
	counted []string
}

// backlinkCountedRelations is every relation the issue's count reads, by name: the tables of its
// arms and of the three SQL functions it calls (block_ref_listed, block_pointer_targets and
// user_threads_login, which reads none). TestTriggerInventoryFromIssueStatement holds it to what
// the statement reads, as Postgres's own pg_depend rows of the statement name it.
var backlinkCountedRelations = backlinkCountedRelationsOf([]backlinkCountedRelation{
	{name: "artifacts", counted: []string{"id", "issue_key", "ref_key"}},
	{name: "block_refs", counted: []string{"artifact_id", "from_node", "kind", "node_address", "node_kind", "to_id", "to_kind", "to_types"}},
	{name: "document_blocks", counted: []string{"node_id", "type"}},
	{name: "graph_nodes", counted: []string{"attributes", "id", "kind", "made_by", "state", "visibility"}},
	{name: "graph_tuples", counted: []string{"asserted", "from_id", "from_kind", "kind", "seq", "to_id", "to_kind"}},
	{name: "issue_links", counted: []string{"issue_key", "kind", "target_key"}},
	{name: "issues", counted: []string{"key", "parent_key"}},
	{name: "refs", counted: []string{"from_id", "from_kind", "kind", "to_id", "to_kind"}},
})

// backlinkCountedRelationsOf is relations with the blocks table and the block refs table of each
// item kind (itemKinds), sorted by name: an item's blocks are read by the item's id, the block's
// id and its position, its block refs by the item's id, the block's id, the citing block's node
// and the far end.
func backlinkCountedRelationsOf(relations []backlinkCountedRelation) []backlinkCountedRelation {
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		relations = append(relations,
			backlinkCountedRelation{name: tables.blocks, counted: sortedColumns(tables.item, "block_id", "position")},
			backlinkCountedRelation{name: tables.refs, counted: sortedColumns(tables.item, "block_id", "from_node", "to_id", "to_kind")},
		)
	}
	slices.SortFunc(relations, func(a, b backlinkCountedRelation) int { return strings.Compare(a.name, b.name) })
	return relations
}

// sortedColumns is columns sorted, as backlinkCountedRelation holds its counted columns.
func sortedColumns(columns ...string) []string {
	slices.Sort(columns)
	return columns
}
