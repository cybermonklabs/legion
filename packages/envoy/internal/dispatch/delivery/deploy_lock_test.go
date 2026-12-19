package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedLiveCheck writes HEAD-<number>, an open issue of acme/widgets, with a live production result
// of program, and answers its key: an issue a deploy of acme/widgets announces itself on.
func seedLiveCheck(t *testing.T, ctx context.Context, pool *store.Pool, number int, program string) string {
	t.Helper()
	issue := seedHeadIssue(t, ctx, pool, number)
	var artifact string
	if err := pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'deploy-check', 'deploy.md', 'doc', '{"kind":"system","id":"test"}') returning id`, issue, deliveryProject).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2, 'live', 1, 'digest', 'tester', $3, 'pass', '{"kind":"system","id":"test"}', 'production', $4)`,
		issue, artifact, fmt.Sprintf("%040d", number), program); err != nil {
		t.Fatal(err)
	}
	return issue
}

// holdIssueOwnerLock begins a transaction that holds issue's owner lock, as every writer of the
// issue takes it, until the test ends or it is rolled back.
func holdIssueOwnerLock(t *testing.T, ctx context.Context, pool *store.Pool, issue string) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := events.NewBroker().LockOwners(ctx, tx, model.Event{IssueKey: &issue}); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	return tx
}

// finishesWithoutWaiting runs write on a pool of its own and fails the test if, before write
// returns, a backend of that pool queues behind a lock holder's transaction owns in a statement
// that takes an advisory lock (advisoryLockStatements): the write waited on a lock the test holds.
// Only the write runs on that pool, so a backend queued there is the write's own
// (storetest.WaitForRunningQueuedBehind), and no other session waiting beside it is taken for it.
func finishesWithoutWaiting(t *testing.T, holder pgx.Tx, pool *store.Pool, what string, write func(writer *store.Pool) error) {
	t.Helper()
	writing := advisoryLockStatements()
	writer := storetest.Traced(t, pool, writing, nil)
	done := make(chan error, 1)
	go func() { done <- write(writer) }()
	pid, err, finished := storetest.WaitForRunningQueuedBehind(t, holder, writing, done)
	if !finished {
		// Let the write go: its pool closes before the holder's cleanup runs, and waits for it.
		_ = holder.Rollback(context.Background())
		t.Fatalf("%s waits on a lock the test holds, on backend %d", what, pid)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// advisoryLockStatements is a tracer for a deploy write's pool (storetest.Traced) that names the
// backend running a statement that takes an advisory lock, the locks this file's tests hold: an
// owner lock (store.LockOwners' public.owner_lock) or an advisory lock taken by hand, a program's
// deploy lock (lockDeployProgram) among them.
func advisoryLockStatements() *storetest.RunningStatements {
	return storetest.NewRunningStatementsWhere(func(sql string, _ []any) bool {
		return strings.Contains(sql, "public.owner_lock(") || strings.Contains(sql, "pg_advisory_xact_lock")
	})
}

func routeDeploy(program string, commit int) displaymodel.Deploy {
	return displaymodel.Deploy{
		Repo: "acme/widgets", Program: program, Commit: fmt.Sprintf("%040d", commit),
		DeployedAt: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).Add(time.Duration(commit) * time.Minute),
		Source:     "route", RecordedBy: model.Actor{Kind: "system", ID: "deploy-test"},
	}
}

// TestRecordingADeployTakesNoIssueOwnerLock: a deploy write, by the route and by the delivery
// timeline, commits while another writer holds the owner lock of an issue the deploy announces
// itself on, and the deploy then owes that issue its event.
func TestRecordingADeployTakesNoIssueOwnerLock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedLiveCheck(t, ctx, pool, 900, "")
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		t.Fatal(err)
	}
	seedDeployRun(t, ctx, pool, 200, base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
	holder := holdIssueOwnerLock(t, ctx, pool, issue)

	finishesWithoutWaiting(t, holder, pool, "the route's deploy write", func(writer *store.Pool) error {
		_, created, err := RecordDeploy(ctx, writer, routeDeploy("renderer", 1))
		if err == nil && !created {
			err = fmt.Errorf("the deploy was not recorded")
		}
		return err
	})
	finishesWithoutWaiting(t, holder, pool, "the delivery timeline's deploy write", func(writer *store.Pool) error {
		recorded, err := RecordProductionDeploys(ctx, writer, settings)
		if err == nil && recorded != 1 {
			err = fmt.Errorf("recorded %d deploys, want 1", recorded)
		}
		return err
	})
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null`).Scan(&owed); err != nil || owed != 2 {
		t.Fatalf("%d deploys owe their events, %v: want both new deploys", owed, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if appended, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || appended != 2 {
		t.Fatalf("the fan-out appended %d events, %v: want one for each deploy", appended, err)
	}
}

// TestRecordingADeployHoldsNoRepositoryLockAcrossTheFanOut: while a fan-out batch waits for the
// owner lock of an issue of its batch, a deploy of the same repository and program is recorded,
// and a writer of an issue of a later batch takes that issue's owner lock, neither waiting.
func TestRecordingADeployHoldsNoRepositoryLockAcrossTheFanOut(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var issues []string
	for number := range DeployFanOutBatch + 10 {
		issues = append(issues, seedLiveCheck(t, ctx, pool, 1000+number, ""))
	}
	if _, _, err := RecordDeploy(ctx, pool, routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	// The fan-out runs on a pool of its own, opened before the holder so that it closes after the
	// holder's cleanup has let the fan-out go: the backend queued behind the holder at an owner lock
	// (advisoryLockStatements) is the batch's.
	fanOut := advisoryLockStatements()
	fanOutPool := storetest.Traced(t, pool, fanOut, nil)
	holder := holdIssueOwnerLock(t, ctx, pool, issues[0])
	fanned := make(chan error, 1)
	go func() {
		_, err := FanOutDeploys(ctx, fanOutPool, events.NewBroker())
		fanned <- err
	}()
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, holder, fanOut, fanned); early {
		t.Fatalf("the fan-out answered (%v) before its first batch waited on the owner lock the test holds", answer)
	}

	recorded := make(chan error, 1)
	go func() {
		_, _, err := RecordDeploy(ctx, pool, routeDeploy("renderer", 2))
		recorded <- err
	}()
	if err := testwait.Receive(t, "the deploy write beside the fan-out", recorded); err != nil {
		t.Fatalf("record a deploy while the fan-out runs: %v", err)
	}
	later, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = later.Rollback(ctx) }()
	lastIssue := issues[len(issues)-1]
	locked := make(chan error, 1)
	go func() { locked <- events.NewBroker().LockOwners(ctx, later, model.Event{IssueKey: &lastIssue}) }()
	if err := testwait.Receive(t, "the owner lock of an issue of a later batch", locked); err != nil {
		t.Fatal(err)
	}
	if err := later.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fan-out", fanned); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := pool.QueryRow(ctx, `select count(*) from events where type = 'deploy.recorded'`).Scan(&events); err != nil || events != 2*len(issues) {
		t.Fatalf("%d deploy.recorded events, %v: want one for each issue of each of the two deploys, %d", events, err, 2*len(issues))
	}
}

// TestTwoProgramsOfOneRepositoryRecordTheirDeploysTogether: a deploy of one program of a
// repository is recorded while a write of another program of it holds its program's lock, and a
// deploy of the held program waits for it.
func TestTwoProgramsOfOneRepositoryRecordTheirDeploysTogether(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := lockDeployProgram(ctx, holder, "acme/widgets", "renderer"); err != nil {
		t.Fatal(err)
	}

	finishesWithoutWaiting(t, holder, pool, "a deploy of the other program", func(writer *store.Pool) error {
		_, _, err := RecordDeploy(ctx, writer, routeDeploy("worker", 1))
		return err
	})
	// The deploy of the held program runs on a pool of its own, so the backend queued behind the
	// holder at its program's lock (advisoryLockStatements) is its own.
	held := advisoryLockStatements()
	heldPool := storetest.Traced(t, pool, held, nil)
	same := make(chan error, 1)
	go func() {
		_, _, err := RecordDeploy(ctx, heldPool, routeDeploy("renderer", 2))
		same <- err
	}()
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, holder, held, same); early {
		t.Fatalf("a deploy of the held program answered (%v) without waiting on its lock", answer)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the deploy of the held program", same); err != nil {
		t.Fatal(err)
	}
}
