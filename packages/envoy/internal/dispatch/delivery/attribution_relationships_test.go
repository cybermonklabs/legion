package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	outcomesOfPullRequest  = `merge_bot_outcomes where repo = $1 and number = $2`
	changesOfPullRequest   = `delivery_changes where repo = $1 and ref = ($2::integer)::text and kind = 'pull_request'`
	targetsDeliveryProject = `["` + deliveryProject + `"]`
)

func requireTargets(t *testing.T, ctx context.Context, q store.Queryer, what, rows, repo string, number int, want string) {
	t.Helper()
	var held []string
	if err := q.QueryRow(ctx, `
		select coalesce(array_agg(distinct coalesce(to_jsonb(target_project_keys)::text, 'unknown')), '{}') from `+rows,
		repo, number).Scan(&held); err != nil {
		t.Fatalf("read the targets of %s: %v", what, err)
	}
	if !slices.Equal(held, []string{want}) {
		t.Fatalf("%s hold the targets %q, want every row to hold %s", what, held, want)
	}
}

func TestAHeadKeysTheCIRowsStoredBeforeIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const checkRun = `ci_check_runs where repo = $1 and check_run_id = $2`
	storeCheckRun := func(id int, head string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
			values (true, $1, 'acme/widgets', $2, now(), now(), $1, 1, 'check-run-' || $1::bigint)`, id, head); err != nil {
			t.Fatalf("store the check run of %s: %v", head, err)
		}
	}
	issue := seedHeadIssue(t, ctx, pool, 8105)
	head := attributedHeadRow(8105, &issue, sourceTitleBody)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: head.Repo, Number: head.Number, Title: head.Title, URL: head.URL, Author: "alice", IssueKey: &issue,
		Attribution: ownHead(head.Repo, AttributionInputs{TitleOnlyKeys: []string{issue}, TitleKeys: []string{issue}}),
	}); err != nil {
		t.Fatal(err)
	}
	storeCheckRun(1, head.HeadSHA)
	requireTargets(t, ctx, pool, "the check run before its head", checkRun, head.Repo, 1, `[]`)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the check run after its head", checkRun, head.Repo, 1, targetsDeliveryProject)

	replaced, pushed := strings.Repeat("8b", 20), time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	storeCheckRun(2, replaced)
	requireTargets(t, ctx, pool, "the check run before the push that names its commit", checkRun, head.Repo, 2, `[]`)
	head.HeadSHA, head.EventAt, head.FromEvent, head.Before = strings.Repeat("9c", 20), &pushed, true, replaced
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the check run after the push that names its commit", checkRun, head.Repo, 2, targetsDeliveryProject)
}

func TestPullRequestHeadCopiesLiveKeysBeforeCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, project := range []string{"KLEFT", "KRIGHT"} {
		if _, err := pool.Exec(ctx, `insert into projects(key,name,default_assignee) values($1,$1,'alice')`, project); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into issues(key,project_key,number,title,created_by,rank)
			values($1||'-1',$1,1,$1,'{"kind":"system","id":"test"}','a')`, project); err != nil {
			t.Fatal(err)
		}
	}
	left, right := "KLEFT-1", "KRIGHT-1"
	head := attributedHeadRow(8101, &left, sourceTitleBody)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_bot_outcomes(repo,number,head,kind,ended_at)
		values($1,$2,$3,'landed',now())`, head.Repo, head.Number, head.HeadSHA); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the outcomes before their pull request moved", outcomesOfPullRequest, head.Repo, head.Number, `["KLEFT"]`)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	head = attributedHeadRow(head.Number, &right, sourceTitleBody)
	if _, err := upsertPullRequestHeadInTx(ctx, tx, nil, head); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, tx, "the outcomes in the transaction that moved their pull request", outcomesOfPullRequest, head.Repo, head.Number, `["KRIGHT"]`)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the outcomes after that transaction rolled back", outcomesOfPullRequest, head.Repo, head.Number, `["KLEFT"]`)
}

func TestDeliveryPullRequestKeyFailureRollsBackAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left := seedHeadIssue(t, ctx, pool, 8102)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8102, Title: left + ": work", URL: "https://github.com/acme/widgets/pull/8102", Author: "alice", IssueKey: &left}
	pr.Attribution = ownHead(pr.Repo, AttributionInputs{TitleOnlyKeys: []string{left}, TitleKeys: []string{left}})
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create function refuse_relationship_key() returns trigger language plpgsql as $$
		begin raise exception 'relationship key refused'; end $$;
		create trigger refuse_relationship_key after update on delivery_changes
		for each row when (old.target_project_keys is distinct from new.target_project_keys)
		execute function refuse_relationship_key()`); err != nil {
		t.Fatal(err)
	}
	pr.Author = "bob"
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatalf("store a new author, which moves no key: %v", err)
	}
	requireTargets(t, ctx, pool, "the changes before the attribution moved", changesOfPullRequest, pr.Repo, pr.Number, targetsDeliveryProject)
	pr.Title, pr.IssueKey, pr.Attribution = "renamed work", nil, ownHead(pr.Repo, AttributionInputs{})
	err := UpsertPullRequest(ctx, pool, pr)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Message != "relationship key refused" {
		t.Fatalf("clear the attribution while its dependent key update is refused: %v, want that refusal", err)
	}
	var issue string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number).Scan(&issue); err != nil || issue != left {
		t.Fatalf("attribution after refused key = %q, %v; want %s", issue, err, left)
	}
	requireTargets(t, ctx, pool, "the changes after the refused key", changesOfPullRequest, pr.Repo, pr.Number, targetsDeliveryProject)
}

func TestDeliveryPullRequestCopiesLiveKeysBeforeCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8103)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8103, Title: issue + ": work", URL: "https://github.com/acme/widgets/pull/8103", Author: "alice", IssueKey: &issue}
	pr.Attribution = ownHead(pr.Repo, AttributionInputs{TitleOnlyKeys: []string{issue}, TitleKeys: []string{issue}})
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the changes before the attribution was cleared", changesOfPullRequest, pr.Repo, pr.Number, targetsDeliveryProject)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockPullRequestHead(ctx, tx, pr.Repo, pr.Number); err != nil {
		t.Fatal(err)
	}
	pr.Title, pr.IssueKey, pr.Attribution = "work", nil, ownHead(pr.Repo, AttributionInputs{})
	if err := upsertPullRequestRow(ctx, tx, pr, false, nil); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, tx, "the changes in the transaction that cleared the attribution", changesOfPullRequest, pr.Repo, pr.Number, `[]`)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireTargets(t, ctx, pool, "the changes after that transaction rolled back", changesOfPullRequest, pr.Repo, pr.Number, targetsDeliveryProject)
}

func storeWholeReadNamingNothing(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	tag, err := pool.Exec(ctx, `update pull_request_items i set own_inputs = jsonb_build_object('version', $3::integer, 'url', 'x', 'inputs',
			'{"TitleKeys":[],"CitedIssues":[],"BranchKeys":[],"CommitKeys":[],"BodyTrailerKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[]}'::jsonb
				|| jsonb_build_object('HeadRepo', $1::text))
			|| coalesce((select jsonb_build_object('head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref, 'title', h.title,
				'read_inputs_digest', h.read_inputs_digest) from pull_request_heads h where h.repo = $1 and h.number = $2), '{}')
		where i.repo = $1 and i.number = $2`, repo, number, attributiontext.Version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the whole read of %s#%d in %d items: %v", repo, number, tag.RowsAffected(), err)
	}
	if _, err := pool.Exec(ctx, refreshItemClaims, repo, number); err != nil {
		t.Fatal(err)
	}
}

func TestStoredAttributionMovesCopyEveryLiveKey(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"move head", "follow head", "move unheaded"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 8104)
			const repo, number = "acme/widgets", 8104
			if name != "move unheaded" {
				head, outcomeTargets := attributedHeadRow(number, nil, sourceNone), `[]`
				if name == "move head" {
					head, outcomeTargets = attributedHeadRow(number, &issue, sourceTitleBody), targetsDeliveryProject
					head.State = "merged"
				}
				recordTestRepositoryIDs(t, ctx, pool, repo)
				if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(head)); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into merge_bot_outcomes(repo,number,head,kind,ended_at)
					values($1,$2,$3,'landed',now())`, head.Repo, number, head.HeadSHA); err != nil {
					t.Fatal(err)
				}
				requireTargets(t, ctx, pool, "the outcomes before the stored attribution moved", outcomesOfPullRequest, repo, number, outcomeTargets)
			}
			merged := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: repo, Number: number, Title: "work", URL: "https://github.com/acme/widgets/pull/8104",
				Author: "alice", IssueKey: &issue, MergedAt: &merged,
				Attribution: ownHead(repo, AttributionInputs{}),
			}); err != nil {
				t.Fatal(err)
			}
			storeWholeReadNamingNothing(t, ctx, pool, repo, number)
			requireTargets(t, ctx, pool, "the changes before the stored attribution moved", changesOfPullRequest, repo, number, targetsDeliveryProject)
			if name == "move unheaded" {
				if _, err := pool.Exec(ctx, `update projects set default_repo = null`); err != nil {
					t.Fatal(err)
				}
			}
			var seen string
			if err := pool.QueryRow(ctx, `select concat_ws(' | ', (select jsonb_agg(to_jsonb(h)) from pull_request_heads h where number = 8104), (select jsonb_agg(to_jsonb(d)) from delivery_pull_requests d where number = 8104), (select jsonb_agg(to_jsonb(i)) from project_repository_ids i), (select jsonb_agg(to_jsonb(p)) from projects p))`).Scan(&seen); err != nil {
				t.Fatal(err)
			}
			t.Logf("SEEN %s", seen)
			judging, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			judged, err := NewAttributor().judgeStoredPullRequests(ctx, judging, 100)
			for _, j := range judged {
				t.Logf("JUDGED %+v head %+v wants %v err %v", j, j.head, j.write, err)
			}
			_ = judging.Rollback(ctx)
			if n, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 100); err != nil || n != 1 {
				t.Fatalf("stored attribution moved %d rows, %v; want one", n, err)
			}
			var issueAfter *string
			if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo='acme/widgets' and number=8104`).Scan(&issueAfter); err != nil || issueAfter != nil {
				t.Fatalf("stored attribution = %v, %v; want none", issueAfter, err)
			}
			requireTargets(t, ctx, pool, "the changes after the stored attribution moved", changesOfPullRequest, repo, number, `[]`)
			if name != "move unheaded" {
				requireTargets(t, ctx, pool, "the outcomes after the stored attribution moved", outcomesOfPullRequest, repo, number, `[]`)
			}
			if n, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 100); err != nil || n != 0 {
				t.Fatalf("repeated stored attribution moved %d rows, %v; want none", n, err)
			}
		})
	}
}

func TestPullRequestUpsertKeepsIdempotencyAcrossTransactionBoundary(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8105, Title: "first", URL: "https://github.com/acme/widgets/pull/8105", Author: "alice"}
	for range 2 {
		if err := UpsertPullRequest(ctx, pool, pr); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number); got != 1 {
		t.Fatalf("unkeyed repeated upsert stored %d rows; want one", got)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_changes where repo=$1 and ref='8105' and kind='pull_request'`, pr.Repo); got != 1 {
		t.Fatalf("unkeyed repeated upsert logged %d changes; want one", got)
	}
	keyed := withDeliveryID(ctx, "relationship-upsert")
	pr.Title = "second"
	if err := UpsertPullRequest(keyed, pool, pr); err != nil {
		t.Fatal(err)
	}
	pr.Title = "replayed"
	if err := UpsertPullRequest(keyed, pool, pr); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number).Scan(&title); err != nil || title != "second" {
		t.Fatalf("replayed delivery title = %q, %v; want second", title, err)
	}
	if got := appliedEffects(t, ctx, pool, "relationship-upsert"); got[effectPullRequest] != 1 || len(got) != 1 {
		t.Fatalf("replayed effects = %v; want one pull_request claim", got)
	}
}
