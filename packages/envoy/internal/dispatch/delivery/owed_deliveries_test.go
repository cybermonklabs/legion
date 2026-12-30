package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		{"workflow", `select format('run stored %s', exists (select from delivery_runs where run_id = 900))`},
	}
	storeSettings := func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
		seedDeliverySettings(t, ctx, pool)
	}
	for _, state := range []struct {
		name    string
		prepare func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub)
		want    map[string]string
	}{
		{"no settings are stored", func(*testing.T, context.Context, *store.Pool, *fakeGitHub) {}, map[string]string{
			"pr":       "head merged, CI kept t, timeline row f; event kept f",
			"push":     "importer told t; event kept f",
			"checks":   "CI kept t; event kept f",
			"workflow": "run stored f; event kept t",
		}},
		{"the access check fails", func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) {
			seedDeliverySettings(t, ctx, pool)
			fake.permissions["actions"] = "none"
		}, map[string]string{
			"pr":       "head merged, CI kept t, timeline row f; event kept t",
			"push":     "importer told t; event kept f",
			"checks":   "CI kept t; event kept f",
			"workflow": "run stored f; event kept t",
		}},
		{"the access check passes", storeSettings, map[string]string{
			"pr":       "head merged, CI kept t, timeline row t; event kept f",
			"push":     "importer told t; event kept f",
			"checks":   "CI kept t; event kept f",
			"workflow": "run stored t; event kept f",
		}},
		{"the read of the settings fails", func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
			seedDeliverySettings(t, ctx, pool)
			if _, err := pool.Exec(ctx, `alter table delivery_settings rename to delivery_settings_away`); err != nil {
				t.Fatal(err)
			}
		}, map[string]string{
			"pr":       "head none, CI kept f, timeline row f; event kept t",
			"push":     "importer told t; event kept f",
			"checks":   "CI kept t; event kept f",
			"workflow": "run stored f; event kept t",
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			createEventTables(t, pool)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			answerCutMergedPull(t, fake, 42, "2024-01-01T02:00:00Z")
			answerDeployRun900(t, fake)
			state.prepare(t, ctx, pool, fake)
			oweEnvelope(t, ctx, pool, "a merge", "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "the database was away")
			oweEventCase(t, pool, "push that deletes a branch", pushed)
			oweEventCase(t, pool, "settlement of a merged pull request", settled)
			oweEnvelope(t, ctx, pool, "a deploy run", deployRun900Subject, deployRun900Payload, "the database was away")

			NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).
				ReadMergedHeadCI(recordsOfOneSuccess()).ImportPushes(branchPushes{pool}).runOnce(ctx)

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
		{"a merge that GitHub does not know", oweMerge, func(_ *testing.T, fake *fakeGitHub) {
			fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
		}, partPullRequest, false},
		{"a merge whose head the database cannot store", func(t *testing.T, pool *store.Pool) {
			oweMerge(t, pool)
			if _, err := pool.Exec(t.Context(), `
				create function refuse_the_value() returns trigger language plpgsql as $$
					begin raise exception 'a value that cannot be stored' using errcode = 'data_exception'; end;
				$$;
				create trigger refuse_the_value before insert on pull_request_heads
					for each row when (new.number = 42) execute function refuse_the_value()`); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, fake *fakeGitHub) { answerCutMergedPull(t, fake, 42, "2024-01-01T02:00:00Z") }, partPullRequest, true},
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
