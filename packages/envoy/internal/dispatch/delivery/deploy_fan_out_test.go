package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deployEventsOf(t *testing.T, ctx context.Context, q store.Queryer) map[string]int {
	t.Helper()
	rows, err := q.Query(ctx, `select issue_key, count(*) from events where type = 'deploy.recorded' group by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			t.Fatal(err)
		}
		counts[issue] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

type statementLog struct {
	mu   sync.Mutex
	sent []string
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, data.SQL)
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) count(parts ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, sql := range l.sent {
		holds := true
		for _, part := range parts {
			holds = holds && strings.Contains(sql, part)
		}
		if holds {
			n++
		}
	}
	return n
}

// If this test fails because it is brittle, delete it.
func TestTheFanOutAppendsEachOpenCheckOneEventInBatchesOf50(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	want := map[string]int{}
	for number := range 2*DeployFanOutBatch + 20 {
		want[seedLiveCheck(t, ctx, pool, 1000+number, "")] = 1
	}
	want[seedLiveCheck(t, ctx, pool, 1200, "renderer")] = 1
	otherProgram := seedLiveCheck(t, ctx, pool, 1201, "worker")
	closed := seedLiveCheck(t, ctx, pool, 1202, "")
	if _, err := pool.Exec(ctx, `update issues set closed_at = now(), status = 'done' where key = $1`, closed); err != nil {
		t.Fatal(err)
	}
	code := seedLiveCheck(t, ctx, pool, 1203, "")
	if _, err := pool.Exec(ctx, `update check_results set check_subject = 'code' where issue_key = $1`, code); err != nil {
		t.Fatal(err)
	}
	otherRepo := seedGadgetsIssue(t, ctx, pool, 1204)
	if _, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		select $1, $1, check_artifact_id, 'live', 1, 'digest', 'tester', commit_sha, 'pass', actor, 'production', ''
		from check_results where issue_key = $2`, otherRepo, code); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}

	log := &statementLog{}
	traced := storetest.Traced(t, pool, log, nil)
	appended, err := FanOutDeploys(ctx, traced, events.NewBroker())
	if err != nil || appended != len(want) {
		t.Fatalf("the fan-out appended %d events, %v: want %d", appended, err, len(want))
	}
	got := deployEventsOf(t, ctx, pool)
	for issue, count := range want {
		if got[issue] != count {
			t.Errorf("%s holds %d deploy.recorded events, want %d", issue, got[issue], count)
		}
	}
	for _, issue := range []string{otherProgram, closed, code, otherRepo} {
		if got[issue] != 0 {
			t.Errorf("%s holds %d deploy.recorded events, want none", issue, got[issue])
		}
	}
	if batches := log.count("update deploys set"); batches != 3 {
		t.Errorf("the fan-out committed %d batches, want 3 for %d issues in batches of %d", batches, len(want), DeployFanOutBatch)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null or fan_out_cursor is not null`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("%d deploys still owe events or hold a cursor, %v", owed, err)
	}
	if again, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || again != 0 {
		t.Fatalf("a second fan-out appended %d events, %v: want none", again, err)
	}
}

func TestAFanOutThatStoppedResumesAfterItsCursor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var issues []string
	for number := range 2*DeployFanOutBatch + 20 {
		issues = append(issues, seedLiveCheck(t, ctx, pool, 1000+number, ""))
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	appended, worked, err := fanOutBatch(ctx, pool, events.NewBroker())
	if err != nil || !worked || appended != DeployFanOutBatch {
		t.Fatalf("the first batch appended %d events (worked %v), %v: want %d", appended, worked, err, DeployFanOutBatch)
	}
	var cursor *string
	if err := pool.QueryRow(ctx, `select fan_out_cursor from deploys where fanned_out_at is null`).Scan(&cursor); err != nil || cursor == nil || *cursor != issues[DeployFanOutBatch-1] {
		t.Fatalf("the stopped deploy's cursor is %v, %v: want %s", cursor, err, issues[DeployFanOutBatch-1])
	}

	if rest, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || rest != len(issues)-DeployFanOutBatch {
		t.Fatalf("the resumed fan-out appended %d events, %v: want %d", rest, err, len(issues)-DeployFanOutBatch)
	}
	got := deployEventsOf(t, ctx, pool)
	for _, issue := range issues {
		if got[issue] != 1 {
			t.Errorf("%s holds %d deploy.recorded events, want 1", issue, got[issue])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFanOutReadsNoRepositoryOneIssueAtATime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := DeployFanOutBatch + 10
	for number := range issues {
		seedLiveCheck(t, ctx, pool, 1000+number, "")
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	log := &statementLog{}
	traced := storetest.Traced(t, pool, log, nil)
	if appended, err := FanOutDeploys(ctx, traced, events.NewBroker()); err != nil || appended != issues {
		t.Fatalf("the fan-out appended %d events, %v: want %d", appended, err, issues)
	}
	if resolutions := log.count("repo_chain"); resolutions != 4 {
		t.Fatalf("the fan-out resolved repositories in %d statements for %d issues, want 4: for each batch, one read before its hold and one under it", resolutions, issues)
	}
}

// An issue whose close commits while the fan-out waits for its owner gets no deploy.recorded, and
// the batch's other issues each get theirs: the fan-out reads the issues the deploy is owed again
// once it holds their owners. The close is made under the issue's owner before the fan-out reads
// its batch, and commits once the fan-out queues behind that owner. Control: the fan-out that
// announces the deploy on the issues it read before its hold (the closed issue holds the event;
// fails).
func TestAnIssueClosedWhileTheFanOutWaitsForItGetsNoDeploy(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := []string{seedLiveCheck(t, ctx, pool, 1000, ""), seedLiveCheck(t, ctx, pool, 1001, ""), seedLiveCheck(t, ctx, pool, 1002, "")}
	closing := issues[1]
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	closer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closer.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, closer, store.IssueOwner(closing)); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.Exec(ctx, `update issues set closed_at = now(), status = 'done' where key = $1`, closing); err != nil {
		t.Fatal(err)
	}
	var appended int
	answered := make(chan error, 1)
	go func() {
		var err error
		appended, err = FanOutDeploys(context.Background(), pool, events.NewBroker())
		answered <- err
	}()
	storetest.WaitForLockWaiters(t, closer, 1)
	if err := closer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fan-out once the close committed", answered); err != nil {
		t.Fatalf("the fan-out: %v", err)
	}
	got := deployEventsOf(t, ctx, pool)
	if got[closing] != 0 || got[issues[0]] != 1 || got[issues[2]] != 1 || appended != 2 {
		t.Errorf("the fan-out appended %d events: %s holds %d, %s %d and the closed %s %d; want one on each open issue and none on the closed one",
			appended, issues[0], got[issues[0]], issues[2], got[issues[2]], closing, got[closing])
	}
}

// TestTheFanOutWaitsForItsIssuesOutsideItsTransaction holds the owner of the one issue a recorded
// deploy owes an event, in another session, for storetest.HeldWaitSpan once the fan-out's backend
// queues behind it (fanOutBatch, requireHeldDeliveryRunOutside). The fan-out waits on the hold's
// statement with no transaction older than storetest.HeldWaitTransactionBound, its wait and its
// write in different virtualtransactions, and once the lock is given back announces the deploy on
// the issue.
func TestTheFanOutWaitsForItsIssuesOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	requireHeldDeliveryRunOutside(t, readyHeldFanOut)
}

// readyHeldFanOut is a recorded deploy that owes one issue its event, and the fan-out that appends
// it (FanOutDeploys), which takes that issue's owner first.
func readyHeldFanOut(t *testing.T) heldDeliveryRun {
	t.Helper()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	issue := seedLiveCheck(t, ctx, pool, 1000, "")
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	return heldDeliveryRun{
		database: database,
		owner:    store.IssueOwner(issue),
		run: func(ctx context.Context) error {
			appended, err := FanOutDeploys(ctx, pool, events.NewBroker())
			if err == nil && appended != 1 {
				err = fmt.Errorf("the fan-out appended %d events, want the deploy announced on %s", appended, issue)
			}
			return err
		},
		wrote: func(t *testing.T) bool { return deployEventsOf(t, context.Background(), pool)[issue] == 1 },
	}
}
