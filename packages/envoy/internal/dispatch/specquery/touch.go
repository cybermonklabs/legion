package specquery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const touchedSQL = `
	with touched_issues as (
		select distinct named.to_id as issue_key
		from unnest($1::text[], $2::text[]) as touched(kind, id)
		cross join lateral (
			select touched.kind as kind, touched.id as id
			where touched.kind in ('` + kindRequirement + `', '` + kindCheck + `')
			union
			select p.from_kind, p.from_id from graph_tuples p
			where p.to_kind = touched.kind and p.to_id = touched.id and p.kind = '` + tuplePartOf + `'
			  and p.from_kind in ('` + kindRequirement + `', '` + kindCheck + `') and p.asserted
			  and p.seq = (
				select max(c.seq) from graph_tuples c
				where c.from_kind = p.from_kind and c.from_id = p.from_id and c.kind = p.kind
				  and c.to_kind = p.to_kind and c.to_id = p.to_id)
		) node
		join graph_nodes n on n.kind = node.kind and n.id = node.id and n.state <> '` + stateGone + `'
		cross join lateral (
			select o.to_id from graph_tuples o
			where o.from_kind = node.kind and o.from_id = node.id and o.kind = 'of_issue'
			  and o.to_kind = 'issue' and o.asserted
			order by o.seq desc
			limit 1
		) named
	),
	held as (
		select h.issue_key from spec_query_heads h
		where h.issue_key in (select issue_key from touched_issues)
		order by h.issue_key
		for no key update
	)
	update spec_query_heads h
	set revision = h.revision + 1, changed_at = now()
	from held
	where h.issue_key = held.issue_key`

// Touch advances, in tx, the revision of the head of each issue that has one and a requirement or
// a check, not gone, that is one of the nodes kinds/ids or stands under one of them now. Its caller
// changed what the issue's requirements read answers of those nodes, such as the words of a node's
// parent or a decision that names a node, and no node's record, so the digest stays. It takes the
// heads in issue order and holds them to the end of tx, as Advance does, so its revision falls
// between theirs, and it makes no head: an issue with no requirement or check has none.
func Touch(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	if len(kinds) == 0 {
		return nil
	}
	if err := store.ExecLockWait(ctx, tx, touchedSQL, kinds, ids); err != nil {
		return fmt.Errorf("advance the spec query heads of the nodes %v %v: %w", kinds, ids, err)
	}
	return nil
}

// QueueTouch queues Touch on b, a batch its caller sends in the transaction of the write.
func QueueTouch(b *store.WriteBatch, kinds, ids []string) {
	if len(kinds) == 0 {
		return
	}
	b.QueueLockWait("advance the spec query heads of the nodes a write names", touchedSQL, kinds, ids)
}
