package delivery

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOnlyAChangedFormerHeadMarksItsPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 3401
	issue := seedHeadIssue(t, ctx, pool, number)
	if err := UpsertPullRequestHead(ctx, pool, nil, attributedHeadRow(number, &issue, sourceTitleBody)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', $1, 'former')`, number); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, write string
		want        []string
	}{
		{"a stamp of its keys", `update pull_request_former_heads set target_project_keys = target_project_keys where number = $1`, nil},
		{"a later event", `update pull_request_former_heads set event_at = now() where number = $1`, nil},
		{"another commit", `update pull_request_former_heads set head_sha = 'changed' where number = $1`, []string{"changed"}},
		{"another former head", `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', $1, 'second')`, []string{"second"}},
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
			if !slices.Equal(marked, tc.want) {
				t.Errorf("the write marks the heads %q, want %q", marked, tc.want)
			}
		})
	}
}
