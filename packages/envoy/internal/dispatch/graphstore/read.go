package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tupleColumns = `seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted`

func CurrentTupleRead(relation, columns, narrow string) string {
	return CurrentTupleReadIn(`graph_tuples`, relation, columns, narrow)
}

func CurrentTupleReadIn(table, relation, columns, narrow string) string {
	return `select distinct on (` + relation + `) ` + columns + `
			from ` + table + ` t
			where ` + narrow + `
			order by ` + relation + `, t.seq desc`
}

func CurrentOut(ctx context.Context, q store.Queryer, fromKind, fromID string, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			`+CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, tupleColumns,
		`t.from_kind = $1 and t.from_id = $2 and t.to_kind <> '`+KindValue+`'
				and ($3::text[] is null or t.kind = any($3::text[]))`)+`
		) newest
		where asserted
		order by kind, to_kind, to_id
	`, fromKind, fromID, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read current relations out of %s/%s: %w", fromKind, fromID, err)
	}
	return scanTuples(rows)
}

func CurrentIn(ctx context.Context, q store.Queryer, toKind, toID string, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			`+CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, tupleColumns,
		`t.to_kind = $1 and t.to_id = $2 and t.to_kind <> '`+KindValue+`'
				and ($3::text[] is null or t.kind = any($3::text[]))`)+`
		) newest
		where asserted
		order by kind, from_kind, from_id
	`, toKind, toID, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read current relations into %s/%s: %w", toKind, toID, err)
	}
	return scanTuples(rows)
}

func CurrentValue(ctx context.Context, q store.Queryer, fromKind, fromID, attribute string) (string, bool, error) {
	var value string
	var asserted bool
	err := q.QueryRow(ctx, `
		select to_id, asserted
		from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = '`+KindValue+`'
		order by seq desc
		limit 1
	`, fromKind, fromID, attribute).Scan(&value, &asserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read attribute %s of %s/%s: %w", attribute, fromKind, fromID, err)
	}
	if !asserted {
		return "", false, nil
	}
	return value, true, nil
}

func AsOfOut(ctx context.Context, q store.Queryer, fromKind, fromID string, at time.Time, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select distinct on (kind, to_kind, to_id) `+tupleColumns+`
			from graph_tuples
			where from_kind = $1 and from_id = $2 and at <= $3
				and ($4::text[] is null or kind = any($4::text[]))
			order by kind, to_kind, to_id, at desc, seq desc
		) newest
		where asserted
		order by kind, to_kind, to_id
	`, fromKind, fromID, at, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read relations out of %s/%s as of %s: %w", fromKind, fromID, at, err)
	}
	return scanTuples(rows)
}

func AsOfIn(ctx context.Context, q store.Queryer, toKind, toID string, at time.Time, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select distinct on (kind, from_kind, from_id) `+tupleColumns+`
			from graph_tuples
			where to_kind = $1 and to_id = $2 and to_kind <> '`+KindValue+`' and at <= $3
				and ($4::text[] is null or kind = any($4::text[]))
			order by kind, from_kind, from_id, at desc, seq desc
		) newest
		where asserted
		order by kind, from_kind, from_id
	`, toKind, toID, at, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read relations into %s/%s as of %s: %w", toKind, toID, at, err)
	}
	return scanTuples(rows)
}

func TuplesIntoNode(ctx context.Context, q store.Queryer, toKind, toID string, kinds []string, limit int) ([]Tuple, error) {
	if limit < 1 {
		return nil, fmt.Errorf("read tuples into %s/%s: limit %d is below one row", toKind, toID, limit)
	}
	args := make([]any, 0, 3+len(kinds))
	args = append(args, toKind, toID, limit)
	branches := make([]string, 0, max(len(kinds), 1))
	if len(kinds) == 0 {
		branches = append(branches, inboxBranch(""))
	}
	named := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		if slices.Contains(named, kind) {
			continue
		}
		named = append(named, kind)
		args = append(args, kind)
		branches = append(branches, inboxBranch(" and kind = $"+strconv.Itoa(len(args))))
	}
	statement := strings.Join(branches, "\nunion all\n")
	if len(branches) > 1 {
		statement += "\norder by at desc, seq desc\nlimit $3"
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read tuples into %s/%s: %w", toKind, toID, err)
	}
	return scanTuples(rows)
}

func inboxBranch(kind string) string {
	return `(select ` + tupleColumns + `
		from graph_tuples
		where to_kind = $1 and to_id = $2 and to_kind <> '` + KindValue + `'` + kind + `
		order by at desc, seq desc
		limit $3)`
}

func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+`
		from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3
		order by seq
	`, fromKind, fromID, kind)
	if err != nil {
		return nil, fmt.Errorf("read history of %s on %s/%s: %w", kind, fromKind, fromID, err)
	}
	return scanTuples(rows)
}

func ReadNode[A Attributes](ctx context.Context, q store.Queryer, kind, id string, options ...AttributeReadOption) (Node, bool, error) {
	return readNode(ctx, q, kind, id, pickShapeOf[A], slices.Contains(options, AllowUnknownAttributes))
}

func ReadAnyNode(ctx context.Context, q store.Queryer, kind, id string) (Node, bool, error) {
	return readNode(ctx, q, kind, id, pickStoreShape, false)
}

func readNode(ctx context.Context, q store.Queryer, kind, id string, pick shapePick, allowUnknown bool) (Node, bool, error) {
	node, err := scanNode(q.QueryRow(ctx, `
		select `+nodeColumns+`
		from graph_nodes
		where kind = $1 and id = $2
	`, kind, id), pick, allowUnknown)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, fmt.Errorf("read node %s/%s: %w", kind, id, err)
	}
	return node, true, nil
}

const nodeColumns = `kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties`

func NodeColumnsOf(alias string) string {
	return alias + `.` + strings.ReplaceAll(nodeColumns, `, `, `, `+alias+`.`)
}

func NodesOfKind[A Attributes](ctx context.Context, q store.Queryer, kind string, options ...AttributeReadOption) ([]Node, error) {
	rows, err := q.Query(ctx, nodesOfKind, kind)
	if err != nil {
		return nil, fmt.Errorf("read nodes of kind %s: %w", kind, err)
	}
	return scanNodesOfKind[A](rows, kind, slices.Contains(options, AllowUnknownAttributes))
}

func QueueNodesOfKind[A Attributes](batch *pgx.Batch, kind string, nodes *[]Node, options func() []AttributeReadOption) {
	batch.Queue(nodesOfKind, kind).Query(func(rows pgx.Rows) error {
		read, err := scanNodesOfKind[A](rows, kind, slices.Contains(options(), AllowUnknownAttributes))
		*nodes = read
		return err
	})
}

const nodesOfKind = `
		select ` + nodeColumns + `
		from graph_nodes
		where kind = $1
		order by id
	`

func nodesBeneath(ctx context.Context, q store.Queryer, kind, id string) ([]Node, error) {
	rows, err := q.Query(ctx, nodesBeneathStatement, kind, id, StateGone)
	if err != nil {
		return nil, fmt.Errorf("read the nodes beneath %s/%s: %w", kind, id, err)
	}
	beneath, err := collectBeneath(rows)
	if err != nil {
		return nil, fmt.Errorf("read the nodes beneath %s/%s: %w", kind, id, err)
	}
	return beneath, nil
}

// collectBeneath decodes nodesBeneathStatement's rows, whether sent alone or on a batch.
func collectBeneath(rows pgx.Rows) ([]Node, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) { return ScanAnyNode(row) })
}

// queueStateNodes queues the same subtree read as StateNodes. Its result is read only
// after the batch has acquired the declared heads and consumed every result.
func queueStateNodes(b *store.WriteBatch, roots []Node) func() []Node {
	var nodes []Node
	taken := map[[2]string]bool{}
	for _, root := range roots {
		b.Queue(fmt.Sprintf("read the nodes beneath %s/%s", root.Kind, root.ID),
			nodesBeneathStatement, root.Kind, root.ID, StateGone).Query(func(rows pgx.Rows) error {
			read, err := collectBeneath(rows)
			if err == nil {
				nodes = appendBeneath(nodes, taken, root, read)
			}
			return err
		})
	}
	return func() []Node { return nodes }
}

// LensCascade answers every lens whose current part_of places it on the node toKind/toID and that
// is not gone, with every node that stands beneath one of them and is not gone, at every depth and
// of every kind, in (kind, id) order, in one statement (lensCascadeStatement): the nodes a removal
// of that node states gone with it. It reads without taking a lock; the removal reads it again
// under its heads in the batch that takes them (QueueLensCascade) and refuses a changed set
// (CheckStatePlan).
func LensCascade(ctx context.Context, q store.Queryer, toKind, toID string) ([]Node, error) {
	rows, err := q.Query(ctx, lensCascadeStatement, toKind, toID, StateGone)
	if err != nil {
		return nil, fmt.Errorf("read the lens cascade of %s/%s: %w", toKind, toID, err)
	}
	cascade, err := collectBeneath(rows)
	if err != nil {
		return nil, fmt.Errorf("read the lens cascade of %s/%s: %w", toKind, toID, err)
	}
	return cascade, nil
}

// QueueLensCascade queues LensCascade's read on b, so it runs in the batch that takes the heads
// and adds no statement of its own to the write phase; its answer is read once the batch has run.
func QueueLensCascade(b *store.WriteBatch, toKind, toID string) func() []Node {
	var cascade []Node
	b.Queue(fmt.Sprintf("read the lens cascade of %s/%s", toKind, toID),
		lensCascadeStatement, toKind, toID, StateGone).Query(func(rows pgx.Rows) error {
		read, err := collectBeneath(rows)
		cascade = read
		return err
	})
	return func() []Node { return cascade }
}

// nodesBeneath each, whether or not it met the root already. StateNodes reads what a
func withBeneath(ctx context.Context, q store.Queryer, roots []Node) ([]Node, error) {
	var nodes []Node
	taken := map[[2]string]bool{}
	for _, root := range roots {
		read, err := nodesBeneath(ctx, q, root.Kind, root.ID)
		if err != nil {
			return nil, err
		}
		nodes = appendBeneath(nodes, taken, root, read)
	}
	return nodes, nil
}

// appendBeneath keeps each root and descendant once, in the order withBeneath promises.
func appendBeneath(nodes []Node, taken map[[2]string]bool, root Node, beneath []Node) []Node {
	take := func(node Node) {
		if key := [2]string{node.Kind, node.ID}; !taken[key] {
			taken[key] = true
			nodes = append(nodes, node)
		}
	}
	take(root)
	for _, node := range beneath {
		take(node)
	}
	return nodes
}

var nodesBeneathStatement = `
		with recursive walked (node_kind, node_id) as (
			select $1::text, $2::text
			union
			select placed.from_kind, placed.from_id
			from walked
			cross join lateral (
				` + CurrentTupleRead(`t.to_kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind in (walked.node_kind, `+AddressKindSQL("walked.node_kind", "walked.node_id")+`)
					and t.to_id = walked.node_id and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
			) placed
			where placed.asserted and placed.from_kind not in ('requirement','check')
		)
		select ` + nodeColumns + `
		from walked
		join graph_nodes held on held.kind = walked.node_kind and held.id = walked.node_id
		where held.state <> $3 and not (held.kind = $1 and held.id = $2)
		order by held.kind, held.id`

// lensCascadeStatement is the statement of LensCascade: $1 and $2 the placed-on node's kind and id
// and $3 the gone state. Its start is each lens whose current part_of tuple into that node asserts,
// as CurrentIn reads it, and whose row is not gone; its walk is nodesBeneathStatement's, from every
// start at once, so what stands under a gone node beneath a lens is still beneath it. It answers
// the lenses and what stands beneath them, each node once, but no gone one.
var lensCascadeStatement = `
		with recursive walked (node_kind, node_id) as (
			select lens.kind, lens.id
			from (
				` + CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = $1 and t.to_id = $2 and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
			) placement
			join graph_nodes lens on lens.kind = placement.from_kind and lens.id = placement.from_id
			where placement.asserted and placement.from_kind = '` + KindLens + `' and lens.state <> $3
			union
			select placed.from_kind, placed.from_id
			from walked
			cross join lateral (
				` + CurrentTupleRead(`t.to_kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind in (walked.node_kind, `+AddressKindSQL("walked.node_kind", "walked.node_id")+`)
					and t.to_id = walked.node_id and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
			) placed
			where placed.asserted and placed.from_kind not in ('requirement','check')
		)
		select ` + nodeColumns + `
		from walked
		join graph_nodes held on held.kind = walked.node_kind and held.id = walked.node_id
		where held.state <> $3
		order by held.kind, held.id`

func scanNodesOfKind[A Attributes](rows pgx.Rows, kind string, allowUnknown bool) ([]Node, error) {
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		node, err := scanNode(rows, pickShapeOf[A], allowUnknown)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read nodes of kind %s: %w", kind, err)
	}
	return nodes, nil
}

func ScanNode[A Attributes](row pgx.Row, more ...any) (Node, error) {
	return scanNode(row, pickShapeOf[A], false, more...)
}

func ScanAnyNode(row pgx.Row, more ...any) (Node, error) {
	return scanNode(row, pickStoreShape, false, more...)
}

func scanNode(row pgx.Row, pick shapePick, allowUnknown bool, more ...any) (Node, error) {
	var node Node
	var attributes, madeBy []byte
	var project *string
	if err := row.Scan(append([]any{&node.Kind, &node.ID, &node.Supertag, &node.Visibility, &node.State,
		&attributes, &node.MadeAt, &madeBy, &node.SourceEvent, &project, &node.Parties}, more...)...); err != nil {
		return Node{}, err
	}
	if project != nil {
		node.Project = *project
	}
	decoded, err := decodeNodeAttributes(pick, node.Supertag, attributes, allowUnknown)
	if err != nil {
		return Node{}, fmt.Errorf("decode attributes of node %s/%s: %w", node.Kind, node.ID, err)
	}
	node.Attributes = decoded
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		return Node{}, fmt.Errorf("decode writer of node %s/%s: %w", node.Kind, node.ID, err)
	}
	return node, nil
}

func kindList(kinds []string) any {
	if len(kinds) == 0 {
		return nil
	}
	return kinds
}

func scanTuples(rows pgx.Rows) ([]Tuple, error) {
	defer rows.Close()
	var tuples []Tuple
	for rows.Next() {
		var tuple Tuple
		var who []byte
		if err := rows.Scan(&tuple.Seq, &tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind,
			&tuple.ToID, &tuple.At, &who, &tuple.SourceEvent, &tuple.LegacySourceSeq, &tuple.Asserted); err != nil {
			return nil, fmt.Errorf("read tuple: %w", err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			return nil, fmt.Errorf("decode tuple writer: %w", err)
		}
		tuples = append(tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tuples: %w", err)
	}
	return tuples, nil
}
