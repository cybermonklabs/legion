package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func mergeEnvelope(number int, sha string) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "repo": marksRepo, "number": strconv.Itoa(number), "author": "octocat",
		"state": "closed", "merged": "true", "head_sha": sha, "head_ref": "topic", "base_ref": "main",
		"title": "ACME-1: a change", "url": fmt.Sprintf("https://github.com/acme/tools/pull/%d", number),
		"updated_at": "2026-12-01T10:00:00Z",
	}
}

func toolsPullRequest(number int) string {
	return contracts.GithubResourceSubject("acme", "tools", "pr", strconv.Itoa(number))
}

func settleChecks(t *testing.T, client *envoybustest.Client, number int, sha string) {
	t.Helper()
	publishGitHubEnvelope(t, client, contracts.GithubSubject("acme", "tools", fmt.Sprintf("pr.%d.checks", number)),
		settlementPayload(marksRepo, number, sha))
	awaitAcknowledged(t, client)
}

func headState(t *testing.T, ctx context.Context, pool *store.Pool, number int) (state, head string) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select state, head_sha from pull_request_heads where repo = $1 and number = $2`, marksRepo, number).
		Scan(&state, &head); err != nil {
		t.Fatalf("read the head row of acme/tools#%d: %v", number, err)
	}
	return state, head
}

func answerToolsMerge(t *testing.T, fake *fakeGitHub, number int) {
	t.Helper()
	fake.handle(fmt.Sprintf("GET /repos/acme/tools/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": number, "title": "ACME-1: a change", "html_url": fmt.Sprintf("https://github.com/acme/tools/pull/%d", number),
			"user": map[string]any{"login": "octocat"}, "state": "closed", "merged": true,
			"head":       map[string]any{"ref": "topic", "repo": map[string]any{"full_name": marksRepo}},
			"created_at": "2024-01-01T00:00:00Z", "updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
		})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/tools/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a tool", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
}

func TestAMergeAndASettledCheckStoreNoCIRuns(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	logs := captureIntakeLogs(t)
	redeliverHeadWritesSoon(t)
	r.openBucket()
	seedDeliverySettings(t, r.ctx, r.pool)
	const first, second = 101, 102
	heads := map[int]string{first: sha("a"), second: sha("b")}
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	for number, head := range heads {
		r.record(number, head, "unit", uint64(number*10), "completed", "success")
		r.record(number, head, "lint", uint64(number*10+1), "completed", "failure")
		answerToolsMerge(t, fake, number)
	}
	recordReads := testnats.StartUnansweredRelayOn(t, r.url, "$JS.API.STREAM.MSG.GET.KV_"+cievidence.BucketName)
	client, err := envoybustest.ConnectOwningStream([]string{recordReads.URL()}, envoybustest.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the intake: %v", err)
	}
	t.Cleanup(client.Close)
	startIntake(t, newIntake(tuningFor(t), client, r.pool, deliveryTestLeases(t, r.pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, r.ctx, r.pool), NewAttributor()))
	awaitBoundDurable(t, client)
	r.awaitAttaches(1)

	wantNoRuns := func(after string) {
		t.Helper()
		var rows int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from ci_merged_head_runs`).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("after %s: ci_merged_head_runs holds %d rows, %v; want none", after, rows, err)
		}
	}
	wantMarked := func(after string) {
		t.Helper()
		if marks := marksByIssue(t, r.ctx, r.pool)[marksIssue]; marks == 0 {
			t.Errorf("after %s: %s is not marked as owed", after, marksIssue)
		}
		clearMarks(t, r.ctx, r.pool)
	}
	wantDelivered := func(number int) {
		t.Helper()
		var delivered bool
		if err := r.pool.QueryRow(r.ctx, `select exists (select from delivery_pull_requests
			where repo = $1 and number = $2 and issue_key = $3 and $3 = any(attribution_title_keys))`, marksRepo, number, marksIssue).Scan(&delivered); err != nil || !delivered {
			t.Errorf("after the merge of #%d: its delivery for %s, with the key its title names, is stored %t, %v; want it stored", number, marksIssue, delivered, err)
		}
	}
	publish := func(delivery string, number int, changes map[string]string) {
		t.Helper()
		envelope := withTestIDs(mergeEnvelope(number, heads[number]), marksRepo, number)
		envelope["head_repo"] = marksRepo
		maps.Copy(envelope, changes)
		publishDelivery(t, client, toolsPullRequest(number), delivery, envelope)
		awaitAcknowledged(t, client)
	}
	open := func(number int) {
		t.Helper()
		publish(testID(t), number, map[string]string{"action": "opened", "state": "open", "merged": "false", "updated_at": "2026-12-01T09:00:00Z"})
		clearMarks(t, r.ctx, r.pool)
	}
	merge := func(delivery string, number int) {
		t.Helper()
		publish(delivery, number, nil)
		if state, head := headState(t, r.ctx, r.pool, number); state != "merged" || head != heads[number] {
			t.Errorf("the merge of #%d stored it %s at %.7s, want merged at %.7s", number, state, head, heads[number])
		}
		wantDelivered(number)
	}

	open(first)
	settleChecks(t, client, first, heads[first])
	wantMarked("the settled check of the open #101")
	firstMerge := testID(t)
	merge(firstMerge, first)
	wantMarked("the merge of #101")
	wantNoRuns("the merge of #101")
	settleChecks(t, client, first, heads[first])
	wantNoRuns("the settled check of the merged #101")
	for _, delivery := range []string{firstMerge, testID(t)} {
		merge(delivery, first)
		wantNoRuns("the repeated merge of #101 in delivery " + delivery)
	}
	if kept := owedCount(t, r.ctx, r.pool); kept != 0 {
		t.Errorf("after the repeated merges of #101: %d events are kept, want none", kept)
	}

	open(second)
	if reads := recordReads.Sent(); reads != 0 {
		t.Errorf("the intake read the listener's CI record %d times for the events of #101, want none", reads)
	}
	recordReads.Arm(1)
	merge(testID(t), second)
	wantMarked("the merge of #102 while a read of the listener's CI record is not answered")
	wantNoRuns("the merge of #102")
	if back := messagesOf(logs(), eventHandedBackLine); len(back) != 0 {
		t.Errorf("an event was handed back, want each taken at its first delivery: %v", back)
	}
}

func TestAMergeWhoseHeadIsStoredAsksGitHubNothingOnItsRedelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 105)
	seedWindowRepository(t, ctx, pool)
	refuseFirstInsert(t, ctx, pool, "pull_request_window_facts")
	redeliverHeadWritesSoon(t)

	var gitHubRequests, commitReads atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{})
	})
	gitHub := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		gitHubRequests.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})
	client := intakeTestClient(t)
	intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), gitHub,
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{deliveryRepo}
	startIntake(t, intake)
	awaitBoundDurable(t, client)
	var firstDeliveryRequests int64
	handBacks := countHandBacks(t, ctx, pool, intake, func(handBack int32) {
		if handBack == 1 {
			firstDeliveryRequests = gitHubRequests.Load()
		}
	})

	merge := withTestIDs(deployMergePayload(105), deliveryRepo, 105)
	merge["head_repo"] = deliveryRepo
	merge["title"] = "A change"
	merge["body"] = "Follows " + issue + "."
	publishDelivery(t, client, contracts.GithubResourceSubject("acme", "widgets", "pr", "105"), testID(t), merge)
	awaitAcknowledged(t, client)
	if back := handBacks.Load(); back != 1 {
		t.Fatalf("the merge of #105 was handed back %d times, want once, for its refused window write", back)
	}
	if pages, first, all := commitReads.Load(), firstDeliveryRequests, gitHubRequests.Load(); pages != 1 || first == 0 || all != first {
		t.Fatalf("the merge of #105 paged its commits %d times and asked GitHub %d times on its first delivery and %d on its redelivery; want its commits paged once, on the first delivery, and nothing asked on the redelivery",
			pages, first, all-first)
	}
}

func TestAMergeReplayRepairsTheWriteThatOwedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		configured bool
	}{
		{"without delivery settings", false},
		{"with delivery settings", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			if tc.configured {
				seedDeliverySettings(t, ctx, pool)
			}
			const number = 106
			head := sha("e")
			if _, err := pool.Exec(ctx, "alter table pull_request_heads add constraint reject_replay_test_write check (false) not valid"); err != nil {
				t.Fatal(err)
			}
			client := intakeTestClient(t)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			answerToolsMerge(t, fake, number)
			github := fake.newTestClient()
			tuning := tuningFor(t)
			tuning.headWriteMaxDeliveries = 1
			startIntake(t, newIntake(tuning, client, pool, deliveryTestLeases(t, pool), github,
				events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, client)

			guid := testID(t)
			merge := mergeEnvelope(number, head)
			merge["head_repo"] = "acme/fork"
			publishDelivery(t, client, toolsPullRequest(number), guid, merge)
			awaitAcknowledged(t, client)
			owed := func() bool {
				t.Helper()
				var got bool
				if err := pool.QueryRow(ctx, `select exists (select from delivery_owed_envelopes where delivery_guid = $1)`, guid).Scan(&got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			if !owed() {
				t.Fatal("intake acknowledged without retaining the envelope")
			}
			if tc.configured {
				var stored bool
				if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = 'acme/tools' and number = $1)`, number).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if !stored {
					t.Error("the merge was not stored while the head write failed")
				}
			}
			pass := NewReconcile(pool, github, events.NewBroker(), NewAttributor())
			pass.runOnce(ctx)
			if !owed() {
				t.Error("replay cleared the envelope while its write still failed")
			}
			if _, err := pool.Exec(ctx, "alter table pull_request_heads drop constraint reject_replay_test_write"); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set next_attempt_at = now() where delivery_guid = $1`, guid); err != nil {
				t.Fatal(err)
			}
			pass.runOnce(ctx)
			if owed() {
				t.Error("replay kept the envelope after its writes could succeed")
			}
			if state, got := headState(t, ctx, pool, number); state != "merged" || got != head {
				t.Errorf("stored head = %s at %s, want merged at %s", state, got, head)
			}
		})
	}
}

// A saved merge whose head write fails on every replay still gets its timeline row from one pass
// whose permission check passes, and keeps its saved row for the write that failed.
// A pass whose permission check fails writes no timeline row and backs the saved row off once.
func TestASavedMergeGetsItsTimelineRowWhileItsHeadWriteFails(t *testing.T) {
	t.Parallel()
	for _, denied := range []bool{false, true} {
		t.Run(fmt.Sprintf("denied=%t", denied), func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			const number = 107
			head := sha("f")
			if _, err := pool.Exec(ctx, "alter table pull_request_heads add constraint reject_replay_test_write check (false) not valid"); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			answerToolsMerge(t, fake, number)
			if denied {
				fake.permissions["actions"] = "none"
			}
			merge := mergeEnvelope(number, head)
			merge["head_repo"] = "acme/fork"
			raw, err := json.Marshal(merge)
			if err != nil {
				t.Fatal(err)
			}
			guid := testID(t)
			oweEnvelope(t, ctx, pool, guid, fmt.Sprintf("notifications.github.acme.tools.pr.%d", number), string(raw), "")
			NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
			var stored bool
			var attempts int64
			if err := pool.QueryRow(ctx, `select
				exists (select from delivery_pull_requests where repo = 'acme/tools' and number = $1),
				coalesce((select attempts from delivery_owed_envelopes where delivery_guid = $2), -1)`, number, guid).Scan(&stored, &attempts); err != nil {
				t.Fatal(err)
			}
			if stored == denied || attempts != 1 {
				t.Errorf("after one pass while the head write fails: timeline row stored %t, saved row's failed replays %d (-1: no row); want stored %t and 1", stored, attempts, !denied)
			}
		})
	}
}
