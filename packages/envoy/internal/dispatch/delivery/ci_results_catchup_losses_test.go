package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	catchUpGadgetsRepo = "acme/gadgets"
	lostEnvelopesTotal = "envoy_dispatch_delivery_envelopes_lost_total"
)

type catchUpRow struct {
	since, until, requestedAt time.Time
	enumerated                bool
	ended, reason             string
}

func (row catchUpRow) String() string {
	return fmt.Sprintf("[%s, %s) requested %s enumerated %t ended %q reason %q", row.since.UTC().Format(time.RFC3339Nano), row.until.UTC().Format(time.RFC3339Nano),
		row.requestedAt.UTC().Format(time.RFC3339Nano), row.enumerated, row.ended, row.reason)
}

func catchUpRowsOf(t *testing.T, pool *store.Pool, repo string) []catchUpRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select c.since, c.until, c.requested_at, c.enumerated_at is not null, coalesce(c.ended, ''), coalesce(to_jsonb(c) ->> 'reason', '')
		from ci_results_catchups c where lower(c.repo) = lower($1) order by c.since, c.requested_at`, repo)
	if err != nil {
		t.Fatalf("read the CI-results catch-up requests of %s: %v", repo, err)
	}
	defer rows.Close()
	var read []catchUpRow
	for rows.Next() {
		var row catchUpRow
		if err := rows.Scan(&row.since, &row.until, &row.requestedAt, &row.enumerated, &row.ended, &row.reason); err != nil {
			t.Fatalf("read a CI-results catch-up request of %s: %v", repo, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the CI-results catch-up requests of %s: %v", repo, err)
	}
	return read
}

func catchUpRowCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_results_catchups`).Scan(&n); err != nil {
		t.Fatalf("count the CI-results catch-up requests: %v", err)
	}
	return n
}

func catchUpCoverageProblem(rows []catchUpRow, from, to time.Time, reason string) string {
	const longest = 72 * 24 * time.Hour
	if len(rows) == 0 {
		return "no request"
	}
	if rows[0].since.After(from) {
		return fmt.Sprintf("the first request starts at %s, after %s", rows[0].since.UTC().Format(time.RFC3339Nano), from.UTC().Format(time.RFC3339Nano))
	}
	for i, row := range rows {
		switch {
		case !row.since.Before(row.until):
			return fmt.Sprintf("request %s does not start before it ends", row)
		case row.until.Sub(row.since) > longest:
			return fmt.Sprintf("request %s spans more than 72 days", row)
		case row.until.After(row.requestedAt):
			return fmt.Sprintf("request %s ends after its request time", row)
		case row.enumerated || row.ended != "":
			return fmt.Sprintf("request %s is not left for the catch-up to run", row)
		case row.reason != reason:
			return fmt.Sprintf("request %s names the reason %q, want %q", row, row.reason, reason)
		case i > 0 && row.since.After(rows[i-1].until):
			return fmt.Sprintf("requests %s and %s leave a hole between them", rows[i-1], row)
		}
	}
	if last := rows[len(rows)-1]; last.until.Before(to) {
		return fmt.Sprintf("the last request %s ends before %s", last, to.UTC().Format(time.RFC3339Nano))
	}
	return ""
}

func countLostEnvelopes[T any](t *testing.T, counted any, registry *metrics.Registry) {
	t.Helper()
	counting, ok := counted.(interface {
		CountLostEnvelopes(*metrics.Registry) T
	})
	if !ok {
		t.Errorf("%T has no CountLostEnvelopes(*metrics.Registry), so an envelope it loses is counted nowhere", counted)
		return
	}
	counting.CountLostEnvelopes(registry)
}

func lostEnvelopesCounted(t *testing.T, registry *metrics.Registry, reason, kind string) {
	t.Helper()
	want := fmt.Sprintf(`%s{reason=%q,kind=%q} 1`, lostEnvelopesTotal, reason, kind)
	if text := string(registry.Text(lostEnvelopesTotal)); !strings.Contains(text, want+"\n") {
		t.Errorf("the registry's %s reads %q, want the line %q", lostEnvelopesTotal, text, want)
	}
}

// TestEachLossOfTheWindowsEventsRequestsACIResultsCatchUpOfEachDefaultRepository: acme/widgets and
// acme/gadgets are the default repositories of two projects, and a read of a run of acme/widgets is
// recorded. Where Dispatch finds that events of the notification stream may have been lost before
// it applied them, a workflow_run event of a CI-results run may have been lost with them, and
// nothing else would read that run. The detection must request a CI-results catch-up (rows of
// ci_results_catchups left for the delivery reconcile to run: enumerated_at and ended unset, the
// detection in reason) whose ranges cover the time from the durable's last catch-up
// (merge_window_event_stream.caught_up_at) to the detection, each range at most 72 days and ending
// no later than its request time, with no hole between two of them:
//   - the stream created again (its identity changed), at the repair pass: stream_recreated, for
//     each default repository;
//   - the durable behind since caught_up_at 72 hours ago, past the stream's MaxAge, at the repair
//     pass: durable_behind, for each default repository;
//   - the same since 100 days ago, which needs at least two ranges of 72 days: durable_behind;
//   - the durable created at the stream's next message while the window holds events it applied
//     (Intake.recordTipCreateGap): durable_created_at_tip, for acme/widgets alone, the one default
//     repository a read is recorded of, so a fresh start requests no catch-up;
//   - messages the durable's filters held lost before delivery (Intake.recordMissedGap):
//     messages_lost, for each default repository.
//
// A repair pass after the loss is over requests no more. Negative control: with nothing lost no
// pass requests a catch-up.
func TestEachLossOfTheWindowsEventsRequestsACIResultsCatchUpOfEachDefaultRepository(t *testing.T) {
	t.Parallel()
	behind := func(ago time.Duration) func(t *testing.T, r *WindowReconcile, feed *windowTestFeed) {
		return func(t *testing.T, r *WindowReconcile, feed *windowTestFeed) {
			feed.consumer.AckFloor, feed.consumer.Pending = 0, 1
			if _, err := r.pool.Exec(t.Context(), `update merge_window_event_stream set caught_up_at = clock_timestamp() - $1::interval`, ago); err != nil {
				t.Fatalf("set caught_up_at %s back: %v", ago, err)
			}
		}
	}
	intake := func(t *testing.T, r *WindowReconcile) *Intake {
		return &Intake{pool: r.pool, windowRepos: []string{deliveryRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	}
	both := []string{deliveryRepo, catchUpGadgetsRepo}
	for _, row := range []struct {
		name, reason string
		requested    []string
		lose         func(t *testing.T, r *WindowReconcile, feed *windowTestFeed)
	}{
		{name: "nothing lost"},
		{name: "the stream created again", reason: "stream_recreated", requested: both, lose: func(_ *testing.T, _ *WindowReconcile, feed *windowTestFeed) {
			feed.stream.ID = "stream-2"
		}},
		{name: "an outage past the stream's MaxAge", reason: "durable_behind", requested: both, lose: behind(72 * time.Hour)},
		{name: "an outage of 100 days", reason: "durable_behind", requested: both, lose: behind(100 * 24 * time.Hour)},
		{name: "the durable created at the stream's next message", reason: "durable_created_at_tip", requested: []string{deliveryRepo},
			lose: func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
				if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_positions (repo, stream_seq, applied_at) values ('acme/widgets', 41, clock_timestamp())`); err != nil {
					t.Fatalf("record an applied event of the window: %v", err)
				}
				if err := intake(t, r).recordTipCreateGap(t.Context()); err != nil {
					t.Fatalf("record the gap of a durable created at the tip: %v", err)
				}
			}},
		{name: "messages lost before delivery", reason: "messages_lost", requested: both, lose: func(t *testing.T, r *WindowReconcile, _ *windowTestFeed) {
			intake(t, r).recordMissedGap(3, 40, 44)
			testwait.Until(t, "the window's gap of the lost messages to be recorded", func() (failureText, bool) {
				var gaps int
				err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_event_gaps where reason like 'the delivery durable lost%'`).Scan(&gaps)
				return func() string { return fmt.Sprintf("%d gaps of lost messages, %v", gaps, err) }, err == nil && gaps > 0
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedProjectRepository(t, ctx, r.pool, ciResultsProject, "CI results", deliveryRepo)
			seedProjectRepository(t, ctx, r.pool, "GDGT", "Gadgets", catchUpGadgetsRepo)
			if _, err := specresults.RefuseRead(ctx, r.pool, specresults.RunRead{
				RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: catchUpRecordedRun, Attempt: 1}, Project: ciResultsProject,
				WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
			}, "RUN_NOT_THE_PAIRS", "an earlier read refused it"); err != nil {
				t.Fatalf("record a read of %s: %v", deliveryRepo, err)
			}
			feed := caughtUpFeed()
			r.WithEventFeed(feed)
			for _, pass := range []string{"the cold start", "the pass that records the stream's state"} {
				if err := r.Repair(ctx); err != nil {
					t.Fatalf("%s: %v", pass, err)
				}
			}
			if n := catchUpRowCount(t, r.pool); n != 0 {
				t.Fatalf("before any loss the passes requested %d CI-results catch-ups, want none", n)
			}
			healthy := feed.consumer
			before := time.Now()
			if row.lose != nil {
				row.lose(t, r, feed)
			}
			var caughtUpAt *time.Time
			if err := r.pool.QueryRow(ctx, `select caught_up_at from merge_window_event_stream`).Scan(&caughtUpAt); err != nil {
				t.Fatalf("read caught_up_at: %v", err)
			}
			if caughtUpAt == nil {
				t.Fatal("control: the passes before the loss left caught_up_at unset")
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after %s: %v", row.name, err)
			}
			for _, repo := range both {
				rows := catchUpRowsOf(t, r.pool, repo)
				if !slicesContainsFold(row.requested, repo) {
					if len(rows) != 0 {
						t.Errorf("after %s the CI-results catch-up requests of %s are %v, want none", row.name, repo, rows)
					}
					continue
				}
				if problem := catchUpCoverageProblem(rows, *caughtUpAt, before.Add(-time.Minute), row.reason); problem != "" {
					t.Errorf("after %s the CI-results catch-up requests of %s are %v: %s; want ranges from caught_up_at %s to the detection",
						row.name, repo, rows, problem, caughtUpAt.UTC().Format(time.RFC3339Nano))
				}
			}
			requested := catchUpRowCount(t, r.pool)
			feed.consumer = healthy
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the pass after that: %v", err)
			}
			if n := catchUpRowCount(t, r.pool); n != requested {
				t.Errorf("the pass after the loss was over requested %d more CI-results catch-ups, want none", n-requested)
			}
		})
	}
}

func slicesContainsFold(repos []string, repo string) bool {
	for _, held := range repos {
		if strings.EqualFold(held, repo) {
			return true
		}
	}
	return false
}

// TestACIResultsEnvelopeTheOwedTableRefusesIsCaughtUp: a completed CI-results envelope of run 7001,
// created an hour before the envelope reached Dispatch, names no delivery id, so the owed table
// refuses it, and the intake, which may deliver it once, acknowledges it after GitHub answered the
// read of the run 502: its fact is dropped. The drop must be counted as
// envoy_dispatch_delivery_envelopes_lost_total{reason="unsaved",kind="ci_results"} 1 and must
// request a catch-up of acme/widgets (reason owed_unsaved) whose range holds the run, so that once
// GitHub answers, three delivery reconcile passes record the run's results. Control: the owed
// table holds no envelope after the drop.
func TestACIResultsEnvelopeTheOwedTableRefusesIsCaughtUp(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rig := newCIEventsIntakeDelivering(t, true, 1, func(in *Intake) { countLostEnvelopes[*Intake](t, in, registry) })
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	read := runPath(ciResultsRunID)
	rig.github.answer(read, http.StatusBadGateway)
	if err := rig.nats.Publish(contracts.Envelope{
		EventID: testID(t), Source: "github", Topic: ciResultsSubject(contracts.CIResultsPath, "completed"),
		Payload: ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPath, "completed", "1"),
		TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("publish the CI-results envelope with no delivery id: %v", err)
	}
	acknowledgePastPageWaits(t, rig.nats, rig.waits)
	if owed, _ := rig.owed(t); owed != 0 {
		t.Fatalf("control: the owed table holds %d CI-results envelopes after the intake met one with no delivery id, want it refused", owed)
	}
	rig.unread(t, "after the envelope was dropped")
	lostEnvelopesCounted(t, registry, "unsaved", "ci_results")
	rows := catchUpRowsOf(t, rig.pool, deliveryRepo)
	if len(rows) == 0 {
		t.Errorf("after the intake dropped the CI-results envelope of run %d, ci_results_catchups holds no request of %s", ciResultsRunID, deliveryRepo)
	}
	for _, row := range rows {
		if row.reason != "owed_unsaved" {
			t.Errorf("the catch-up request %s names the reason %q, want \"owed_unsaved\"", row, row.reason)
		}
	}

	rig.github.answer(read, 0)
	for range 3 {
		rig.reconcile.runOnce(t.Context())
	}
	rig.recorded(t, "after the drop and three delivery reconcile passes with GitHub answering")
}

// TestAnExpiredOwedCIResultsEnvelopeIsCaughtUp: a completed CI-results envelope of run 7001 was owed
// 29 days ago, past the 28 days an owed envelope is kept, and the run was created an hour before
// the envelope reached Dispatch. The delivery reconcile pass that expires the envelope must count
// it as envoy_dispatch_delivery_envelopes_lost_total{reason="expired",kind="ci_results"} 1 and
// request a catch-up of acme/widgets (reason owed_expired) whose range holds the run, so that within
// three passes the run is read. GitHub kept the run's report 7 days, so its artifact is listed as
// expired and its download answers 410, and the read must record that refusal, ARTIFACT_EXPIRED,
// not results; the pass after it must count that loss too, as
// envoy_dispatch_delivery_envelopes_lost_total{reason="artifact_expired",kind="ci_results"} 1. An
// expired deploy envelope is counted with the kind "workflow" and requests no catch-up.
func TestAnExpiredOwedCIResultsEnvelopeIsCaughtUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, payload, kind string
		ciResults                    bool
	}{
		{name: "a CI-results envelope", ciResults: true, kind: "ci_results", subject: ciResultsSubject(contracts.CIResultsPath, "completed")},
		{name: "control: a deploy envelope", kind: "workflow", subject: deployRun900Subject, payload: deployRun900Payload},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
			github := newCIEventsGitHub(t)
			received := time.Now().Add(-29 * 24 * time.Hour)
			github.addRun(ciResultsRunID, "completed", received.Add(-time.Hour))
			payload := row.payload
			if row.ciResults {
				payload = ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPath, "completed", "1")
			}
			const guid = "expired-envelope"
			if _, err := saveOwedEnvelope(ctx, pool, guid, row.subject, payload, "GitHub answered 502", received); err != nil {
				t.Fatalf("owe the envelope: %v", err)
			}
			if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = $2, next_attempt_at = $2 where delivery_guid = $1`, guid, received); err != nil {
				t.Fatalf("date the owed envelope %s: %v", received, err)
			}
			registry := metrics.New()
			reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
			reconcile.clock = pausingClock{Clock: clock.Real()}
			countLostEnvelopes[*Reconcile](t, reconcile, registry)
			for range 3 {
				reconcile.runOnce(ctx)
			}
			if owed := owedCount(t, ctx, pool); owed != 0 {
				t.Fatalf("control: after three passes %d envelopes are owed, want the one owed 29 days ago expired", owed)
			}
			lostEnvelopesCounted(t, registry, "expired", row.kind)
			rows := catchUpRowsOf(t, pool, deliveryRepo)
			if !row.ciResults {
				if len(rows) != 0 {
					t.Fatalf("the expiry of a deploy envelope requested CI-results catch-ups: %v", rows)
				}
				return
			}
			if len(rows) == 0 {
				t.Errorf("after the owed CI-results envelope of run %d expired, ci_results_catchups holds no request of %s", ciResultsRunID, deliveryRepo)
			}
			for _, caughtUp := range rows {
				if caughtUp.reason != "owed_expired" {
					t.Errorf("the catch-up request %s names the reason %q, want \"owed_expired\"", caughtUp, caughtUp.reason)
				}
			}
			if stored, found := storedReadOf(t, pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRefused || stored.Code != "ARTIFACT_EXPIRED" {
				t.Fatalf("after the owed envelope of run %d expired and three passes ran, the record of its read = %+v, %v; want refused ARTIFACT_EXPIRED: GitHub keeps the report of a run 29 days old no more", ciResultsRunID, stored, found)
			}
			reconcile.runOnce(ctx)
			lostEnvelopesCounted(t, registry, "artifact_expired", "ci_results")
		})
	}
}

const (
	missingRunLine           = "dispatch delivery: a CI-results run completed and no read of it is recorded; requested a CI-results catch-up of its repository"
	expiredReportLine        = "dispatch delivery: a CI-results run's read found its report expired; its results are lost"
	missingCheckUnknownLine  = "dispatch delivery: the CI-results missing-run check is UNKNOWN"
	missingCheckUnknownGauge = "envoy_dispatch_ci_results_missing_check_unknown"
)

func missingRunsKept(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select m.repo, m.run_id, m.attempt, coalesce(to_jsonb(m) ->> 'reason', '') from ci_results_missing_runs m order by m.repo, m.run_id, m.attempt`)
	if err != nil {
		t.Fatalf("read ci_results_missing_runs: %v", err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var repo, reason string
		var runID, attempt int64
		if err := rows.Scan(&repo, &runID, &attempt, &reason); err != nil {
			t.Fatalf("read a row of ci_results_missing_runs: %v", err)
		}
		kept = append(kept, fmt.Sprintf("%s %d %d %s", repo, runID, attempt, reason))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ci_results_missing_runs: %v", err)
	}
	return kept
}

func requireMissingCheckUnknown(t *testing.T, logs *logtest.Buffer, registry *metrics.Registry, passes int, kind string) {
	t.Helper()
	lines := linesOf(logs, missingCheckUnknownLine)
	if len(lines) != passes {
		t.Errorf("%d passes logged %d lines %q, want one a pass:\n%s", passes, len(lines), missingCheckUnknownLine, logs.String())
	}
	for _, line := range lines {
		if line["level"] != "ERROR" || line["check"] != "ci_results_missing" || !slices.Contains(strings.Split(fmt.Sprint(line["unknown"]), ","), kind) {
			t.Errorf("the line = %v, want ERROR with check \"ci_results_missing\" and unknown naming %q", line, kind)
		}
	}
	want := missingCheckUnknownGauge + " 1\n"
	if text := string(registry.Text(missingCheckUnknownGauge)); !strings.Contains(text, want) {
		t.Errorf("the registry's %s reads %q, want %q", missingCheckUnknownGauge, text, want)
	}
}

func requireMissingCheckRan(t *testing.T, logs *logtest.Buffer, registry *metrics.Registry) {
	t.Helper()
	if lines := linesOf(logs, missingCheckUnknownLine); len(lines) != 0 {
		t.Errorf("the passes logged %v, want no line %q: the check read the store", lines, missingCheckUnknownLine)
	}
	want := missingCheckUnknownGauge + " 0\n"
	if text := string(registry.Text(missingCheckUnknownGauge)); !strings.Contains(text, want) {
		t.Errorf("the registry's %s reads %q, want %q", missingCheckUnknownGauge, text, want)
	}
}

// TestACIResultsReadThatFindsItsReportExpiredIsCountedLostOnce: GitHub ran run 7001 of
// ci-results.yaml on acme/widgets 8 days ago, past the 7 days it keeps the run's report, and
// Dispatch owes the run's completed envelope, received an hour ago (a late redelivery, as an owed
// replay on day 8 or a catch-up of an old range reads late). The delivery reconcile's replay reads
// the run, GitHub lists its report expired, and the read records the refusal ARTIFACT_EXPIRED: the
// run's results are lost. Within three passes Dispatch must count the loss once, whatever the
// run's age, by when the refusal was recorded: count
// envoy_dispatch_delivery_envelopes_lost_total{reason="artifact_expired",kind="ci_results"} 1, log
// one ERROR line "dispatch delivery: a CI-results run's read found its report expired; its results
// are lost" naming the repository, the run and the attempt, keep the attempt in
// ci_results_missing_runs (reason artifact_expired) so no later pass counts it again, and request
// no catch-up: no read can get the report back. No event store is configured: the count reads
// Postgres alone.
//
// Control: a read of run 7001 refused now for another reason (REPOSITORY_NOT_THE_PROJECTS) is not
// counted, logged or kept. In both, run 7002's refusal RUN_NOT_THE_PAIRS is not counted.
//
// Fails where a refusal is final and nothing counts it: the read records ARTIFACT_EXPIRED at INFO,
// and the results are lost with no count and no ERROR line.
func TestACIResultsReadThatFindsItsReportExpiredIsCountedLostOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		expired    bool
	}{
		{name: "a replay that finds the report expired", code: "ARTIFACT_EXPIRED", expired: true},
		{name: "control: a read refused for another reason", code: "REPOSITORY_NOT_THE_PROJECTS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, false)
			rig.reconcile.clock = pausingClock{Clock: clock.Real()}
			registry := metrics.New()
			countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
			now := time.Now().UTC().Truncate(time.Second)
			started := now.Add(-8 * 24 * time.Hour)
			rig.github.addRun(ciResultsRunID, "completed", started)
			if row.expired {
				oweCIResultsRun(t, rig.pool, ciResultsRunID, started, now.Add(-time.Hour), 0)
			} else if _, err := specresults.RefuseRead(t.Context(), rig.pool, specresults.RunRead{
				RunKey: ciResultsKey, Project: ciResultsProject, WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
			}, row.code, "two projects default to the repository"); err != nil {
				t.Fatalf("record the refused read of run %d: %v", ciResultsRunID, err)
			}
			for range 3 {
				rig.pass(t)
			}
			if stored, found := storedReadOf(t, rig.pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRefused || stored.Code != row.code {
				t.Fatalf("control: after three passes the record of run %d's read = %+v, %v; want refused %s", ciResultsRunID, stored, found, row.code)
			}
			lines := linesOf(rig.logs, expiredReportLine)
			kept := missingRunsKept(t, rig.pool)
			if n := catchUpRowCount(t, rig.pool); n != 0 {
				t.Errorf("after three passes ci_results_catchups holds %d requests, want none: no read gets an expired report back", n)
			}
			if !row.expired {
				if counted := strings.Contains(string(registry.Text(lostEnvelopesTotal)), `{reason="artifact_expired",kind="ci_results"} 1`); len(lines) != 0 || counted || len(kept) != 0 {
					t.Errorf("after a read refused %s three passes logged %v, counted the loss %t and kept %v; want none of them", row.code, lines, counted, kept)
				}
				return
			}
			if len(lines) != 1 {
				t.Errorf("three passes logged %d lines %q, want one:\n%s", len(lines), expiredReportLine, rig.logs.String())
			} else if line := lines[0]; line["level"] != "ERROR" || line["repo"] != deliveryRepo || line["run_id"] != float64(ciResultsRunID) || line["attempt"] != float64(1) {
				t.Errorf("the line of the expired report = %v, want ERROR naming %s, run %d and attempt 1", line, deliveryRepo, ciResultsRunID)
			}
			lostEnvelopesCounted(t, registry, "artifact_expired", "ci_results")
			if want := []string{fmt.Sprintf("%s %d 1 artifact_expired", deliveryRepo, ciResultsRunID)}; !slices.Equal(kept, want) {
				t.Errorf("after three passes ci_results_missing_runs holds %v, want %v", kept, want)
			}
		})
	}
}

// TestAMissingRunCheckWithNoEventStoreIsUnknown: Dispatch runs with no event store
// (Reconcile.ReadEventStore never called, as with no DISPATCH_CLICKHOUSE_URL or no
// DISPATCH_CLICKHOUSE_READ_USER), so nothing tells it whether a CI-results run of acme/widgets
// completed with no read recorded. Each of two delivery reconcile passes must say so, not report
// none missing: set envoy_dispatch_ci_results_missing_check_unknown to 1; log the ERROR line
// "dispatch delivery: the CI-results missing-run check is UNKNOWN" with check ci_results_missing
// and unknown naming not_configured once for the process, not on every pass; and keep, count and
// request nothing.
//
// Fails where a check that read nothing says nothing, which reads the same as a check that found
// every run read.
func TestAMissingRunCheckWithNoEventStoreIsUnknown(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	for range 2 {
		rig.pass(t)
	}
	requireMissingCheckUnknown(t, rig.logs, registry, 1, "not_configured")
	if kept := missingRunsKept(t, rig.pool); len(kept) != 0 {
		t.Errorf("with no event store ci_results_missing_runs holds %v, want nothing", kept)
	}
	if text := string(registry.Text(lostEnvelopesTotal)); strings.Contains(text, `{reason="missing",kind="ci_results"} 1`) {
		t.Errorf("with no event store the registry's %s reads %q, want no missing run counted", lostEnvelopesTotal, text)
	}
	if n := catchUpRowCount(t, rig.pool); n != 0 {
		t.Errorf("with no event store ci_results_catchups holds %d requests, want none", n)
	}
}
