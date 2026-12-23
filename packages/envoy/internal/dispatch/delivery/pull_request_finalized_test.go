package delivery

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAMergeIntoMainIsProtectedDelivery(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "main", "a2", "merged", true, 1, false, false)
}

func TestAMergeIntoAnotherIssuesBranchIsFinalizedButNotProtected(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "infra-x/branch", "a2", "merged", false, 1, false, false)
}

func TestAnA1FinalizedMergeOpensNoArchitectObligation(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "main", "a1", "merged", true, 0, false, false)
}

func TestAnOrdinaryCloseRecordsClosedUnmerged(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "main", "a2", "closed_unmerged", false, 1, false, false)
}

func TestAnUnreadMergeOutcomeReachesTheArchitectAndTheReadOutcomeFollows(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "main", "a2", "merged", true, 1, true, false)
}

func TestAFinalizedMergeWhileStoppedReachesTheNextRun(t *testing.T) {
	t.Parallel()
	testFinalizedWebhook(t, "main", "a2", "merged", true, 1, false, true)
}

func testFinalizedWebhook(t *testing.T, base, mode, wantOutcome string, wantProtected bool, wantObligations int, coldRetry, stopped bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 621)
	if _, err := pool.Exec(ctx, `update issues set mode = $2 where key = $1`, issue, mode); err != nil {
		t.Fatal(err)
	}
	if stopped {
		if _, err := pool.Exec(ctx, `update issues set status='backlog',run_epoch=2 where key=$1`, issue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into work_records(issue_key,record_revision) values ($1, 8)`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into work_tasks (issue_key,task_id) values ($1,'delivery')`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into work_pr_bindings (repo,number,issue_key,task_id,carrier_issue)
		values ('acme/widgets',621,$1,'delivery',$1)`, issue); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var failDefault atomic.Bool
	failDefault.Store(coldRetry)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, r *http.Request) {
		if installationIDFromToken(r) != 1 {
			t.Errorf("repository request used %q, want installation 1", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if failDefault.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mustEncode(t, w, map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/pulls/621", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 621, "title": issue + " work", "state": "closed", "merged": true,
			"merge_commit_sha": strings.Repeat("b", 40), "html_url": "https://github.com/acme/widgets/pull/621",
			"head": map[string]any{"ref": "legion/work", "sha": strings.Repeat("a", 40), "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": base, "repo": map[string]any{"full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	broker := events.NewBroker()
	attributor := NewAttributor()
	if !coldRetry {
		NewReconcile(pool, client, broker, attributor).runOnce(ctx)
	}
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, broker, nil, attributor)
	at := time.Now().UTC().Truncate(time.Second)
	commit := strings.Repeat("b", 40)
	payload := map[string]string{
		"kind": "pr", "action": "closed", "state": "closed", "merged": "true", "repo": "acme/widgets", "number": "621",
		"title": issue + " work", "head_ref": "legion/work", "head_repo": "acme/widgets",
		"head_sha": strings.Repeat("a", 40), "base_ref": base, "url": "https://github.com/acme/widgets/pull/621",
		"updated_at": at.Format(time.RFC3339), "merged_at": at.Format(time.RFC3339), "merge_commit_sha": commit,
	}
	if coldRetry {
		if _, err := intake.recordPullRequestHead(ctx, payload, 621); err != nil {
			t.Fatalf("a failed protected-base read must still store the head: %v", err)
		}
		var heads int
		if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads
			where repo='acme/widgets' and number=621 and state='merged' and merge_commit_sha=$1`, commit).Scan(&heads); err != nil || heads != 1 {
			t.Fatalf("failed default read dropped the merged head: %d (%v)", heads, err)
		}
		var unreadReason string
		if err := pool.QueryRow(ctx, `select unread_reason from work_pr_finalized where issue_key=$1 and outcome='unread'`, issue).
			Scan(&unreadReason); err != nil || unreadReason == "" {
			t.Fatalf("failed branch read did not leave an unread outcome: %q (%v)", unreadReason, err)
		}
		payload["action"], payload["updated_at"] = "labeled", at.Add(time.Minute).Format(time.RFC3339)
		if _, err := intake.recordPullRequestHead(ctx, payload, 621); err != nil {
			t.Fatal(err)
		}
		var outcome string
		if err := pool.QueryRow(ctx, `select outcome from work_pr_finalized where issue_key=$1`, issue).
			Scan(&outcome); err != nil || outcome != "unread" {
			t.Fatalf("a later labeled webhook must leave the unknown base unread: %q (%v)", outcome, err)
		}
		payload["action"], payload["updated_at"] = "closed", at.Add(2*time.Minute).Format(time.RFC3339)
		var unread, obligations int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from events where issue_key=$1 and type='pull_request.finalized'
			   and payload->'payload'->>'outcome'='unread' and nullif(payload->'payload'->>'unread_reason','') is not null),
			(select count(*) from work_obligations where addressed_issue=$1 and kind='pull_request_finalized')`, issue).
			Scan(&unread, &obligations); err != nil || unread != 1 || obligations != 0 {
			t.Fatalf("unread merge produced %d reasoned notices and %d obligations (%v), want one notice and no obligation", unread, obligations, err)
		}
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 621, at); err != nil {
			t.Fatal(err)
		}
		if offered, err := ListStalePullRequestHeads(ctx, pool, 50); err != nil || len(offered) != 0 {
			t.Fatalf("a recently checked unread head was offered again: %+v (%v)", offered, err)
		}
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 621, at.Add(-2*ReconcileInterval)); err != nil {
			t.Fatal(err)
		}
		failDefault.Store(false)
		NewReconcile(pool, client, broker, attributor).runOnce(ctx)
		var reconciled string
		if err := pool.QueryRow(ctx, `select outcome from work_pr_finalized where issue_key=$1`, issue).
			Scan(&reconciled); err != nil || reconciled != "merged" {
			t.Fatalf("reconcile did not settle unread without another webhook: %q (%v)", reconciled, err)
		}
	}
	observations := []string{"false", "false"}
	if wantOutcome == "merged" {
		observations = []string{"true", "true", "false"}
	}
	for _, merged := range observations {
		payload["merged"] = merged
		if _, err := intake.recordPullRequestHead(ctx, payload, 621); err != nil {
			t.Fatal(err)
		}
	}
	if stopped {
		var status string
		var epoch int64
		if err := pool.QueryRow(ctx, `select status,run_epoch from issues where key=$1`, issue).Scan(&status, &epoch); err != nil || status != "backlog" || epoch != 2 {
			t.Fatalf("finalization advanced a stopped issue: %s epoch %d (%v)", status, epoch, err)
		}
		if _, err := pool.Exec(ctx, `update issues set status='todo' where key=$1`, issue); err != nil {
			t.Fatal(err)
		}
		var recordedEpoch int64
		if err := pool.QueryRow(ctx, `select (engine_payload->>'run_epoch')::bigint from events
			where issue_key=$1 and type='pull_request.finalized'`, issue).Scan(&recordedEpoch); err != nil || recordedEpoch != 2 {
			t.Fatalf("next run's finalization has epoch %d (%v)", recordedEpoch, err)
		}
	}
	var outcome, gotBase string
	var gotCommit *string
	var protected bool
	var obligation *string
	err := pool.QueryRow(ctx, `select outcome,base_ref,merged_commit,protected_base,obligation_id::text
		from work_pr_finalized where issue_key=$1 and repo='acme/widgets' and number=621`, issue).
		Scan(&outcome, &gotBase, &gotCommit, &protected, &obligation)
	var commitMatches bool
	if wantOutcome == "merged" {
		commitMatches = gotCommit != nil && *gotCommit == commit
	} else {
		commitMatches = gotCommit == nil
	}
	if err != nil || outcome != wantOutcome || gotBase != base || !commitMatches || protected != wantProtected || (obligation != nil) != (wantObligations != 0) {
		t.Fatalf("finalization = %s %s commit=%v protected=%t obligation=%v (%v); want %s %s protected=%t, obligations=%d",
			outcome, gotBase, gotCommit, protected, obligation, err, wantOutcome, base, wantProtected, wantObligations)
	}
	var moved bool
	if err := pool.QueryRow(ctx, `select last_movement_at is not null from work_tasks where issue_key=$1 and task_id='delivery'`, issue).
		Scan(&moved); err != nil || !moved {
		t.Fatalf("finalization did not move its task: %t (%v)", moved, err)
	}
	var eventBase string
	var eventProtected bool
	if err := pool.QueryRow(ctx, `select payload->'payload'->>'base_ref',(payload->'payload'->>'protected_base')::boolean
		from events where issue_key=$1 and type='pull_request.finalized' and payload->'payload'->>'outcome'<>'unread'`, issue).Scan(&eventBase, &eventProtected); err != nil || eventBase != base || eventProtected != wantProtected {
		t.Fatalf("event has base %q protected=%t (%v); want %q protected=%t", eventBase, eventProtected, err, base, wantProtected)
	}
	eventCount := 1
	if coldRetry {
		eventCount++
		var outcomes []string
		if err := pool.QueryRow(ctx, `select array_agg(payload->'payload'->>'outcome' order by seq) from events
			where issue_key=$1 and type='pull_request.finalized'`, issue).Scan(&outcomes); err != nil ||
			len(outcomes) != 2 || outcomes[0] != "unread" || outcomes[1] != "merged" {
			t.Fatalf("finalization sequence=%v (%v), want unread then merged", outcomes, err)
		}
	}
	for _, row := range []struct {
		query string
		want  int
	}{
		{`select count(*) from work_obligations where addressed_issue=$1 and kind='pull_request_finalized' and record_revision=8`, wantObligations},
		{`select count(*) from events where issue_key=$1 and type='pull_request.finalized'`, eventCount},
		{`select count(*) from events where issue_key=$1 and type='work.obligation_opened'`, wantObligations},
	} {
		var got int
		if err := pool.QueryRow(ctx, row.query, issue).Scan(&got); err != nil || got != row.want {
			t.Errorf("%s = %d, %v; want %d", row.query, got, err, row.want)
		}
	}
}
