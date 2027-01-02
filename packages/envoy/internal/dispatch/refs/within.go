package refs

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WithinKinds are the edge kinds a read with Query.Within takes: a risk's pointer at the check that
// covers it, and the place of a lens or of a constraint. The place of a block in its document is a
// part_of in graph_edges too, and such a read leaves it out: it is the issue's own content and no
// link into it. placedTuple says the same in the words of the index graph_tuples_placed_in, which
// serves no other words, with placedSources for what is placed by a part_of.
var WithinKinds = []string{graphstore.TuplePreventedBy, graphstore.TuplePartOf}

var placedSources = []string{graphstore.KindLens, graphstore.KindConstraint}

var placedTuple = `t.to_kind <> '` + graphstore.KindValue + `' and (t.kind = '` + graphstore.TuplePreventedBy + `' or t.kind = '` + graphstore.TuplePartOf +
	`' and t.from_kind in (` + store.QuoteLiterals(placedSources) + `))`

func placedTuples(end string) string {
	return graphstore.CurrentTupleRead(`t.to_kind, t.to_id collate "C", t.kind, t.from_kind, t.from_id`,
		`t.kind, t.from_kind, t.from_id, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`,
		placedTuple+` and t.kind = any($3) and `+end)
}

func placedInRange(kinds, low, high string) string {
	return placedTuples(`t.to_kind in (` + kinds + `) and t.to_id collate "C" >= ` + low + ` and t.to_id collate "C" < ` + high)
}

func edgesWithinStatement(who model.Actor, argument []byte, query Query) (string, []any) {
	args := []any{query.ID, VisibilityArg(who), query.Kinds}
	const seen = "$2"
	ends := []string{
		placedTuples(`t.to_kind = 'issue' and t.to_id collate "C" = $1::text`),
		placedInRange(`'artifact', 'block'`, `$1::text || '/'`, `$1::text || '0'`),
	}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		stored, _ := EndsAt(string(item), "")
		for _, kind := range stored {
			low, high := nodeIDBounds(`'` + kind + `/' || x.id::text`)
			ends = append(ends,
				placedTuples(`t.to_kind = '`+kind+`' and t.to_id collate "C" = any (array(
				select x.id::text from `+tables.items+` x where x.issue_key = $1::text))`),
				`select placed.* from `+tables.items+` x cross join lateral (`+
					placedInRange(`'`+ItemKind(kind).BlockKind()+`'`, store.SearchValue(low), store.SearchValue(high))+`
				offset 0) placed where x.issue_key = $1::text`)
		}
	}
	for index, end := range ends {
		ends[index] = `(` + end + `)`
	}
	var sql strings.Builder
	sql.WriteString(`select ` + EdgesTag + ` e.kind, e.from_kind, e.from_id, e.at, e.legacy_source_seq, e.to_kind, e.to_id
		from (select p.kind, p.from_kind, p.from_id, p.at, p.legacy_source_seq, p.asserted, ` + movedPostPlace("p") + ` from (` + strings.Join(ends, `
			union all
			`) + `) p) e
		where e.asserted
		  and ` + liveNode(`e.from_kind`, `e.from_id`, gatedEnd(`e.from_kind`, `e.from_id`, false, seen)) + `
		  and ` + gatedEnd(`e.to_kind`, `e.to_id`, true, seen))
	if argument != nil {
		viewer := boundOnce(binder(&args), argument)
		sql.WriteString(` and ` + sourceReadable(`e.from_kind`, `e.from_id`, false, viewer) +
			` and ` + sourceReadable(`e.to_kind`, `e.to_id`, true, viewer))
	}
	if query.Since != nil {
		args = append(args, *query.Since)
		sql.WriteString(` and e.legacy_source_seq > $` + strconv.Itoa(len(args)))
	}
	if query.Through != nil {
		args = append(args, *query.Through)
		sql.WriteString(` and e.legacy_source_seq <= $` + strconv.Itoa(len(args)))
	}
	sql.WriteString(` order by e.at desc, e.kind, e.from_kind, e.from_id, e.to_kind, e.to_id`)
	return sql.String(), args
}

// movedPostPlace is, as to_kind and to_id, the node that the stored end of the row alias reaches, as MovedPostTarget names it: a
// link that an older build placed on a message, or on a block of one, ends at the comment of the same id, or at its block.
func movedPostPlace(alias string) string {
	return `case ` + alias + `.to_kind when '` + string(ItemMessage) + `' then '` + string(ItemComment) + `'
			when '` + ItemMessage.BlockKind() + `' then '` + ItemComment.BlockKind() + `' else ` + alias + `.to_kind end as to_kind,
		case ` + alias + `.to_kind when '` + ItemMessage.BlockKind() + `'
			then '` + string(ItemComment) + `/' || substr(` + alias + `.to_id, 9) else ` + alias + `.to_id end as to_id`
}

type placedRow struct {
	edgeRow
	atKind, atID string
}

func edgesWithin(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]resolvedEdge, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	statement, args := edgesWithinStatement(who, argument, query)
	var placed []placedRow
	if err := sendEdgeRead(ctx, q, statement, args, false, func(rows pgx.Rows) error {
		placed, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (placedRow, error) {
			var edge placedRow
			err := row.Scan(&edge.kind, &edge.otherKind, &edge.otherID, &edge.createdAt, &edge.sourceSeq, &edge.atKind, &edge.atID)
			return edge, err
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the edges within %s: %w", query.ID, err)
	}
	lookups := make([]edgeRow, 0, 2*len(placed))
	for _, row := range placed {
		lookups = append(lookups, row.edgeRow, edgeRow{otherKind: row.atKind, otherID: row.atID})
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, lookups)
	if err != nil {
		return nil, err
	}
	edges := make([]resolvedEdge, 0, len(placed))
	for _, row := range placed {
		node, found := nodes[[2]string{row.otherKind, row.otherID}]
		at, held := nodes[[2]string{row.atKind, row.atID}]
		if !found || !held {
			continue
		}
		edge := edgeOf(row.edgeRow, node, query)
		if row.atKind != query.Kind {
			edge.At = &at.GraphNode
		}
		edges = append(edges, edge)
	}
	return edges, nil
}
