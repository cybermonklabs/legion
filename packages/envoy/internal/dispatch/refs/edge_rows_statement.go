package refs

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// edgeRowsStatement is readEdgeRows' statement for query, whose kind is one nodeKinds holds, and
// its arguments, as readEdgeRows' comment describes them: the rows the read lists, in the read's
// order. The three restrictions of the paged Referenced by list (Query.onlyEdges, Query.counted,
// Query.viewer) each add a condition over the rows' own columns, kind, other_kind and other_id,
// which Postgres pushes into every arm of graph_edges as it pushes to_kind and to_id; unset, the
// statement and its arguments are the whole read's, byte for byte.
func edgeRowsStatement(who model.Actor, query Query) (string, []any, error) {
	if query.viewer != nil && query.Direction != "in" {
		return "", nil, errors.New("read graph edges: the reader's access rule holds the sources of an in read alone")
	}
	kind := `'` + query.Kind + `'`
	args := []any{query.ID}
	// The node's id, and the id again as the uuid an item's or a document's blocks are keyed
	// by, for the reads that need it.
	id, blocks := "$1", "$2"
	document := query.Kind == "artifact"
	item, itemBlocks := itemRead(query)
	if itemBlocks || (query.Direction == "out" && document) {
		args = append(args, query.ID)
	}
	// The acting credential, bound once and named by every predicate this read renders.
	seen := "$" + strconv.Itoa(len(args)+1)
	args = append(args, VisibilityArg(who))
	var arms string
	switch {
	case query.Direction == "in":
		source := `not ` + heldByABlock("g")
		if document && query.WholeDocuments {
			// The document's citers, each by its own edges: a document's, an ask's, a comment's
			// or a message's blocks are listed by their item.
			source = `g.from_kind not in ` + blockNodeKinds
		}
		// The citer is the far end of an inbound edge, and the from side of an edge names an
		// artifact by its uuid (edgeFrom).
		from := edgeFrom("g")
		source += ` and ` + gatedEnd("g.from_kind", from, false, seen)
		own := source
		if itemBlocks {
			own += ` and not ` + repliesToABlockOf(repliesFrom(item), item, "g", blocks)
		}
		arms = `select g.kind, g.from_kind, ` + from + `, g.created_at, g.source_seq, null::text
			from graph_edges g where g.to_kind = ` + kind + ` and g.to_id = (select ` + id + `::text) and ` + own
		switch {
		case document:
			arms += `
			union all
			` + keyedBlockArm("block", documentBlockIDs(id), source+` and `+gatedKind("block", "g.to_id", seen))
			if query.WholeDocuments {
				// An ask's row holds its question's links alone, so the only edge from an ask
				// that cites the document in an option or in its answer is that part's.
				arms += `
			union all
			` + asksCitingTheDocument(id, seen)
			}
		case itemBlocks:
			arms += `
			union all
			` + keyedBlockArm(item.BlockKind(), itemBlockIDs(item, blocks), source+` and `+gatedKind(item.BlockKind(), "g.to_id", seen))
		}
	case query.Direction == "out" && document:
		// The document's own edges name it by its uuid, but the one the store states out of it
		// with no projection row behind it, which names it by its ref_key (edgeFrom), read through
		// that ref_key.
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text
			from graph_edges g where g.from_kind = ` + kind + ` and g.kind = '` + graphstore.TupleChangedByRun + `'
			and g.from_id = (select a.ref_key from artifacts a where a.id = ` + blocks + `::uuid)` +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq, b.from_node
			from block_refs b where b.artifact_id = ` + blocks + `::uuid and ` + blockRefListed("b", "b.to_id") +
			` and ` + gatedKind("block", "b.from_node", seen) + ` and ` + gatedEnd("b.to_kind", "b.to_id", true, seen)
	case query.Direction == "out" && itemBlocks:
		tables, _ := item.tables()
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, r.from_node
			from ` + itemBlockLinks(item) + `
			where r.` + tables.item + ` = ` + blocks + `::uuid and ` + itemBlockCurrent +
			` and ` + gatedKind(item.BlockKind(), "r.from_node", seen) + ` and ` + gatedEnd("r.to_kind", "r.to_id", true, seen)
	case query.Direction == "out":
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
	default:
		return "", nil, fmt.Errorf("reference direction %q must be in or out", query.Direction)
	}
	columns := `kind, other_kind, other_id, created_at, source_seq, at_block`
	if query.counted != nil {
		columns = `count(*)`
	}
	var sql strings.Builder
	sql.WriteString(`select ` + columns + ` from (` + arms + `)
		as e (kind, other_kind, other_id, created_at, source_seq, at_block) where true`)
	if len(query.Kinds) > 0 {
		args = append(args, query.Kinds)
		sql.WriteString(" and kind = any($" + strconv.Itoa(len(args)) + ")")
	}
	if len(query.ExcludeKinds) > 0 {
		args = append(args, query.ExcludeKinds)
		sql.WriteString(" and not (kind = any($" + strconv.Itoa(len(args)) + "))")
	}
	if foldsAnswers(query) {
		if query.Direction == "in" {
			sql.WriteString(" and not (kind = 'answers' and exists (select 1 from comments c where c.id::text = other_id and (c.reply_to::text = " + id)
			if itemBlocks {
				sql.WriteString(" or c.replies_to_block in " + itemBlockIDs(ItemComment, blocks))
			}
			sql.WriteString(")))")
		} else {
			sql.WriteString(` and not (kind = 'answers' and exists (
				select 1 from comments c where c.id::text = ` + id + ` and (c.reply_to::text = other_id or exists (
					select 1 from comment_blocks b where b.node_id = c.replies_to_block
					and b.comment_id::text = other_id and b.position is not null))))`)
		}
	}
	if query.Since != nil {
		args = append(args, *query.Since)
		sql.WriteString(" and source_seq > $" + strconv.Itoa(len(args)))
	}
	if query.Through != nil {
		args = append(args, *query.Through)
		sql.WriteString(" and source_seq <= $" + strconv.Itoa(len(args)))
	}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if query.counted != nil {
		sql.WriteString(" and (" + query.counted.condition(bind, seen) + ")")
	}
	if query.viewer != nil && !query.viewer.All {
		// other_kind and other_id are the source's kind and its id as the from side spells it
		// (edgeFrom): the access rule reads the same row the source's own loader reads.
		sql.WriteString(" and " + sourceReadable("e.other_kind", "e.other_id", bind(access.VisibilityArgument(*query.viewer))))
	}
	if len(query.onlyEdges) > 0 {
		// The restriction is the edges' kinds, their sources' kinds and their sources' ids, each
		// an array. Each column's test of its array is a condition on one column of e, which
		// Postgres pushes into every arm of graph_edges as it pushes to_kind and to_id, so each arm
		// reads only the rows of the sources named, by an index of its own where it has one, and an
		// arm whose literal kind no named edge has reads nothing. The test of the three together,
		// above the arms, keeps the named edges alone: each row's three columns are one text,
		// written with a space after the kind and after the source's kind, neither of which holds
		// one, and Postgres tests a text against an array of nine or more known values by a hash
		// of the array. A semi-join over the three arrays instead was planned as a nested loop over
		// every pair of a row and an edge named, the arms read as 8 rows: measured on a seed of
		// 8,160 links into an issue, 16 of the 22 ms of a batch of 300.
		kinds, fromKinds, fromIDs, named := make([]string, len(query.onlyEdges)), make([]string, len(query.onlyEdges)),
			make([]string, len(query.onlyEdges)), make([]string, len(query.onlyEdges))
		for index, edge := range query.onlyEdges {
			kinds[index], fromKinds[index], fromIDs[index] = edge.kind, edge.fromKind, edge.fromID
			named[index] = edge.kind + " " + edge.fromKind + " " + edge.fromID
		}
		sql.WriteString(" and kind = any(" + bind(kinds) + ") and other_kind = any(" + bind(fromKinds) + ") and other_id = any(" + bind(fromIDs) + ")" +
			" and kind || ' ' || other_kind || ' ' || other_id = any(" + bind(named) + ")")
		// It is planned with its values, under QueryExecModeDescribeExec, as loadBlockNodes'
		// arrays are (blockNodesAddressed): the plan a connection keeps for the statement reads an
		// array as one of unknown length. On the same seed the first page's two checks took 123 ms
		// under the plans the pool's connections kept, and 49 ms planned with their values, where
		// a batch of 32 runs in 1.2 ms beside about 6.5 ms of planning.
		args = append([]any{pgx.QueryExecModeDescribeExec}, args...)
	}
	if query.counted == nil {
		sql.WriteString(" order by created_at desc, kind, other_kind, other_id, at_block")
	}
	return sql.String(), args, nil
}
