package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// LinkedBlocks reads the address, as id, of each block of a document that holds a link, and of each
// decision of it that says who decided. document and refKey are the document's id and address. A save that
// leaves the index of a large document to a later pass writes no row of document_blocks for a new decision,
// but it writes these links.
func LinkedBlocks(document, refKey string) string {
	return `select ` + refKey + ` || '#' || l.block_id as id from text_links l
		where l.from_kind = 'artifact' and l.from_id = ` + document + ` and l.block_id <> ''
		union
		select decided.from_id from (` + decidedBlocks(refKey) + `) decided`
}

// decidedBlocks reads who decided each decision of the document whose address is refKey. The document's
// blocks are read before their supertag is asked, because the planner can otherwise read each decision of
// the database through graph_nodes_supertag.
func decidedBlocks(refKey string) string {
	return `select decided.from_id, decided.kind, decided.to_kind, decided.to_id, decided.at, decided.legacy_source_seq
			from (
				select block_of_text.id, block_of_text.supertag, block_of_text.state from graph_nodes block_of_text
				where block_of_text.kind = '` + BlockNodeKind + `' and split_part(block_of_text.id, '#', 1) collate "C" = ` + refKey + `
				offset 0
			) g
			cross join lateral (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`,
		`t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = g.id and t.kind = '`+graphstore.TupleDecidedBy+`'`) + `) decided
			where g.supertag = '` + DecisionSupertag + `' and g.state <> '` + graphstore.StateGone + `' and decided.asserted`
}
