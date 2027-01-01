package cireconcile

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func registerProcess(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var instance string
	if err := pool.QueryRow(t.Context(), `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), now(), $1)
		returning instance::text
	`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a server process: %v", err)
	}
	return instance
}

func deregisterProcess(t *testing.T, pool *store.Pool, instance string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from server_processes where instance = $1`, instance); err != nil {
		t.Fatalf("deregister %s: %v", instance, err)
	}
}

func seedPass(t *testing.T, pool *store.Pool, instance string, startedAgo time.Duration) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `
		insert into ci_reconcile_passes (instance, started_at)
		values ($1, now() - make_interval(secs => $2))
		returning id
	`, instance, startedAgo.Seconds()).Scan(&id); err != nil {
		t.Fatalf("seed a pass of %s: %v", instance, err)
	}
	return id
}

func rowCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_reconcile_passes`).Scan(&count); err != nil {
		t.Fatalf("count the pass rows: %v", err)
	}
	return count
}

type passRow struct {
	id       int64
	instance string
	endedAt  *time.Time
	outcome  PassState
	counts   *passCounts
}

type passCounts struct{ heads, headsKnown int }

func passRows(t *testing.T, pool *store.Pool) []passRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select id, instance::text, ended_at, outcome, heads, heads_known
		from ci_reconcile_passes order by started_at desc, id desc`)
	if err != nil {
		t.Fatalf("read the pass rows: %v", err)
	}
	passes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (passRow, error) {
		var pass passRow
		var outcome *PassState
		var heads, headsKnown *int
		if err := row.Scan(&pass.id, &pass.instance, &pass.endedAt, &outcome, &heads, &headsKnown); err != nil {
			return passRow{}, err
		}
		if outcome != nil {
			pass.outcome = *outcome
		}
		if heads != nil && headsKnown != nil {
			pass.counts = &passCounts{heads: *heads, headsKnown: *headsKnown}
		}
		return pass, nil
	})
	if err != nil {
		t.Fatalf("read the pass rows: %v", err)
	}
	return passes
}

func passRowOf(t *testing.T, pool *store.Pool, id int64) passRow {
	t.Helper()
	passes := passRows(t, pool)
	for _, pass := range passes {
		if pass.id == id {
			return pass
		}
	}
	t.Fatalf("pass %d is not among the %d rows: %+v", id, len(passes), passes)
	return passRow{}
}

func waitForRow(t *testing.T, pool *store.Pool, instance string) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the instance's open pass row", func() (int64, bool) {
		var id int64
		err := pool.QueryRow(ctx, `
			select id from ci_reconcile_passes where instance = $1 and ended_at is null
			order by started_at desc, id desc limit 1
		`, instance).Scan(&id)
		return id, err == nil
	})
}

func TestAPassHeldOpenRecordsNoEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	instance := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = 10 * time.Second
	h.boundByTheTest()
	h.github.stall(checkRunsPath)
	stalled := make(chan struct{})
	var once sync.Once
	h.github.atStall(func() { once.Do(func() { close(stalled) }) })

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		h.pass()
	}()
	testwait.Receive(t, "GitHub holding the head's check runs open", stalled)
	id := waitForRow(t, h.pool, instance)

	running := passRowOf(t, h.pool, id)
	if running.outcome != "" {
		t.Errorf("a running pass has the outcome %q", running.outcome)
	}
	if running.endedAt != nil {
		t.Errorf("a running pass has an end time of %v", running.endedAt)
	}
	if running.counts != nil {
		t.Errorf("a running pass carries counts %+v, want none until it ends", running.counts)
	}
	if running.instance != instance {
		t.Errorf("the row names instance %q, want this process's %q", running.instance, instance)
	}
	if row := newestPassRow(h, instance); row.readAt != nil || row.oldest != nil || row.undated != nil {
		t.Errorf("a running pass's row reads %s, want all three owed columns null until it ends", row)
	}

	h.endBound()
	testwait.Receive(t, "the end of the pass its bound cut short", finished)
	ended := passRowOf(t, h.pool, id)
	if ended.outcome != outcomeDeadline {
		t.Fatalf("the pass ended %q, want %q: %+v", ended.outcome, outcomeDeadline, ended)
	}
	if row := newestPassRow(h, instance); row.readAt == nil || row.oldest == nil || !row.oldest.Equal(longAgo) || row.undated == nil || *row.undated != 0 {
		t.Errorf("the ended pass's row reads %s, want its read recorded with the one head's event, %s, and no undated head", row, longAgo.Format(time.RFC3339))
	}
}

func TestAPassCutShortByItsDeadlineRecordsThatItsBoundEndedIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	first, second := head(1), head(2)
	h.github.setCheckRuns(gitHubRepository, first.sha, atHead(gitHubRepository, first.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.listHeads(first, second)
	instance := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = Interval
	h.boundEndsAtTheStall()
	h.github.stall(runsOf(second))

	h.pass()

	passes := passRows(t, h.pool)
	if len(passes) != 1 {
		t.Fatalf("the table holds %d passes, want the one this test ran: %+v", len(passes), passes)
	}
	pass := passes[0]
	if pass.outcome != outcomeDeadline {
		t.Fatalf("the pass ended %q, want %q: %+v", pass.outcome, outcomeDeadline, pass)
	}
	if pass.endedAt == nil {
		t.Fatal("a pass its bound cut short has no end time, so nothing tells it from a pass whose process died")
	}
	if pass.counts == nil {
		t.Fatal("a pass its bound cut short recorded no counts")
	}
	if pass.counts.heads != 1 || pass.counts.headsKnown != 2 {
		t.Errorf("the row records %d heads read of %d taken up, want 1 of 2: %+v", pass.counts.heads, pass.counts.headsKnown, pass.counts)
	}
	if line := h.passLine(); line["heads"] != float64(pass.counts.heads) {
		t.Errorf("the row records %d heads and the line %v: the row carries the count the line carries", pass.counts.heads, line["heads"])
	}
	if read := h.ciReadSHA(gitHubRepository, second.number); read != "" {
		t.Errorf("the head the bound fell on is stamped read at %s, want it unread for the next pass", read)
	}
	if state := h.stateAt(gitHubRepository, first.number, first.sha); state == nil || len(state.Checks) != 1 {
		t.Errorf("the head the pass read has the record %+v, want its one run", state)
	}
}

func TestAPassCancelledByItsCallerRecordsThatItWasCancelled(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	instance := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return instance }
	h.reconciler.PassTimeout = 0
	h.github.stall(checkRunsPath)

	shutting, shutdown := context.WithCancel(h.ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		h.reconciler.Pass(shutting)
	}()
	id := waitForRow(t, h.pool, instance)
	shutdown()
	testwait.Receive(t, "the end of the pass its caller cancelled", ended)

	pass := passRowOf(t, h.pool, id)
	if pass.outcome != outcomeCancelled {
		t.Fatalf("the pass ended %q, want %q: its caller cancelled it, so it read nothing of what was left: %+v", pass.outcome, outcomeCancelled, pass)
	}
	if pass.endedAt == nil {
		t.Error("a cancelled pass has no end time, so nothing tells it from a pass whose process died in the middle of it")
	}
	if pass.counts == nil {
		t.Error("a cancelled pass recorded no counts, and what it did before the shutdown is what the row is for")
	}
	if line := h.passLine(); line["deadline_reached"] != false {
		t.Errorf("the pass reports deadline_reached = %v, want false: its own bound did not end it: %v", line["deadline_reached"], line)
	}
}

func TestAPassWhoseCallerIsAlreadyCancelledStillRecordsTheCancellation(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	instance := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return instance }

	shutting, shutdown := context.WithCancel(h.ctx)
	shutdown()
	h.reconciler.Pass(shutting)

	passes := passRows(t, h.pool)
	if len(passes) != 1 {
		t.Fatalf("the pass left %d rows, want the one row a pass writes: a pass that holds no row's id records nothing of how it ended", len(passes))
	}
	pass := passes[0]
	if pass.outcome != outcomeCancelled {
		t.Errorf("the pass reads %q, want %q: its caller had cancelled it before it began: %+v", pass.outcome, outcomeCancelled, pass)
	}
	if pass.endedAt == nil {
		t.Error("the pass has no end time, so nothing tells it from a pass whose process died in the middle of it")
	}
	if pass.instance != instance {
		t.Errorf("the row names instance %q, want this process's %q", pass.instance, instance)
	}
}

func TestTheRecordSurvivesARestartOfTheProcessThatWroteIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	before := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return before }

	h.pass()

	deregisterProcess(t, h.pool, before)
	after := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return after }

	h.pass()

	passes := passRows(t, h.pool)
	if len(passes) != 2 {
		t.Fatalf("the table holds %d passes, want the two this test ran: %+v", len(passes), passes)
	}
	if passes[0].instance != after || passes[1].instance != before {
		t.Fatalf("the passes read %q then %q, want the newest first: %q then %q", passes[0].instance, passes[1].instance, after, before)
	}
	for _, pass := range passes {
		if pass.outcome != outcomeComplete {
			t.Errorf("the pass of %s ended %q, want %q", pass.instance, pass.outcome, outcomeComplete)
		}
		if pass.counts == nil {
			t.Errorf("the pass of %s records no counts", pass.instance)
		}
	}
}

func TestRowsPastTheRetentionArePrunedByThePassThatEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	instance := registerProcess(t, h.pool)
	h.reconciler.Instance = func() string { return instance }
	old := seedPass(t, h.pool, instance, PassRetention+time.Hour)
	kept := seedPass(t, h.pool, instance, PassRetention-time.Hour)
	if rowCount(t, h.pool) != 2 {
		t.Fatalf("the seed left %d rows, want 2", rowCount(t, h.pool))
	}

	h.pass()

	if got := rowCount(t, h.pool); got != 2 {
		t.Fatalf("the table holds %d rows, want the row within the retention and this pass's own", got)
	}
	var stillThere bool
	if err := h.pool.QueryRow(t.Context(), `select exists (select 1 from ci_reconcile_passes where id = $1)`, old).Scan(&stillThere); err != nil {
		t.Fatalf("read whether the old row is still there: %v", err)
	}
	if stillThere {
		t.Errorf("the row %d, older than the %s retention, was not pruned", old, PassRetention)
	}
	if err := h.pool.QueryRow(t.Context(), `select exists (select 1 from ci_reconcile_passes where id = $1)`, kept).Scan(&stillThere); err != nil {
		t.Fatalf("read whether the kept row is still there: %v", err)
	}
	if !stillThere {
		t.Errorf("the row %d, within the %s retention, was pruned", kept, PassRetention)
	}
}

func TestAPassLeavesTheOpenRowOfAKilledProcessAsItIs(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	killed := registerProcess(t, h.pool)
	open := seedPass(t, h.pool, killed, time.Minute)

	other := registerProcess(t, h.pool)
	replica := h.replica()
	replica.Instance = func() string { return other }
	replica.Pass(h.ctx)

	passes := passRows(t, h.pool)
	if len(passes) != 2 {
		t.Fatalf("the table holds %d passes, want the killed one and the other process's: %+v", len(passes), passes)
	}
	if left := passRowOf(t, h.pool, open); left.endedAt != nil || left.outcome != "" {
		t.Errorf("the killed process's pass has the end %v and the outcome %q, want neither", left.endedAt, left.outcome)
	}
	newest := passes[0]
	if newest.instance != other || newest.outcome != outcomeComplete {
		t.Errorf("the newest pass is %q %q, want the other process's completed one", newest.instance, newest.outcome)
	}
	var live int
	if err := h.pool.QueryRow(t.Context(), `select count(*) from server_processes where instance = $1`, killed).Scan(&live); err != nil {
		t.Fatalf("read the killed process's registry row: %v", err)
	}
	if live != 1 {
		t.Fatalf("the killed process's registry row is gone, so this case proves nothing")
	}
}

func TestAPassBeforeItsProcessIsRegisteredRecordsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.reconciler.Instance = func() string { return "" }

	h.pass()

	if got := rowCount(t, h.pool); got != 0 {
		t.Fatalf("the table holds %d rows, want none: the process holds no registry row", got)
	}
	if line := h.passLine(); line["records"] == nil {
		t.Fatalf("the pass logged no line, so it did not run at all: %v", line)
	}
}
