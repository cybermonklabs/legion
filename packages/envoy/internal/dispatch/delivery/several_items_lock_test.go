package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPassOverSeveralPullRequestsAndANewIssueWithALinkDoNotDeadlock settles two pull requests in one transaction. The first
// cites the link of a new issue and the second names the issue, which takes its key before its link.
func TestAPassOverSeveralPullRequestsAndANewIssueWithALinkDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		cites, names = 701, 702
		issue        = "GDGT-90"
		link         = "https://github.com/acme/gadgets/issues/60"
	)
	repos, numbers := []string{gadgetsRepo, gadgetsRepo}, []int{cites, names}
	for _, ahead := range []bool{true, false} {
		t.Run(fmt.Sprintf("the locks of both taken first %t", ahead), func(t *testing.T) {
			t.Parallel()
			pool, _ := deliveryTestPool(t)
			ctx := testwait.Context(t)
			seedGadgetsIssue(t, ctx, pool, 1)
			if _, err := pool.Exec(ctx, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_title_keys,
					attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
					attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
				select $1, number, 'Work', 'https://github.com/' || $1 || '/pull/' || number, 'octocat', now(), named, cited, '{}', '{}', '{}', '{}', '{}', $1
				from (values ($2::integer, '{}'::text[], array[$4::text]), ($3::integer, array[$5::text], '{}'::text[])) stored(number, named, cited)`,
				gadgetsRepo, cites, names, link, issue); err != nil {
				t.Fatalf("store the pull requests without an item: %v", err)
			}

			pass, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pass.Rollback(context.Background()) }()
			if err := lockStoredPullRequestHeads(ctx, pass, repos, numbers); err != nil {
				t.Fatal(err)
			}
			if ahead {
				if err := lockUnfoundItemSources(ctx, pass, repos, numbers); err != nil {
					t.Fatal(err)
				}
			}
			settle := func(number int) error {
				_, err := pass.Exec(ctx, `update delivery_pull_requests set attribution_inputs_stale = true where repo = $1 and number = $2`, gadgetsRepo, number)
				return err
			}
			if err := settle(cites); err != nil {
				t.Fatalf("settle the pull request that cites the link: %v", err)
			}
			created := make(chan error, 1)
			go func() {
				created <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
						values ($1, 'GDGT', 90, 'New work', 'todo', '{"kind":"system","id":"test"}', '90', $2)`, issue, gadgetsRepo); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, issue, link)
					return err
				})
			}()
			testwait.Until(t, "the new issue to wait for the pass", func() (int, bool) {
				var waiting int
				if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
					where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting > 0
			})
			passErr := settle(names)
			if passErr == nil {
				passErr = pass.Commit(ctx)
			} else if err := pass.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			createdErr := testwait.Receive(t, "the new issue", created)
			if stopped := passErr != nil || createdErr != nil; stopped == ahead {
				t.Fatalf("the pass ends with %v and the new issue with %v; want one of them stopped: %t", passErr, createdErr, !ahead)
			}
			if !ahead {
				return
			}
			if err := (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, ""); err != nil {
				t.Fatal(err)
			}
			for _, number := range numbers {
				var claims []string
				if err := pool.QueryRow(ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&claims); err != nil || !slices.Contains(claims, issue) {
					t.Errorf("#%d is claimed by %v, %v; want the new issue %s", number, claims, err, issue)
				}
			}
		})
	}
}
