package delivery

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestAFanOutThatWaitedLeavesOutTheIssueThatClosedMeanwhile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	closes, stays := seedLiveCheck(t, ctx, pool, 1001, ""), seedLiveCheck(t, ctx, pool, 1002, "")
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	holder := holdIssueOwnerLock(t, ctx, pool, closes)
	fanned := make(chan error, 1)
	go func() {
		_, err := FanOutDeploys(ctx, pool, events.NewBroker())
		fanned <- err
	}()
	testwait.Eventually(t, "the fan-out to wait for the issue that the test holds", func() bool { return advisoryWaiter(t, ctx, pool) })
	if _, err := holder.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closes); err != nil {
		t.Fatalf("close %s: %v", closes, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fan-out", fanned); err != nil {
		t.Fatal(err)
	}
	if got := deployEventsOf(t, ctx, pool); got[closes] != 0 || got[stays] != 1 {
		t.Errorf("the deploy's events are %v, want one on %s and none on %s, which closed during the wait", got, stays, closes)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null`).Scan(&owed); err != nil || owed != 0 {
		t.Errorf("%d deploys still owe their events, %v: want none", owed, err)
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
	if resolutions := log.count("repo_chain"); resolutions != 2 {
		t.Fatalf("the fan-out resolved repositories in %d statements for %d issues, want 2: one for each batch", resolutions, issues)
	}
}

func TestARecordedDeployIsAnnouncedOnItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	issue := seedLiveCheck(t, ctx, pool, 1000, "")
	wake := hubtest.Wakes(t, database, DeployFanOutChannel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	scans := &statementLog{}
	traced := storetest.Traced(t, pool, scans, nil)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunDeployFanOut(running, traced, events.NewBroker(), wake)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the fan-out's loop to return", stopped)
	})
	testwait.Until(t, "the loop's first scan, which finds no deploy", func() (int, bool) {
		n := scans.count("where fanned_out_at is null")
		return n, n > 0
	})

	recorded := time.Now()
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the loop to announce the deploy to "+issue, func() (int, bool) {
		n := deployEventsOf(t, ctx, pool)[issue]
		return n, n == 1
	})
	if took := time.Since(recorded); took >= DeployFanOutScan {
		t.Fatalf("the deploy was announced after %s, when the loop's own scan is due every %s", took, DeployFanOutScan)
	}
}
