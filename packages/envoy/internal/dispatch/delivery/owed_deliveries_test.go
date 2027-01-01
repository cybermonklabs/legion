package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func recordsOfOneSuccess() CIRecords {
	return windowLegacyRead(func() (cirecord.State, bool, error) {
		return cirecord.State{Checks: map[string]cirecord.Check{"acme-unit": {
			Name: "acme-unit", CheckRunID: 901, Status: "completed", Conclusion: "success", AppID: "15368",
		}}}, true, nil
	})
}

func oweEventCase(t *testing.T, pool *store.Pool, name string, number int) {
	t.Helper()
	event := eventCaseNamed(t, name)
	event.seed(t, pool, number)
	envelope := event.envelope(t, eventGUID(number), number)
	oweEnvelope(t, t.Context(), pool, envelope.SourceEventID, envelope.Topic, envelope.Payload, "the database was away")
}

func storeSettings(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
	t.Helper()
	seedDeliverySettings(t, ctx, pool)
}

func refuseTheAccessCheck(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) {
	t.Helper()
	seedDeliverySettings(t, ctx, pool)
	fake.permissions["actions"] = "none"
}

func storeHalfADeployRepository(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
	t.Helper()
	seedDeliverySettings(t, ctx, pool)
	if _, err := pool.Exec(ctx, `update delivery_settings set deploy_repo = 'widgets'`); err != nil {
		t.Fatal(err)
	}
}

func takeTheSettingsAway(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
	t.Helper()
	seedDeliverySettings(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table delivery_settings rename to delivery_settings_away`); err != nil {
		t.Fatal(err)
	}
}

func TestEachKeptKindIsReplayedByTheSettingsThatExist(t *testing.T) {
	t.Parallel()
	const pushed, settled = firstEventNumber, firstEventNumber + 1
	kinds := []struct{ kind, stored string }{
		{"pr", `select format('head %s, CI kept %s, timeline row %s',
			coalesce((select state from pull_request_heads where number = 42), 'none'),
			exists (select from ci_merged_head_runs where head_sha = 'cafef00d'),
			exists (select from delivery_pull_requests where number = 42))`},
		{"push", `select format('importer told %s', exists (select from pushed_branches_test))`},
		{"checks", `select format('CI kept %s', exists (select from ci_merged_head_runs where head_sha <> 'cafef00d'))`},
		{"workflow", `select format('run stored %s, deploy recorded %s', exists (select from delivery_runs where run_id = 900),
			exists (select from deploys where source = 'delivery_run' and run_id = 900))`},
	}
	var listed []string
	for _, row := range kinds {
		listed = append(listed, row.kind)
	}
	slices.Sort(listed)
	if table := slices.Sorted(maps.Keys(keptKinds)); !slices.Equal(listed, table) {
		t.Fatalf("the test replays the kinds %v, want each kind that can be kept: %v", listed, table)
	}
	all := map[string]string{
		"pr":       "head merged, CI kept t, timeline row t; event kept f",
		"push":     "importer told t; event kept f",
		"checks":   "CI kept t; event kept f",
		"workflow": "run stored t, deploy recorded t; event kept f",
	}
	withoutSettings := map[string]string{
		"pr":       "head merged, CI kept t, timeline row f; event kept f",
		"push":     "importer told t; event kept f",
		"checks":   "CI kept t; event kept f",
		"workflow": "run stored f, deploy recorded f; event kept t",
	}
	whileTheTimelineWaits := map[string]string{
		"pr":       "head merged, CI kept t, timeline row f; event kept t",
		"push":     "importer told t; event kept f",
		"checks":   "CI kept t; event kept f",
		"workflow": "run stored f, deploy recorded f; event kept t",
	}
	noSettings := func(*testing.T, context.Context, *store.Pool, *fakeGitHub) {}
	for _, state := range []struct {
		name    string
		noApp   bool
		prepare func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub)
		want    map[string]string
	}{
		{"no settings are stored", false, noSettings, withoutSettings},
		{"the access check fails", false, refuseTheAccessCheck, whileTheTimelineWaits},
		{"the access check passes", false, storeSettings, all},
		{"the name of the deploy repository is not whole", false, storeHalfADeployRepository, whileTheTimelineWaits},
		{"the read of the settings fails", false, takeTheSettingsAway, whileTheTimelineWaits},
		{"no App, and no settings are stored", true, noSettings, withoutSettings},
		{"no App, and settings are stored", true, storeSettings, all},
		{"no App, and the read of the settings fails", true, takeTheSettingsAway, whileTheTimelineWaits},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			createEventTables(t, pool)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
			answerDeployRun900(t, fake)
			state.prepare(t, ctx, pool, fake)
			oweEnvelope(t, ctx, pool, "a merge", "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "the database was away")
			oweEventCase(t, pool, "push that deletes a branch", pushed)
			oweEventCase(t, pool, "settlement of a merged pull request", settled)
			oweEnvelope(t, ctx, pool, "a deploy run", deployRun900Subject, deployRun900Payload, "the database was away")

			var calls sync.Mutex
			callers, counter := map[string]int{}, githubrate.NewCounter()
			counter.SetRecorder(func(call githubrate.Call) {
				calls.Lock()
				defer calls.Unlock()
				callers[call.Caller]++
			})
			app, reader := fake.newTestClient(githubapp.WithRateCounter(counter)), (*githubapp.Client)(nil)
			if state.noApp {
				app, reader = nil, app
			}
			NewReconcile(pool, app, events.NewBroker(), NewAttributor()).ReadWithoutApp(reader).
				ReadMergedHeadCI(recordsOfOneSuccess()).ImportPushes(branchPushes{pool}).runOnce(ctx)

			calls.Lock()
			defer calls.Unlock()
			for caller, sent := range callers {
				if caller != string(githubreads.DeliveryReconcile) && caller != AppCoverageCaller {
					t.Errorf("the pass sent GitHub %d requests as %q, want each as %q or %q", sent, caller, githubreads.DeliveryReconcile, AppCoverageCaller)
				}
			}
			for _, row := range kinds {
				t.Run(row.kind, func(t *testing.T) {
					var stored string
					var kept bool
					if err := pool.QueryRow(ctx, `select (`+row.stored+`), exists (select from delivery_owed_envelopes where kind = $1)`, row.kind).
						Scan(&stored, &kept); err != nil {
						t.Fatal(err)
					}
					if got := fmt.Sprintf("%s; event kept %.1s", stored, fmt.Sprint(kept)); got != state.want[row.kind] {
						t.Errorf("after the pass: %s\nwant: %s", got, state.want[row.kind])
					}
				})
			}
		})
	}
}

func TestMoreKeptHeadsThanABatchEachGetTheirTurnWhileTheTimelineWaits(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name    string
		prepare func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub)
	}{
		{"the access check fails", refuseTheAccessCheck},
		{"the name of the deploy repository is not whole", storeHalfADeployRepository},
		{"the read of the settings fails", takeTheSettingsAway},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			state.prepare(t, ctx, pool, fake)
			const merges, last = owedDeliveryBatch / 2, firstEventNumber + owedDeliveryBatch
			for number := firstEventNumber; number <= last; number++ {
				name := "pull request opened"
				if number < firstEventNumber+merges {
					name = "pull request merged"
				}
				oweEventCase(t, pool, name, number)
			}
			var logs logtest.Buffer
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(recordsOfOneSuccess())
			reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
			reconcile.runOnce(ctx)
			if stored := count(t, ctx, pool, `select count(*) from pull_request_heads where number = $1`, last); stored != 0 {
				t.Fatal("the first pass reached the last event, so the test does not fill a batch")
			}
			reconcile.runOnce(ctx)

			if stored := count(t, ctx, pool, `select count(*) from pull_request_heads where number = $1`, last); stored != 1 {
				t.Errorf("after two passes the head of #%d is stored %d times, want once: the %d events before it held its place", last, stored, owedDeliveryBatch)
			}
			if saved := owedCount(t, ctx, pool); saved != merges {
				t.Errorf("after two passes %d events are kept, want the %d merges whose timeline waits", saved, merges)
			}
			if moved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes
				where attempts = 1 and next_attempt_at > now() and last_error like 'the merge is stored, and its timeline row waits: %'`); moved != merges {
				t.Errorf("%d merges wait for a later attempt with what they wait for, want %d", moved, merges)
			}
			for _, line := range messagesOf(loggedRecords(&logs), "dispatch delivery: an owed envelope is still owed") {
				if line["error"] == nil || line["error"] == "" {
					t.Errorf("the line %v names no cause", line)
				}
			}
		})
	}
}

func TestAKeptEventReplayedAfterANewerOneChangesNothing(t *testing.T) {
	t.Parallel()
	rig := startEventRig(t)
	const number = firstEventNumber
	event := eventCaseNamed(t, "pull request synchronized")
	event.seed(t, rig.pool, number)
	first := eventHead(number)
	second, third := "a"+first[1:], "c"+first[1:]
	synchronize := func(guid, before, head string, seconds int) {
		t.Helper()
		envelope := event.envelope(t, guid, number)
		changedPayload(t, envelope, func(payload map[string]any) {
			payload["before"], payload["head_sha"] = before, head
			payload["updated_at"] = formerHeadsAt(seconds).Format(time.RFC3339)
		})
		if err := rig.client.Publish(*envelope); err != nil {
			t.Fatal(err)
		}
		awaitAcknowledged(t, rig.client)
	}
	rig.failing.failMatching("the older event", writesHead)
	synchronize("the older event", first, second, 10)
	rig.failing.release()
	synchronize("the newer event", second, third, 20)
	due := func(when string) {
		t.Helper()
		if marked, err := rig.pool.Exec(t.Context(), `update delivery_owed_envelopes set next_attempt_at = now() + $1::interval`, when); err != nil || marked.RowsAffected() != 1 {
			t.Fatalf("move the next attempt of the older event: %d events are kept, %v; want one", marked.RowsAffected(), err)
		}
	}
	facts := func() map[string][]string {
		held := databaseFacts(t, rig.pool, number)
		delete(held, "pull_request_former_heads")
		return held
	}
	due("1 day")
	rig.reconcile.runOnce(t.Context())
	want := facts()

	due("0")
	rig.reconcile.runOnce(t.Context())

	if apart := factsApart(facts(), want); apart != "" {
		t.Errorf("the older event, applied after the newer one, changed what the newer one left.\n%s", apart)
	}
	var head string
	var former []string
	if err := rig.pool.QueryRow(t.Context(), `select head_sha, array(select head_sha from pull_request_former_heads where number = $1 order by head_sha)
		from pull_request_heads where number = $1`, number).Scan(&head, &former); err != nil || head != third {
		t.Errorf("the head is %q, %v; want the newer event's %q", head, err, third)
	}
	if !slices.Equal(former, []string{first, second}) {
		t.Errorf("the former heads are %q, want %q and the %q that only the older event names", former, second, first)
	}
	if saved := owedCount(t, t.Context(), rig.pool); saved != 0 {
		t.Errorf("after the pass %d events are kept, want none", saved)
	}
}

func TestAKeptEventTooOldIsCountedAndNamed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	createEventTables(t, pool)
	tooOld := map[string]eventPart{"pr": partPullRequest, "push": partPush, "checks": partChecks, "workflow": partDeployRun}
	for kind := range tooOld {
		oweEnvelope(t, ctx, pool, "old "+kind, "notifications.github.acme.widgets."+kind, fmt.Sprintf(`{"kind":%q}`, kind), "the database was away")
	}
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '28 days 1 minute'`); err != nil {
		t.Fatal(err)
	}
	oweEventCase(t, pool, "push that deletes a branch", firstEventNumber)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '27 days 23 hours 59 minutes' where delivery_guid = $1`, eventGUID(firstEventNumber)); err != nil {
		t.Fatal(err)
	}

	var logs logtest.Buffer
	outcomes := NewEventOutcomes(metrics.New())
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ImportPushes(branchPushes{pool}).CountOutcomes(outcomes)
	reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
	reconcile.runOnce(ctx)

	wantCounts := map[string]int64{}
	named := map[string]string{}
	for _, line := range messagesOf(loggedRecords(&logs), eventTooOldLine) {
		if line["level"] == "ERROR" && line["last_error"] == "the database was away" {
			named[fmt.Sprint(line["delivery_guid"])] += fmt.Sprint(line["part"])
		}
	}
	wantNamed := map[string]string{}
	for kind, part := range tooOld {
		wantCounts[string(part)+" "+outcomeTooOld] = 1
		wantNamed["old "+kind] = string(part)
	}
	if !maps.Equal(named, wantNamed) {
		t.Errorf("the ERROR lines name %v, want one line for each: %v\n%s", named, wantNamed, logs.String())
	}
	if got := outcomes.counts(); !maps.Equal(got, wantCounts) {
		t.Errorf("the counts of what was not applied are %v, want %v", got, wantCounts)
	}
	if saved := owedCount(t, ctx, pool); saved != 0 {
		t.Errorf("%d events are kept, want none: four are too old, and the one that is a minute younger is applied", saved)
	}
	if told := count(t, ctx, pool, `select count(*) from pushed_branches_test`); told != 1 {
		t.Errorf("the importer was told of %d pushes, want the one that is not too old", told)
	}
}

func TestAKeptEventThatNothingCanApplyIsGivenUp(t *testing.T) {
	t.Parallel()
	oweMerge := func(t *testing.T, pool *store.Pool) {
		oweEnvelope(t, t.Context(), pool, eventGUID(firstEventNumber), "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "the database was away")
	}
	for _, row := range []struct {
		name     string
		owe      func(t *testing.T, pool *store.Pool)
		answer   func(t *testing.T, fake *fakeGitHub)
		part     eventPart
		timeline bool
	}{
		{"a settlement whose CI record is gone", func(t *testing.T, pool *store.Pool) {
			oweEventCase(t, pool, "settlement of a merged pull request", firstEventNumber)
		}, func(*testing.T, *fakeGitHub) {}, partChecks, false},
		{"a merge whose head the database cannot store", func(t *testing.T, pool *store.Pool) {
			oweMerge(t, pool)
			refuseHeadValues(t, pool, 42)
		}, func(t *testing.T, fake *fakeGitHub) { answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z") }, partPullRequest, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			createEventTables(t, pool)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			row.answer(t, fake)
			row.owe(t, pool)

			var logs logtest.Buffer
			outcomes := NewEventOutcomes(metrics.New())
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).
				ReadMergedHeadCI(windowLegacyRead(func() (cirecord.State, bool, error) { return cirecord.State{}, false, nil })).CountOutcomes(outcomes)
			reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
			reconcile.runOnce(ctx)

			if saved := owedCount(t, ctx, pool); saved != 0 {
				t.Errorf("%d events are kept, want none", saved)
			}
			want := map[string]int64{fmt.Sprintf("%s %s", row.part, outcomeGaveUp): 1}
			if got := outcomes.counts(); !maps.Equal(got, want) {
				t.Errorf("the counts of what was not applied are %v, want %v", got, want)
			}
			lines := messagesOf(loggedRecords(&logs), eventGivenUpLine)
			if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["part"] != string(row.part) ||
				lines[0]["delivery_guid"] != eventGUID(firstEventNumber) || lines[0]["error"] == nil {
				t.Errorf("the lines of what was given up are %v, want one ERROR of part %s that names %q and the error\n%s", lines, row.part, eventGUID(firstEventNumber), logs.String())
			}
			if stored := mergeOf42Stored(t, ctx, pool); stored != row.timeline {
				t.Errorf("the merge's timeline row is stored %t, want %t", stored, row.timeline)
			}
		})
	}
}

func TestAReplayGivesAMergeUpOnlyOnceTheCIOfItsHeadIsKept(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	createEventTables(t, pool)
	const number = firstEventNumber
	seedEventPullRequest("merged")(t, pool, number)
	refuseHeadValues(t, pool, number)
	envelope := eventCaseNamed(t, "pull request merged").envelope(t, eventGUID(number), number)
	oweEnvelope(t, ctx, pool, envelope.SourceEventID, envelope.Topic, envelope.Payload, "the database was away")

	readable := false
	records := windowLegacyRead(func() (cirecord.State, bool, error) {
		if !readable {
			return cirecord.State{}, false, errors.New("NATS is away")
		}
		return recordsOfOneSuccess().Head(ctx, "", "", "", "")
	})
	outcomes := NewEventOutcomes(metrics.New())
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(records).CountOutcomes(outcomes)
	reconcile.runOnce(ctx)
	if saved, counted := owedCount(t, ctx, pool), outcomes.counts(); saved != 1 || len(counted) != 0 {
		t.Errorf("while the CI record cannot be read, %d events are kept and the counts of what was not applied are %v; want the merge kept and no count", saved, counted)
	}

	readable = true
	replayAtOnce(t, pool)
	reconcile.runOnce(ctx)
	if kept := keptCIRuns(t, pool, number); kept != 1 {
		t.Errorf("the database keeps %d CI runs of the merged head, want the one of the listener's record", kept)
	}
	want := map[string]int64{"pull_request gave_up": 1}
	if saved, counted := owedCount(t, ctx, pool), outcomes.counts(); saved != 0 || !maps.Equal(counted, want) {
		t.Errorf("once the CI is kept, %d events are kept and the counts of what was not applied are %v; want none kept and %v", saved, counted, want)
	}
}

func TestAReaderlessReplayLeavesARefusedMergesReaderWorkDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, initialState string
		terminal           bool
		keptCI             int
	}{
		{name: "retryable", initialState: "open", keptCI: 1},
		{name: "terminal", initialState: "merged", terminal: true, keptCI: 1},
		{name: "terminal with an open head", initialState: "open", terminal: true, keptCI: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = firstEventNumber
			seedEventPullRequest(row.initialState)(t, pool, number)
			envelope := eventCaseNamed(t, "pull request merged").envelope(t, eventGUID(number), number)
			oweEnvelope(t, ctx, pool, envelope.SourceEventID, envelope.Topic, envelope.Payload, "the database was away")
			if row.terminal {
				refuseHeadValues(t, pool, number)
			} else if _, err := pool.Exec(ctx, fmt.Sprintf(`alter table pull_request_heads add constraint refuse_head check (number <> %d) not valid`, number)); err != nil {
				t.Fatal(err)
			}
			retry := func() (attempts int, next time.Time, lastError string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select attempts, next_attempt_at, last_error from delivery_owed_envelopes
					where delivery_guid = $1`, eventGUID(number)).Scan(&attempts, &next, &lastError); err != nil {
					t.Fatalf("the reader's saved merge must remain due: %v", err)
				}
				return attempts, next, lastError
			}
			attempts, next, lastError := retry()
			due, leases := time.Now(), deliveryTestLeases(t, pool)
			NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReplayPullRequestsWithoutReader(true).leasedPass(ctx, leases, due)
			if gotAttempts, gotNext, gotError := retry(); gotAttempts != attempts || !gotNext.Equal(next) || gotError != lastError {
				t.Errorf("the refused head changed the reader's retry: got (%d, %s, %q), want (%d, %s, %q)",
					gotAttempts, gotNext, gotError, attempts, next, lastError)
			}
			if !row.terminal {
				if _, err := pool.Exec(ctx, `alter table pull_request_heads drop constraint refuse_head`); err != nil {
					t.Fatal(err)
				}
			}
			reader := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).
				ReadMergedHeadCI(recordsOfOneSuccess())
			reader.leasedPass(ctx, leases, due)
			if kept, owed := keptCIRuns(t, pool, number), owedCount(t, ctx, pool); kept != row.keptCI || owed != 0 {
				t.Errorf("the reader stored %d merged-head CI records and left %d envelopes, want %d records and no envelopes in the same reconcile period",
					kept, owed, row.keptCI)
			}
		})
	}
}

func TestAReaderlessReplayReachesNewHeadsPastRefusedOlderOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = firstEventNumber
	oweEventCase(t, pool, "pull request merged", number)
	if _, err := pool.Exec(ctx, `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since)
			select 'older-refused-' || n, 'notifications.github.acme.widgets.pr.42', '{"kind":"pr"}',
				'pr', 'closed', now() - interval '1 minute'
			from generate_series(1, $1::integer) n`, owedDeliveryBatch); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set next_attempt_at = now() + interval '1 hour' where delivery_guid = $1`,
		eventGUID(number)); err != nil {
		t.Fatal(err)
	}
	pass := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReplayPullRequestsWithoutReader(true)
	stored := func() int {
		t.Helper()
		return count(t, ctx, pool, `select count(*) from pull_request_heads where repo = $1 and number = $2 and state = 'merged'`, deliveryRepo, number)
	}
	pass.runOnce(ctx)
	if got := stored(); got != 0 {
		t.Fatalf("the first bounded pass stored %d newer merged heads, want none", got)
	}
	pass.runOnce(ctx)
	if got, kept := stored(), owedCount(t, ctx, pool); got != 1 || kept != owedDeliveryBatch+1 {
		t.Errorf("the second readerless pass stored %d newer merged heads and kept %d envelopes, want one stored and %d kept",
			got, kept, owedDeliveryBatch+1)
	}
}

func replayAtOnce(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update delivery_owed_envelopes set next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
}

func interceptedClient(t *testing.T, fake *fakeGitHub, intercept func(w http.ResponseWriter, r *http.Request) bool) *githubapp.Client {
	t.Helper()
	return newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !intercept(w, r) {
			fake.mux.ServeHTTP(w, r)
		}
	}})
}

func startIntakeWithSettings(t *testing.T, github *githubapp.Client) (*store.Pool, *envoybustest.Client, *EventOutcomes) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	client, tuning := intakeTestClient(t), tuningFor(t)
	tuning.headWriteRedeliverAfter, tuning.headWriteMaxDeliveries = 20*time.Millisecond, 2
	intake := newIntake(tuning, client, pool, deliveryTestLeases(t, pool), github, events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.outcomes = NewEventOutcomes(metrics.New())
	startIntake(t, intake)
	awaitBoundDurable(t, client)
	return pool, client, intake.outcomes
}

func TestAnEventWhoseObjectGitHubDoesNotShowIsKeptUntilGitHubShowsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path, subject, payload string
		part                         eventPart
		answer                       func(t *testing.T, fake *fakeGitHub)
		stored                       string
	}{
		{"a merged pull request", "/repos/acme/widgets/pulls/42", "notifications.github.acme.widgets.pr.42", mergeOf42Payload, partPullRequest,
			func(t *testing.T, fake *fakeGitHub) { answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z") },
			`select count(*) from delivery_pull_requests where number = 42`},
		{"a deploy run", "/repos/acme/widgets/actions/runs/900", deployRun900Subject, deployRun900Payload, partDeployRun, answerDeployRun900,
			`select count(*) from delivery_run_jobs where run_id = 900`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			row.answer(t, fake)
			var shown atomic.Bool
			var reads atomic.Int64
			github := interceptedClient(t, fake, func(w http.ResponseWriter, r *http.Request) bool {
				matches := r.URL.Path == row.path
				if matches {
					reads.Add(1)
				}
				hidden := matches && !shown.Load()
				if hidden {
					w.WriteHeader(http.StatusNotFound)
				}
				return hidden
			})
			pool, client, outcomes := startIntakeWithSettings(t, github)
			publishGitHubEnvelope(t, client, row.subject, row.payload)
			awaitAcknowledged(t, client)
			want := map[string]int64{string(row.part) + " kept": 1}
			if saved, counted := owedCount(t, t.Context(), pool), outcomes.counts(); saved != 1 || !maps.Equal(counted, want) {
				t.Errorf("after GitHub's 404 %d events are kept and the counts of what was not applied are %v; want one kept and %v", saved, counted, want)
			}
			replayAtOnce(t, pool)
			retryState := func() (attempts int, next time.Time) {
				t.Helper()
				if err := pool.QueryRow(t.Context(), `select attempts, next_attempt_at from delivery_owed_envelopes`).Scan(&attempts, &next); err != nil {
					t.Fatalf("read the kept event's retry state: %v", err)
				}
				return attempts, next
			}
			attempts, next := retryState()
			due := time.Now()
			leases := deliveryTestLeases(t, pool)
			NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReplayPullRequestsWithoutReader(true).leasedPass(t.Context(), leases, due)
			if gotAttempts, gotNext := retryState(); gotAttempts != attempts || !gotNext.Equal(next) {
				t.Errorf("the pass without a reader changed the timeline retry: got attempts=%d due=%s, want attempts=%d due=%s", gotAttempts, gotNext, attempts, next)
			}
			if count(t, t.Context(), pool, row.stored) != 0 {
				t.Error("the pass without a reader wrote a timeline row")
			}
			reconcile := NewReconcile(pool, github, events.NewBroker(), NewAttributor()).ReadMergedHeadCI(recordsOfOneSuccess())
			beforeReader := reads.Load()
			reconcile.leasedPass(t.Context(), leases, due)
			if reads.Load() == beforeReader {
				t.Error("the pass without a reader prevented the reader from fetching its kept object in the same period")
			}
			if saved := owedCount(t, t.Context(), pool); saved != 1 {
				t.Errorf("after a pass that GitHub answered with 404 too, %d events are kept, want one", saved)
			}
			shown.Store(true)
			replayAtOnce(t, pool)
			reconcile.runOnce(t.Context())
			if saved, stored := owedCount(t, t.Context(), pool), count(t, t.Context(), pool, row.stored); saved != 0 || stored != 1 {
				t.Errorf("once GitHub shows it, %d events are kept and %d rows are stored, want none and one", saved, stored)
			}
		})
	}
}

func TestADeployRunIsReadUntilAllItsJobsAreListedAndEnded(t *testing.T) {
	t.Parallel()
	list := func(jobs ...map[string]any) map[string]any { return map[string]any{"total_count": 2, "jobs": jobs} }
	job := func(name string) map[string]any {
		return listedJob(name, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z", "success")
	}
	running := job("notify")
	running["completed_at"], running["conclusion"] = nil, nil
	whole := list(job("widgets-release / widgets-release"), job("notify"))
	for _, first := range []struct {
		name string
		list map[string]any
	}{
		{"a job has not ended", list(job("widgets-release / widgets-release"), running)},
		{"the list is not whole", list(job("widgets-release / widgets-release"))},
	} {
		for _, row := range []struct {
			name        string
			reads, kept int
		}{
			{"the next delivery reads them", 1, 0},
			{"the event is kept and the replay reads them", 2, 1},
		} {
			t.Run(first.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				fake := newFakeGitHub(t)
				answerGitHub(t, fake, nil)
				answerDeployRun900(t, fake)
				var reads atomic.Int32
				github := interceptedClient(t, fake, func(w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path != "/repos/acme/widgets/actions/runs/900/jobs" {
						return false
					}
					answer := whole
					if int(reads.Add(1)) <= row.reads {
						answer = first.list
					}
					mustEncode(t, w, answer)
					return true
				})
				pool, client, _ := startIntakeWithSettings(t, github)
				publishGitHubEnvelope(t, client, deployRun900Subject, deployRun900Payload)
				awaitAcknowledged(t, client)
				if saved := owedCount(t, t.Context(), pool); saved != row.kept {
					t.Errorf("after %d reads the database keeps %d events, want %d", reads.Load(), saved, row.kept)
				}
				NewReconcile(pool, github, events.NewBroker(), NewAttributor()).runOnce(t.Context())
				var ended int
				var complete bool
				if err := pool.QueryRow(t.Context(), `select jobs_complete, (select count(*) from delivery_run_jobs j where j.run_id = r.run_id and j.completed_at is not null)
					from delivery_runs r where run_id = 900`).Scan(&complete, &ended); err != nil {
					t.Fatal(err)
				}
				if saved := owedCount(t, t.Context(), pool); saved != 0 || ended != 2 || !complete || int(reads.Load()) != row.reads+1 {
					t.Errorf("after %d reads %d jobs have ended, the jobs are complete %t and %d events are kept; want 2 jobs, complete, none kept, after %d reads",
						reads.Load(), ended, complete, saved, row.reads+1)
				}
			})
		}
	}
}

func TestADeployRunDeliveredAgainWritesItsJobsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerDeployRun900(t, fake)
	in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	for range 2 {
		if _, failures := in.route(ctx, &settings, &contracts.Envelope{SourceEventID: "the run's end", Topic: deployRun900Subject, Payload: deployRun900Payload}); failures != nil {
			t.Fatalf("route returned the failures %v", failures)
		}
		if _, err := pool.Exec(ctx, `update delivery_run_jobs set apply_step = coalesce(apply_step, '') || 'left' where run_id = 900`); err != nil {
			t.Fatal(err)
		}
	}
	var step string
	if err := pool.QueryRow(ctx, `select apply_step from delivery_run_jobs where run_id = 900`).Scan(&step); err != nil || step != "leftleft" {
		t.Errorf("after the same delivery twice the job's row holds %q, %v; want what the test wrote into it: the second delivery wrote the job again", step, err)
	}
}

func TestAPassWithNoCIReaderKeepsASavedSettlement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	createEventTables(t, pool)
	oweEventCase(t, pool, "settlement of a merged pull request", firstEventNumber)
	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	var attempts int
	var lastError string
	if err := pool.QueryRow(ctx, `select attempts, last_error from delivery_owed_envelopes where delivery_guid = $1`, eventGUID(firstEventNumber)).
		Scan(&attempts, &lastError); err != nil || attempts != 1 || !strings.Contains(lastError, "no reader") {
		t.Errorf("the saved settlement was tried %d times and its last error is %q, %v; want it kept after one try, naming the missing reader", attempts, lastError, err)
	}
}
