//go:build testhooks

package legion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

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

func mustRaise(t *testing.T, database *store.Store, project string, epoch int64) RaiseResult {
	t.Helper()
	raised, err := RaiseFence(context.Background(), database.Pool, project, epoch, "legion-daemon:"+project, RaiseHooks{})
	if err != nil || !raised.Raised || raised.Fence.Epoch != epoch {
		t.Fatalf("raise the fence of %s to %d: %+v, %v; want it raised", project, epoch, raised, err)
	}
	return raised
}

func readFence(t *testing.T, database *store.Store, project string) Fence {
	t.Helper()
	fence, err := ReadFence(context.Background(), database.Pool, project)
	if err != nil {
		t.Fatalf("read the fence of %s: %v", project, err)
	}
	return fence
}

func sameFence(a, b Fence) bool {
	sameTime := (a.RaisedAt == nil) == (b.RaisedAt == nil) && (a.RaisedAt == nil || a.RaisedAt.Equal(*b.RaisedAt))
	sameBy := (a.RaisedBy == nil) == (b.RaisedBy == nil) && (a.RaisedBy == nil || *a.RaisedBy == *b.RaisedBy)
	return a.Project == b.Project && a.Epoch == b.Epoch && sameTime && sameBy
}

func TestTheFenceJudgesAWriterThatMayNotSeeItsProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedProject(t, database, "FENCEA")
	mustRaise(t, database, "FENCEA", 2)
	request := storetest.Request(t, database)
	unseeing := store.WithViewer(context.Background(), store.Viewer{Person: "mallory"})
	ctx := store.WithFenceStep(unseeing, TransactionStep("FENCEA", 1, func(string, *StaleEpochError) {}, StepHooks{}))
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var seen int
	if err := tx.QueryRow(ctx, `select count(*) from legion_fences where pg_current_xact_id() is not null`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the writer sees %d fences (%v), want none", seen, err)
	}
	var stale *StaleEpochError
	if err := tx.Commit(ctx); !errors.As(err, &stale) || stale.Fence != 2 {
		t.Errorf("the commit of a write at epoch 1 answers %v, want a refusal by the fence of 2", err)
	}
	if raised, err := RaiseFence(unseeing, request.Pool, "FENCEA", 3, "legion-daemon:FENCEA", RaiseHooks{}); err != nil || !raised.Raised || raised.Fence.Epoch != 3 {
		t.Errorf("the raise to 3 answers %+v, %v, want the fence raised", raised, err)
	}
}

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

// A daemon write's transaction step (TransactionStep, which the pool takes before COMMIT under
// store.WithFenceStep) judges a transaction that wrote alone: at read committed it takes the gate
// shared and passes an epoch at or above the fence, which a project with no fence holds at 0; it
// refuses one below the fence (StaleEpochError), and a transaction that wrote at another level
// whatever its epoch (ErrFenceIsolation), each rolled back before its COMMIT and counted. A
// transaction that wrote nothing commits as it would with no step, and is counted nowhere.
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
			}, StepHooks{AfterGate: func() { heldAfterGate = gateHeld(t, database, row.project, "ShareLock") }})
			ctx := store.WithFenceStep(context.Background(), step)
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
			err = tx.Commit(ctx)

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
			var rolledBack *store.BeforeCommitError
			var stale *StaleEpochError
			var isolation *FenceIsolationError
			switch row.refused {
			case "":
				if err != nil {
					t.Errorf("the commit answered %v, want nil", err)
				}
			case "stale":
				if !errors.As(err, &rolledBack) || !errors.As(err, &stale) ||
					*stale != (StaleEpochError{Project: row.project, Epoch: row.epoch, Fence: 2}) {
					t.Errorf("the commit answered %v, want a StaleEpochError of %s at epoch %d below fence 2, rolled back before its COMMIT", err, row.project, row.epoch)
				}
				if len(handed) != 1 || handed[0] != stale {
					t.Errorf("the step handed its count %v, want the refusal it answered, %v", handed, stale)
				}
				if err != nil && (!strings.Contains(err.Error(), row.project) || !strings.Contains(err.Error(), "epoch 2")) {
					t.Errorf("the refusal reads %q, which names not the project and the fence", err)
				}
			case "isolation":
				if !errors.As(err, &rolledBack) || !errors.Is(err, ErrFenceIsolation) || !errors.As(err, &isolation) ||
					isolation.Level != pgxLevelName(row.level) {
					t.Errorf("the commit answered %v, want ErrFenceIsolation naming %q, rolled back before its COMMIT", err, pgxLevelName(row.level))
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
	ctx := store.WithFenceStep(context.Background(), TransactionStep("FENCEA", 2, func(string, *StaleEpochError) {}, StepHooks{}))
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

func pgxLevelName(level pgx.TxIsoLevel) string {
	return strings.ToLower(string(level))
}

// A raise (RaiseFence) to an epoch above the fence writes it, with when and by whom, while it holds
// the project's gate exclusively; a raise to the fence's own epoch or below it changes nothing and
// answers the fence as it stands; a raise of one project leaves another's fence as it was. A
// fence of 0 reads with no time and no raiser (ReadFence).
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

// A raise beside a lapsed server process of a build that does not check the fence answers
// FenceNotCheckedError naming it, reports no setup failure and changes nothing.
func TestARaiseBesideAnEarlierBuildIsNoSetupFailure(t *testing.T) {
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
	var setupErr error
	_, err := RaiseFence(ctx, database.Pool, "FENCEA", 1, "legion-daemon:FENCEA",
		RaiseHooks{SetupFailed: func(err error) { setupErr = err }})
	var notChecked *FenceNotCheckedError
	if !errors.As(err, &notChecked) || notChecked.Project != "FENCEA" || len(notChecked.Processes) != 1 ||
		notChecked.Processes[0].ID != earlier || !strings.Contains(err.Error(), earlier) || !strings.Contains(err.Error(), "commit c0") {
		t.Fatalf("a raise beside a lapsed process of an earlier build: %v, want a FenceNotCheckedError naming %s of commit c0", err, earlier)
	}
	if setupErr != nil {
		t.Errorf("an earlier build's refusal reported a setup failure: %v", setupErr)
	}
	if fence := readFence(t, database, "FENCEA"); fence.Epoch != 0 {
		t.Fatalf("the fence after a refused raise reads %+v, want 0", fence)
	}
}

func TestARaiseActivationTimeoutIsNotASetupFailure(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the activation lock: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, FenceActivationNamespace, FenceActivationKey); err != nil {
		t.Fatalf("hold the activation lock exclusively: %v", err)
	}
	var setupErr error
	_, err = RaiseFence(ctx, database.Pool, "FENCEA", 1, "legion-daemon:FENCEA",
		RaiseHooks{SetupFailed: func(err error) { setupErr = err }})
	if !errors.Is(err, ErrFenceBusy) || setupErr != nil {
		t.Fatalf("a raise behind the activation lock answered %v, setup failure %v; want ErrFenceBusy and no setup failure", err, setupErr)
	}
	if fence := readFence(t, database, "FENCEA"); fence.Epoch != 0 {
		t.Errorf("the fence after a raise that gave up reads %+v, want 0", fence)
	}
}
