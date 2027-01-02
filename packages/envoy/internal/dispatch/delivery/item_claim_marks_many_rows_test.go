package delivery

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestTheClaimsTriggersTakeManyRowsInOneStatement updates 1,600 rows on a connection that wrote one row at a time before. A
// function keeps the plan of its first call for a query without a parameter, and PostgreSQL can keep one after five calls for
// the others. A nested loop over the old and the new rows then takes minutes.
func TestTheClaimsTriggersTakeManyRowsInOneStatement(t *testing.T) {
	t.Parallel()
	const single, rows, limit = 8, 1600, 10 * time.Second
	pool, ctx := deliveryTestPool(t)
	for _, tc := range []struct{ table, seed, trigger, change string }{
		{"delivery_pull_requests", `insert into delivery_pull_requests (repo, number, title, url, author)
			select 'acme/widgets', number, 'Work', 'https://github.com/acme/widgets/pull/' || number, 'bob' from generate_series(1, $1::integer) number`,
			"delivery_pull_requests_item_claims_update",
			`attribution_title_keys = '{KEYS-1}', attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}'`},
		{"pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			select 'acme/widgets', number, 'head-' || number, 'work', 'main', 'open' from generate_series(1, $1::integer) number`,
			"pull_request_heads_item_claims_update", `head_sha = head_sha || '-pushed'`},
	} {
		t.Run(tc.table, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			table := pgx.Identifier{tc.table}.Sanitize()
			exec(`alter table ` + table + ` disable trigger user`)
			exec(tc.seed, single+rows)
			exec(`alter table ` + table + ` enable trigger ` + pgx.Identifier{tc.trigger}.Sanitize())
			for number := range single {
				exec(`update `+table+` set `+tc.change+` where number = $1`, number+1)
			}
			exec(`select set_config('statement_timeout', $1, true)`, limit.String())
			exec(`update `+table+` set `+tc.change+` where number > $1`, single)
			var marked int
			if err := tx.QueryRow(ctx, `select count(distinct number) from pull_request_item_claim_marks`).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if marked != single+rows {
				t.Errorf("the updates marked %d pull requests, want %d", marked, single+rows)
			}
		})
	}
}
