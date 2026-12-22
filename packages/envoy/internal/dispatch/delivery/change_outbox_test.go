package delivery

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lock-order tests assert which writes take the change log's lock and when. They log hold
// times without asserting them, since the build farm measures the timing bound.

// The two keys of the change log's lock, pg_advisory_xact_lock(6900, 0) (lockChangesStatement).
const (
	changeLockClass  = 6900
	changeLockObject = 0
)

// wideTestPool is a pool of its own on pool's database with room for every connection a test of
// several writers at once holds, beside the shared one's few.
func wideTestPool(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) { config.MaxConns = 16 }).Pool
}

// takeChangeLock begins a transaction holding the change log's lock, which the test commits to let
// the paths waiting on it on.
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

// timedCall is a call's error and the moment it answered.
type timedCall struct {
	err error
	at  time.Time
}

// goTimed runs call on a goroutine of its own and answers what it answers, and when.
func goTimed(call func() error) <-chan timedCall {
	done := make(chan timedCall, 1)
	go func() {
		err := call()
		done <- timedCall{err: err, at: testwait.Now()}
	}()
	return done
}

// rowLockedByAnother reports whether a statement of another transaction finds the row the query
// names locked: the probe takes it `for no key update nowait`, as an update of it would, and is
// refused with lock_not_available (55P03) where another transaction holds it.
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

// requireNotDeadlocked fails the test where err is not nil, saying where it is Postgres's deadlock.
func requireNotDeadlocked(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		t.Errorf("%s deadlocked (SQLSTATE %s): %v", what, pgerrcode.DeadlockDetected, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

// TestARunsJobsWriteTakesTheChangeLogLockLast: a run's jobs write (UpsertRunJobs) of 400 jobs, sent
// while the change log's lock is held elsewhere, waits for the lock holding its run's row and the
// row of each of its jobs already, since it takes the lock once, in the statement's change
// triggers, after its rows; let go, it lands. The run's 400 jobs are written unfinished first, so
// the gated write updates and locks each existing row, and the run carries a jobs-unfetchable mark
// that the write clears, so its run row moves too. A write that cleared the mark in a statement of
// its own before its jobs' would take the lock in that statement's trigger, holding the run's row
// and none of its jobs', and take it again in the jobs' statement: another transaction would then
// find the 400 job rows unlocked. The time from the lock's release to its answer, which bounds its
// hold from above, is logged and asserted nowhere: the wall clock is the build farm's measure
// (k20). Its deadlock test against a run write of the same run is
// TestAJobsWriteAndARunWriteOfOneRunNeverDeadlock.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 811, nil, unfinished, false); err != nil {
		t.Fatalf("write the run's jobs unfinished: %v", err)
	}
	// MarkRunJobsUnfetchable refuses a run that holds job rows, so the mark is set by hand: what
	// matters here is that the write's clearing of it moves the run's row, which the run's change
	// trigger logs (0100's delivery_runs_changed ignores jobs_complete alone).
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

	gate := takeChangeLock(t, ctx, pool)
	done := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 811, nil, jobs, true) })
	// The jobs write waits for the change log's lock.
	storetest.WaitForLockWaiters(t, gate, 1)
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

// jobRowsFreeToAnother is how many of the run's job rows another transaction can lock: it takes
// them `for no key update skip locked`, as an update of them would, and counts the rows no other
// transaction holds.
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

// TestTheDeployedWriteTakesTheChangeLogLockLastAndNeverDeadlocksWithAPullRequestWrite: the
// issue.deployed write of a pull request (recordDeployedEvent), sent while the change log's lock
// is held elsewhere, appends its event and locks the pull request's row in the marker's statement,
// its last, before it waits there for the lock; a one-statement write of the same pull request
// (UpsertPullRequest, its row's lock and then the change log's) waits behind it. Let go, both land,
// neither a deadlock; the time from the release to the deployed write's answer, which bounds its
// hold from above, is logged. Taking the lock first, it would wait for the pull request's row the
// other write holds while that write waits for the lock it holds.
func TestTheDeployedWriteTakesTheChangeLogLockLastAndNeverDeadlocksWithAPullRequestWrite(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 21, merged, deployedIssue)
	broker := events.NewBroker()
	shipped := shippedPullRequest{Repo: "acme/widgets", Number: 21, IssueKey: deployedIssue, RunID: 901, CompletedAt: merged.Add(time.Hour)}
	issue := deployedIssue
	created := merged.Add(-time.Hour)
	retitled := DeliveryPullRequest{
		Repo: "acme/widgets", Number: 21, Title: deployedIssue + ": a widget, retitled", URL: "https://github.com/acme/widgets/pull/21",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, IssueKey: &issue,
	}

	gate := takeChangeLock(t, ctx, pool)
	var wrote bool
	deployed := goTimed(func() error {
		var err error
		wrote, err = recordDeployedEvent(ctx, pool, broker, shipped)
		return err
	})
	// The deployed write waits for the change log's lock.
	storetest.WaitForLockWaiters(t, gate, 1)
	if !rowLockedByAnother(t, ctx, pool, `select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = 21`) {
		t.Error("the deployed write waits for the change log's lock holding no lock of its pull request's row: it takes the change log's lock before its rows")
	}
	retitle := goTimed(func() error { return UpsertPullRequest(ctx, pool, retitled) })
	// The pull request's write waits, behind the change log's lock or the deployed write.
	storetest.WaitForLockWaiters(t, gate, 2)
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

// clearSessionGroups removes the named groups from the clone's seed.
func clearSessionGroups(t *testing.T, pool *store.Pool, names ...string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from delivery_session_groups where name = any($1)`, names); err != nil {
		t.Fatalf("clear the groups: %v", err)
	}
}

// TestASessionGroupWriteReadsBeforeItTakesTheChangeLogLock: a session group's create runs every
// read that decides it, the title rule's read of every pull request's sessions among them, under
// the session groups' own lock and before it takes the change log's lock, so it holds the change
// log's lock for its writes alone. The test holds delivery_pull_requests in access exclusive mode,
// which the title rule's read waits for: while the create waits there, it holds the session
// groups' lock, and the change log's lock is free to another transaction. Let on, the create lands;
// each hold of the change log's lock the samples saw from the release on is logged, with the
// statement its backend ran last, and asserted nowhere: the wall clock is the build farm's measure
// (k20).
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
	create := goTimed(func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := CreateSessionGroup(ctx, tx, "Reading crew", []string{"reading-s1"}, actor)
			return err
		})
	})
	// The group's create reads the pull requests' sessions.
	storetest.WaitForLockWaiters(t, gate, 1)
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

// TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows: a session group's update, sent while the
// change log's lock is held elsewhere, waits for it holding the session groups' own lock and no row
// of the group tables, since it takes the change log's lock after its reads and before its first
// write: the group tables' one position for the lock. A run write of the intake (a one-statement
// write, its row's lock and then the change log's) waits behind the lock, and a second group's
// create behind the session groups' lock. Let go, all three land, none a deadlock; the time from
// the release to the update's answer, which bounds its hold of the lock from above, is logged.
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

	gate := takeChangeLock(t, ctx, pool)
	update := goTimed(func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := UpdateSessionGroup(ctx, tx, crew.ID, SessionGroupUpdate{Add: []string{"outbox-s2"}, Remove: []string{"outbox-s1"}}, actor)
			return err
		})
	})
	// The group's update waits for the change log's lock.
	storetest.WaitForLockWaiters(t, gate, 1)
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
	run := goTimed(func() error { return UpsertRun(ctx, pool, changeTestRun(812, DeliveryRunKindDeploy, started, started)) })
	second := goTimed(func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := CreateSessionGroup(ctx, tx, names[1], []string{"outbox-s3"}, actor)
			return err
		})
	})
	// The run write and the second create both wait, behind the change log's lock or the update.
	storetest.WaitForLockWaiters(t, gate, 3)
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
	groups, err := ListSessionGroups(ctx, pool)
	if err != nil {
		t.Fatalf("read the groups: %v", err)
	}
	stored := map[string][]string{}
	for _, group := range groups {
		stored[group.Name] = group.Sessions
	}
	if !slices.Equal(stored[names[0]], []string{"outbox-s2"}) || !slices.Equal(stored[names[1]], []string{"outbox-s3"}) {
		t.Errorf("the groups hold %v; want %s holding outbox-s2 and %s holding outbox-s3", stored, names[0], names[1])
	}
	t.Logf("the group's update waited for the change log's lock holding the session groups' lock and no group row; it held the lock at most %s, the run write and the second create behind it", held.Round(time.Microsecond))
}

// TestASessionGroupEditThatChangesNothingWritesNothing: an edit naming the group's own name, a
// session it holds and one it does not hold, by another actor than the one that wrote it, changes
// nothing the group holds, so it writes nothing. The decision is a read under the session groups'
// lock, so with the change log's lock held elsewhere the edit answers without waiting for it, the
// group as it stands, and leaves the stored group as it was (its updated_by and updated_at
// included) with no session_group change row: the trigger logs none for an update that moves
// updated_at alone (migration 0100), so such an update would leave a live view answering the old
// updated_at while the read answered the new.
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
		if change.Kind == ChangeKindSessionGroup {
			t.Errorf("the edit that changes nothing logged a session_group change at seq %d", change.Seq)
		}
	}
	t.Logf("the edit answered with the change log's lock held elsewhere and logged none of the %d changes after seq %d", len(changes), seq)
}

// changeKinds is every kind of change the package declares (changes.go), each named by its
// constant: the kinds the check constraint of delivery_changes must admit beside the reserved
// ones, which TestEveryChangeKindIsAdmittedByTheChangeLog holds it to. The code-rule analyzer
// changekinds (internal/lint/changekinds) holds the list to the package's ChangeKind constants in
// every vet run.
var changeKinds = []string{
	ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings,
}

// retiredChangeKinds is how many kinds the check constraint of delivery_changes still admits that
// this build declares none of: the two Legion kinds the previous release's builds log while a
// release rolls, which a later migration drops with the tables whose triggers log them.
const retiredChangeKinds = 2

// TestEveryChangeKindIsAdmittedByTheChangeLog: the check constraint of delivery_changes admits
// every kind the package declares and every reserved kind, and beside them only the
// retiredChangeKinds kinds the previous release logs.
func TestEveryChangeKindIsAdmittedByTheChangeLog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	// No writer in this slice records these reserved kinds.
	reserved := []string{"eval_readings", "eval_versions", "eval_days"}
	want := append(slices.Clone(reserved), changeKinds...)
	var definition string
	if err := pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'delivery_changes'::regclass and conname = 'delivery_changes_kind_check'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	var admitted []string
	for _, match := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(definition, -1) {
		admitted = append(admitted, match[1])
	}
	var others []string
	for _, kind := range admitted {
		if !slices.Contains(want, kind) {
			others = append(others, kind)
		}
	}
	for _, kind := range want {
		if !slices.Contains(admitted, kind) {
			t.Errorf("delivery_changes does not admit the kind %q; it admits %v", kind, admitted)
		}
	}
	if len(others) != retiredChangeKinds {
		t.Errorf("delivery_changes admits %v beside the declared and reserved kinds, want the %d retired kinds alone", others, retiredChangeKinds)
	}
}

// changeLockGoTakers is each function of the package's non-test files that takes the change log's
// lock, written "<file>:<function> -> <name>" for the name its body takes it through
// (queueLockChanges or lockChangesStatement), with the test that drives the lock it takes. The
// code-rule analyzer changelocktakers (internal/lint/changelocktakers) holds the list to the
// package's source in every vet run, as TestEveryTakerOfTheChangeLogLockIsListed holds its list
// of the SQL functions and triggers that take the lock to the database.
var changeLockGoTakers = map[string]string{
	"changes.go:queueLockChanges -> lockChangesStatement": "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
	"groups.go:writeSessionGroup -> queueLockChanges":     "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
	"groups.go:DeleteSessionGroup -> queueLockChanges":    "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
}

func TestEveryTakerOfTheChangeLogLockIsListed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		direct = "TestADirectChangeWaitsForTheWriterBeforeItSoNoCursorSkipsIt"
		jobs   = "TestARunsJobsWriteTakesTheChangeLogLockLast"
		pr     = "TestTheDeployedWriteTakesTheChangeLogLockLastAndNeverDeadlocksWithAPullRequestWrite"
		groups = "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows"
		// retired is the outbox drain, which only the previous release's builds call while a
		// release rolls, and which a later migration drops.
		retired = "no test: only the previous release calls it"
	)
	remaining := map[string]string{
		"function delivery_change_log":                                                  direct,
		"function delivery_changes_drain":                                               retired,
		"function delivery_pull_requests_changed":                                       pr,
		"function delivery_runs_changed":                                                jobs,
		"function delivery_run_jobs_changed":                                            jobs,
		"function delivery_settings_changed":                                            direct,
		"function delivery_session_groups_changed":                                      groups,
		"trigger delivery_pull_requests.delivery_pull_requests_changed":                 pr,
		"trigger delivery_runs.delivery_runs_changed":                                   jobs,
		"trigger delivery_run_jobs.delivery_run_jobs_changed":                           jobs,
		"trigger delivery_settings.delivery_settings_changed":                           direct,
		"trigger delivery_session_groups.delivery_session_groups_changed":               groups,
		"trigger delivery_session_group_members.delivery_session_group_members_changed": groups,
	}
	seen := map[string]bool{}
	check := func(taker string) {
		if _, listed := remaining[taker]; !listed && !seen[taker] {
			t.Errorf("unlisted change log lock taker: %s", taker)
		}
		delete(remaining, taker)
		seen[taker] = true
	}
	// The catalog does not record call dependencies within PL/pgSQL bodies.
	rows, err := pool.Query(ctx, `
		with recursive funcs as (
			select p.oid, p.proname, pg_get_functiondef(p.oid) as definition
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where n.nspname = any(current_schemas(false)) and p.prokind in ('f', 'p')
		), takers as (
			select oid, proname from funcs
			where definition ~* 'pg_(try_)?advisory_(xact_)?lock(_shared)?[[:space:]]*\([[:space:]]*6900[[:space:]]*,[[:space:]]*0[[:space:]]*\)'
			union
			select f.oid, f.proname from funcs f join takers t
			on f.oid <> t.oid and f.definition ~* ('\m' || t.proname || '[[:space:]]*\(')
		)
		select 'function ' || proname from takers
		union all
		select 'trigger ' || c.relname || '.' || g.tgname from pg_trigger g
		join pg_class c on c.oid = g.tgrelid join takers t on t.oid = g.tgfoid
		where not g.tgisinternal`)
	if err != nil {
		t.Fatal(err)
	}
	takers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, taker := range takers {
		check(taker)
	}
	for taker, test := range remaining {
		t.Errorf("listed change log lock taker not found: %s (%s)", taker, test)
	}
}
