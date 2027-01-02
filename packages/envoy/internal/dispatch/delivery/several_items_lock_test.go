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
		"a commit of the head":              `select store_pull_request_commit_keys(repo, number, head_sha, base_ref, array[$3::text], '{}', 1) from pull_request_heads where repo = $1 and number = $2`,
		"the trailer of a commit":           `select store_pull_request_commit_keys(repo, number, head_sha, base_ref, '{}', array[$3::text], 1) from pull_request_heads where repo = $1 and number = $2`,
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

// A new issue holds its key and is about to take the address of its link. A head that cites that address and moves its pull
// request to another issue waits for the delivery change log. So a write of a delivery that waits for the key cannot hold the
// change log yet.
func TestAWriteOfADeliveryWaitsForAKeyBeforeItLocksTheChangeLog(t *testing.T) {
	t.Parallel()
	const (
		number, citing = 721, 722
		unmade         = "GDGT-900"
		cited          = "https://github.com/acme/gadgets/issues/60"
	)
	named := AttributionInputs{TitleKeys: []string{unmade}, TitleOnlyKeys: []string{unmade}}
	delivered := func(number int, title string, inputs AttributionInputs) DeliveryPullRequest {
		return DeliveryPullRequest{
			Repo: gadgetsRepo, Number: number, Title: title, URL: firstSourceURL(number), Author: "octocat",
			MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, inputs),
		}
	}
	for _, tc := range []struct {
		name, stored string
		headRead     bool
		write        func(ctx context.Context, pool *store.Pool) error
	}{
		{name: "a completed pull request", write: func(ctx context.Context, pool *store.Pool) error {
			return UpsertPullRequest(ctx, pool, delivered(number, unmade+": work", named))
		}},
		{name: "a later title and a citation beside a head that was read whole", stored: "Work", headRead: true, write: func(ctx context.Context, pool *store.Pool) error {
			later := named
			later.CitedIssues = []string{cited}
			return UpsertPullRequest(ctx, pool, delivered(number, unmade+": work", later))
		}},
		{name: "the inputs that a read found", stored: "Work", write: func(ctx context.Context, pool *store.Pool) error {
			var listed time.Time
			if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&listed); err != nil {
				return err
			}
			return StoreAttributionInputs(ctx, pool, gadgetsRepo, number, listed, *ownHead(gadgetsRepo, named), nil)
		}},
		{name: "forgotten inputs beside a title that names the key", stored: unmade + ": work", write: func(ctx context.Context, pool *store.Pool) error {
			return ForgetAttributionInputs(ctx, pool, gadgetsRepo, number)
		}},
		{name: "a deleted delivery whose title names the key", stored: unmade + ": work", write: func(ctx context.Context, pool *store.Pool) error {
			left, err := DeletePullRequest(ctx, pool, DeliverySettings{}, gadgetsRepo, number, time.Now().Add(time.Hour))
			if err == nil && left {
				err = errors.New("the delivery stays")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, citing, &pull)
			read := func(pool *store.Pool) error {
				return NewAttributor().RefreshPullRequestHead(rig.ctx, pool, fake.newTestClient(), nil, nil, gadgetsRepo, citing, time.Now())
			}
			if err := read(rig.pool); err != nil {
				t.Fatalf("store the head that cites nothing yet: %v", err)
			}
			if err := UpsertPullRequest(rig.ctx, rig.pool, delivered(citing, "Work", AttributionInputs{})); err != nil {
				t.Fatalf("store its delivery: %v", err)
			}
			if tc.stored != "" {
				if err := UpsertPullRequest(rig.ctx, rig.pool, delivered(number, tc.stored, AttributionInputs{})); err != nil {
					t.Fatalf("store the delivery: %v", err)
				}
			}
			if tc.headRead {
				claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
					values ($1, $2, $3, 'work', 'main', 'merged', 'Work', 'none')`, gadgetsRepo, number, commitNumbered(1))
				storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, number)
			}

			created := openGadgetsIssue(t, rig.pool, unmade, 900)
			writerPool, writer := oneConnectionPool(t, rig.pool)
			written := make(chan error, 1)
			go func() { written <- tc.write(rig.ctx, writerPool) }()
			if err, ended := storetest.WaitForQueuedBehind(t, created, writer, written); ended {
				t.Fatalf("the write of the delivery ends with %v, want it to wait for the new issue", err)
			}
			pull.body, pull.updated = "Closes "+cited+".\n\nDispatch: "+rig.own, firstSourceMerged.Add(time.Hour).Format(time.RFC3339)
			headPool, head := oneConnectionPool(t, rig.pool)
			moved := make(chan error, 1)
			go func() { moved <- read(headPool) }()
			headErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: rig.pool}, writer, head, moved)
			if !ended {
				t.Error("the head waits for the write of the delivery, which waits for the new issue")
			}
			requireNotDeadlocked(t, "the new issue with its link", linkAndCommit(rig.ctx, created, unmade, cited))
			if !ended {
				headErr = testwait.Receive(t, "the head", moved)
			}
			requireNotDeadlocked(t, "the head", headErr)
			requireNotDeadlocked(t, "the write of the delivery", testwait.Receive(t, "the write of the delivery", written))
			requireItemClaim(t, rig.pool, number, unmade)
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
		"the title of a delivery that follows the head to no issue": func(t *testing.T, rig *itemProtectionRig) {
			deliver(t, rig, unmade+": work", &rig.own, cited)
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

// Two pull requests with one head commit share its runs. So a pass that held a run while it waits for a new issue could hold
// up a write of the other one, which can hold the address of the issue's link.
func TestAPassWaitsForAKeyBeforeItLocksARun(t *testing.T) {
	t.Parallel()
	const number, unmade = 724, "GDGT-900"
	rig := newItemProtectionRig(t)
	if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: number, Title: "Work", URL: firstSourceURL(number), Author: "octocat",
		IssueKey: &rig.away, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
	}); err != nil {
		t.Fatalf("store the delivery: %v", err)
	}
	rig.recordRun(t, number)
	seedHeadRowIDs(t, rig.ctx, rig.pool, gadgetsRepo, number, rig.away)
	rig.link(t, rig.own, firstSourceURL(number))
	claimMarkExec(t, rig.pool, `update delivery_pull_requests set attribution_commit_keys = array[$3::text] where repo = $1 and number = $2`, gadgetsRepo, number, unmade)

	created := openGadgetsIssue(t, rig.pool, unmade, 900)
	pool, pid := oneConnectionPool(t, rig.pool)
	passed := make(chan error, 1)
	go func() {
		moved, err := NewAttributor().AttributePullRequests(rig.ctx, pool, nil, AttributionResolveBatch)
		if err == nil && moved == 0 {
			err = errors.New("the pass moved no row")
		}
		passed <- err
	}()
	if err, ended := storetest.WaitForQueuedBehind(t, created, pid, passed); ended {
		t.Fatalf("the pass ends with %v, want it to wait for the new issue", err)
	}
	var free int
	if err := created.QueryRow(rig.ctx, `select count(*) from (select from delivery_runs where repo = $1 and run_id = $2 for no key update skip locked) run`, gadgetsRepo, number).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free != 1 {
		t.Error("the pass waits for the new issue and holds the run of its pull request")
	}
	if err := created.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass", passed); err != nil {
		t.Errorf("the pass: %v", err)
	}
	requireItemClaim(t, rig.pool, number, unmade)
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

// TestAPassCreditsManyPullRequestsInShortTransactions stores one of them under two spellings of its repository, at the place
// where the first transaction ends.
func TestAPassCreditsManyPullRequestsInShortTransactions(t *testing.T) {
	t.Parallel()
	const first, pulls = 801, 2*attributionMovesTogether + 1
	const twice = first + attributionMovesTogether - 1
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 1)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, pull_repository_id)
		select $1, number, lpad(to_hex(number), 40, '0'), 'work', 'main', 'merged', 'the work', 'none', $4
		from generate_series($2::integer, $3::integer) number`, gadgetsRepo, first, first+pulls-1, testRepositoryID(gadgetsRepo)); err != nil {
		t.Fatalf("store the heads, which hold GitHub's id of the repository: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_title_keys,
			attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
			attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		select repo, number, $4 || ': the work', 'https://github.com/' || $1 || '/pull/' || number, 'octocat', now(), array[$4::text], '{}', '{}', '{}', '{}', '{}', array[$4::text], $1
		from (select $1::text as repo, number from generate_series($2::integer, $3::integer) number union all select 'Acme/Gadgets', $5::integer) stored`,
		gadgetsRepo, first, first+pulls-1, issue, twice); err != nil {
		t.Fatalf("store the pull requests that nobody is credited with: %v", err)
	}
	if _, err := pool.Exec(ctx, `create table credited (writer xid8 not null, number integer not null);
		create function note_credit() returns trigger language plpgsql as $$ begin
			insert into credited values (pg_current_xact_id(), new.number);
			return null;
		end $$;
		create trigger note_credit after update of issue_key on delivery_pull_requests for each row
			when (old.issue_key is distinct from new.issue_key) execute function note_credit()`); err != nil {
		t.Fatalf("note each credit: %v", err)
	}
	changed, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch)
	if err != nil || changed != pulls+1 {
		t.Fatalf("the pass credited %d rows, %v; want %d", changed, err, pulls+1)
	}
	var sizes []int
	if err := pool.QueryRow(ctx, `select array_agg(size order by writer) from (select writer, count(distinct number)::integer as size from credited group by writer) written`).Scan(&sizes); err != nil {
		t.Fatal(err)
	}
	if want := []int{attributionMovesTogether, attributionMovesTogether, 1}; !slices.Equal(sizes, want) {
		t.Errorf("the transactions credited %v pull requests, want %v", sizes, want)
	}
	var writers, uncredited int
	if err := pool.QueryRow(ctx, `select (select count(distinct writer) from credited where number = $1),
		(select count(*) from delivery_pull_requests where issue_key is distinct from $2)`, twice, issue).Scan(&writers, &uncredited); err != nil {
		t.Fatal(err)
	}
	if writers != 1 || uncredited != 0 {
		t.Errorf("the two rows of #%d were credited in %d transactions, and %d rows have no credit; want one transaction and none", twice, writers, uncredited)
	}
	if again, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil || again != 0 {
		t.Errorf("a second pass changed %d rows, %v; want none", again, err)
	}
}
