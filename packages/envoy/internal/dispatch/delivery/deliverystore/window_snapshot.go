package deliverystore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowIssueFacts = store.NewStatement("delivery.windowIssueFacts", `
	with recursive subjects as (select unnest($2::text[]) as key), `+refs.IssuePriorityTermsText+`
	select i.key, i.status = 'backlog', `+refs.IssuePriorityResolved+`
	from issues i `+refs.IssuePriorityJoinText+` where i.key = any($1)`, store.Read)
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

// ReadMergeBotClaimedHeads returns the open heads of issue in repo for the gate of pull request
// requested: each head explicitly claimed by issue, and each possible one whose claim is unread,
// since unread is not proof that its check is not due. A body claim does not win where a link
// names a different issue. An unlinked fork is a head of its own gate alone. Acceptance reads
// the stored branch; a fork's branch stays hidden from check placement by ApplicabilityBranch.
func ReadMergeBotClaimedHeads(ctx context.Context, db any, repo, issue string, broadOpen []int, requested int) ([]deliverydata.AttributedHead, error) {
	if broadOpen == nil {
		broadOpen = []int{}
	}
	rows, err := store.RunOn(db).QueryStatement(ctx, windowClaimedHeads, repo, issue, broadOpen, requested)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.AttributedHead, error) {
		h := deliverydata.AttributedHead{Open: true}
		err := row.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.HeadRef, &h.CheckedAt, &h.EventAt, &h.InRepo)
		return h, err
	})
}
