package mergewindow_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStackLendingChangeIsAnEventOfItsRepositorysProjects(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const repo = "cybermonklabs/legion"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'cybermonklabs/legion')`,
		`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
		`insert into projects (key, name, default_assignee, default_repo) values ('ELSE', 'Else', 'alice', 'cybermonklabs/else')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'OTHR-1', 'cybermonklabs/legion')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	lending := []deliveryrank.StackLending{{
		Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 30},
		Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 31},
		Stack: deliveryrank.StackRef{Repository: repo, Number: 4, Trunk: "main"},
	}}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	pass := func(lending []deliveryrank.StackLending, minutes int, told bool) int {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		appended, err := mergewindow.StoreStackLending(ctx, tx, events.NewBroker(), repo, lending, at.Add(time.Duration(minutes)*time.Minute), told)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return len(appended)
	}

	if got := pass(lending, 0, false); got != 2 {
		t.Fatalf("the first pass appended %d events, want one on each of ACME and OTHR", got)
	}
	if got := pass(lending, 5, true); got != 0 {
		t.Errorf("control: a pass that leaves the same lending appended %d events, want none", got)
	}
	if got := pass(lending, 6, false); got != 2 {
		t.Errorf("a process's first pass that leaves the same lending appended %d events, want 2", got)
	}
	if got := pass(nil, 10, true); got != 2 {
		t.Errorf("a pass that ends the lending appended %d events, want 2", got)
	}

	rows, err := pool.Query(ctx, `select project_key, payload::text, notify from events where type = $1 order by id`,
		mergewindow.StackLendingChangedEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type event struct {
		project string
		at      string
		lending []mergewindow.StackLendingEdge
	}
	var got []event
	var passes []int64
	for rows.Next() {
		var project, raw string
		var notify bool
		if err := rows.Scan(&project, &raw, &notify); err != nil {
			t.Fatal(err)
		}
		if notify || strings.Contains(raw, "ACME-") {
			t.Errorf("the event on %s notifies (%t) or names an issue: %s", project, notify, raw)
		}
		var payload mergewindow.StackLendingChangedPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Repo != repo || payload.Lending == nil {
			t.Errorf("the event on %s is %s, want repository %s and a lending list", project, raw, repo)
		}
		got = append(got, event{project, payload.PassAt.UTC().Format("15:04"), payload.Lending})
		passes = append(passes, payload.Pass)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(passes); i += 2 {
		if passes[i] <= 0 || passes[i] != passes[i+1] || i > 0 && passes[i] <= passes[i-1] {
			t.Errorf("the passes' numbers are %v, want one number for each pass's two events, each pass's greater than the one before", passes)
			break
		}
	}
	lent := []mergewindow.StackLendingEdge{{Lower: 30, Lender: 31, Stack: 4, Trunk: "main"}}
	want := []event{{"ACME", "10:00", lent}, {"OTHR", "10:00", lent}, {"ACME", "10:06", lent}, {"OTHR", "10:06", lent},
		{"ACME", "10:10", []mergewindow.StackLendingEdge{}}, {"OTHR", "10:10", []mergewindow.StackLendingEdge{}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the stack lending events are %+v, want %+v", got, want)
	}
}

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
	return []deliveryrank.StackLending{{
		Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: lendingOwnerRepo, Number: lower},
		Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: lendingOwnerRepo, Number: lender},
		Stack: deliveryrank.StackRef{Repository: lendingOwnerRepo, Number: 4, Trunk: "main"},
	}}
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
		t.Fatalf("pass completed=%q pending=%q failures=%d lending rows=%d with #%d lent by #%d=%d; want %q completed with that one row",
			completed, pending, failures, rows, lower, lender, matching, fingerprint)
	}
}

func TestStackLendingWaitsForProjectOwnersWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"ACME", "OTHR"} {
		t.Run(project, func(t *testing.T) {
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
			published, unsubscribe := broker.Subscribe()
			defer unsubscribe()

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatal(err)
			}
			answered := make(chan time.Time, 1)
			go func() {
				answered <- mergewindow.FinishPass(e, lease, lendingOwnerRepo, "second", true, time.Time{}, 0, lendingBetween(30, 32))
			}()
			if due, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
				t.Fatalf("the pass returned %s before waiting for its project owner", due)
			}
			if held, err := storetest.HoldsTransactionID(ctx, database, pid); err != nil || held {
				t.Fatalf("lease backend %d holds a permanent transaction-id lock while waiting: %t, %v", pid, held, err)
			}
			if _, err := holder.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
				t.Fatal(err)
			}
			var xid *string
			var sameDatabase bool
			if err := holder.QueryRow(ctx, `select backend_xid::text, datname = current_database()
				from pg_stat_activity where pid = $1`, pid).Scan(&xid, &sameDatabase); err != nil || xid != nil || !sameDatabase {
				t.Fatalf("lease backend %d: backend_xid=%v, current database=%t, error=%v", pid, xid, sameDatabase, err)
			}
			var advisory int
			if err := holder.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid()
				and locktype = 'advisory' and granted`+advisorystore.WithoutRequestKeyHolder).Scan(&advisory); err != nil || advisory != 1 {
				t.Fatalf("project holder has %d advisory locks, %v; want only its project owner", advisory, err)
			}
			select {
			case event := <-published:
				t.Fatalf("the pass published before its commit: %+v", event)
			default:
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if due := testwait.Receive(t, "finish the pass after its project owner is released", answered); !due.IsZero() {
				t.Fatalf("the completed pass is due again at %s", due)
			}
			requireCompletedPass(t, pool, "second", 30, 32)
			for range 2 {
				if event := testwait.Receive(t, "publish the committed lending event", published); event.Type != mergewindow.StackLendingChangedEventType {
					t.Fatalf("published event = %+v", event)
				}
			}
			var total, passes int
			var projects []string
			var lent bool
			if err := pool.QueryRow(ctx, `select count(*), array_agg(project_key order by project_key), count(distinct payload->>'pass'),
				bool_and(type = $2 and not notify and issue_key is null and artifact_id is null and payload->>'repo' = $3
					and (payload->>'pass_at')::timestamptz = $4
					and payload->'lending' = '[{"lower":30,"lender":32,"stack":4,"trunk":"main"}]'::jsonb)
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
	go func() {
		answered <- mergewindow.FinishPass(e, lease, lendingOwnerRepo, "second", true, time.Time{}, 0, lendingBetween(30, 31))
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

func TestStackLendingPassesOfSupportedBuildsExcludeEachOther(t *testing.T) {
	t.Parallel()
	const (
		precedingLeaseNamespace int32 = 0x4C4F4F50
		precedingTakeLease            = `select pg_try_advisory_lock($1, hashtext($2))`
		precedingFreeLease            = `select pg_advisory_unlock($1, hashtext($2))`
		precedingLeaseName            = "merge-window"
		precedingRelease              = "5d31354332e46caf706d01c6787d93132781d175"
	)
	database := storetest.Open(t)
	ctx := t.Context()
	t.Logf("preceding release %s; baseline e69a507f7053bbce2291d1360eba99829a97312d; both lease-arrival orders", precedingRelease)
	preceding, err := storetest.SingleConnection(t, database).Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer preceding.Release()
	take := func(statement string) bool {
		t.Helper()
		var answer bool
		if err := preceding.QueryRow(ctx, statement, precedingLeaseNamespace, precedingLeaseName).Scan(&answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	var leases duty.Leases = database.Pool
	e := &mergewindow.Evaluator{}

	if !take(precedingTakeLease) {
		t.Fatal("the preceding build could not take the free window lease")
	}
	if e.WindowPass(ctx, leases, func(context.Context) { t.Error("this build's pass ran beside the preceding build's") }) {
		t.Fatal("this build took the window lease the preceding build holds")
	}
	if !take(precedingFreeLease) {
		t.Fatal("the preceding build did not hold the window lease it frees")
	}

	ran := false
	if !e.WindowPass(ctx, leases, func(context.Context) {
		ran = true
		if take(precedingTakeLease) {
			t.Error("the preceding build took the window lease this build's pass holds")
			take(precedingFreeLease)
		}
	}) || !ran {
		t.Fatal("this build could not take the freed window lease")
	}
	if !take(precedingTakeLease) {
		t.Fatal("the preceding build could not take the window lease this build's pass freed")
	}
	take(precedingFreeLease)
}
