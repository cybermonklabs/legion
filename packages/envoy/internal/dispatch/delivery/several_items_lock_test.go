//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			for _, number := range numbers {
				requireItemClaim(t, pool, number, issue)
			}
		})
	}
}

// TestTheLocksTakenFirstAreThoseThatTheSettlementsTake settles two pull requests after one call took their locks. A
// settlement that took a further one could take a key after an address.
func TestTheLocksTakenFirstAreThoseThatTheSettlementsTake(t *testing.T) {
	t.Parallel()
	const first, second = 711, 712
	repos, numbers := []string{gadgetsRepo, gadgetsRepo}, []int{first, second}
	const stored = `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys)
		select $1, number, 'Work', 'https://github.com/' || $1 || '/pull/' || number, 'octocat', array['GDGT-' || number],
			array['https://github.com/' || $1 || '/issues/' || number], '{}', '{}', '{}', '{}', '{}' from unnest($2::integer[]) number`
	const removed = `delete from delivery_pull_requests where repo = $1 and number = any($2::integer[])`
	for _, tc := range []struct {
		name    string
		before  []string
		settled bool
		want    int
	}{
		{name: "rows that no item holds", before: []string{stored}, want: 4},
		{name: "rows that went before their marks were settled", before: []string{stored, removed}, want: 4},
		{name: "rows whose items are settled", before: []string{stored}, settled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedGadgetsIssue(t, ctx, pool, 1)
			claimMarkExec(t, pool, `insert into pull_request_items (repo, number) select $1, unnest($2::integer[])`, gadgetsRepo, numbers)
			for _, statement := range tc.before {
				claimMarkExec(t, pool, statement, gadgetsRepo, numbers)
			}
			if tc.settled {
				if err := (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, ""); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := lockStoredPullRequestHeads(ctx, tx, repos, numbers); err != nil {
				t.Fatal(err)
			}
			if err := lockUnfoundItemSources(ctx, tx, repos, numbers); err != nil {
				t.Fatal(err)
			}
			if held := sharedValueLocksHeld(t, tx); held != tc.want {
				t.Errorf("the call takes %d locks, want %d", held, tc.want)
			}
			for _, number := range numbers {
				claimMarkExec(t, tx, `select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, number)
			}
			if held := sharedValueLocksHeld(t, tx); held != tc.want {
				t.Errorf("after both settlements the transaction holds %d locks, want the %d that it took first", held, tc.want)
			}
		})
	}
}

// The claims leave these keys out while the head that stands was read whole. A push shows them again, when its transaction can
// hold an address already.
func TestTheLocksTakenFirstHoldTheKeysThatAWholeReadHides(t *testing.T) {
	t.Parallel()
	const number, unmade = 713, "GDGT-900"
	for name, names := range map[string]string{
		"a mark":                            `insert into pull_request_item_claim_marks (repo, number, own_issue_keys) values ($1, $2, array[$3::text])`,
		"the item":                          `update pull_request_items set own_issue_keys = array[$3::text] where repo = $1 and number = $2`,
		"a commit of the head":              `update pull_request_heads set commit_keys = array[$3::text] where repo = $1 and number = $2`,
		"the trailer of a commit":           `update pull_request_heads set commit_trailer_keys = array[$3::text] where repo = $1 and number = $2`,
		"the title of an unread delivery":   `update delivery_pull_requests set title = $3::text || ': work', attribution_head_repo = null where repo = $1 and number = $2`,
		"the commits of an unread delivery": `update delivery_pull_requests set attribution_commit_keys = array[$3::text], attribution_head_repo = null where repo = $1 and number = $2`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			claimMarkExec(t, pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
				values ($1, $2, $3, 'work', 'main', 'open', 'Work', 'none')`, gadgetsRepo, number, commitNumbered(1))
			claimMarkExec(t, pool, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
					attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
					attribution_title_only_keys, attribution_head_repo)
				values ($1, $2, 'Work', 'https://github.com/' || $1 || '/pull/' || $2::integer, 'octocat', '{}', '{}', '{}', '{}', '{}', '{}', '{}', $1)`, gadgetsRepo, number)
			storetest.StoreWholeRead(t, pool, gadgetsRepo, number)
			claimMarkExec(t, pool, names, gadgetsRepo, number, unmade)
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := lockStoredPullRequestHeads(ctx, tx, []string{gadgetsRepo}, []int{number}); err != nil {
				t.Fatal(err)
			}
			pushed := PullRequestHead{Repo: gadgetsRepo, Number: number, Title: "GDGT-901: work"}
			if err := lockUnfoundItemSources(ctx, tx, []string{gadgetsRepo}, []int{number}, pushed.itemSources()); err != nil {
				t.Fatal(err)
			}
			if held := sharedValueLocksHeld(t, tx); held != 2 {
				t.Errorf("the call takes %d locks, want the one on the new key and the one on the hidden key", held)
			}
			claimMarkExec(t, tx, `update pull_request_heads set head_sha = $3, title = $4 where repo = $1 and number = $2`, gadgetsRepo, number, commitNumbered(2), pushed.Title)
			claimMarkExec(t, tx, `select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, number)
			if held := sharedValueLocksHeld(t, tx); held != 2 {
				t.Errorf("after the settlement of the push the transaction holds %d locks, want the 2 that it took first", held)
			}
			var found bool
			if err := tx.QueryRow(ctx, `select $3 = any(unfound_issue_keys) from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number, unmade).Scan(&found); err != nil || !found {
				t.Errorf("the push shows the hidden key: %t, %v; want it shown", found, err)
			}
		})
	}
}

// The body of this head lost its last word, so it names nothing, and its item is settled twice: for the issue that the head
// loses, and for what comes after. The first settlement finds the address that a server of the release before stored. Only
// the second shows the key.
func TestAHeadThatNamesNothingLocksTheKeyThatItShowsAgain(t *testing.T) {
	t.Parallel()
	const (
		number, unmade = 723, "GDGT-900"
		cited          = "https://github.com/acme/gadgets/issues/60"
	)
	deliver := func(t *testing.T, rig *itemProtectionRig, title string, issue *string, cites ...string) {
		claimMarkExec(t, rig.pool, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
				attribution_title_only_keys, attribution_head_repo)
			values ($1, $2, $3, $4, 'octocat', $5, '{}', $6, '{}', '{}', '{}', '{}', '{}', $1)`, gadgetsRepo, number, title, firstSourceURL(number), issue, nonNil(cites))
	}
	for name, seed := range map[string]func(t *testing.T, rig *itemProtectionRig){
		"a key that a whole read had hidden": func(t *testing.T, rig *itemProtectionRig) {
			deliver(t, rig, "Work", nil)
			storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, number)
			claimMarkExec(t, rig.pool, `update pull_request_items set own_issue_keys = array[$3::text] where repo = $1 and number = $2`, gadgetsRepo, number, unmade)
			claimMarkExec(t, rig.pool, `update delivery_pull_requests set attribution_cited_issues = array[$3::text] where repo = $1 and number = $2`, gadgetsRepo, number, cited)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}, body: "Dispatch: " + rig.own}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &pull)
			pool, pid := oneConnectionPool(t, rig.pool)
			read := func() error {
				return NewAttributor().RefreshPullRequestHead(rig.ctx, pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now())
			}
			if err := read(); err != nil {
				t.Fatalf("store the head that names %s: %v", rig.own, err)
			}
			seed(t, rig)

			created := openGadgetsIssue(t, rig.pool, unmade, 900)
			pull.body, pull.updated = "The work.", firstSourceMerged.Add(time.Hour).Format(time.RFC3339)
			stored := make(chan error, 1)
			go func() { stored <- read() }()
			if err, ended := storetest.WaitForQueuedBehind(t, created, pid, stored); ended {
				t.Fatalf("the head is stored with %v, want it to wait for the new issue", err)
			}
			if held := sharedValueLocksHeld(t, rig.pool); held != 0 {
				t.Errorf("the head waits for the new issue and holds %d locks on other keys and addresses, want none", held)
			}
			requireNotDeadlocked(t, "the new issue with its link", linkAndCommit(rig.ctx, created, unmade, cited))
			requireNotDeadlocked(t, "the head", testwait.Receive(t, "the head", stored))
		})
	}
}

func openGadgetsIssue(t *testing.T, pool *store.Pool, key string, number int) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	claimMarkExec(t, tx, `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ($1, 'GDGT', $2, 'New work', 'todo', '{"kind":"system","id":"test"}', $1, $3)`, key, number, gadgetsRepo)
	return tx
}

func linkAndCommit(ctx context.Context, tx pgx.Tx, issue, link string) error {
	if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, issue, link); err != nil {
		return errors.Join(err, tx.Rollback(ctx))
	}
	return tx.Commit(ctx)
}

func requireItemClaim(t *testing.T, pool *store.Pool, number int, issue string) {
	t.Helper()
	if err := (&store.Store{Pool: pool}).SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	var claims []string
	if err := pool.QueryRow(t.Context(), `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&claims); err != nil || !slices.Contains(claims, issue) {
		t.Errorf("#%d is claimed by %v, %v; want the new issue %s", number, claims, err, issue)
	}
}

func commitNumbered(n int) string { return fmt.Sprintf("%040x", n) }

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	if err := lockNamedPullHeads(ctx, tx, repos, numbers, nil, nil); err != nil {
		return err
	}
	return markPullRequestWriter(ctx, tx, repos, numbers)
}
