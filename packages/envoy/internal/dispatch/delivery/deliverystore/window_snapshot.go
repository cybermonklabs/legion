package deliverystore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowIssueFacts = store.NewStatement("delivery.windowIssueFacts", `
	with recursive subjects as (select unnest($2::text[]) as key), `+refs.IssuePriorityTerms+`
	select i.key, i.status = 'backlog', `+refs.IssuePriorityResolved+`
	from issues i `+refs.IssuePriorityJoin+` where i.key = any($1)`, store.Read)
var windowClaimedHeads = store.NewStatement("delivery.windowClaimedHeads", `select c.repo, c.number, c.head_sha, h.head_ref, c.checked_at, c.event_at, c.in_repo
	from merge_bot_claimed_heads($1, $2, $3::int[], $4) c
	join pull_request_heads h on h.repo = c.repo and h.number = c.number order by c.number`, store.Read)

func ReadWindowIssueFacts(ctx context.Context, tx pgx.Tx, keys, ranked []string) ([]deliverydata.WindowIssueFacts, error) {
	rows, err := windowIssueFacts.Query(ctx, tx, keys, ranked)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowIssueFacts, error) {
		var f deliverydata.WindowIssueFacts
		err := row.Scan(&f.Key, &f.Backlog, &f.Priority)
		return f, err
	})
}

func ReadMergeBotClaimedHeads(ctx context.Context, db any, repo, issue string, broadOpen []int, requested int) ([]deliverydata.AttributedHead, error) {
	if broadOpen == nil {
		broadOpen = []int{}
	}
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.AttributedHead, error) {
		rows, err := windowClaimedHeads.Query(ctx, tx, repo, issue, broadOpen, requested)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.AttributedHead, error) {
			h := deliverydata.AttributedHead{Open: true}
			err := row.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.HeadRef, &h.CheckedAt, &h.EventAt, &h.InRepo)
			return h, err
		})
	})
}
