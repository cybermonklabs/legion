package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMigrateFromSeveralProcessesAtOnceOnAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := openEmptyTestStore(t)
	const processes = 4
	stores := []*Store{first}
	for len(stores) < processes {
		another, err := Open(ctx, first.Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open another process's store: %v", err)
		}
		t.Cleanup(func() {
			testwait.Returns(t, "every connection of another process's pool to come back, so the pool closes", another.Pool.Close)
		})
		stores = append(stores, withTestDeadline(t, another))
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	for _, process := range stores {
		process.locking.Clock = fake
	}
	running, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	set := fstest.MapFS{"migrations/0001_first.up.sql": {Data: []byte("create table guard_first (id integer)")}}
	start := make(chan struct{})
	runners := make([]keyRunner, len(stores))
	for i, process := range stores {
		migrated := make(chan error, 1)
		runners[i] = keyRunner{name: fmt.Sprintf("process %d of %d", i+1, processes), returned: migrated}
		go func() {
			<-start
			migrated <- process.migrate(running, set)
		}()
	}
	close(start)
	receiveEveryRunnerMovingPastTheKeyPauses(t, first, fake, "every process's migrate to return", runners)
	var recorded int
	if err := first.Pool.QueryRow(ctx, "select count(*) from schema_migrations where version = 1").Scan(&recorded); err != nil {
		t.Fatalf("count version 1: %v", err)
	}
	if recorded != 1 {
		t.Errorf("version 1 recorded %d times, want once", recorded)
	}
}

func TestMigrateRefusesTwoMigrationsSharingAVersionBeforeApplyingAny(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  fstest.MapFS
		want []string
	}{
		{
			name: "two numbered migrations",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":  {Data: []byte("create table guard_first (id integer)")},
				"migrations/0002_second.up.sql": {Data: []byte("create table guard_second (id integer)")},
				"migrations/0002_third.up.sql":  {Data: []byte("create table guard_third (id integer)")},
			},
			want: []string{"0002_second.up.sql", "0002_third.up.sql", "version 2"},
		},
		{
			name: "two timestamped migrations carrying one moment",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":       {Data: []byte("create table guard_first (id integer)")},
				"migrations/20261030120000_a.up.sql": {Data: []byte("create table guard_a (id integer)")},
				"migrations/20261030120000_b.up.sql": {Data: []byte("create table guard_b (id integer)")},
			},
			want: []string{"20261030120000_a.up.sql", "20261030120000_b.up.sql", "version 20261030120000"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := openEmptyTestStore(t)

			err := store.migrate(ctx, tc.set)
			left := existingTables(t, store, "guard_first", "guard_second", "guard_third", "guard_a", "guard_b", "schema_migrations")
			if err == nil {
				t.Errorf("migrate accepted two migrations sharing a version and reported success; the tables it left: %v", left)
			} else {
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("migrate error = %q, want it to name %q", err, want)
					}
				}
			}
			if len(left) != 0 {
				t.Errorf("the refused set left %v behind; want nothing applied, not even the version table", left)
			}
		})
	}
}

const threeAttempts = 10 * time.Second

const threeAttemptCount = 3

const runnerGivesUpAfter = threeAttemptCount*pgmigrate.LockTimeout + ((1<<(threeAttemptCount-1))-1)*pgmigrate.LockTimeoutRetryPause

//nolint:paralleltest // it holds migrate's give-up to a bound on the database's clock, every attempt's lock_timeout and 10 s more, which the package's tests beside it could stretch. Every attempt waits out the lock timeout, which the server counts from the moment that attempt's wait began; the pauses between them run on the store's fake clock.
func TestMigrateBoundsTheWaitForALockAnotherTransactionHolds(t *testing.T) {
	gaveUp := threeAttemptCount * pgmigrate.LockTimeout
	ctx := context.Background()
	store := openEmptyTestStore(t)
	store.locking.RetryBudget = threeAttempts
	fake := underLocking(store, 0)
	if _, err := store.Pool.Exec(ctx, "create table guard_held (id integer)"); err != nil {
		t.Fatalf("create the held table: %v", err)
	}
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, "lock table guard_held in access share mode"); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_widen_held.up.sql": {Data: []byte("alter table guard_held add column wider integer")},
	}

	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, set) }()
	pause := fake.Now().Add(retryPause(1))
	began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
	everyAttemptTimesOut(t, store, fake, "guard_held", "AccessExclusiveLock")
	err = testwait.Receive(t, "migrate to give up after its last attempt", migrated)
	waited := waitedSince(t, store, began)
	if err == nil {
		t.Fatalf("migrate applied a migration whose lock another transaction held, %s after its first wait for that lock began, on the database's clock", waited.Round(time.Millisecond))
	}
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || !strings.Contains(err.Error(), fmt.Sprintf("after %d attempts:", threeAttemptCount)) {
		t.Fatalf("migrate = %v, want a *pgmigrate.LockTimeoutError after %d attempts: nothing bounds a migration's lock wait", err, threeAttemptCount)
	}
	if lockTimeout.Timeout != pgmigrate.LockTimeout {
		t.Errorf("the migration gave up under a lock_timeout of %v, want the store's, %v", lockTimeout.Timeout, pgmigrate.LockTimeout)
	}
	if waited < gaveUp || waited > gaveUp+10*time.Second {
		t.Errorf("migrate gave up %s after its first wait for the lock began, on the database's clock; want about %s: %d attempts of the %s lock timeout", waited.Round(time.Millisecond), gaveUp, threeAttemptCount, pgmigrate.LockTimeout)
	}
	t.Logf("migrate gave up %s after its first wait for the lock began, on the database's clock: %v", waited.Round(time.Millisecond), err)
	holderPID := strconv.FormatUint(uint64(holder.PgConn().PID()), 10)
	for _, want := range []string{"0001_widen_held.up.sql", "AccessExclusiveLock", "guard_held", "pid " + holderPID, "pg_stat_activity"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("migrate error = %q, want it to name %q", err, want)
		}
	}
	var widened bool
	if err := store.Pool.QueryRow(ctx, `select exists(select 1 from information_schema.columns
		where table_name = 'guard_held' and column_name = 'wider')`).Scan(&widened); err != nil {
		t.Fatalf("look for the migration's column: %v", err)
	}
	var recorded bool
	if err := store.Pool.QueryRow(ctx, "select exists(select 1 from schema_migrations where version = 1)").Scan(&recorded); err != nil {
		t.Fatalf("look for the migration's version: %v", err)
	}
	if widened || recorded {
		t.Errorf("the migration that gave up left its column (%t) or its version (%t) behind", widened, recorded)
	}
}

func existingTables(t *testing.T, store *Store, names ...string) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(),
		"select name from unnest($1::text[]) as name where to_regclass(name) is not null order by name", names)
	if err != nil {
		t.Fatalf("look for tables: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read tables: %v", err)
	}
	return found
}
