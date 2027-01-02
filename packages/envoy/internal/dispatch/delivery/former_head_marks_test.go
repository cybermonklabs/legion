package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAReplacedCommitMarksNoClaims(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 3401
	issue := seedHeadIssue(t, ctx, pool, number)
	if err := UpsertPullRequestHead(ctx, pool, nil, attributedHeadRow(number, &issue, sourceTitleBody)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `select pull_request_commit_left('acme/widgets', $1, 'former', null, now())`, number); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, write string }{
		{"a later event", `select pull_request_commit_left('acme/widgets', $1, 'former', now(), now())`},
		{"another replaced commit", `select pull_request_commit_left('acme/widgets', $1, 'second', now(), now())`},
		{"a commit that is no replaced one any more", `update pull_request_item_heads set left_at = null, left_event_at = null where number = $1`},
		{"a later event from the older build", `update pull_request_former_heads set event_at = now() where number = $1`},
		{"another replaced commit from the older build", `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', $1, 'second')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, `delete from pull_request_item_claim_marks`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, tc.write, number); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, `select head_sha from pull_request_item_claim_marks where number = $1 order by id`, number)
			if err != nil {
				t.Fatal(err)
			}
			marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if len(marked) != 0 {
				t.Errorf("the write marks the heads %q, want none", marked)
			}
		})
	}
}
