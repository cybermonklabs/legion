package prioritystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tupleColumns = `seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted`

const nodeColumns = `kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event`

const nodeReadColumns = nodeColumns + `, project_key, owner, parties`

func AdvancesTupleRead(columns, narrow string) string {
	return `select distinct on (t.from_id, t.to_id) t.from_id, t.to_id` + columns + `
		from priority_tuples t
		where t.from_kind = '` + KindIssue + `' and t.kind = '` + RelationAdvances + `'
			and t.to_kind = '` + KindPriority + `'
			` + narrow + `
		order by t.from_id, t.to_id, t.seq desc`
}

func AdvancesMemberWalk(children string, depthCap int) string {
	return `members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join ` + children + ` c on c.parent_key = m.key
		where m.depth < ` + strconv.Itoa(depthCap) + `
	)`
}

const AdvancesLiveJoin = `priority_nodes live on live.kind = '` + KindPriority + `' and live.id = cu.to_id
			and live.state = '` + StateLive + `'`

func AdvancesChainOf(chain string) string { return advancesChainWhere(chain, "") }

func AdvancesChainSeenOf(chain string) string {
	return advancesChainWhere(chain, "\n\t\twhere c.seen_open")
}

func advancesChainWhere(chain, where string) string {
	return `advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from ` + chain + ` c` + where + `
	)`
}

func AdvancesTermsJoining(chain, live string) string {
	return AdvancesTermsNamed("advances", chain, live)
}

// AdvancesTermsNamed is AdvancesTermsJoining with its answer in a term called name.
func AdvancesTermsNamed(name, chain, live string) string {
	return chain + `, advances_current as (
		` + AdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id in (select issue_key from advances_chain)`) + `
	), ` + name + ` as (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join advances_current cu on cu.from_id = c.issue_key
		left join ` + live + `
		group by c.start
	)`
}

func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind <> '`+KindValue+`'
		) stated
		order by seq
	`, fromKind, fromID, kind)
	if err != nil {
		return nil, fmt.Errorf("read history of %s on %s/%s: %w", kind, fromKind, fromID, err)
	}
	return scanTuples(rows)
}

func Read(ctx context.Context, q store.Queryer, id string) (Node, bool, error) {
	node, err := scanNode(q.QueryRow(ctx, `
		select `+nodeReadColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and id = $1
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, fmt.Errorf("read priority %s: %w", id, err)
	}
	return node, true, nil
}

func ReadForWrite(ctx context.Context, tx pgx.Tx, id string) (Node, error) {
	node, err := scanNode(tx.QueryRow(ctx, `
		select `+nodeReadColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and id = $1`+liveRow+`
		for update
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, fmt.Errorf("read priority %s: %w", id, ErrNoPriority)
	}
	if err != nil {
		return Node{}, fmt.Errorf("read priority %s: %w", id, err)
	}
	return node, nil
}

func List(ctx context.Context, q store.Queryer) ([]Node, error) {
	rows, err := q.Query(ctx, `
		select `+nodeReadColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and state = $1
		order by `+rankKey+`, id
	`, StateLive)
	if err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	return nodes, nil
}

func Timeline(ctx context.Context, q store.Queryer, id string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = '`+KindPriority+`' and from_id = $1 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = '`+KindPriority+`' and from_id = $1 and to_kind <> '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where to_kind = '`+KindPriority+`' and to_id = $1 and kind = '`+RelationAdvances+`'
		) stated
		order by seq desc
	`, id)
	if err != nil {
		return nil, fmt.Errorf("read the history of priority %s: %w", id, err)
	}
	return scanTuples(rows)
}

func scanNode(row pgx.Row) (Node, error) {
	var node Node
	var attributes, madeBy []byte
	if err := row.Scan(&node.Kind, &node.ID, &node.Supertag, &node.Visibility, &node.State,
		&attributes, &node.MadeAt, &madeBy, &node.SourceEvent, &node.Project, &node.Owner, &node.Parties); err != nil {
		return Node{}, err
	}
	if err := graphstore.DecodeAttributes(attributes, &node.Attributes); err != nil {
		return Node{}, fmt.Errorf("decode attributes of priority %s: %w", node.ID, err)
	}
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		return Node{}, fmt.Errorf("decode writer of priority %s: %w", node.ID, err)
	}
	return node, nil
}

func scanTuples(rows pgx.Rows) ([]Tuple, error) {
	defer rows.Close()
	var tuples []Tuple
	for rows.Next() {
		var tuple Tuple
		var who []byte
		if err := rows.Scan(&tuple.Seq, &tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind,
			&tuple.ToID, &tuple.At, &who, &tuple.SourceEvent, &tuple.Asserted); err != nil {
			return nil, fmt.Errorf("read priority tuple: %w", err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			return nil, fmt.Errorf("decode priority tuple writer: %w", err)
		}
		tuples = append(tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read priority tuples: %w", err)
	}
	return tuples, nil
}
