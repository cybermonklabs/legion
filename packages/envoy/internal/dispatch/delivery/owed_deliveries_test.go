package delivery

import (
	"encoding/json"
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

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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

func TestEachKeptKindIsReplayedInOnePass(t *testing.T) {
	t.Parallel()
	const pushed, settled = firstEventNumber, firstEventNumber + 1
	merge := withTestIDs(deployMergePayload(42), deliveryRepo, 42)
	merge["head_repo"] = deliveryRepo
	mergePayload, err := json.Marshal(merge)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []struct{ kind, stored, want string }{
		{"pr", `select 'head ' || coalesce((select state || ' at ' || head_sha from pull_request_heads where number = 42), 'none')`,
			"head merged at " + merge["head_sha"]},
		{"push", `select 'importer told of ' || coalesce((select string_agg(repo || ' ' || branch, ', ') from pushed_branches_test), 'none')`,
			"importer told of " + deliveryRepo + " " + eventBranch(pushed)},
		{"checks", fmt.Sprintf(`select format('states owed %%s', exists (select from check_states_owed where issue_key = 'HEAD-%d'))`, settled),
			"states owed t"},
	}
	var listed []string
	for _, row := range kinds {
		listed = append(listed, row.kind)
	}
	slices.Sort(listed)
	if table := slices.Sorted(maps.Keys(keptKinds)); !slices.Equal(listed, table) {
		t.Fatalf("the test replays the kinds %v, want each kind that can be kept: %v", listed, table)
	}
	for _, state := range []struct {
		name  string
		noApp bool
	}{
		{"with an App", false},
		{"with only a reader", true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			createEventTables(t, pool)
			fake := newFakeGitHub(t)
			var commitReads atomic.Int32
			fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, _ *http.Request) {
				commitReads.Add(1)
				mustEncode(t, w, []any{})
			})
			oweEnvelope(t, ctx, pool, "a merge", "notifications.github.acme.widgets.pr.42", string(mergePayload), "the database was away")
			oweEventCase(t, pool, "push that deletes a branch", pushed)
			oweEventCase(t, pool, "settlement of an open pull request", settled)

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
				ImportPushes(branchPushes{}).runOnce(ctx)

			calls.Lock()
			defer calls.Unlock()
			if reads := commitReads.Load(); reads != 1 {
				t.Errorf("the pass read the merge's commits from GitHub %d times, want once", reads)
			}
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
					if stored != row.want || kept {
						t.Errorf("after the pass: %s; event kept %t\nwant: %s; event kept false", stored, kept, row.want)
					}
				})
			}
		})
	}
}

func TestAKeptWorkflowEventIsDeletedAndNotApplied(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name  string
		noApp bool
	}{
		{"with an App", false},
		{"with only a reader", true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			for _, guid := range []string{"a run", "a run that is too old"} {
				oweEnvelope(t, ctx, pool, guid, deployRun900Subject, deployRun900Payload, "the database was away")
			}
			if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '28 days 1 minute' where delivery_guid = 'a run that is too old'`); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			var calls sync.Mutex
			var asked []string
			app, reader := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				calls.Lock()
				asked = append(asked, r.Method+" "+r.URL.Path)
				calls.Unlock()
				fake.mux.ServeHTTP(w, r)
			}}), (*githubapp.Client)(nil)
			if state.noApp {
				app, reader = nil, app
			}
			var logs logtest.Buffer
			outcomes := NewEventOutcomes(metrics.New())
			reconcile := NewReconcile(pool, app, events.NewBroker(), NewAttributor()).ReadWithoutApp(reader).CountOutcomes(outcomes)
			reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
			reconcile.runOnce(ctx)

			if saved := owedCount(t, ctx, pool); saved != 0 {
				t.Errorf("after the pass %d workflow events are kept, want none", saved)
			}
			if stored := count(t, ctx, pool, `select (select count(*) from delivery_runs) + (select count(*) from delivery_run_jobs)
				+ (select count(*) from deploys) + (select count(*) from applied_deliveries)`); stored != 0 {
				t.Errorf("the pass stored %d rows for the workflow events, want none", stored)
			}
			calls.Lock()
			defer calls.Unlock()
			if len(asked) != 0 {
				t.Errorf("the pass asked GitHub %v, want nothing", asked)
			}
			if got := outcomes.counts(); len(got) != 0 {
				t.Errorf("the counts of what was not applied are %v, want none", got)
			}
			if lines := messagesOf(loggedRecords(&logs), eventTooOldLine); len(lines) != 0 {
				t.Errorf("the lines that say an event is too old are %v, want none", lines)
			}
		})
	}
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestAPassWhoseReplayFailsNamesTheStep(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `alter table delivery_owed_envelopes rename to delivery_owed_envelopes_away`); err != nil {
		t.Fatal(err)
	}
	reads := &readRecorder{}
	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).RecordGitHubReads(reads.record).runOnce(ctx)

	lines := messagesOf(loggedRecords(&logs), "dispatch delivery: replay owed deliveries")
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(lines[0]["error"]), "delivery_owed_envelopes") {
		t.Errorf("the lines of the failed replay are %v, want one ERROR with the error of its read\n%s", lines, logs.String())
	}
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded || !strings.HasPrefix(got[0].failure.Cause, "replay owed deliveries: ") {
		t.Errorf("the pass recorded %+v, want one failed %s attempt whose cause names the replay", got, githubreads.DeliveryReconcile)
	}
}

func TestAFullBatchOfOneKindLeavesTheLaterKindsTheirPlaces(t *testing.T) {
	t.Parallel()
	for _, batch := range []struct {
		name, kind, subject string
		later               func(t *testing.T, pool *store.Pool)
	}{
		{"older heads, then a push and a settlement", "pr", "notifications.github.acme.widgets.pr.42", func(t *testing.T, pool *store.Pool) {
			oweEventCase(t, pool, "push that deletes a branch", firstEventNumber)
			oweEventCase(t, pool, "settlement of an open pull request", firstEventNumber+1)
		}},
		{"older pushes, then a merge", "push", "notifications.github.acme.widgets.push.main", func(t *testing.T, pool *store.Pool) {
			merge := withTestIDs(deployMergePayload(42), deliveryRepo, 42)
			merge["head_repo"] = deliveryRepo
			payload, err := json.Marshal(merge)
			if err != nil {
				t.Fatal(err)
			}
			oweEnvelope(t, t.Context(), pool, "a merge", "notifications.github.acme.widgets.pr.42", string(payload), "the database was away")
		}},
	} {
		t.Run(batch.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if _, err := pool.Exec(ctx, `
				insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since, next_attempt_at)
					select 'older-' || n, $2, jsonb_build_object('kind', $3::text), $3, 'older', now() - interval '1 hour', now() - interval '1 hour'
					from generate_series(1, $1::integer + 1) n`, owedDeliveryBatch, batch.subject, batch.kind); err != nil {
				t.Fatal(err)
			}
			batch.later(t, pool)
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) })
			NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

			if older := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid like 'older-%'`); older != 1 {
				t.Fatalf("the pass left %d older events, want 1: the test does not fill a batch", older)
			}
			if later := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid not like 'older-%'`); later != 0 {
				t.Errorf("the pass left %d later events of the other kinds behind a full batch, want none", later)
			}
		})
	}
}

func TestMoreKeptHeadsThanABatchEachGetTheirTurn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const refused, last = owedDeliveryBatch / 2, firstEventNumber + owedDeliveryBatch
	for number := firstEventNumber; number <= last; number++ {
		name := "pull request opened"
		if number < firstEventNumber+refused {
			name = "pull request merged"
		}
		oweEventCase(t, pool, name, number)
	}
	if _, err := pool.Exec(ctx, `alter table pull_request_heads add constraint refuse_merges check (state <> 'merged') not valid`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
	reconcile.runOnce(ctx)
	if stored := count(t, ctx, pool, `select count(*) from pull_request_heads where number = $1`, last); stored != 0 {
		t.Fatal("the first pass reached the last event, so the test does not fill a batch")
	}
	reconcile.runOnce(ctx)

	if stored := count(t, ctx, pool, `select count(*) from pull_request_heads where number = $1`, last); stored != 1 {
		t.Errorf("after two passes the head of #%d is stored %d times, want once: the %d events before it held its place", last, stored, owedDeliveryBatch)
	}
	if saved := owedCount(t, ctx, pool); saved != refused {
		t.Errorf("after two passes %d events are kept, want the %d merges whose head write is refused", saved, refused)
	}
	if moved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes
		where attempts = 1 and next_attempt_at > now() and last_error like '%refuse_merges%'`); moved != refused {
		t.Errorf("%d merges wait for a later attempt with the error of their write, want %d", moved, refused)
	}
	for _, line := range messagesOf(loggedRecords(&logs), "dispatch delivery: an owed envelope is still owed") {
		if line["error"] == nil || line["error"] == "" {
			t.Errorf("the line %v names no cause", line)
		}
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
	tooOld := map[string]eventPart{"pr": partPullRequest, "push": partPush, "checks": partChecks}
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
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ImportPushes(branchPushes{}).CountOutcomes(outcomes)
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
		t.Errorf("%d events are kept, want none: three are too old, and the one that is a minute younger is applied", saved)
	}
	if told := count(t, ctx, pool, `select count(*) from pushed_branches_test`); told != 1 {
		t.Errorf("the importer was told of %d pushes, want the one that is not too old", told)
	}
}

func TestAKeptMergeWhoseHeadCannotBeStoredIsGivenUp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	createEventTables(t, pool)
	oweEnvelope(t, ctx, pool, eventGUID(firstEventNumber), "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "the database was away")
	refuseHeadValues(t, pool, 42)

	var logs logtest.Buffer
	outcomes := NewEventOutcomes(metrics.New())
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).CountOutcomes(outcomes)
	reconcile.log = slog.New(slog.NewJSONHandler(&logs, nil))
	reconcile.runOnce(ctx)
	if saved := owedCount(t, ctx, pool); saved != 0 {
		t.Errorf("%d events are kept, want none", saved)
	}
	want := map[string]int64{fmt.Sprintf("%s %s", partPullRequest, outcomeGaveUp): 1}
	if got := outcomes.counts(); !maps.Equal(got, want) {
		t.Errorf("the counts of what was not applied are %v, want %v", got, want)
	}
	lines := messagesOf(loggedRecords(&logs), eventGivenUpLine)
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["part"] != string(partPullRequest) ||
		lines[0]["delivery_guid"] != eventGUID(firstEventNumber) || lines[0]["error"] == nil {
		t.Errorf("the lines of what was given up are %v, want one ERROR of part %s that names %q and the error\n%s", lines, partPullRequest, eventGUID(firstEventNumber), logs.String())
	}
}

func TestAReaderlessReplayLeavesARefusedMergesReaderWorkDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		terminal bool
	}{
		{name: "retryable"},
		{name: "terminal", terminal: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = firstEventNumber
			seedEventPullRequest("open")(t, pool, number)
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
			NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).leasedPass(ctx, leases, due)
			if owed := owedCount(t, ctx, pool); owed != 0 {
				t.Errorf("the reader left %d envelopes, want none in the same reconcile period", owed)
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
