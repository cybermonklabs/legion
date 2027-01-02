package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var tupleColumns = tupleColumnsWithWriter(`who`)

func answeredTupleColumns(alias string) string {
	return tupleColumnsWithWriter(store.TupleWriterSQL(alias))
}

func tupleColumnsWithWriter(writer string) string {
	return `seq, from_kind, from_id, kind, to_kind, to_id, at, ` + writer + `, source_event, legacy_source_seq, asserted`
}

func CurrentTupleRead(relation, columns, narrow string) string {
	return CurrentTupleReadIn(`graph_tuples`, relation, columns, narrow)
}

func CurrentTupleReadIn(table, relation, columns, narrow string) string {
	return `select distinct on (` + relation + `) ` + columns + `
			from ` + table + ` t
			where ` + narrow + `
			order by ` + relation + `, t.seq desc`
}

const linkColumns = `from_kind, from_id, kind, to_kind, to_id`

func currentOutSQL(answered, held string) string {
	return `
		select ` + answered + ` from (
			` + CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, held,
		`t.from_kind = $1 and t.from_id = $2 and t.to_kind <> '`+KindValue+`'
				and ($3::text[] is null or t.kind = any($3::text[]))`) + `
		) newest
		where asserted
		order by kind, to_kind, to_id
	`
}

func currentInSQL(answered, held string) string {
	return `
		select ` + answered + ` from (
			` + CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, held,
		`t.to_kind = $1 and t.to_id = $2 and t.to_kind <> '`+KindValue+`'
				and ($3::text[] is null or t.kind = any($3::text[]))`) + `
		) newest
		where asserted
		order by kind, from_kind, from_id
	`
}

func CurrentOut(ctx context.Context, q store.Queryer, fromKind, fromID string, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, currentOutSQL(answeredTupleColumns("newest"), tupleColumns), fromKind, fromID, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read current relations out of %s/%s: %w", fromKind, fromID, err)
	}
	return scanTuples(rows)
}

func CurrentIn(ctx context.Context, q store.Queryer, toKind, toID string, kinds []string) ([]Tuple, error) {
	rows, err := q.Query(ctx, currentInSQL(answeredTupleColumns("newest"), tupleColumns), toKind, toID, kindList(kinds))
	if err != nil {
		return nil, fmt.Errorf("read current relations into %s/%s: %w", toKind, toID, err)
	}
	return scanTuples(rows)
}

// LinksOut is CurrentOut for a command that a login without the right to look up writers runs.
func LinksOut(ctx context.Context, q store.Queryer, fromKind, fromID string, kinds []string) ([]Link, error) {
	links, err := readLinks(ctx, q, currentOutSQL(linkColumns, linkColumns+`, asserted`), fromKind, fromID, kinds)
	if err != nil {
		return nil, fmt.Errorf("read current links out of %s/%s: %w", fromKind, fromID, err)
	}
	return links, nil
}

// LinksIn is CurrentIn for a command that a login without the right to look up writers runs.
func LinksIn(ctx context.Context, q store.Queryer, toKind, toID string, kinds []string) ([]Link, error) {
	links, err := readLinks(ctx, q, currentInSQL(linkColumns, linkColumns+`, asserted`), toKind, toID, kinds)
	if err != nil {
		return nil, fmt.Errorf("read current links into %s/%s: %w", toKind, toID, err)
	}
	return links, nil
}

func readLinks(ctx context.Context, q store.Queryer, statement, kind, id string, kinds []string) ([]Link, error) {
	rows, err := q.Query(ctx, statement, kind, id, kindList(kinds))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Link])
}

func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+answeredTupleColumns("t")+`
		from graph_tuples t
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

// StoredTypes is the type that the row of each node of kind at addresses holds, by address. A newer
// build can have stored a type that this build does not declare, and a write of the node keeps it.
// An address that no node stands at is absent.
func StoredTypes(ctx context.Context, q store.Queryer, kind string, addresses []string) (map[string]NodeType, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select id, supertag from graph_nodes where kind = $1 and id = any($2::text[])`, kind, addresses)
	if err != nil {
		return nil, fmt.Errorf("read the types of nodes of kind %s: %w", kind, err)
	}
	defer rows.Close()
	types := make(map[string]NodeType, len(addresses))
	for rows.Next() {
		var address, supertag string
		if err := rows.Scan(&address, &supertag); err != nil {
			return nil, fmt.Errorf("scan the type of a node of kind %s: %w", kind, err)
		}
		types[address] = storedType(kind, supertag)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the types of nodes of kind %s: %w", kind, err)
	}
	return types, nil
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
	beneath, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) { return ScanAnyNode(row) })
	if err != nil {
		return nil, fmt.Errorf("read the nodes beneath %s/%s: %w", kind, id, err)
	}
	return beneath, nil
}

// StandingOn reads the nodes of kinds that are not gone and stand right under one of the nodes ids
// of onKind.
func StandingOn(ctx context.Context, q store.Queryer, onKind string, ids, kinds []string) ([]Node, error) {
	rows, err := q.Query(ctx, standingOnStatement, onKind, ids, kinds, StateGone)
	if err != nil {
		return nil, fmt.Errorf("read the nodes that stand on %d %s nodes: %w", len(ids), onKind, err)
	}
	standing, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) { return ScanAnyNode(row) })
	if err != nil {
		return nil, fmt.Errorf("read the nodes that stand on %d %s nodes: %w", len(ids), onKind, err)
	}
	return standing, nil
}

func withBeneath(ctx context.Context, q store.Queryer, roots []Node) ([]Node, error) {
	var nodes []Node
	taken := map[[2]string]bool{}
	take := func(node Node) {
		if key := [2]string{node.Type.Kind(), node.ID}; !taken[key] {
			taken[key] = true
			nodes = append(nodes, node)
		}
	}
	for _, root := range roots {
		take(root)
		beneath, err := nodesBeneath(ctx, q, root.Type.Kind(), root.ID)
		if err != nil {
			return nil, err
		}
		for _, node := range beneath {
			take(node)
		}
	}
	return nodes, nil
}

// StandsUnder reports whether the node kind/id is the node aboveKind/aboveID or stands beneath it in
// the issue's conversation tree, each step up being the parent TreeParentSQL names. It walks up from
// kind/id, so it reads one parent per level of that node's own chain, and a loop already stored ends
// the walk.
func StandsUnder(ctx context.Context, q store.Queryer, kind, id, aboveKind, aboveID string) (bool, error) {
	var beneath bool
	err := q.QueryRow(ctx, standsUnderStatement, kind, id, aboveKind, aboveID).Scan(&beneath)
	if err != nil {
		return false, fmt.Errorf("read whether %s/%s stands under %s/%s: %w", kind, id, aboveKind, aboveID, err)
	}
	return beneath, nil
}

// TreeParentSQL is the query of the one node the conversation tree shows the node kind/id right
// under, as (kind, id): for a comment that answers or replies to a comment, that comment; for a
// comment that replies to an ask, the ask; for any other node, the node its newest current part_of
// names (PostKindSQL). kind and id are SQL expressions.
func TreeParentSQL(kind, id string) string {
	return `select above.kind, above.id from (
		select '` + KindComment + `'::text as kind, coalesce(c.answers, c.reply_to)::text as id, false as placed, null::bigint as seq
		from comments c where c.id = ` + treePost(kind, id, KindComment) + ` and coalesce(c.answers, c.reply_to) is not null
		union all
		select '` + KindAsk + `', c.ask_id::text, false, null
		from comments c where c.id = ` + treePost(kind, id, KindComment) + `
			and c.answers is null and c.reply_to is null and c.ask_id is not null
		union all
		select ` + PostKindSQL("placed.to_kind") + `, placed.to_id, true, placed.seq from (
			` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
		) placed
		where placed.asserted
	) above
	order by above.placed, above.seq desc
	limit 1`
}

func treePost(kind, id, of string) string {
	return `(case when ` + kind + ` = '` + of + `' then ` + id + ` end)::uuid`
}

var standsUnderStatement = `
		with recursive walked (node_kind, node_id) as (
			select $1::text, $2::text
			union
			select above.kind, above.id
			from walked
			cross join lateral (` + TreeParentSQL(`walked.node_kind`, `walked.node_id`) + `) above
		)
		select exists (select 1 from walked where node_kind = $3 and node_id = $4)`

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
			where placed.asserted and placed.from_kind not in ('` + KindRequirement + `', '` + KindCheck + `')
		)
		select ` + nodeColumns + `
		from walked
		join graph_nodes held on held.kind = walked.node_kind and held.id = walked.node_id
		where held.state <> $3 and not (held.kind = $1 and held.id = $2)
		order by held.kind, held.id`

var standingOnStatement = `
		select ` + nodeColumns + `
		from (
			` + CurrentTupleRead(`t.to_id, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = $1 and t.to_id = any($2::text[]) and t.from_kind = any($3::text[])
				and t.kind = '`+TuplePartOf+`' and t.to_kind <> '`+KindValue+`'`) + `
		) placed
		join graph_nodes held on held.kind = placed.from_kind and held.id = placed.from_id
		where placed.asserted and held.state <> $4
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
	var kind, supertag string
	var attributes, madeBy []byte
	var project *string
	if err := row.Scan(append([]any{&kind, &node.ID, &supertag, &node.Visibility, &node.State,
		&attributes, &node.MadeAt, &madeBy, &node.SourceEvent, &project, &node.Parties}, more...)...); err != nil {
		return Node{}, err
	}
	node.Type = storedType(kind, supertag)
	if project != nil {
		node.Project = *project
	}
	decoded, err := decodeNodeAttributes(pick, node.Type.Supertag(), attributes, allowUnknown)
	if err != nil {
		return Node{}, fmt.Errorf("decode attributes of node %s/%s: %w", node.Type.Kind(), node.ID, err)
	}
	node.Attributes = decoded
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		return Node{}, fmt.Errorf("decode writer of node %s/%s: %w", node.Type.Kind(), node.ID, err)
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
		var name string
		var who []byte
		if err := rows.Scan(&tuple.Seq, &tuple.FromKind, &tuple.FromID, &name, &tuple.ToKind,
			&tuple.ToID, &tuple.At, &who, &tuple.SourceEvent, &tuple.LegacySourceSeq, &tuple.Asserted); err != nil {
			return nil, fmt.Errorf("read tuple: %w", err)
		}
		if tuple.ToKind == KindValue {
			tuple.Attribute = name
		} else {
			tuple.Kind = WithdrawnLink(name)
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
