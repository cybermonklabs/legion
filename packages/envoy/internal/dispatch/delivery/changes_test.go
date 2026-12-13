package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// latestChange is the change log's newest seq, which a test reads after its setup so its
// assertions see only what it did.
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

// laggingDatabaseClock opens a pool on pool's database whose now() runs lag behind this process's
// clock, as a database server's clock may run behind a server process's: a schema of the test's
// own, dropped after it, holds a now() answering pg_catalog.now() - lag, and the pool's search_path
// names that schema ahead of pg_catalog, so every unqualified now() a statement on the pool runs
// reads the lagging clock. The pool is storetest's reopened one, closed as the test ends, before the
// schema is dropped.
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

// databaseAge is how long before the database's now() the timestamp query reads was, as the
// database measures it; nil when the timestamp is null.
func databaseAge(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) *time.Duration {
	t.Helper()
	var age *time.Duration
	if err := pool.QueryRow(ctx, `select now() - (`+query+`)`, args...).Scan(&age); err != nil {
		t.Fatalf("read the age of %s: %v", query, err)
	}
	return age
}

// justNow reports whether age is a moment the database's clock reached within the last minute.
func justNow(age *time.Duration) bool { return age != nil && *age >= 0 && *age < time.Minute }

// listenConn opens a connection of its own to pool's database, outside the pool, listening on
// channel.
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

// nextNotification waits through the shared wait for the next notification conn receives, what
// naming it in the failure.
func nextNotification(t *testing.T, conn *pgx.Conn, what string) *pgconn.Notification {
	t.Helper()
	notification, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for %s: %v", what, err)
	}
	return notification
}

// notifyMarker notifies channel from pool with a marker of the test's own, in a transaction that
// commits after every write the test has made, and returns the marker.
func notifyMarker(t *testing.T, ctx context.Context, pool *store.Pool, channel string) string {
	t.Helper()
	marker := "marker " + testID(t)
	if _, err := pool.Exec(ctx, `select pg_notify($1, $2)`, channel, marker); err != nil {
		t.Fatalf("notify %s with the marker: %v", channel, err)
	}
	return marker
}

// notifiedBeforeMarker notifies channel with a marker from pool (notifyMarker), and returns what
// conn receives before the marker, or nil. Postgres hands a listener the notifications of
// different transactions in the order they committed, so a notification any earlier write made is
// received before the marker: this is the later action whose effect proves that nothing more was
// notified.
func notifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel string) *pgconn.Notification {
	t.Helper()
	marker := notifyMarker(t, ctx, pool, channel)
	notification := nextNotification(t, conn, "the marker notified on "+channel)
	if notification.Channel == channel && notification.Payload == marker {
		return nil
	}
	return notification
}

// notificationsBeforeMarker is every notification conn receives before a marker notified on
// channel from pool, in the order received: notifiedBeforeMarker's proof for a row that counts
// what its writes notified. Each of those writes committed before the marker's transaction, so
// Postgres hands conn each of their notifications before the marker.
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

// requireNotifiedBeforeMarker is notifiedBeforeMarker's verdict on name, the write the test made
// last: it fails the test when conn receives a notification before the marker and heard is false,
// or none and heard is true.
func requireNotifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel, name string, heard bool) {
	t.Helper()
	switch notified := notifiedBeforeMarker(t, ctx, pool, conn, channel); {
	case heard && notified == nil:
		t.Fatalf("%s: nothing was notified before the marker, want a notification on %s", name, channel)
	case !heard && notified != nil:
		t.Fatalf("%s: notified %q on %s before the marker, want nothing", name, notified.Payload, notified.Channel)
	}
}

// TestAPullRequestUpsertWithNewContentLogsOneChange: a new pull request logs one change carrying
// its merge time, and a later upsert that changes its title logs a second with that time on both
// sides.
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

// TestAReconcileReupsertOfTheSameFactsLogsNothing: what a reconcile pass that finds nothing new
// writes -- the merged-PR search's partial re-upsert of a complete row and of a partial one, the
// attribution pass over rows whose issue did not change, and a run and its jobs written again with
// the same facts -- logs no change.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, jobs, true); err != nil {
		t.Fatalf("seed the jobs: %v", err)
	}
	after := latestChange(t, ctx, pool)

	// reconcile.go:335 writes what the search returned, Partial true, for both rows.
	for _, pr := range []DeliveryPullRequest{complete, partial} {
		searched := changeTestPR(pr.Number, merged, pr.Title)
		searched.Partial = true
		if err := UpsertPullRequest(ctx, pool, searched); err != nil {
			t.Fatalf("reconcile re-upsert of #%d: %v", pr.Number, err)
		}
	}
	for range 2 {
		if _, err := NewAttributor().AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
			t.Fatalf("AttributePullRequests: %v", err)
		}
	}
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("re-upsert the run: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, jobs, true); err != nil {
		t.Fatalf("re-upsert the jobs: %v", err)
	}
	if changes := changesAfter(t, ctx, pool, after); len(changes) != 0 {
		t.Fatalf("a pass that found nothing new logged %+v, want nothing", changes)
	}
}

// TestARunChangeLogsItsKindAndItsLaterTime: a run logs its kind and the later of its head commit
// and its start, and a job of it logs the run's kind and the same time.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 600, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 600, Name: "build", StartedAt: &started}}, false); err != nil {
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

// freshnessPayload is what a delivery_freshness notification carries.
type freshnessPayload struct {
	LastEventAt     *time.Time `json:"last_event_at"`
	LastReconcileAt *time.Time `json:"last_reconcile_at"`
	LastError       *string    `json:"last_error"`
}

// TestFreshnessOnlySettingsWritesLogNoChangeButNotify: the freshness writes every GitHub event and
// every reconcile pass make log no change, and each committed one notifies delivery_freshness with
// the row's three freshness values.
func TestFreshnessOnlySettingsWritesLogNoChangeButNotify(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	conn := listenConn(t, ctx, pool, "delivery_freshness")
	before := latestChange(t, ctx, pool)
	reconciledAt := time.Date(2026, 9, 3, 12, 1, 0, 0, time.UTC)
	// eventAt is the database's time RecordEventAt stamps, read from its notification.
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
			return sameTime(p.LastReconcileAt, reconciledAt) && p.LastError != nil && *p.LastError == "rate limited"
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

// TestRecordEventAtStampsTheDatabasesClock: last_event_at is the database's now(), not the calling
// process's clock: with this process's clock two hours ahead of the database's, the stamp is a
// moment the database's clock reached just now. It never moves backward: a later stamp already
// in the row stays.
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

// TestPruneChangesCutsAtTheDatabasesClock: the prune's cutoff is ChangeRetention before the
// database's now(), the clock each change's at is written by: with this process's clock two hours
// ahead of the database's, a change the database dates 25 hours old goes and one it dates 23 hours
// old stays.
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

// TestTheFreshnessPayloadStaysUnderTheNotifyLimit: an error JSON writes at six bytes a character,
// and one of four-byte characters, each commit and notify a payload under Postgres's 8,000-byte
// limit, rather than failing the settings write.
func TestTheFreshnessPayloadStaysUnderTheNotifyLimit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	conn := listenConn(t, ctx, pool, "delivery_freshness")
	for name, message := range map[string]string{
		"control characters":   strings.Repeat("\x01", 5000),
		"four-byte characters": strings.Repeat("\U0001F600", 5000),
	} {
		if err := RecordReconcileError(ctx, pool, message); err != nil {
			t.Fatalf("RecordReconcileError with 5,000 %s: %v", name, err)
		}
		notification := nextNotification(t, conn, "the notification of 5,000 "+name)
		if size := len(notification.Payload); size >= 8000 {
			t.Fatalf("5,000 %s notified %d bytes, want under 8,000", name, size)
		}
	}
}

// TestEveryLoggedChangeNotifiesAtCommit: a change notifies delivery_changes once its transaction
// commits, and not before.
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

// TestADirectChangeWaitsForTheWriterBeforeItSoNoCursorSkipsIt: a second writer's change waits on
// the change log's lock in its trigger until the first writer commits, so it cannot take a seq a
// reader could pass before the first writer's lands: a reader's cursor never skips a change row.
// B runs on a connection of its own, and the row commits A only once that backend has queued
// behind A (storetest.WaitForQueuedBehind) and is then the one waiter on the change log's advisory
// lock (classid 6900, objid 0, objsubid 2) in the test's database, read from pg_locks: no other
// backend queued behind A ends the wait, and B queued on any other lock of A's fails it.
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
	// An advisory lock's pg_locks row is the whole server's, so the count is of the test's own
	// database; it reads through A's own connection, as the wait did.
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

// TestRunJobAndGroupAndSettingsChangesAreLogged: a job's new content, a session group's and its
// members' writes, and a settings change each log their change; settings written again unchanged
// log none.
func TestRunJobAndGroupAndSettingsChangesAreLogged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(700, DeliveryRunKindPRChecks, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 700, Name: "lint", StartedAt: &started}}, false); err != nil {
		t.Fatalf("UpsertRunJobs: %v", err)
	}

	before := latestChange(t, ctx, pool)
	finished := started.Add(time.Minute)
	failure := DeliveryJobConclusionFailure
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, []DeliveryRunJob{{Repo: "acme/widgets", RunID: 700, Name: "lint", StartedAt: &started, CompletedAt: &finished, Conclusion: &failure}}, false); err != nil {
		t.Fatalf("UpsertRunJobs finished: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 1 || changes[0].Kind != "run_job" || changes[0].RunKind != "pr_checks" {
		t.Fatalf("a finished job logged %+v, want one run_job of a pr_checks run", changes)
	}

	actor := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "delivery-test"}}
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

// TestTheSameSettingsSavedByAnotherPersonLogNoChange: a save of the delivery settings that moves
// only who saved them and when (updated_by and updated_at, which PutSettings writes on every save)
// logs no settings change and announces nothing on SettingsChannel (migration 20261120111107), so
// no reader begins anything for it: no day row, delivery window or intake reads either column. A
// save that moves a value still announces its change, whoever makes it; that it logs one is
// TestRunJobAndGroupAndSettingsChangesAreLogged's.
//
// Postgres hands a listener the notifications of committed transactions in commit order, so a
// sentinel sent after the save has committed is the next notification on the channel unless the
// save announced one first: the silence is read with no wait of the test's own.
func TestTheSameSettingsSavedByAnotherPersonLogNoChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	listener := listenConn(t, ctx, pool, SettingsChannel)
	before := latestChange(t, ctx, pool)
	saved, err := PutSettings(ctx, pool, settings, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "someone-else"}})
	if err != nil {
		t.Fatalf("save the same settings as another person: %v", err)
	}
	if saved.UpdatedBy.ID != "someone-else" {
		t.Fatalf("the save recorded %+v as who saved the settings, want someone-else", saved.UpdatedBy)
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Errorf("the same settings saved by another person logged %+v, want nothing", changes)
	}
	const sentinel = "sentinel"
	if _, err := pool.Exec(ctx, `select pg_notify($1, $2)`, SettingsChannel, sentinel); err != nil {
		t.Fatalf("send the sentinel on %s: %v", SettingsChannel, err)
	}
	if notification := nextNotification(t, listener, "the settings sentinel"); notification.Payload != sentinel {
		t.Fatalf("the same settings saved by another person announced %q on %s before the sentinel, want nothing", notification.Payload, SettingsChannel)
	}

	settings.PRChecksRollupJobName = new("checks-complete")
	if _, err := PutSettings(ctx, pool, settings, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "a-third-person"}}); err != nil {
		t.Fatalf("save a new roll-up job: %v", err)
	}
	if notification := nextNotification(t, listener, "the changed roll-up job's notification"); notification.Payload != "" {
		t.Errorf("a new roll-up job saved by another person announced %q on %s, want the settings' empty announcement", notification.Payload, SettingsChannel)
	}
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

// TestDeletingAPullRequestLogsItsOldMergeTime: a deleted pull request logs its merge time as the
// time before and none after.
func TestDeletingAPullRequestLogsItsOldMergeTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, changeTestPR(13, merged, "chore: task")); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	before := latestChange(t, ctx, pool)
	if err := DeletePullRequest(ctx, pool, "acme/widgets", 13); err != nil {
		t.Fatalf("DeletePullRequest: %v", err)
	}
	changes := changesAfter(t, ctx, pool, before)
	if len(changes) != 1 || changes[0].Kind != "pull_request" || changes[0].Ref != "13" ||
		!sameTime(changes[0].TOld, merged) || changes[0].TNew != nil {
		t.Fatalf("a deleted pull request logged %+v, want TOld %v and no TNew", changes, merged)
	}
}
