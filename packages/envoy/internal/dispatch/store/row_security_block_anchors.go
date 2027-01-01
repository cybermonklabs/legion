//go:build testhooks

package store

import (
	"fmt"
	"strings"
)

var blockAnchorFunctions = []struct{ table, function string }{
	{"asks", "dispatch_ask_block_anchor_keys"},
	{"comments", "dispatch_comment_block_anchor_keys"},
}

const blockAnchorHeader = `-- PostgreSQL's jsonb operator ->> is not leakproof, so a policy keeps a request's condition on anchor->>'artifact_id'
-- out of asks_anchor_block_id_idx and comments_anchor_block_id_idx. Each function searches its index as the owner and
-- gives only the ids of the rows that the caller's policy admits.
`

// RowSecurityBlockAnchorSQL renders the owner-run functions that find the asks and comments anchored in a document's
// blocks for a request. The operator that reads an anchor's document is not leakproof, so a policy on the table takes
// the anchor index from any search that the request runs itself.
func RowSecurityBlockAnchorSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(blockAnchorHeader)
	for _, anchored := range blockAnchorFunctions {
		predicate, err := RowSecurityPredicate(classes, anchored.table, "t", requestRowViewer.forFewRows())
		if err != nil {
			return "", err
		}
		sql.WriteString(requestReadSQL(anchored.function, "document_id text", "text", "table (id uuid)", "", fmt.Sprintf(
			`  select t.id
    from public.%s t
   where t.anchor->>'artifact_id' = document_id
     and t.anchor->>'block_id' is not null
     and t.anchor->>'block_id' <> ''
     and (%s)`, anchored.table, predicate)))
	}
	return sql.String(), nil
}

// RowSecurityBlockAnchorDownSQL drops what RowSecurityBlockAnchorSQL creates.
func RowSecurityBlockAnchorDownSQL() string {
	var sql strings.Builder
	for _, anchored := range blockAnchorFunctions {
		fmt.Fprintf(&sql, "drop function public.%s(text);\n", anchored.function)
	}
	return sql.String()
}
