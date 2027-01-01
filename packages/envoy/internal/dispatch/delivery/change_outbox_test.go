package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	changeLockClass  = 6900
	changeLockObject = 0
)

const (
	runJobsWrite      = "insert into delivery_run_jobs ("
	deployedMark      = "update delivery_pull_requests pr set deployed_event_at"
	pullRequestLock   = "select pg_advisory_xact_lock(" + store.PullRequestHeadAdvisoryKey + ")"
	runInsert         = "insert into delivery_runs ("
	sessionsRead      = "select distinct unnest(sessions) from delivery_pull_requests"
	sessionGroupsLock = "hashtext('delivery-session-groups')"
)

var changeLogLock, _ = advisorystore.LockDeliveryChangeLog().SQL()

func wideTestPool(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) { config.MaxConns = 16 }).Pool
}

func takeChangeLock(t *testing.T, ctx context.Context, pool *store.Pool) pgx.Tx {
	t.Helper()
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, changeLockClass, changeLockObject); err != nil {
		t.Fatalf("take the change log's lock: %v", err)
	}
	return gate
}

type timedCall struct {
	err error
	at  time.Time
}

func goTimed(call func() error) <-chan timedCall {
	done := make(chan timedCall, 1)
	go func() {
		err := call()
		done <- timedCall{err: err, at: testwait.Now()}
	}()
	return done
}

func rowLockedByAnother(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) bool {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	_, err = probe.Exec(ctx, query+` for no key update nowait`, args...)
	switch {
	case err == nil:
		return false
	case store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return true
	default:
		t.Fatalf("probe the row's lock: %v", err)
		return false
	}
}

func requireNotDeadlocked(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		t.Errorf("%s deadlocked (SQLSTATE %s): %v", what, pgerrcode.DeadlockDetected, err)
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			t.Logf("DEADLOCK detail %s\nwhere %s\nposition %s", pe.Detail, pe.Where, pe.InternalQuery)
		}
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARunsJobsWriteTakesTheChangeLogLockLast(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(811, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	unfinished := make([]DeliveryRunJob, 400)
	for i := range unfinished {
		unfinished[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 811, Name: fmt.Sprintf("job-%d", i), StartedAt: &started}
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 811, nil, unfinished, ListedWhileRunning()); err != nil {
		t.Fatalf("write the run's jobs unfinished: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		update delivery_runs set jobs_unfetchable_at = now(), jobs_unfetchable_reason = 'a listing that failed'
		where repo = 'acme/widgets' and run_id = 811
	`); err != nil {
		t.Fatalf("mark the run's jobs unfetchable: %v", err)
	}
	finished, success := started.Add(10*time.Minute), DeliveryJobConclusionSuccess
	jobs := make([]DeliveryRunJob, len(unfinished))
	for i := range jobs {
		jobs[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 811, Name: fmt.Sprintf("job-%d", i), StartedAt: &started, CompletedAt: &finished, Conclusion: &success}
	}

	jobsWrite := storetest.NewRunningStatements(runJobsWrite)
	jobsPool := storetest.Traced(t, pool, jobsWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	done := goTimed(func() error { return UpsertRunJobs(ctx, jobsPool, "acme/widgets", 811, nil, jobs, ListedAfterEnd(nil)) })
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, gate, jobsWrite, done); early {
		t.Fatalf("the jobs write answered (%v) before it queued behind the change log's lock", answer.err)
	}
	if !rowLockedByAnother(t, ctx, pool, `select 1 from delivery_runs where repo = 'acme/widgets' and run_id = 811`) {
		t.Error("the jobs write waits for the change log's lock holding no lock of its run's row: it takes the change log's lock before its rows")
	}
	if free := jobRowsFreeToAnother(t, ctx, pool, "acme/widgets", 811); free != 0 {
		t.Errorf("the jobs write waits for the change log's lock while another transaction can lock %d of its %d job rows: it takes the change log's lock before its jobs' rows", free, len(jobs))
	}
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	answer := testwait.Receive(t, "the jobs write to finish", done)
	if answer.err != nil {
		t.Fatalf("UpsertRunJobs: %v", answer.err)
	}
	held := answer.at.Sub(released)
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 811)
	if err != nil || len(stored) != len(jobs) {
		t.Fatalf("jobs after the write = %d, %v; want %d", len(stored), err, len(jobs))
	}
	t.Logf("the jobs write of %d jobs answered at most %s after the change log's lock was let go", len(jobs), held.Round(time.Microsecond))
}

func jobRowsFreeToAnother(t *testing.T, ctx context.Context, pool *store.Pool, repo string, runID int64) int {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	var free int
	if err := probe.QueryRow(ctx, `
		select count(*) from (
			select 1 from delivery_run_jobs where repo = $1 and run_id = $2 for no key update skip locked
		) free
	`, repo, runID).Scan(&free); err != nil {
		t.Fatalf("probe the job rows' locks: %v", err)
	}
	return free
}

// If this test fails because it is brittle, delete it.
func TestTheDeployedWriteTakesTheChangeLogLockLastAndNeverDeadlocksWithAPullRequestWrite(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 21, merged, deployedIssue)
	seedDeployRun(t, ctx, pool, 901, merged.Add(30*time.Minute), merged.Add(time.Hour), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	broker := events.NewBroker()
	shipped := shippedPullRequest{Repo: "acme/widgets", Number: 21, IssueKey: deployedIssue, RunID: 901, CompletedAt: merged.Add(time.Hour)}
	issue := deployedIssue
	created := merged.Add(-time.Hour)
	retitled := DeliveryPullRequest{
		Repo: "acme/widgets", Number: 21, Title: deployedIssue + ": a widget, retitled", URL: "https://github.com/acme/widgets/pull/21",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, IssueKey: &issue,
	}

	deployedWrite, retitleWrite := storetest.NewRunningStatements(deployedMark), storetest.NewRunningStatements(pullRequestLock)
	deployedPool, retitlePool := storetest.Traced(t, pool, deployedWrite, nil), storetest.Traced(t, pool, retitleWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	var wrote bool
	deployed := goTimed(func() error {
		var err error
		wrote, err = recordDeployedEvent(ctx, deployedPool, broker, shipped)
		return err
	})
	deployedPID, deployedEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, deployedWrite, deployed)
	if early {
		t.Fatalf("the deployed write answered (%v) before it queued behind the change log's lock", deployedEarly.err)
	}
	if !rowLockedByAnother(t, ctx, pool, `select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = 21`) {
		t.Error("the deployed write waits for the change log's lock holding no lock of its pull request's row: it takes the change log's lock before its rows")
	}
	retitle := goTimed(func() error { return UpsertPullRequest(ctx, retitlePool, retitled) })
	retitlePID, retitleEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, retitleWrite, retitle)
	if early {
		t.Fatalf("the pull request's write answered (%v) before it queued behind the change log's lock or the deployed write", retitleEarly.err)
	}
	storetest.WaitForEachQueuedBehind(t, gate, deployedPID, retitlePID)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	deployedAnswer := testwait.Receive(t, "the deployed write to finish", deployed)
	retitleAnswer := testwait.Receive(t, "the retitle to finish", retitle)
	requireNotDeadlocked(t, "the deployed write", deployedAnswer.err)
	requireNotDeadlocked(t, "the pull request's write", retitleAnswer.err)
	if t.Failed() {
		return
	}
	held := deployedAnswer.at.Sub(released)
	if !wrote || deployedEventAt(t, ctx, pool, "acme/widgets", 21) == nil || len(deployedEvents(t, ctx, pool, deployedIssue)) != 1 {
		t.Errorf("the deployed write wrote %t; want the row marked and one issue.deployed on %s", wrote, deployedIssue)
	}
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo = 'acme/widgets' and number = 21`).Scan(&title); err != nil || title != retitled.Title {
		t.Errorf("the pull request's title is %q, %v; want %q", title, err, retitled.Title)
	}
	t.Logf("the deployed write waited for the change log's lock holding its pull request's row, the pull request's write behind it; it held the lock at most %s", held.Round(time.Microsecond))
}

func clearSessionGroups(t *testing.T, pool *store.Pool, names ...string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from delivery_session_groups where name = any($1)`, names); err != nil {
		t.Fatalf("clear the groups: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionGroupWriteReadsBeforeItTakesTheChangeLogLock(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeliverySettings(t, ctx, pool)
	clearSessionGroups(t, pool, "Reading crew")
	actor := model.Actor{Kind: "system", ID: "delivery-test"}

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `lock table delivery_pull_requests in access exclusive mode`); err != nil {
		t.Fatalf("hold the pull requests from every read: %v", err)
	}
	createWrite := storetest.NewRunningStatements(sessionsRead)
	createPool := storetest.Traced(t, pool, createWrite, nil)
	create := goTimed(func() error {
		return pgx.BeginFunc(ctx, createPool, func(tx pgx.Tx) error {
			_, err := CreateSessionGroup(ctx, tx, "Reading crew", []string{"reading-s1"}, actor)
			return err
		})
	})
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, gate, createWrite, create); early {
		t.Fatalf("the group's create answered (%v) before its read of the pull requests queued behind the held table", answer.err)
	}
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	var changesFree, groupsFree bool
	err = probe.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, $2), pg_try_advisory_xact_lock(hashtext('delivery-session-groups'))`,
		changeLockClass, changeLockObject).Scan(&changesFree, &groupsFree)
	_ = probe.Rollback(ctx)
	if err != nil {
		t.Fatalf("probe the locks: %v", err)
	}
	if !changesFree {
		t.Error("the group's create reads the pull requests' sessions holding the change log's lock: it takes the lock before its reads")
	}
	if groupsFree {
		t.Error("the group's create reads the pull requests' sessions without the session groups' lock, which two writes' title checks need")
	}
	stop := storetest.SampleAdvisoryHolds(t, pool, changeLockClass, changeLockObject)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the reads on: %v", err)
	}
	answer := testwait.Receive(t, "the group create to finish", create)
	holds := stop()
	if answer.err != nil {
		t.Fatalf("the group's create: %v", answer.err)
	}
	for _, hold := range holds {
		t.Logf("the change log's lock: %s", hold)
	}
	t.Logf("the group's create waited for its read of the pull requests holding the session groups' lock and not the change log's; let on, it answered %s later", answer.at.Sub(released).Round(time.Microsecond))
}

// If this test fails because it is brittle, delete it.
func TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeliverySettings(t, ctx, pool)
	names := []string{"Outbox crew", "Outbox night crew"}
	clearSessionGroups(t, pool, names...)
	actor := model.Actor{Kind: "system", ID: "delivery-test"}
	var crew SessionGroup
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		crew, err = CreateSessionGroup(ctx, tx, names[0], []string{"outbox-s1"}, actor)
		return err
	}); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	updateWrite, runWrite, secondWrite := storetest.NewRunningStatements(changeLogLock), storetest.NewRunningStatements(runInsert), storetest.NewRunningStatements(sessionGroupsLock)
	updatePool, runPool, secondPool := storetest.Traced(t, pool, updateWrite, nil), storetest.Traced(t, pool, runWrite, nil), storetest.Traced(t, pool, secondWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	update := goTimed(func() error {
		return pgx.BeginFunc(ctx, updatePool, func(tx pgx.Tx) error {
			_, err := UpdateSessionGroup(ctx, tx, crew.ID, SessionGroupUpdate{Add: []string{"outbox-s2"}, Remove: []string{"outbox-s1"}}, actor)
			return err
		})
	})
	updatePID, updateEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, updateWrite, update)
	if early {
		t.Fatalf("the group's update answered (%v) before it queued behind the change log's lock", updateEarly.err)
	}
	var groupsFree bool
	if err := pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('delivery-session-groups'))`).Scan(&groupsFree); err != nil {
		t.Fatal(err)
	}
	if groupsFree {
		t.Error("the update waits for the change log's lock without the session groups' lock")
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_session_groups where id = $1::uuid`, crew.ID) {
		t.Error("the group's update waits for the change log's lock holding its group's row: it writes before it takes the lock")
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_session_group_members where session_id = 'outbox-s1'`) {
		t.Error("the group's update waits for the change log's lock holding the member it removes: it writes before it takes the lock")
	}
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := goTimed(func() error {
		return UpsertRun(ctx, runPool, changeTestRun(812, DeliveryRunKindDeploy, started, started))
	})
	var created SessionGroup
	second := goTimed(func() error {
		return pgx.BeginFunc(ctx, secondPool, func(tx pgx.Tx) error {
			var err error
			created, err = CreateSessionGroup(ctx, tx, names[1], []string{"outbox-s3"}, actor)
			return err
		})
	})
	runPID, runEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, runWrite, run)
	if early {
		t.Fatalf("the run write answered (%v) before it queued behind the change log's lock", runEarly.err)
	}
	secondPID, secondEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, secondWrite, second)
	if early {
		t.Fatalf("the second group's create answered (%v) before it queued behind the update", secondEarly.err)
	}
	storetest.WaitForEachQueuedBehind(t, gate, updatePID, runPID, secondPID)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	updateAnswer := testwait.Receive(t, "the group update to finish", update)
	runAnswer := testwait.Receive(t, "the run write to finish", run)
	secondAnswer := testwait.Receive(t, "the second group create to finish", second)
	requireNotDeadlocked(t, "the group's update", updateAnswer.err)
	requireNotDeadlocked(t, "the run write", runAnswer.err)
	requireNotDeadlocked(t, "the second group's create", secondAnswer.err)
	if t.Failed() {
		return
	}
	held := updateAnswer.at.Sub(released)
	edited, err := getSessionGroup(ctx, pool, crew.ID)
	if err != nil {
		t.Fatalf("read the updated group: %v", err)
	}
	if !slices.Equal(edited.Sessions, []string{"outbox-s2"}) || !slices.Equal(created.Sessions, []string{"outbox-s3"}) {
		t.Errorf("%s holds %v and %s holds %v; want outbox-s2 and outbox-s3", names[0], edited.Sessions, names[1], created.Sessions)
	}
	t.Logf("the group's update waited for the change log's lock holding the session groups' lock and no group row; it held the lock at most %s, the run write and the second create behind it", held.Round(time.Microsecond))
}

func TestASessionGroupEditThatChangesNothingWritesNothing(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	clearSessionGroups(t, pool, "Steady crew")
	author := model.Actor{Kind: "system", ID: "delivery-test"}
	var crew SessionGroup
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		crew, err = CreateSessionGroup(ctx, tx, "Steady crew", []string{"steady-s1", "steady-s2"}, author)
		return err
	}); err != nil {
		t.Fatalf("create the group: %v", err)
	}
	seq := latestChange(t, ctx, pool)

	gate := takeChangeLock(t, ctx, pool)
	name := crew.Name
	var answered SessionGroup
	edit := goTimed(func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			answered, err = UpdateSessionGroup(ctx, tx, crew.ID, SessionGroupUpdate{
				Name: &name, Add: []string{"steady-s1"}, Remove: []string{"steady-absent"},
			}, model.Actor{Kind: "user", ID: "another-editor"})
			return err
		})
	})
	if answer := testwait.Receive(t, "the unchanged edit to answer while the change log's lock is held", edit).err; answer != nil {
		t.Fatalf("the edit that changes nothing: %v", answer)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("let the change log's lock go: %v", err)
	}

	stored, err := getSessionGroup(ctx, pool, crew.ID)
	if err != nil {
		t.Fatalf("read the group: %v", err)
	}
	for label, group := range map[string]SessionGroup{"the edit's answer": answered, "the stored group": stored} {
		if group.Name != crew.Name || !slices.Equal(group.Sessions, crew.Sessions) || group.UpdatedBy.ID != author.ID || !group.UpdatedAt.Equal(crew.UpdatedAt) {
			t.Errorf("%s = %+v, want the group as created, %+v", label, group, crew)
		}
	}
	changes := changesAfter(t, ctx, pool, seq)
	for _, change := range changes {
		if change.Kind == "session_group" {
			t.Errorf("the edit that changes nothing logged a session_group change at seq %d", change.Seq)
		}
	}
	t.Logf("the edit answered with the change log's lock held elsewhere and logged none of the %d changes after seq %d", len(changes), seq)
}

func TestAFactsAndAFilingsWriteTakeNoChangeLogLock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OUT', 'Outbox', 'alice')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, sql string }{
		{"issue_facts", `insert into issue_facts (project_key, issue_key) values ('OUT', 'OUT-1')`},
		{"issue_filings", `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
			values ('OUT', 'OUT-1', now(), 'architect', 'out_of_tree')`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var locked bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'
				and classid = $1 and objid = $2 and objsubid = 2 and granted
			)`, changeLockClass, changeLockObject).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if locked {
				t.Errorf("%s trigger took the change log's lock (6900)", tc.kind)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var pending, logged int
			if err := pool.QueryRow(ctx, `
				select (select count(*) from delivery_changes_pending where kind = $1 and repo = 'OUT' and ref = 'OUT-1'),
				       (select count(*) from delivery_changes where kind = $1 and repo = 'OUT' and ref = 'OUT-1')`,
				tc.kind).Scan(&pending, &logged); err != nil {
				t.Fatal(err)
			}
			if pending != 1 || logged != 0 {
				t.Errorf("%s wrote %d pending rows and %d log rows; want 1 and 0", tc.kind, pending, logged)
			}
		})
	}
}
