package legion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// fenceRig is a database with the projects FENCEA and FENCEB, neither fenced, and fence_writes,
// the table the tests' transactions write as a daemon write's transaction writes its own rows.
func fenceRig(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedProject(t, database, "FENCEA")
	seedProject(t, database, "FENCEB")
	if _, err := database.Pool.Exec(context.Background(), `create table fence_writes (n integer primary key)`); err != nil {
		t.Fatalf("create the table the transactions write: %v", err)
	}
	return database
}

// mustRaise raises project's fence to epoch, as its daemon's session, and requires it raised.
func mustRaise(t *testing.T, database *store.Store, project string, epoch int64) RaiseResult {
	t.Helper()
	raised, err := RaiseFence(context.Background(), database.Pool, project, epoch, "legion-daemon:"+project, RaiseHooks{})
	if err != nil || !raised.Raised || raised.Fence.Epoch != epoch {
		t.Fatalf("raise the fence of %s to %d: %+v, %v; want it raised", project, epoch, raised, err)
	}
	return raised
}

// readFence is project's fence as it stands.
func readFence(t *testing.T, database *store.Store, project string) Fence {
	t.Helper()
	fence, err := ReadFence(context.Background(), database.Pool, project)
	if err != nil {
		t.Fatalf("read the fence of %s: %v", project, err)
	}
	return fence
}

// sameFence reports whether a and b are one fence: one project, epoch, raise time and raiser.
func sameFence(a, b Fence) bool {
	sameTime := (a.RaisedAt == nil) == (b.RaisedAt == nil) && (a.RaisedAt == nil || a.RaisedAt.Equal(*b.RaisedAt))
	sameBy := (a.RaisedBy == nil) == (b.RaisedBy == nil) && (a.RaisedBy == nil || *a.RaisedBy == *b.RaisedBy)
	return a.Project == b.Project && a.Epoch == b.Epoch && sameTime && sameBy
}

// gateHeld reports whether a backend holds project's fence gate in mode (pg_locks' ShareLock for
// shared, ExclusiveLock for exclusive) in database's own database, read on a connection of its
// own. pg_locks lists the advisory locks of every database on the server, and other tests, of this
// package and of others, take the gates of the same projects in databases of their own.
func gateHeld(t *testing.T, database *store.Store, project, mode string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select from pg_locks
			where locktype = 'advisory' and objsubid = 2 and granted and mode = $3
				and database = (select oid from pg_database where datname = current_database())
				and classid::bigint = $1 and objid::bigint = (hashtext($2)::bigint & 4294967295))`,
		FenceGateNamespace, project, mode).Scan(&held); err != nil {
		t.Fatalf("read whether the fence gate of %s is held: %v", project, err)
	}
	return held
}

// A daemon write's transaction step (TransactionStep, which WithTransactionStep registers as a
// commit step) judges a transaction that wrote alone: at read committed it takes the gate shared
// and passes an epoch at or above the fence, which a project with no fence holds at 0; it refuses
// one below the fence (StaleEpochError), and a transaction that wrote at another level whatever
// its epoch (ErrFenceIsolation), each rolled back before its COMMIT and counted, and hands its
// refusal to the call its commit's context carries (WithRefusal) while the transaction still holds
// the gate. A transaction that wrote nothing commits as it would with no step, and is counted
// nowhere.
func TestTheFenceStepJudgesEachTransactionThatWrote(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	mustRaise(t, database, "FENCEA", 2)
	for n, row := range []struct {
		name    string
		project string
		epoch   int64
		level   pgx.TxIsoLevel
		writes  bool
		outcome string
		// refused is how the commit is refused: "", "stale" or "isolation".
		refused string
	}{
		{name: "a write with no epoch to a project with no fence", project: "FENCEB", writes: true, outcome: "passed"},
		{name: "a write at the fence", project: "FENCEA", epoch: 2, writes: true, outcome: "passed"},
		{name: "a write above the fence", project: "FENCEA", epoch: 3, writes: true, outcome: "passed"},
		{name: "a write below the fence", project: "FENCEA", epoch: 1, writes: true, outcome: "stale_epoch", refused: "stale"},
		{name: "a read below the fence", project: "FENCEA", epoch: 1},
		{name: "a write at repeatable read", project: "FENCEA", epoch: 2, level: pgx.RepeatableRead, writes: true, outcome: "isolation", refused: "isolation"},
		{name: "a write at serializable", project: "FENCEB", level: pgx.Serializable, writes: true, outcome: "isolation", refused: "isolation"},
		{name: "a read at repeatable read below the fence", project: "FENCEA", epoch: 1, level: pgx.RepeatableRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			var outcomes []string
			var handed []*StaleEpochError
			heldAfterGate := false
			step := TransactionStep(row.project, row.epoch, func(outcome string, stale *StaleEpochError) {
				outcomes = append(outcomes, outcome)
				handed = append(handed, stale)
			}, func() { heldAfterGate = gateHeld(t, database, row.project, "ShareLock") })
			ctx := WithTransactionStep(context.Background(), step)
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: row.level})
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			statement, args := `select 1`, []any(nil)
			if row.writes {
				statement, args = `insert into fence_writes (n) values ($1)`, []any{n}
			}
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("the transaction's statement: %v", err)
			}
			var refusal error
			heldAtRefusal := false
			err = tx.Commit(WithRefusal(ctx, func(err error) {
				refusal = err
				heldAtRefusal = gateHeld(t, database, row.project, "ShareLock")
			}))
			if refusal != err {
				t.Errorf("the step handed its refusal call %v, want the commit's error %v", refusal, err)
			}
			if heldAtRefusal != (row.refused == "stale") {
				t.Errorf("the gate held shared when the step handed its refusal on: %v, want %v", heldAtRefusal, row.refused == "stale")
			}

			var want []string
			if row.outcome != "" {
				want = []string{row.outcome}
			}
			if !slices.Equal(outcomes, want) {
				t.Errorf("the step counted %q, want %q", outcomes, want)
			}
			if heldAfterGate != (row.outcome == "passed") {
				t.Errorf("the gate held shared after the step passed: %v, want %v", heldAfterGate, row.outcome == "passed")
			}
			var stale *StaleEpochError
			var isolation *FenceIsolationError
			switch row.refused {
			case "":
				if err != nil {
					t.Errorf("the commit answered %v, want nil", err)
				}
			case "stale":
				if !errors.As(err, &stale) ||
					*stale != (StaleEpochError{Project: row.project, Epoch: row.epoch, Fence: 2}) {
					t.Errorf("the commit answered %v, want a StaleEpochError of %s at epoch %d below fence 2", err, row.project, row.epoch)
				}
				if len(handed) != 1 || handed[0] != stale {
					t.Errorf("the step handed its count %v, want the refusal it answered, %v", handed, stale)
				}
				if err != nil && (!strings.Contains(err.Error(), row.project) || !strings.Contains(err.Error(), "epoch 2")) {
					t.Errorf("the refusal reads %q, which names not the project and the fence", err)
				}
			case "isolation":
				if !errors.Is(err, ErrFenceIsolation) || !errors.As(err, &isolation) ||
					isolation.Level != pgxLevelName(row.level) {
					t.Errorf("the commit answered %v, want ErrFenceIsolation naming %q", err, pgxLevelName(row.level))
				}
			}
			if row.refused != "stale" && slices.ContainsFunc(handed, func(stale *StaleEpochError) bool { return stale != nil }) {
				t.Errorf("the step handed its count the refusals %v for an outcome %q, want none", handed, row.outcome)
			}
			var stored bool
			if err := database.Pool.QueryRow(context.Background(), `select exists (select from fence_writes where n = $1)`, n).Scan(&stored); err != nil {
				t.Fatalf("read whether the row is stored: %v", err)
			}
			if want := row.writes && row.refused == ""; stored != want {
				t.Errorf("the row stored %v, want %v", stored, want)
			}
		})
	}
}

// A transaction of FENCEA's daemon's write at epoch 2 that writes at REPEATABLE READ, while the fence
// stands at 3, is refused at its step for its level (ErrFenceIsolation), and the line that logs the
// refusal names the project, the write's epoch, the fence and the level: the API logs nothing of
// that refusal itself.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnIsolationRefusalIsLoggedWithTheEpochAndTheFence(t *testing.T) {
	database := fenceRig(t)
	mustRaise(t, database, "FENCEA", 3)
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	ctx := WithTransactionStep(context.Background(), TransactionStep("FENCEA", 2, nil, nil))
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `insert into fence_writes (n) values (1)`); err != nil {
		t.Fatalf("the transaction's statement: %v", err)
	}
	if err := tx.Commit(ctx); !errors.Is(err, ErrFenceIsolation) {
		t.Fatalf("the commit answered %v, want ErrFenceIsolation", err)
	}
	line, found := logtest.LineWhere(logtest.JSONLines(t, logged.String()), func(line map[string]any) bool {
		return strings.Contains(fmt.Sprint(line["msg"]), "isolation level the fence does not check")
	})
	if !found {
		t.Fatalf("no line logs the refusal of the transaction's level; the log:\n%s", logged.String())
	}
	want := map[string]any{"level": "ERROR", "project": "FENCEA", "epoch": float64(2), "fence": float64(3), "isolation": "repeatable read"}
	for field, value := range want {
		if line[field] != value {
			t.Errorf("the refusal's line holds %s=%v, want %v (the line: %v)", field, line[field], value, line)
		}
	}
}

// pgxLevelName is how transaction_isolation names level.
func pgxLevelName(level pgx.TxIsoLevel) string {
	return strings.ToLower(string(level))
}

// A raise (RaiseFence) to an epoch above the fence writes it, with when and by whom, while it holds
// the project's gate exclusively; a raise to the fence's own epoch or below it changes nothing and
// answers the fence as it stands; a raise of one project leaves another's fence at 0, which reads
// with no time and no raiser (ReadFence).
func TestARaiseMovesTheFenceOnlyUp(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	if fence := readFence(t, database, "FENCEA"); !sameFence(fence, Fence{Project: "FENCEA"}) {
		t.Fatalf("the fence of a project no raise set reads %+v, want epoch 0 with no time and no raiser", fence)
	}
	heldExclusive := false
	first, err := RaiseFence(context.Background(), database.Pool, "FENCEA", 2, "legion-daemon:FENCEA",
		RaiseHooks{AfterGate: func() { heldExclusive = gateHeld(t, database, "FENCEA", "ExclusiveLock") }})
	if err != nil || !first.Raised || first.Fence.Epoch != 2 || first.Fence.RaisedAt == nil ||
		first.Fence.RaisedBy == nil || *first.Fence.RaisedBy != "legion-daemon:FENCEA" {
		t.Fatalf("the first raise to 2: %+v, %v; want it raised by legion-daemon:FENCEA", first, err)
	}
	if !heldExclusive {
		t.Error("the raise did not hold the fence gate exclusively past the gate")
	}
	if fence := readFence(t, database, "FENCEA"); !sameFence(fence, first.Fence) {
		t.Errorf("the fence reads %+v after the raise, want what the raise answered, %+v", fence, first.Fence)
	}
	for _, epoch := range []int64{2, 1} {
		again, err := RaiseFence(context.Background(), database.Pool, "FENCEA", epoch, "legion-daemon:FENCEB", RaiseHooks{})
		if err != nil || again.Raised || !sameFence(again.Fence, first.Fence) {
			t.Errorf("a raise to %d at fence 2: %+v, %v; want nothing changed and the fence answered", epoch, again, err)
		}
	}
	third := mustRaise(t, database, "FENCEA", 3)
	if third.Fence.RaisedAt.Before(*first.Fence.RaisedAt) {
		t.Errorf("the raise to 3 is stamped %v, before the raise to 2 at %v", third.Fence.RaisedAt, first.Fence.RaisedAt)
	}
	if fence := readFence(t, database, "FENCEB"); !sameFence(fence, Fence{Project: "FENCEB"}) {
		t.Errorf("the fence of FENCEB reads %+v after raises of FENCEA, want epoch 0", fence)
	}
}

// insertEarlierBuild writes, through q, the registration of a process of a build before the fence
// in the form that build's admit sends it: its server_processes row, whose conflict it takes as a
// heartbeat, and the keyword and excerpt registration rows that row feeds, and no row in
// server_process_fence_protocols, so the trigger of migration 20261208055908 judges it.
func insertEarlierBuild(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, id string) error {
	_, err := q.Exec(ctx, `
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
			values ($1, 'c0', 'build-c0', '{k0}', 1, 1)
			on conflict (instance) do update set heartbeat_at = now()
			returning instance
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
			select instance, 1 from registered
			on conflict (instance) do nothing
		)
		insert into server_process_excerpts_owed_by_document (instance)
		select instance from registered
		on conflict (instance) do nothing`, id)
	return err
}

// A raise beside a server process of a build that does not check the fence, live or lapsed,
// answers FenceNotCheckedError naming it and changes nothing; once its row is gone the raise
// passes. From then on the database refuses such a build's registration (the trigger of migration
// 20261208055908): a new row (SQLStateActivationBesideAFence, naming the fence), and an insert whose
// conflict would take the existing row of such a process, one that stood before the fence, as a
// heartbeat, since Postgres fires a BEFORE INSERT trigger for that statement too. A registration
// at another level than read committed is refused whatever the fences
// (SQLStateActivationIsolation), and one of this build, which writes its fence registration first,
// is admitted.
func TestNoRaiseBesideAnEarlierBuildAndNoEarlierBuildBesideAFence(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	ctx := context.Background()
	earlier := uuid.NewString()
	if err := insertEarlierBuild(ctx, database.Pool, earlier); err != nil {
		t.Fatalf("register an earlier build while no fence stands: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '5 minutes' where instance = $1`, earlier); err != nil {
		t.Fatalf("lapse the earlier build's heartbeat: %v", err)
	}
	_, err := RaiseFence(ctx, database.Pool, "FENCEA", 1, "legion-daemon:FENCEA", RaiseHooks{})
	var notChecked *FenceNotCheckedError
	if !errors.As(err, &notChecked) || notChecked.Project != "FENCEA" || len(notChecked.Processes) != 1 ||
		notChecked.Processes[0].ID != earlier || !strings.Contains(err.Error(), earlier) || !strings.Contains(err.Error(), "commit c0") {
		t.Fatalf("a raise beside a lapsed process of an earlier build: %v, want a FenceNotCheckedError naming %s of commit c0", err, earlier)
	}
	if fence := readFence(t, database, "FENCEA"); fence.Epoch != 0 {
		t.Fatalf("the fence after a refused raise reads %+v, want 0", fence)
	}

	isolated, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin at repeatable read: %v", err)
	}
	err = insertEarlierBuild(ctx, isolated, uuid.NewString())
	_ = isolated.Rollback(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != SQLStateActivationIsolation || !strings.Contains(pgErr.Message, "repeatable read") {
		t.Fatalf("an earlier build's registration at repeatable read with no fence: %v, want %s naming the level", err, SQLStateActivationIsolation)
	}

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
		t.Fatalf("prune the earlier build's row: %v", err)
	}
	mustRaise(t, database, "FENCEA", 1)
	if err := insertEarlierBuild(ctx, database.Pool, earlier); !errors.As(err, &pgErr) || pgErr.Code != SQLStateActivationBesideAFence ||
		!strings.Contains(pgErr.Message, "FENCEA at epoch 1") {
		t.Errorf("an earlier build's registration beside a fence: %v, want %s naming the fence of FENCEA at epoch 1", err, SQLStateActivationBesideAFence)
	}
	current := uuid.NewString()
	registration, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin this build's registration: %v", err)
	}
	defer func() { _ = registration.Rollback(ctx) }()
	if _, err := registration.Exec(ctx, `insert into server_process_fence_protocols (instance, fence_protocol) values ($1, $2)`,
		current, processes.FenceProtocol); err != nil {
		t.Fatalf("this build's fence registration beside a fence: %v", err)
	}
	if _, err := registration.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values ($1, 'c1', 'build-c1', '{k0}', 1, 1)`, current); err != nil {
		t.Fatalf("a registration of this build beside a fence: %v, want it admitted", err)
	}
	if err := registration.Commit(ctx); err != nil {
		t.Fatalf("commit this build's registration: %v", err)
	}

	// A lapsed row of an earlier build that stood before the fence: written while FENCEA's fence
	// is taken away, and the fence written back as it stood.
	stood := readFence(t, database, "FENCEA")
	lapsed := uuid.NewString()
	if _, err := database.Pool.Exec(ctx, `delete from legion_fences where project_key = $1`, "FENCEA"); err != nil {
		t.Fatalf("take FENCEA's fence away for the lapsed row's insert: %v", err)
	}
	if err := insertEarlierBuild(ctx, database.Pool, lapsed); err != nil {
		t.Fatalf("register an earlier build while no fence stands: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '5 minutes' where instance = $1`, lapsed); err != nil {
		t.Fatalf("lapse the earlier build's heartbeat: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into legion_fences (project_key, epoch, raised_at, raised_by) values ($1, $2, $3, $4)`,
		"FENCEA", stood.Epoch, *stood.RaisedAt, *stood.RaisedBy); err != nil {
		t.Fatalf("write FENCEA's fence back beside the lapsed row: %v", err)
	}
	if err := insertEarlierBuild(ctx, database.Pool, lapsed); !errors.As(err, &pgErr) || pgErr.Code != SQLStateActivationBesideAFence {
		t.Errorf("an earlier build's insert whose conflict takes its existing row, beside a fence: %v, want %s", err, SQLStateActivationBesideAFence)
	}
	var earlierRows []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(s.instance::text), '{}')
		from server_processes s
		where not exists (select from server_process_fence_protocols f where f.instance = s.instance and f.fence_protocol = $1)`,
		processes.FenceProtocol).Scan(&earlierRows); err != nil ||
		!slices.Equal(earlierRows, []string{lapsed}) {
		t.Errorf("the registry holds %v as processes that registered no fence protocol (%v), want only the lapsed row %s that stood before the fence", earlierRows, err, lapsed)
	}
}

// A raise whose wait for the project's gate outlasts RaiseLockTimeout, behind a daemon write's
// transaction that holds the gate shared, gives up with ErrFenceBusy and changes nothing.
func TestARaiseGivesUpOnTheGateAfterItsBound(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the gate: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, FenceGateNamespace, "FENCEA"); err != nil {
		t.Fatalf("hold the gate of FENCEA shared: %v", err)
	}
	started := time.Now()
	_, err = RaiseFence(ctx, database.Pool, "FENCEA", 1, "legion-daemon:FENCEA", RaiseHooks{})
	if waited := time.Since(started); !errors.Is(err, ErrFenceBusy) || waited < RaiseLockTimeout-100*time.Millisecond {
		t.Fatalf("a raise behind a holder of the gate answered %v after %v, want ErrFenceBusy after about %v", err, waited, RaiseLockTimeout)
	}
	if fence := readFence(t, database, "FENCEA"); fence.Epoch != 0 {
		t.Errorf("the fence after a raise that gave up reads %+v, want 0", fence)
	}
}
