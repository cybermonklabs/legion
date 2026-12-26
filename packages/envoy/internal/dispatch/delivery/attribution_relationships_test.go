package delivery

import (
	"testing"
	"time"
)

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
	if _, err := pool.Exec(ctx, `insert into merge_bot_outcomes(repo,number,head,kind,ended_at,target_project_key)
		values($1,$2,$3,'landed',now(),'KLEFT')`, head.Repo, head.Number, head.HeadSHA); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	head.IssueKey = &right
	if _, err := upsertPullRequestHeadInTx(ctx, tx, nil, head); err != nil {
		t.Fatal(err)
	}
	var target string
	if err := tx.QueryRow(ctx, `select target_project_key from merge_bot_outcomes where repo=$1 and number=$2`, head.Repo, head.Number).Scan(&target); err != nil || target != "KRIGHT" {
		t.Fatalf("uncommitted outcome target = %q, %v; want KRIGHT", target, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select target_project_key from merge_bot_outcomes where repo=$1 and number=$2`, head.Repo, head.Number).Scan(&target); err != nil || target != "KLEFT" {
		t.Fatalf("rolled-back outcome target = %q, %v; want KLEFT", target, err)
	}
}

func TestDeliveryPullRequestKeyFailureRollsBackAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left := seedHeadIssue(t, ctx, pool, 8102)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8102, Title: "work", URL: "https://github.com/acme/widgets/pull/8102", Author: "alice", IssueKey: &left}
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update delivery_changes set target_project_key='old-target'
		where repo=$1 and ref=$2 and kind='pull_request'`, pr.Repo, "8102"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create function refuse_relationship_key() returns trigger language plpgsql as $$
		begin raise exception 'relationship key refused'; end $$;
		create trigger refuse_relationship_key before update of target_project_key on delivery_changes
		for each row execute function refuse_relationship_key()`); err != nil {
		t.Fatal(err)
	}
	pr.IssueKey = nil
	if err := UpsertPullRequest(ctx, pool, pr); err == nil {
		t.Fatal("attribution committed after its dependent key update was refused")
	}
	var issue string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo=$1 and number=$2`, pr.Repo, pr.Number).Scan(&issue); err != nil || issue != left {
		t.Fatalf("attribution after refused key = %q, %v; want %s", issue, err, left)
	}
}

func TestDeliveryPullRequestCopiesLiveKeysBeforeCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8103)
	pr := DeliveryPullRequest{Repo: "acme/widgets", Number: 8103, Title: "work", URL: "https://github.com/acme/widgets/pull/8103", Author: "alice", IssueKey: &issue}
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update delivery_changes set target_project_key='old-target'
		where repo=$1 and ref='8103' and kind='pull_request'`, pr.Repo); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pr.IssueKey = nil
	if err := upsertPullRequestRow(ctx, tx, pr, false, nil); err != nil {
		t.Fatal(err)
	}
	var stale int
	if err := tx.QueryRow(ctx, `select count(*) from delivery_changes where repo=$1 and ref='8103'
		and kind='pull_request' and target_project_key is distinct from ''`, pr.Repo).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("uncommitted stale delivery targets = %d, %v; want none", stale, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var target string
	if err := pool.QueryRow(ctx, `select target_project_key from delivery_changes where repo=$1 and ref='8103'
		and kind='pull_request' order by seq limit 1`, pr.Repo).Scan(&target); err != nil || target != "old-target" {
		t.Fatalf("rolled-back delivery target = %q, %v; want old-target", target, err)
	}
}

func TestStoredAttributionMovesCopyEveryLiveKey(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"move head", "follow head", "move unheaded"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 8104)
			const number = 8104
			if name != "move unheaded" {
				head := attributedHeadRow(number, &issue, sourceTitleBody)
				if name == "move head" {
					head.State = "merged"
				} else {
					head.IssueKey = nil
				}
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into merge_bot_outcomes(repo,number,head,kind,ended_at,target_project_key)
					values($1,$2,$3,'landed',now(),'old-target')`, head.Repo, number, head.HeadSHA); err != nil {
					t.Fatal(err)
				}
			}
			merged := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: number, Title: "work", URL: "https://github.com/acme/widgets/pull/8104",
				Author: "alice", IssueKey: &issue, MergedAt: &merged,
				Attribution: ownHead("acme/widgets", AttributionInputs{}),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update delivery_changes set target_project_key='old-target'
				where repo='acme/widgets' and ref='8104' and kind='pull_request'`); err != nil {
				t.Fatal(err)
			}
			if n, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 100); err != nil || n != 1 {
				t.Fatalf("stored attribution moved %d rows, %v; want one", n, err)
			}
			var issueAfter *string
			if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo='acme/widgets' and number=8104`).Scan(&issueAfter); err != nil || issueAfter != nil {
				t.Fatalf("stored attribution = %v, %v; want none", issueAfter, err)
			}
			var stale int
			if err := pool.QueryRow(ctx, `select count(*) from delivery_changes where repo='acme/widgets' and ref='8104'
				and kind='pull_request' and target_project_key is distinct from ''`).Scan(&stale); err != nil || stale != 0 {
				t.Fatalf("stale delivery-change targets = %d, %v; want none", stale, err)
			}
			if name == "move head" {
				var target string
				if err := pool.QueryRow(ctx, `select target_project_key from merge_bot_outcomes where repo='acme/widgets' and number=8104`).Scan(&target); err != nil || target != "" {
					t.Fatalf("head-move outcome target = %q, %v; want empty", target, err)
				}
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
