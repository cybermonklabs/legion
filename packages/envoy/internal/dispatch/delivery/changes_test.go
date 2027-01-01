package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func latestChange(t *testing.T, ctx context.Context, pool *store.Pool) int64 {
	t.Helper()
	head, err := ChangesHead(ctx, pool)
	if err != nil {
		t.Fatalf("ChangesHead: %v", err)
	}
	return head.Seq
}

func changesAfter(t *testing.T, ctx context.Context, pool *store.Pool, seq int64) []Change {
	t.Helper()
	changes, err := ChangesSince(ctx, pool, seq, 1000)
	if err != nil {
		t.Fatalf("ChangesSince(%d): %v", seq, err)
	}
	return changes
}

func changeTestPR(number int, merged time.Time, title string) DeliveryPullRequest {
	created := merged.Add(-time.Hour)
	return DeliveryPullRequest{
		Repo: "acme/widgets", Number: number, Title: title, Author: "octocat",
		URL:       fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		CreatedAt: &created, MergedAt: &merged, Sessions: []string{},
	}
}

func changeTestRun(id int64, kind DeliveryRunKind, headAt, startedAt time.Time) DeliveryRun {
	return DeliveryRun{
		Repo: "acme/widgets", RunID: id, Kind: kind, HeadSHA: fmt.Sprintf("sha%d", id),
		HeadCommitAt: headAt, StartedAt: startedAt, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
	}
}

func sameTime(a *time.Time, b time.Time) bool { return a != nil && a.Equal(b) }

func laggingDatabaseClock(t *testing.T, ctx context.Context, pool *store.Pool, lag time.Duration) *store.Pool {
	t.Helper()
	schema := fmt.Sprintf("lagging_clock_%d", testSerials.Add(1))
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select pg_catalog.now() - interval '%[2]d microseconds' $$;
	`, schema, lag.Microseconds())); err != nil {
		t.Fatalf("make the database's clock lag: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "drop schema "+schema+" cascade"); err != nil {
			t.Errorf("drop the lagging clock's schema %s: %v", schema, err)
		}
	})
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	}).Pool
}

func databaseAge(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) *time.Duration {
	t.Helper()
	var age *time.Duration
	if err := pool.QueryRow(ctx, `select now() - (`+query+`)`, args...).Scan(&age); err != nil {
		t.Fatalf("read the age of %s: %v", query, err)
	}
	return age
}

func justNow(age *time.Duration) bool { return age != nil && *age >= 0 && *age < time.Minute }

func listenConn(t *testing.T, ctx context.Context, pool *store.Pool, channel string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		t.Fatalf("listen %s: %v", channel, err)
	}
	return conn
}

func nextNotification(t *testing.T, conn *pgx.Conn, what string) *pgconn.Notification {
	t.Helper()
	notification, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for %s: %v", what, err)
	}
	return notification
}

func notifyMarker(t *testing.T, ctx context.Context, pool *store.Pool, channel string) string {
	t.Helper()
	marker := "marker " + testID(t)
	if _, err := pool.Exec(ctx, `select pg_notify($1, $2)`, channel, marker); err != nil {
		t.Fatalf("notify %s with the marker: %v", channel, err)
	}
	return marker
}

func notifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel string) *pgconn.Notification {
	t.Helper()
	marker := notifyMarker(t, ctx, pool, channel)
	notification := nextNotification(t, conn, "the marker notified on "+channel)
	if notification.Channel == channel && notification.Payload == marker {
		return nil
	}
	return notification
}

func notificationsBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel string) []*pgconn.Notification {
	t.Helper()
	marker := notifyMarker(t, ctx, pool, channel)
	var before []*pgconn.Notification
	for {
		notification := nextNotification(t, conn, "the marker notified on "+channel)
		if notification.Channel == channel && notification.Payload == marker {
			return before
		}
		before = append(before, notification)
	}
}

func requireNotifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel, name string, heard bool) {
	t.Helper()
	switch notified := notifiedBeforeMarker(t, ctx, pool, conn, channel); {
	case heard && notified == nil:
		t.Fatalf("%s: nothing was notified before the marker, want a notification on %s", name, channel)
	case !heard && notified != nil:
		t.Fatalf("%s: notified %q on %s before the marker, want nothing", name, notified.Payload, notified.Channel)
	}
}

func TestAPullRequestUpsertWithNewContentLogsOneChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	before := latestChange(t, ctx, pool)

	if err := UpsertPullRequest(ctx, pool, changeTestPR(7, merged, "feat: first")); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 1 {
		t.Fatalf("changes after a new pull request = %+v, want one", changes)
	}
	got := changes[0]
	if got.Kind != "pull_request" || got.Repo != "acme/widgets" || got.Ref != "7" || got.RunKind != "" ||
		got.TOld != nil || !sameTime(got.TNew, merged) {
		t.Fatalf("the new pull request's change = %+v, want pull_request acme/widgets 7 with TNew %v", got, merged)
	}

	if err := UpsertPullRequest(ctx, pool, changeTestPR(7, merged, "feat: first, retitled")); err != nil {
		t.Fatalf("UpsertPullRequest again: %v", err)
	}
	changes = changesAfter(t, ctx, pool, got.Seq)
	if len(changes) != 1 || !sameTime(changes[0].TOld, merged) || !sameTime(changes[0].TNew, merged) {
		t.Fatalf("changes after a retitle = %+v, want one with TOld = TNew = %v", changes, merged)
	}
}

func TestAReconcileReupsertOfTheSameFactsLogsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)

	complete := changeTestPR(8, merged, "feat: complete")
	complete.Attribution = &AttributionInputs{}
	if err := UpsertPullRequest(ctx, pool, complete); err != nil {
		t.Fatalf("seed the complete row: %v", err)
	}
	partial := changeTestPR(9, merged, "feat: partial")
	partial.Partial = true
	if err := UpsertPullRequest(ctx, pool, partial); err != nil {
		t.Fatalf("seed the partial row: %v", err)
	}
	run := changeTestRun(500, DeliveryRunKindDeploy, merged, merged.Add(time.Minute))
	completed := merged.Add(time.Hour)
	success := DeliveryRunConclusionSuccess
	run.CompletedAt, run.Conclusion = &completed, &success
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("seed the run: %v", err)
	}
	jobSuccess := DeliveryJobConclusionSuccess
	jobs := []DeliveryRunJob{{Repo: "acme/widgets", RunID: 500, Name: "widgets-release / widgets-release", StartedAt: &merged, CompletedAt: &completed, Conclusion: &jobSuccess}}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, nil, jobs, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed the jobs: %v", err)
	}
	after := latestChange(t, ctx, pool)

	for _, pr := range []DeliveryPullRequest{complete, partial} {
		partialUpdate := changeTestPR(pr.Number, merged, pr.Title)
		partialUpdate.Partial = true
		if err := UpsertPullRequest(ctx, pool, partialUpdate); err != nil {
			t.Fatalf("re-upsert partial data for #%d: %v", pr.Number, err)
		}
	}
	for range 2 {
		if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
			t.Fatalf("AttributePullRequests: %v", err)
		}
	}
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("re-upsert the run: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, nil, jobs, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("re-upsert the jobs: %v", err)
	}
	if changes := changesAfter(t, ctx, pool, after); len(changes) != 0 {
		t.Fatalf("a pass that found nothing new logged %+v, want nothing", changes)
	}
}

func TestARunChangeLogsItsKindAndItsLaterTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	before := latestChange(t, ctx, pool)

	if err := UpsertRun(ctx, pool, changeTestRun(600, DeliveryRunKindDeploy, started.Add(-time.Hour), started)); err != nil {
		t.Fatalf("UpsertRun deploy: %v", err)
	}
	if err := UpsertRun(ctx, pool, changeTestRun(601, DeliveryRunKindPRChecks, started, started.Add(-time.Minute))); err != nil {
		t.Fatalf("UpsertRun pr_checks: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 600, nil, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 600, Name: "build", StartedAt: &started}}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 3 {
		t.Fatalf("changes = %+v, want three", changes)
	}
	deploy, checks, job := changes[0], changes[1], changes[2]
	if deploy.Kind != "run" || deploy.RunKind != "deploy" || deploy.Ref != "600" || deploy.TOld != nil || !sameTime(deploy.TNew, started) {
		t.Fatalf("the deploy run's change = %+v, want run deploy 600 with TNew %v (its start, after its head commit)", deploy, started)
	}
	if checks.Kind != "run" || checks.RunKind != "pr_checks" || !sameTime(checks.TNew, started) {
		t.Fatalf("the PR-checks run's change = %+v, want run pr_checks with TNew %v (its head commit, after its start)", checks, started)
	}
	if job.Kind != "run_job" || job.RunKind != "deploy" || job.Ref != "600" || !sameTime(job.TOld, started) || !sameTime(job.TNew, started) {
		t.Fatalf("the job's change = %+v, want run_job deploy 600 with TOld = TNew = %v", job, started)
	}
}

type freshnessPayload struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

func TestFreshnessOnlySettingsWritesLogNoChangeButNotify(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	conn := listenConn(t, ctx, pool, "delivery_freshness")
	before := latestChange(t, ctx, pool)
	reconciledAt := time.Date(2026, 9, 3, 12, 1, 0, 0, time.UTC)
	var eventAt time.Time

	writes := []struct {
		name  string
		write func() error
		want  func(freshnessPayload) bool
	}{
		{"RecordEventAt", func() error { return RecordEventAt(ctx, pool) }, func(p freshnessPayload) bool {
			if p.LastEventAt == nil || p.LastReconcileAt != nil || p.LastError != nil {
				return false
			}
			eventAt = *p.LastEventAt
			return true
		}},
		{"RecordReconcileSuccess", func() error { return RecordReconcileSuccess(ctx, pool, reconciledAt) }, func(p freshnessPayload) bool {
			return sameTime(p.LastEventAt, eventAt) && sameTime(p.LastReconcileAt, reconciledAt) && p.LastError == nil
		}},
		{"RecordReconcileError", func() error { return RecordReconcileError(ctx, pool, "rate limited") }, func(p freshnessPayload) bool {
			return sameTime(p.LastReconcileAt, reconciledAt) && p.LastError != nil && *p.LastError == "The last delivery reconcile failed."
		}},
		{"RecordEventAt beside an error", func() error { return RecordEventAt(ctx, pool) }, func(p freshnessPayload) bool {
			return p.LastError != nil && *p.LastError == "The last delivery reconcile failed."
		}},
		{"RecordReconcileSuccess after an error", func() error { return RecordReconcileSuccess(ctx, pool, reconciledAt) }, func(p freshnessPayload) bool {
			return p.LastError == nil
		}},
	}
	for _, write := range writes {
		if err := write.write(); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		notification := nextNotification(t, conn, write.name+"'s notification")
		var payload freshnessPayload
		if err := json.Unmarshal([]byte(notification.Payload), &payload); err != nil {
			t.Fatalf("%s's payload %q: %v", write.name, notification.Payload, err)
		}
		if !write.want(payload) {
			t.Fatalf("%s notified %s", write.name, notification.Payload)
		}
		if extra := notifiedBeforeMarker(t, ctx, pool, conn, "delivery_freshness"); extra != nil {
			t.Fatalf("%s notified twice: %s", write.name, extra.Payload)
		}
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("freshness writes logged %+v, want nothing", changes)
	}
}

func TestRecordEventAtStampsTheDatabasesClock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pool = laggingDatabaseClock(t, ctx, pool, 2*time.Hour)
	seedDeliverySettings(t, ctx, pool)
	if err := RecordEventAt(ctx, pool); err != nil {
		t.Fatalf("RecordEventAt: %v", err)
	}
	if age := databaseAge(t, ctx, pool, `select last_event_at from delivery_settings where singleton`); !justNow(age) {
		t.Fatalf("last_event_at is %v before the database's now(), want a moment within its last minute", age)
	}
	if _, err := pool.Exec(ctx, `update delivery_settings set last_event_at = now() + interval '1 hour' where singleton`); err != nil {
		t.Fatalf("stamp last_event_at an hour ahead: %v", err)
	}
	if err := RecordEventAt(ctx, pool); err != nil {
		t.Fatalf("RecordEventAt: %v", err)
	}
	if age := databaseAge(t, ctx, pool, `select last_event_at from delivery_settings where singleton`); age == nil || *age > -59*time.Minute {
		t.Fatalf("last_event_at is %v before the database's now() after a stamp behind the row's, want the row's an hour ahead kept", age)
	}
}

func TestPruneChangesCutsAtTheDatabasesClock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pool = laggingDatabaseClock(t, ctx, pool, 2*time.Hour)
	if _, err := pool.Exec(ctx, `delete from delivery_changes`); err != nil {
		t.Fatalf("clear the change log: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_changes (at, kind, ref) values (now() - interval '25 hours', 'settings', '25h'), (now() - interval '23 hours', 'settings', '23h')
	`); err != nil {
		t.Fatalf("seed changes: %v", err)
	}
	pruned, err := PruneChanges(ctx, pool)
	if err != nil {
		t.Fatalf("PruneChanges: %v", err)
	}
	var kept []string
	rows, err := pool.Query(ctx, `select ref from delivery_changes order by seq`)
	if err != nil {
		t.Fatalf("read the change log: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatalf("scan a change: %v", err)
		}
		kept = append(kept, ref)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the change log: %v", err)
	}
	if pruned != 1 || len(kept) != 1 || kept[0] != "23h" {
		t.Fatalf("PruneChanges deleted %d and kept %v, want 1 deleted and the change 23 hours old kept", pruned, kept)
	}
}

func logIssueFacts(t *testing.T, ctx context.Context, pool *store.Pool, hours ...int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `delete from delivery_changes`); err != nil {
		t.Fatalf("clear the change log: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into delivery_changes (at, kind, repo, ref)
		select now() - make_interval(hours => hours), 'issue_facts', 'PRUNE', hours::text from unnest($1::int[]) with ordinality given(hours, place) order by place`, hours); err != nil {
		t.Fatalf("log the changes: %v", err)
	}
}

func requireIssueFacts(t *testing.T, ctx context.Context, pool *store.Pool, when string, hours ...int) {
	t.Helper()
	var left []int
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(ref::int order by seq), '{}') from delivery_changes where kind = 'issue_facts'`).Scan(&left); err != nil {
		t.Fatalf("read the change log: %v", err)
	}
	if !slices.Equal(left, hours) {
		t.Fatalf("%s, the log holds the changes of %v hours, want %v", when, left, hours)
	}
}

func TestEveryPassPrunesTheChangeLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		configured bool
		withoutApp bool
		prepare    func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub)
		wantError  string
	}{
		{name: "with no delivery settings"},
		{name: "with no App key", withoutApp: true},
		{name: "after steps that failed", configured: true, wantError: "replay owed deliveries",
			prepare: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) {
				if _, err := pool.Exec(ctx, `alter table delivery_owed_envelopes rename to delivery_owed_envelopes_away`); err != nil {
					t.Fatalf("take the owed envelopes away: %v", err)
				}
			}},
		{name: "with a GitHub permission missing", configured: true, wantError: "Actions",
			prepare: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) {
				fake.permissions = map[string]string{"contents": "read", "pull_requests": "read"}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			if tc.configured {
				seedDeliverySettings(t, ctx, pool)
			}
			if tc.prepare != nil {
				tc.prepare(t, ctx, pool, fake)
			}
			logIssueFacts(t, ctx, pool, 72, 25, 23, 0)

			app, reader := fake.newTestClient(), (*githubapp.Client)(nil)
			if tc.withoutApp {
				app, reader = nil, app
			}
			NewReconcile(pool, app, events.NewBroker(), NewAttributor()).ReadWithoutApp(reader).leasedPass(ctx, deliveryTestLeases(t, pool), time.Now())
			requireIssueFacts(t, ctx, pool, "after one pass", 23, 0)
			settings, err := GetSettings(ctx, pool)
			if !tc.configured {
				if !errors.Is(err, ErrNoSettings) {
					t.Fatalf("the delivery settings after the pass: %v, want none saved", err)
				}
				return
			}
			if err != nil || settings.LastError == nil || !strings.Contains(*settings.LastError, tc.wantError) {
				t.Fatalf("the pass recorded %+v (%v), want a failure that names %q", settings, err, tc.wantError)
			}
		})
	}
}

func TestAChangeLogThatCannotBePrunedStopsNothingElseOfAPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	logIssueFacts(t, ctx, pool, 25, 23)
	refuseChangeDeletes(t, ctx, pool, 25)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	requireIssueFacts(t, ctx, pool, "after a pass whose prune failed", 25, 23)
	if settings, err := GetSettings(ctx, pool); err != nil || settings.LastReconcileAt == nil || settings.LastError != nil {
		t.Fatalf("the pass recorded %+v (%v), want the success of its other steps", settings, err)
	}
}

func refuseChangeDeletes(t *testing.T, ctx context.Context, pool *store.Pool, hours int) {
	t.Helper()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create function refuse_change_delete() returns trigger language plpgsql as $$ begin raise exception 'delete refused'; end $$;
		create trigger refuse_change_delete before delete on delivery_changes for each row when (old.ref = '%d') execute function refuse_change_delete()`, hours)); err != nil {
		t.Fatalf("refuse the delete of the change of %d hours: %v", hours, err)
	}
}

func TestAPruneTakesTheOldestChangesInBatchesOfTheirOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		end     time.Duration
		refused int
		pruned  int64
		left    []int
	}{
		{name: "with time for every batch", end: time.Hour, pruned: 5, left: []int{23}},
		{name: "with its time over after one batch", pruned: 2, left: []int{70, 60, 50, 23}},
		{name: "with a third batch that fails", end: time.Hour, refused: 50, pruned: 4, left: []int{50, 23}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			logIssueFacts(t, ctx, pool, 90, 80, 70, 60, 50, 23)
			if tc.refused != 0 {
				refuseChangeDeletes(t, ctx, pool, tc.refused)
			}
			pruned, err := pruneChangesUntil(ctx, pool, 2, time.Now().Add(tc.end))
			if (err != nil) != (tc.refused != 0) || pruned != tc.pruned {
				t.Fatalf("the prune took %d changes, %v; want %d, and an error only for a refused change", pruned, err, tc.pruned)
			}
			requireIssueFacts(t, ctx, pool, "after the prune", tc.left...)
			if tc.refused != 0 {
				return
			}
			if _, err := PruneChanges(ctx, pool); err != nil {
				t.Fatalf("prune again: %v", err)
			}
			requireIssueFacts(t, ctx, pool, "after the next prune", 23)
		})
	}
}

func TestAPruneLeavesNoGapBehindAHeldChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logIssueFacts(t, ctx, pool, 90, 80, 70, 60, 50, 23)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if held, err := holder.Exec(ctx, `select from delivery_changes where ref = '70' for update`); err != nil || held.RowsAffected() != 1 {
		t.Fatalf("hold the change of 70 hours: %d rows, %v", held.RowsAffected(), err)
	}
	if pruned, err := pruneChangesUntil(ctx, pool, 2, time.Now().Add(time.Hour)); err != nil || pruned != 2 {
		t.Fatalf("the prune took %d changes, %v; want the 2 before the held one", pruned, err)
	}
	requireIssueFacts(t, ctx, pool, "with a change held", 70, 60, 50, 23)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := PruneChanges(ctx, pool); err != nil {
		t.Fatalf("prune again: %v", err)
	}
	requireIssueFacts(t, ctx, pool, "with the change let go", 23)
}

func TestAPruneThatEndsAmongChangesOfOneTimeTakesTheEarlierOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logIssueFacts(t, ctx, pool)
	if _, err := pool.Exec(ctx, `insert into delivery_changes (seq, at, kind, repo, ref)
		select 900000 + place, now() - interval '25 hours', 'issue_facts', 'PRUNE', place::text from generate_series(3, 1, -1) place`); err != nil {
		t.Fatalf("log three changes of one time, the last one first: %v", err)
	}
	if pruned, err := pruneChangesUntil(ctx, pool, 2, time.Now()); err != nil || pruned != 2 {
		t.Fatalf("one batch took %d changes, %v; want 2", pruned, err)
	}
	requireIssueFacts(t, ctx, pool, "after a batch that ends among them", 3)
}

func TestEveryLoggedChangeNotifiesAtCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	conn := listenConn(t, ctx, pool, "delivery_changes")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, partial)
		values ('acme/widgets', 10, 'feat: in a transaction', 'https://github.com/acme/widgets/pull/10', 'octocat', now(), true)
	`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if early := notifiedBeforeMarker(t, ctx, pool, conn, "delivery_changes"); early != nil {
		t.Fatalf("notified before commit: %+v", early)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	nextNotification(t, conn, "the commit's notification")
	if extra := notifiedBeforeMarker(t, ctx, pool, conn, "delivery_changes"); extra != nil {
		t.Fatalf("one change notified twice: %+v", extra)
	}
}

func TestADirectChangeWaitsForTheWriterBeforeItSoNoCursorSkipsIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	before := latestChange(t, ctx, pool)
	insert := `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, partial)
		values ('acme/widgets', $1::int, 'feat: ordered', 'https://github.com/acme/widgets/pull/' || $1::text, 'octocat', now(), true)`

	a, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	defer func() { _ = a.Rollback(context.Background()) }()
	if _, err := a.Exec(ctx, insert, 11); err != nil {
		t.Fatalf("A's insert: %v", err)
	}

	bPool, bPID := oneConnectionPool(t, pool)
	var wg sync.WaitGroup
	bErr := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		b, err := bPool.Begin(ctx)
		if err != nil {
			bErr <- err
			return
		}
		defer func() { _ = b.Rollback(context.Background()) }()
		if _, err := b.Exec(ctx, insert, 12); err != nil {
			bErr <- err
			return
		}
		bErr <- b.Commit(ctx)
	}()

	if err, early := storetest.WaitForQueuedBehind(t, a, bPID, bErr); early {
		t.Fatalf("B answered (%v) before it waited on the change log's advisory lock A holds", err)
	}
	var waiting, waitingB int
	if err := a.QueryRow(ctx, `
		select count(*), count(*) filter (where pid = $1) from pg_locks
		where locktype = 'advisory' and not granted and classid = 6900 and objid = 0 and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
	`, bPID).Scan(&waiting, &waitingB); err != nil {
		t.Fatalf("read the waiters on the change log's advisory lock: %v", err)
	}
	if waiting != 1 || waitingB != 1 {
		t.Fatalf("%d backends wait on the change log's advisory lock, B (backend %d) among them %d times; want B alone", waiting, bPID, waitingB)
	}

	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	testwait.Returns(t, "B's insert and commit to return once A committed and let the change log's lock go", wg.Wait)
	if err := <-bErr; err != nil {
		t.Fatalf("B: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 2 || changes[0].Ref != "11" || changes[1].Ref != "12" || changes[0].Seq >= changes[1].Seq {
		t.Fatalf("changes = %+v, want A's (11) before B's (12)", changes)
	}
}

func TestRunJobAndGroupAndSettingsChangesAreLogged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(700, DeliveryRunKindPRChecks, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, nil, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 700, Name: "lint", StartedAt: &started}}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs: %v", err)
	}

	before := latestChange(t, ctx, pool)
	finished := started.Add(time.Minute)
	failure := DeliveryJobConclusionFailure
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, nil, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 700, Name: "lint", StartedAt: &started, CompletedAt: &finished, Conclusion: &failure}}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs finished: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 1 || changes[0].Kind != "run_job" || changes[0].RunKind != "pr_checks" {
		t.Fatalf("a finished job logged %+v, want one run_job of a pr_checks run", changes)
	}

	actor := model.Actor{Kind: "system", ID: "delivery-test"}
	before = latestChange(t, ctx, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	group, err := CreateSessionGroup(ctx, tx, "Planners", []string{"s1", "s2"}, actor)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("CreateSessionGroup: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the group: %v", err)
	}
	assertKinds := func(what string, after int64, want string) {
		t.Helper()
		changes := changesAfter(t, ctx, pool, after)
		if len(changes) == 0 {
			t.Fatalf("%s logged nothing", what)
		}
		for _, change := range changes {
			if change.Kind != want {
				t.Fatalf("%s logged %+v, want only %s", what, changes, want)
			}
		}
	}
	assertKinds("a new session group", before, "session_group")

	before = latestChange(t, ctx, pool)
	if _, err := pool.Exec(ctx, `delete from delivery_session_group_members where session_id = 's2'`); err != nil {
		t.Fatalf("remove a member: %v", err)
	}
	assertKinds("a removed member", before, "session_group")

	before = latestChange(t, ctx, pool)
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := DeleteSessionGroup(ctx, tx, group.ID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("DeleteSessionGroup: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the delete: %v", err)
	}
	assertKinds("a deleted session group", before, "session_group")

	before = latestChange(t, ctx, pool)
	if _, err := PutSettings(ctx, pool, settings, actor); err != nil {
		t.Fatalf("PutSettings unchanged: %v", err)
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("settings written again unchanged logged %+v, want nothing", changes)
	}
	settings.ProductionJobNames = []string{"widgets-release / production"}
	if _, err := PutSettings(ctx, pool, settings, actor); err != nil {
		t.Fatalf("PutSettings changed: %v", err)
	}
	assertKinds("a settings change", before, "settings")
}

func TestACursorAtSeqZeroIsLostOnceThePruneTookAChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `truncate delivery_changes restart identity`); err != nil {
		t.Fatal(err)
	}
	cursor, err := ChangesHead(ctx, pool)
	if err != nil || cursor.Seq != 0 {
		t.Fatalf("empty log head = %+v, %v", cursor, err)
	}
	var checked time.Time
	if err := pool.QueryRow(ctx, `select now()`).Scan(&checked); err != nil {
		t.Fatal(err)
	}
	cursor.ReadAt = checked.Add(-26 * time.Hour)
	if _, err := pool.Exec(ctx, `insert into delivery_changes (kind, at) values ('settings', now() - interval '25 hours')`); err != nil {
		t.Fatal(err)
	}
	if n, err := PruneChanges(ctx, pool); n != 1 || err != nil {
		t.Fatalf("prune removed %d changes, %v; want one", n, err)
	}
	if lost, err := CursorLost(ctx, pool, cursor, checked); !lost || err != nil {
		t.Errorf("CursorLost at seq 0 after pruning an unread change = %t, %v; want true", lost, err)
	}
	cursor.ReadAt = checked
	if lost, err := CursorLost(ctx, pool, cursor, checked); lost || err != nil {
		t.Errorf("CursorLost after reading the empty log again = %t, %v; want false", lost, err)
	}
}

func TestAChangeCursorStampsOnlyAPageThatReadsToTheEnd(t *testing.T) {
	t.Parallel()
	before := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	stamped := before.Add(time.Minute)
	checked := before.Add(2 * time.Minute)
	cursor := ChangeCursor{Seq: 1, At: &before, ReadAt: before}
	for _, tc := range []struct {
		name     string
		page     []Change
		seq      int64
		at, read time.Time
	}{
		{"full", []Change{{Seq: 2, At: before}, {Seq: 3, At: stamped}}, 3, stamped, before},
		{"short", []Change{{Seq: 2, At: stamped}}, 2, stamped, checked},
		{"empty", nil, 1, before, checked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cursor.Through(tc.page, 2, checked)
			if n := len(tc.page); n > 0 {
				tc.page[n-1].At = checked
			}
			if got.Seq != tc.seq || got.At == nil || !got.At.Equal(tc.at) || !got.ReadAt.Equal(tc.read) {
				t.Errorf("Through returned seq %d, at %v, read at %v; want %d, %v, %v",
					got.Seq, got.At, got.ReadAt, tc.seq, tc.at, tc.read)
			}
		})
	}
}

func TestDeletingAPullRequestLogsItsOldMergeTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, changeTestPR(13, merged, "chore: task")); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	before := latestChange(t, ctx, pool)
	if _, err := DeletePullRequest(ctx, pool, DeliverySettings{}, "acme/widgets", 13, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("DeletePullRequest: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 1 || changes[0].Kind != "pull_request" || changes[0].Ref != "13" ||
		!sameTime(changes[0].TOld, merged) || changes[0].TNew != nil {
		t.Fatalf("a deleted pull request logged %+v, want TOld %v and no TNew", changes, merged)
	}
}
