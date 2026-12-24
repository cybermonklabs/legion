package refs

import (
	"slices"
	"strings"
)

type backlinkCountedRelation struct {
	name    string
	counted []string
}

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

func sortedColumns(columns ...string) []string {
	slices.Sort(columns)
	return columns
}
