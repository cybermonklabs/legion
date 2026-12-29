package mergewindow_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lendingOwnerRepo = "cybermonklabs/legion"

func seedLendingProjectOwners(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'cybermonklabs/legion')`,
		`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}', 'OTHR-1', 'cybermonklabs/legion')`,
		`insert into merge_window_passes (repo, pending) values ('cybermonklabs/legion', 'before')`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func lendingBetween(lower, lender int) []deliveryrank.StackLending {
	return []deliveryrank.StackLending{{Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: lendingOwnerRepo, Number: lower}, Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: lendingOwnerRepo, Number: lender}, Stack: deliveryrank.StackRef{Repository: lendingOwnerRepo, Number: 4, Trunk: "main"}}}
}

func requireCompletedPass(t *testing.T, pool *store.Pool, fingerprint string, lower, lender int) {
	t.Helper()
	var completed, pending string
	var failures, rows, matching int
	if err := pool.QueryRow(t.Context(), `select completed, pending, failures,
		(select count(*) from merge_window_stack_lending where repo = $1),
		(select count(*) from merge_window_stack_lending where repo = $1 and lower_pr = $2 and lender_pr = $3)
		from merge_window_passes where repo = $1`, lendingOwnerRepo, lower, lender).Scan(&completed, &pending, &failures, &rows, &matching); err != nil {
		t.Fatal(err)
	}
	if completed != fingerprint || pending != "" || failures != 0 || rows != 1 || matching != 1 {
		t.Fatalf("pass completed=%q pending=%q failures=%d lending rows=%d with #%d lent by #%d=%d; want %q completed with that one row", completed, pending, failures, rows, lower, lender, matching, fingerprint)
	}
}

func TestStackLendingWaitsForProjectOwnersWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"ACME", "OTHR"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			seedLendingProjectOwners(t, pool)
			lease, err := storetest.SingleConnection(t, database).Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			pid := lease.Conn().PgConn().PID()
			at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
			broker := events.NewBroker()
			e := &mergewindow.Evaluator{Clock: clocktest.New(at), Events: broker}
			mergewindow.FinishPass(e, lease, lendingOwnerRepo, "first", true, time.Time{}, 0, lendingBetween(30, 31))
			requireCompletedPass(t, pool, "first", 30, 31)
			var after int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatal(err)
			}
			answered := make(chan time.Time, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				answered <- mergewindow.FinishPass(e, lease, lendingOwnerRepo, "second", true, time.Time{}, 0, lendingBetween(30, 32))
			}()
			defer func() {
				_ = holder.Rollback(ctx)
				testwait.Receive(t, "the lending writer to stop before releasing its connection", finished)
			}()
			if due, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
				t.Fatalf("the pass returned %s before waiting for its project owner", due)
			}
			if held, err := storetest.HoldsTransactionID(ctx, database, pid); err != nil || held {
				t.Fatalf("lease backend %d holds a permanent transaction-id lock while waiting: %t, %v", pid, held, err)
			}
			var xid *string
			var sameDatabase bool
			if err := pool.QueryRow(ctx, `select backend_xid::text, datname = current_database() from pg_stat_activity where pid = $1`, pid).Scan(&xid, &sameDatabase); err != nil || xid != nil || !sameDatabase {
				t.Fatalf("lease backend %d: backend_xid=%v, current database=%t, error=%v", pid, xid, sameDatabase, err)
			}
			var advisory int
			if err := holder.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&advisory); err != nil || advisory != 1 {
				t.Fatalf("project holder has %d advisory locks, %v; want only its project owner", advisory, err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if due := testwait.Receive(t, "finish the pass after its project owner is released", answered); !due.IsZero() {
				t.Fatalf("the completed pass is due again at %s", due)
			}
			requireCompletedPass(t, pool, "second", 30, 32)
			var total, passes int
			var projects []string
			var lent bool
			if err := pool.QueryRow(ctx, `select count(*), array_agg(project_key order by project_key), count(distinct payload->>'pass'),
				bool_and(type = $2 and not notify and issue_key is null and artifact_id is null and payload->>'repo' = $3
					and (payload->>'pass_at')::timestamptz = $4 and payload->'lending' = '[{"lower":30,"lender":32,"stack":4,"trunk":"main"}]'::jsonb)
				from events where id > $1`, after, mergewindow.StackLendingChangedEventType, lendingOwnerRepo, at).Scan(&total, &projects, &passes, &lent); err != nil {
				t.Fatal(err)
			}
			if total != 2 || passes != 1 || !lent || !reflect.DeepEqual(projects, []string{"ACME", "OTHR"}) {
				t.Fatalf("the changed lending appended %d events on %v of %d passes, matching=%t; want one matching event on each of ACME and OTHR", total, projects, passes, lent)
			}
		})
	}
}

func TestAPassThatLeavesItsLendingWaitsForNoProjectOwner(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	seedLendingProjectOwners(t, pool)
	lease, err := storetest.SingleConnection(t, database).Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	e := &mergewindow.Evaluator{Clock: clocktest.New(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)), Events: events.NewBroker()}
	mergewindow.FinishPass(e, lease, lendingOwnerRepo, "first", true, time.Time{}, 0, lendingBetween(30, 31))
	requireCompletedPass(t, pool, "first", 30, 31)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwners(ctx, holder, store.ProjectOwner("ACME"), store.ProjectOwner("OTHR")); err != nil {
		t.Fatal(err)
	}
	pid := lease.Conn().PgConn().PID()
	answered := make(chan time.Time, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		answered <- mergewindow.FinishPass(e, lease, lendingOwnerRepo, "second", true, time.Time{}, 0, lendingBetween(30, 31))
	}()
	defer func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the unchanged lending writer to stop before releasing its connection", finished)
	}()
	if _, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); !returned {
		t.Fatal("a pass that leaves its lending waits for a project owner it appends nothing on")
	}
	requireCompletedPass(t, pool, "second", 30, 31)
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from events`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("lending events = %d, %v; want the first pass's 2", count, err)
	}
}
