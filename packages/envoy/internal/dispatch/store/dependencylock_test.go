package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Earlier builds omit the dependency-lock column but already write owner-lock protocol 1.
const earlierDependencyPublish = `insert into dashboard_builds (build, entry, owner_lock_protocol) values ('earlier', '', 1)`
const earlierDependencyRegistration = `insert into server_processes (instance, signing_keys, owner_lock_protocol) values (gen_random_uuid(), '{fingerprint}', 1)`

type dependencyFleetFixture struct {
	t        *testing.T
	database *store.Store
	ctx      context.Context
}

func newDependencyFleetFixture(t *testing.T) *dependencyFleetFixture {
	t.Helper()
	return &dependencyFleetFixture{t, store.OpenDependencyLockTestStore(t), testwait.Context(t)}
}

func (f *dependencyFleetFixture) exec(statement string, args ...any) {
	f.t.Helper()
	if _, err := f.database.Pool.Exec(f.ctx, statement, args...); err != nil {
		f.t.Fatalf("%s: %v", statement, err)
	}
}

func (f *dependencyFleetFixture) begin() pgx.Tx {
	f.t.Helper()
	tx, err := f.database.Pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (f *dependencyFleetFixture) requireFleet(ctx context.Context, tx pgx.Tx, want bool) {
	f.t.Helper()
	got, err := store.EarlierDependencyLockFleet(ctx, tx)
	if err != nil || got != want {
		f.t.Fatalf("earlier dependency-lock fleet = %v, %v; want %v, nil", got, err, want)
	}
}

func (f *dependencyFleetFixture) registerEarlier(age time.Duration) {
	f.t.Helper()
	f.exec(`insert into server_processes (instance, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', 1, now() - make_interval(secs => $1))`, age.Seconds())
	// These rows measure the heartbeat window, not the mark that registration also stamps.
	f.exec(`delete from dependency_lock_earlier_mark`)
}

func (f *dependencyFleetFixture) startArrival(ctx context.Context, holder pgx.Tx, statement string) <-chan error {
	f.t.Helper()
	conn, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	answer := make(chan error, 1)
	go func() {
		defer conn.Release()
		_, err := conn.Exec(ctx, statement)
		answer <- err
	}()
	if err, answered := storetest.WaitForQueuedBehind(f.t, holder, pid, answer); answered {
		f.t.Fatalf("%s answered without waiting for the gate: %v", statement, err)
	}
	storetest.WaitForStatementBehind(f.t, f.database, holder, statement)
	return answer
}

func TestTheDependencyLockFleetReadsEachStateItsWindowsGive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		prepare func(*dependencyFleetFixture)
		earlier bool
	}{
		{"no row at protocol 0 and no mark", nil, false},
		{"a row at 0 with heartbeat now", func(f *dependencyFleetFixture) {
			f.registerEarlier(0)
		}, true},
		{"a row at 0 past the live window and within ten minutes", func(f *dependencyFleetFixture) {
			f.registerEarlier(processes.LiveWindow + time.Minute)
		}, true},
		{"a row at 0 past ten minutes", func(f *dependencyFleetFixture) {
			f.registerEarlier(store.DependencyLockRowWindow + time.Minute)
		}, false},
		{"a row at 1 only", func(f *dependencyFleetFixture) {
			f.exec(`insert into server_processes (instance, signing_keys, owner_lock_protocol, dependency_lock_protocol)
				values (gen_random_uuid(), '{fingerprint}', 1, $1)`, store.DependencyLockProtocol)
		}, false},
		{"the mark within the hour", func(f *dependencyFleetFixture) {
			f.exec(earlierDependencyPublish)
			f.exec(`update dependency_lock_earlier_mark set seen_at = now() - interval '59 minutes'`)
		}, true},
		{"the mark past the hour", func(f *dependencyFleetFixture) {
			f.exec(earlierDependencyPublish)
			f.exec(`update dependency_lock_earlier_mark set seen_at = now() - interval '61 minutes'`)
		}, false},
		{"an arrival holds the gate", func(f *dependencyFleetFixture) {
			if _, err := f.begin().Exec(f.ctx, earlierDependencyPublish); err != nil {
				f.t.Fatal(err)
			}
		}, true},
		{"an arrival waits for the gate", func(f *dependencyFleetFixture) {
			holder := f.begin()
			f.requireFleet(f.ctx, holder, false)
			f.startArrival(f.ctx, holder, earlierDependencyPublish)
		}, true},
		{"an arrival committed after the first read and before the try", func(f *dependencyFleetFixture) {
			// The read's transaction holds its connection, so this insert commits on another one.
			f.ctx = store.WithAfterFirstFleetReadForTest(f.ctx, func() { f.exec(earlierDependencyPublish) })
		}, true},
		{"a row at 0 removed by Deregister after its drain", func(f *dependencyFleetFixture) {
			registration, err := processes.Register(f.ctx, f.database.Pool, processes.Instance{SigningKeys: []string{"fingerprint"}})
			if err != nil {
				f.t.Fatal(err)
			}
			deregistered := false
			defer func() {
				if !deregistered {
					_ = registration.Deregister(context.Background())
				}
			}()
			// Let the earlier process keep its registry connection, but remove any arrival mark to
			// isolate the effect of deregistration on the fleet's read of the process row.
			f.exec(`update server_processes set dependency_lock_protocol = 0 where instance = $1`, registration.ID)
			f.exec(`delete from dependency_lock_earlier_mark`)
			f.requireFleet(f.ctx, f.begin(), true)
			deregistered = true
			if err := registration.Deregister(f.ctx); err != nil {
				f.t.Fatal(err)
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newDependencyFleetFixture(t)
			if row.prepare != nil {
				row.prepare(f)
			}
			f.requireFleet(f.ctx, f.begin(), row.earlier)
		})
	}
}

func TestAnEarlierBuildsArrivalWaitsForADependencyWriteThatHoldsTheGate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		statement string
		timesOut  bool
	}{
		{"dashboard_builds", earlierDependencyPublish, false},
		{"server_processes", earlierDependencyRegistration, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDependencyFleetFixture(t)
			holder := f.begin()
			f.requireFleet(f.ctx, holder, false)
			ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
			defer cancel()
			started := time.Now()
			answer := f.startArrival(ctx, holder, row.statement)
			if row.timesOut {
				err := testwait.Receive(t, "the earlier registration's lock timeout", answer)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || time.Since(started) < 5*time.Second {
					t.Fatalf("registration answered in %v with %v; want SQLSTATE 55P03 after its five-second lock timeout", time.Since(started), err)
				}
			} else {
				if err := holder.Commit(f.ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the earlier dashboard publish after the gate is released", answer); err != nil {
					t.Fatal(err)
				}
			}
			f.requireFleet(f.ctx, f.begin(), !row.timesOut)
		})
	}
}

func TestAnInsertAtThisProtocolTakesNoGate(t *testing.T) {
	t.Parallel()
	f := newDependencyFleetFixture(t)
	f.requireFleet(f.ctx, f.begin(), false)
	for _, row := range []struct {
		name      string
		statement string
	}{
		{"dashboard_builds", `insert into dashboard_builds (build, entry, owner_lock_protocol, dependency_lock_protocol)
			values ('current', '', 1, $1)`},
		{"server_processes", `insert into server_processes (instance, signing_keys, owner_lock_protocol, dependency_lock_protocol)
			values (gen_random_uuid(), '{fingerprint}', 1, $1)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := &dependencyFleetFixture{t, f.database, f.ctx}
			insert := f.begin()
			ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
			defer cancel()
			if _, err := insert.Exec(ctx, row.statement, store.DependencyLockProtocol); err != nil {
				t.Fatalf("insert at the current protocol while a dependency write holds the gate: %v", err)
			}
			var holdsGate bool
			if err := insert.QueryRow(ctx, `select exists (select from pg_catalog.pg_locks
				where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and objsubid = 2
					and classid = $1::integer::oid and objid = $2::integer::oid)`,
				advisorystore.DependencyLockGateNamespace, advisorystore.DependencyLockGateKey).Scan(&holdsGate); err != nil || holdsGate {
				t.Fatalf("insert holds the dependency lock gate = %v, %v; want false, nil", holdsGate, err)
			}
			if err := insert.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			var marked bool
			if err := f.database.Pool.QueryRow(f.ctx, `select exists (select from dependency_lock_earlier_mark)`).Scan(&marked); err != nil || marked {
				t.Fatalf("earlier dependency-lock arrival marked = %v, %v; want false, nil", marked, err)
			}
		})
	}
}
