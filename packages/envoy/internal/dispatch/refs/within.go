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

// WithinKinds are the edge kinds EdgesWithin reads: a risk's pointer at the check that covers it,
// and the place of a lens or of a constraint. The place of a block in its document is a part_of in
// graph_edges too, and EdgesWithin leaves it out: it is the issue's own content and no link into it.
var WithinKinds = []string{graphstore.TuplePreventedBy, graphstore.TuplePartOf}

const placedTuple = `t.to_kind <> 'value' and (t.kind = 'prevented_by' or t.kind = 'part_of' and t.from_kind in ('lens', 'constraint'))`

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
			blocks := `'` + kind + `/' || x.id::text`
			ends = append(ends,
				placedTuples(`t.to_kind = '`+kind+`' and t.to_id collate "C" = any (array(
				select x.id::text from `+tables.items+` x where x.issue_key = $1::text))`),
				`select placed.* from `+tables.items+` x cross join lateral (`+
					placedInRange(`'`+ItemKind(kind).BlockKind()+`'`, blocks+` || '#'`, blocks+` || '$'`)+`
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
		  and exists (select 1 from graph_nodes live
			where live.kind = e.from_kind and live.id = e.from_id and live.state <> '` + graphstore.StateGone + `')
		  and ` + gatedEnd(`e.from_kind`, `e.from_id`, false, seen) + `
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

// EdgesWithin reads the edges of query.Kinds, which are of WithinKinds, that end at the issue
// query.ID or at what stands in it: a document, an ask or a comment of the issue, or a block of one. Each edge that does not end at the issue itself names the node it ends at (Edge.At).
//
// who is the person or session the read acts for, as in Edges: an edge is absent for a reader who
// may not see its source or the node it ends at.
func EdgesWithin(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]Edge, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	statement, args := edgesWithinStatement(who, argument, query)
	var placed []placedRow
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, edgesStatementTimeout)
	batch.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		placed, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (placedRow, error) {
			var edge placedRow
			err := row.Scan(&edge.kind, &edge.otherKind, &edge.otherID, &edge.createdAt, &edge.sourceSeq, &edge.atKind, &edge.atID)
			return edge, err
		})
		return err
	})
	restore()
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("read the edges within %s: %w", query.ID, err)
	}
	sources, places := make([]edgeRow, len(placed)), make([]edgeRow, 0, len(placed))
	for index, row := range placed {
		sources[index] = row.edgeRow
		if row.atKind != query.Kind {
			places = append(places, edgeRow{otherKind: row.atKind, otherID: row.atID})
		}
	}
	read, nodes, err := queueNodes(ctx, who, false, allScopes, sources, nodeRegistry)
	if err != nil {
		return nil, err
	}
	readPlaces, atNodes, err := queueNodes(ctx, who, true, allScopes, places, nodeRegistry)
	if err != nil {
		return nil, err
	}
	read.loads = append(read.loads, readPlaces.loads...)
	if err := read.send(ctx, q); err != nil {
		return nil, err
	}
	edges := make([]Edge, 0, len(placed))
	for _, row := range placed {
		node, found := nodes[[2]string{row.otherKind, row.otherID}]
		if !found {
			continue
		}
		edge := edgeOf(row.edgeRow, node, query)
		if row.atKind != query.Kind {
			at, found := atNodes[[2]string{row.atKind, row.atID}]
			if !found {
				continue
			}
			edge.At = &at.GraphNode
		}
		edges = append(edges, edge.Edge)
	}
	return edges, nil
}
