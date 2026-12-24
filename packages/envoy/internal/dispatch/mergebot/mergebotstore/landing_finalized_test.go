package mergebotstore_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestAJournalledMergeStaysMergedWhenGitHubLaterClosesThePullRequest(t *testing.T) {
	t.Parallel()
	st, pool, staging := stagingFixture(t)
	ctx := t.Context()
	layer := staging.Members[0]
	const issue = "PFNL-1"
	if _, err := pool.Exec(ctx, `insert into projects(key,name,default_assignee,default_repo) values ('PFNL','Finalization','alice',$1)`, staging.Repo); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issues(key,project_key,number,title,created_by,rank,mode)
		values ($1,'PFNL',1,'Finalization','{"kind":"system","id":"test"}','U','a2')`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into repository_protected_bases (repo,base_ref,source)
		values (lower($1),'main','github_default')`, staging.Repo); err != nil {
		t.Fatalf("seed the repository's confirmed default branch: %v", err)
	}
	broker := events.NewBroker()
	now := time.Now().UTC()
	head := delivery.PullRequestHead{
		Repo: staging.Repo, Number: layer.Number, HeadSHA: layer.Head, BaseRef: "main", State: "open",
		IssueKey: new(issue), AttributionSource: "branch", AttributionComplete: true, EventAt: &now,
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	ok, err := st.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand)
	if err != nil || !ok {
		t.Fatalf("pass staging: %v, %v", ok, err)
	}
	id, err := st.IntendMerge(ctx, staging.Repo, staging.ID, []mergebot.Member{layer}, "base-before")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("c", 40)
	layers := []mergebot.MergeLayer{{Number: layer.Number, Head: layer.Head, Commit: commit, LandedAt: now}}
	if _, err := pool.Exec(ctx, `create function reject_finalization_obligation() returns trigger language plpgsql as $$
		begin raise exception 'planted obligation failure'; end $$;
		create trigger reject_finalization_obligation before insert on work_obligations
		for each row execute function reject_finalization_obligation()`); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmMerge(ctx, id, layers, false); err == nil || !strings.Contains(err.Error(), "planted obligation failure") {
		t.Fatalf("confirmation without its obligation returned %v; want the planted failure", err)
	}
	var confirmed bool
	var before string
	if err := pool.QueryRow(ctx, `select m.confirmed_at is not null,h.state
		from merge_bot_merges m join pull_request_heads h on h.repo=m.repo and h.number=$2 where m.id=$1`, id, layer.Number).
		Scan(&confirmed, &before); err != nil || confirmed || before != "open" {
		t.Fatalf("after rollback: confirmed=%t head=%s (%v); want unconfirmed and open", confirmed, before, err)
	}
	if _, err := pool.Exec(ctx, `drop trigger reject_finalization_obligation on work_obligations`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.ConfirmMerge(ctx, id, layers, false); err != nil {
			t.Fatal(err)
		}
	}
	var state, outcome, mergedCommit string
	if err := pool.QueryRow(ctx, `select h.state,f.outcome,f.merged_commit from pull_request_heads h
		join work_pr_finalized f on f.repo=lower(h.repo) and f.number=h.number where f.issue_key=$1`, issue).
		Scan(&state, &outcome, &mergedCommit); err != nil || state != "merged" || outcome != "merged" || mergedCommit != commit {
		t.Fatalf("journal finalization: head=%s outcome=%s commit=%s (%v)", state, outcome, mergedCommit, err)
	}
	later := now.Add(time.Second)
	head.State, head.FromEvent, head.EventAt = "closed", true, &later
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordOutcomes(ctx, []mergebot.Outcome{{
		Repo: staging.Repo, Number: layer.Number, Head: layer.Head, Kind: mergebot.OutcomeLeftOther, At: later,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select h.state,f.outcome,f.merged_commit from pull_request_heads h
		join work_pr_finalized f on f.repo=lower(h.repo) and f.number=h.number where f.issue_key=$1`, issue).
		Scan(&state, &outcome, &mergedCommit); err != nil || state != "merged" || outcome != "merged" || mergedCommit != commit {
		t.Fatalf("after close: head=%s outcome=%s commit=%s (%v); want the journalled merge", state, outcome, mergedCommit, err)
	}
	var finalized, obligations int
	if err := pool.QueryRow(ctx, `select (select count(*) from events where issue_key=$1 and type='pull_request.finalized'),
		(select count(*) from work_obligations where addressed_issue=$1 and kind='pull_request_finalized')`, issue).
		Scan(&finalized, &obligations); err != nil || finalized != 1 || obligations != 1 {
		t.Fatalf("after close: %d events, %d obligations (%v); want one each", finalized, obligations, err)
	}
}

func TestLeavingTheQueueRecordsOneUnprotectedOutcomeAndStillAllowsAnOrdinaryClose(t *testing.T) {
	t.Parallel()
	st, pool := openStore(t)
	ctx := t.Context()
	const issue, repo, number = "PFNL-2", "acme/widgets", 42
	if _, err := pool.Exec(ctx, `insert into projects(key,name,default_assignee,default_repo) values ('PFNL','Finalization','alice','acme/widgets');
		insert into issues(key,project_key,number,title,created_by,rank,mode) values
		('PFNL-2','PFNL',2,'Finalization','{"kind":"system","id":"test"}','U','a2')`); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	now := time.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "open",
		IssueKey: new(issue), AttributionComplete: true, EventAt: &now,
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	left := mergebot.Outcome{Repo: repo, Number: number, Head: head.HeadSHA, Kind: mergebot.OutcomeLeftOther, At: now.Add(time.Second)}
	for range 2 {
		if err := st.RecordOutcomes(ctx, []mergebot.Outcome{left}); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(wantState, wantOutcome string, wantEvents int) {
		t.Helper()
		var state, outcome string
		var protected bool
		var n int
		err := pool.QueryRow(ctx, `select h.state, f.outcome, f.protected_base,
			(select count(*) from events where issue_key=$3 and type='pull_request.finalized')
			from pull_request_heads h join work_pr_finalized f on f.repo=lower(h.repo) and f.number=h.number
			where f.repo=$1 and f.number=$2 and f.issue_key=$3`, repo, number, issue).Scan(&state, &outcome, &protected, &n)
		if err != nil || state != wantState || outcome != wantOutcome || protected || n != wantEvents {
			t.Fatalf("head = %q; outcome = %q, protected = %t, events = %d (%v); want %q, %q, false, %d",
				state, outcome, protected, n, err, wantState, wantOutcome, wantEvents)
		}
	}
	assert("open", "left_queue", 1)
	later := left.At.Add(time.Second)
	head.State, head.FromEvent, head.EventAt = "closed", true, &later
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	assert("closed", "closed_unmerged", 2)
}
