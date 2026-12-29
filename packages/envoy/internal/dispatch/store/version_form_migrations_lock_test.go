package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const taskRunStartsMigration = "20261224144057_version_task_run_starts.up.sql"

var versionFormMigrations = []string{
	"20261222010748_artifact_versions_text_form.up.sql",
	"20261222010749_artifact_version_text_functions.up.sql",
	"20261222010750_server_processes_version_forms.up.sql",
	taskRunStartsMigration,
}

var heldTables = []string{"artifact_versions", "server_processes"}

var heldTableModes = []string{"ShareLock", "ShareRowExclusiveLock", "AccessExclusiveLock"}

var previousReleaseLocks = []struct{ table, mode, lockMode string }{
	{"artifact_versions", "access share", "AccessShareLock"},
	{"artifact_versions", "row exclusive", "RowExclusiveLock"},
	{"server_processes", "access share", "AccessShareLock"},
	{"server_processes", "row exclusive", "RowExclusiveLock"},
}

var shippedWriteLockMigrations = []struct{ name, table string }{
	{"20261225215433_search_omit_plan_bindings.up.sql", "artifact_versions"},
	{"20261227102834_check_scope_input_wakes.up.sql", "artifact_versions"},
	{"20261228110421_qualified_need_reader_floor.up.sql", "server_processes"},
	{"20261228190652_qualified_need_activation.up.sql", "server_processes"},
}

func TestTheVersionFormMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations := versionFormSet(t)
	read := previousReleaseStore(t, migrations[0].Version)
	for _, migration := range migrations {
		locks := migrationLocks(t, read, migration)
		for _, lock := range locks {
			t.Logf("%s takes %s", migration.Name, lock)
		}
		for _, finding := range heldTableLockFindings(locks) {
			if migration.Name == taskRunStartsMigration && finding.lock.name == "artifact_version_forms" && finding.lock.mode == "AccessExclusiveLock" {
				continue
			}
			t.Errorf("%s takes %s", migration.Name, finding)
		}
		var formID string
		if migration.Name == taskRunStartsMigration {
			t.Run("task run starts migration yields to an open form read", func(t *testing.T) {
				formID = seedVersionFormForLockTest(t, read)
				locking := read.locking
				locking.Timeout = time.Minute
				requireTaskRunStartsMigrationDoesNotQueue(t, read, formID, func(ctx context.Context, tx pgx.Tx) error {
					return locking.Exec(ctx, tx, migration, read.Pool.Config().BeforeConnect)
				})
			})
		}
		if err := read.MigrateThrough(ctx, migration.Version); err != nil {
			t.Fatalf("apply %s once its locks are read: %v", migration.Name, err)
		}
		if formID != "" {
			var empty bool
			if err := read.Pool.QueryRow(ctx, `select task_run_starts is null from artifact_version_forms where version_id = $1`, formID).Scan(&empty); err != nil || !empty {
				t.Errorf("read the new column on the existing form: null=%t, err=%v", empty, err)
			}
			t.Run("task run starts rollback yields to an open form read", func(t *testing.T) {
				if migration.Down == "" {
					t.Fatal("the task run starts migration has no rollback")
				}
				requireTaskRunStartsMigrationDoesNotQueue(t, read, formID, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local lock_timeout = '1min'`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, migration.Down)
					return err
				})
				if err := pgx.BeginFunc(t.Context(), read.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), migration.Down)
					return err
				}); err != nil {
					t.Fatalf("apply the rollback after the reader releases its lock: %v", err)
				}
				if _, err := read.Pool.Exec(t.Context(), `select task_run_starts from artifact_version_forms`); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
					t.Fatalf("read the rollback's removed column: %v, want undefined column", err)
				}
			})
		}
	}

	store := previousReleaseStore(t, migrations[0].Version)

	t.Run("Migrate applies them beside the held locks", func(t *testing.T) {
		before := recordedVersions(t, store)
		start := time.Now()
		var afterTheWrites []string
		for _, shipped := range shippedWriteLockMigrations {
			migration := shippedMigrationNamed(t, shipped.name)
			t.Run(shipped.name+" gives up beside the held writes of "+shipped.table, func(t *testing.T) {
				holders := holdThePreviousReleasesLocks(t, store)
				if err := store.MigrateThrough(ctx, shippedVersionBefore(t, migration.Version)); err != nil {
					t.Fatalf("Migrate through the migrations before %s beside the held locks returned after %s: %v", shipped.name, time.Since(start).Round(time.Millisecond), err)
				}
				requireGivesUpBesideTheHeldWrites(t, store, migration, shipped.table, holders)
			})
			if err := store.MigrateThrough(ctx, migration.Version); err != nil {
				t.Fatalf("apply %s once the previous release's transactions ended: %v", shipped.name, err)
			}
			afterTheWrites = append(afterTheWrites, shipped.name)
		}
		holders := holdThePreviousReleasesLocks(t, store)
		err := store.Migrate(ctx)
		took := time.Since(start)
		if err != nil {
			t.Fatalf("Migrate beside the held locks returned after %s: %v", took.Round(time.Millisecond), err)
		}
		after := recordedVersions(t, store)
		var applied []string
		for _, migration := range shippedMigrations(t) {
			if migration.Baseline == nil && slices.Contains(after, migration.Version) && !slices.Contains(before, migration.Version) {
				applied = append(applied, migration.Name)
			}
		}
		var want []string
		for _, migration := range shippedMigrations(t) {
			if migration.Baseline == nil && (slices.Contains(versionFormMigrations, migration.Name) || migration.Version >= readerGrantVersion) {
				want = append(want, migration.Name)
			}
		}
		if !slices.Equal(applied, want) {
			t.Errorf("Migrate applied %v, want the pending version form and cutover-era migrations, %v", applied, want)
		}
		for _, problem := range heldLockProblems(t, store, holders) {
			t.Errorf("after Migrate: %s", problem)
		}
		t.Logf("Migrate applied %d migrations in %s: %s", len(applied), took.Round(time.Millisecond), strings.Join(applied, ", "))
		t.Logf("of them, %d applied only once the previous release's transactions ended: %s", len(afterTheWrites), strings.Join(afterTheWrites, ", "))
		for _, holder := range holders {
			t.Logf("pid %d held %s on %s through the run, idle in its open transaction", holder.pid, holder.lockMode, holder.table)
		}
	})

	controlVersions := freeVersionsBelow(t, migrations[0].Version, len(heldTables))
	const controlLockTimeout = time.Second
	for i, table := range heldTables {
		t.Run("control: alter table "+table+" add column", func(t *testing.T) {
			name := fmt.Sprintf("%d_control_%s_add_column.up.sql", controlVersions[i], table)
			statement := "alter table " + table + " add column lock_control integer"
			control := controlMigration(t, name, statement)
			store.locking.RetryBudget = threeAttempts
			fake := underLocking(store, controlLockTimeout)

			locks := migrationLocks(t, store, control)
			for _, lock := range locks {
				t.Logf("%s takes %s", name, lock)
			}
			findings := heldTableLockFindings(locks)
			for _, finding := range findings {
				t.Logf("the lock read fails %s: it takes %s", name, finding)
			}
			if !slices.ContainsFunc(findings, func(finding lockFinding) bool {
				return finding.lock.name == table && finding.lock.mode == "AccessExclusiveLock"
			}) {
				t.Errorf("the lock read of %s found %v, want AccessExclusiveLock on %s among them", name, findings, table)
			}

			set := migrationsThrough(t, latestVersion)
			set["migrations/"+name] = &fstest.MapFile{Data: []byte(statement)}
			holders := holdThePreviousReleasesLocks(t, store)
			runCtx, cancel := context.WithCancel(ctx)
			migrated := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				migrated <- store.migrate(runCtx, set)
			}()
			t.Cleanup(func() {
				testwait.Returns(t, "the control's runner to return once its context is cancelled", func() {
					cancel()
					<-done
				})
			})
			pause := fake.Now().Add(retryPause(1))
			began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
			everyAttemptTimesOut(t, store, fake, table, "AccessExclusiveLock")
			err := testwait.Receive(t, "the runner to give up on "+name+" after its last attempt", migrated)
			waited := waitedSince(t, store, began)

			var lockTimeout *pgmigrate.LockTimeoutError
			if !errors.As(err, &lockTimeout) || lockTimeout.Migration != name {
				t.Fatalf("the runner beside the held locks answered %v, want a lock timeout of %s", err, name)
			}
			wants := []string{
				fmt.Sprintf("after %d attempts:", threeAttemptCount),
				"gave up waiting for AccessExclusiveLock on " + table,
				"it was queued behind",
			}
			for _, holder := range holders {
				if holder.table == table {
					wants = append(wants, fmt.Sprintf("pid %d (", holder.pid))
				}
			}
			for _, want := range wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the runner's error lacks %q: %v", want, err)
				}
			}
			if gaveUp := threeAttemptCount * controlLockTimeout; waited < gaveUp {
				t.Errorf("the runner gave up %s after its first wait for the lock began, on the database's clock, short of %d attempts of the %s lock timeout",
					waited.Round(time.Millisecond), threeAttemptCount, controlLockTimeout)
			}
			if slices.Contains(recordedVersions(t, store), control.Version) {
				t.Errorf("the runner recorded %s, which gave up", name)
			}
			var added bool
			if err := store.Pool.QueryRow(ctx, `select exists(select from information_schema.columns
				where table_name = $1 and column_name = 'lock_control')`, table).Scan(&added); err != nil {
				t.Fatalf("look for the control's column: %v", err)
			}
			if added {
				t.Errorf("%s left its column on %s, having given up", name, table)
			}
			for _, problem := range heldLockProblems(t, store, holders) {
				t.Errorf("after the runner gave up: %s", problem)
			}
			t.Logf("the runner gave up on %s %s after its first wait for the lock began, on the database's clock: %v", name, waited.Round(time.Millisecond), err)
		})
	}
}

func seedVersionFormForLockTest(t *testing.T, store *Store) string {
	t.Helper()
	ctx := t.Context()
	var formID string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifact_version_forms (version_id)
		select v.id from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.project_key = 'LOCK' and a.slug = 'notes' and v.number = 1
		returning version_id::text`).Scan(&formID); err != nil {
		t.Fatalf("seed the version form before the migration: %v", err)
	}
	return formID
}

func requireTaskRunStartsMigrationDoesNotQueue(t *testing.T, store *Store, formID string, execute func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	const readForm = `select version_id::text from artifact_version_forms where version_id = $1`
	var heldID string
	if err := holder.QueryRow(ctx, readForm, formID).Scan(&heldID); err != nil || heldID != formID {
		t.Fatalf("hold a read of form %s: read %q, err=%v", formID, heldID, err)
	}

	observer, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Release()
	holderPID := holder.Conn().PgConn().PID()
	var held bool
	if err := observer.QueryRow(ctx, `
		select exists (select 1 from pg_locks where pid = $1 and granted
			and relation = 'public.artifact_version_forms'::regclass and mode = 'AccessShareLock')
	`, holderPID).Scan(&held); err != nil || !held {
		t.Fatalf("reader %d does not hold the form table: held=%t, err=%v", holderPID, held, err)
	}

	attempt, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback(context.Background())
	attemptPID := attempt.Conn().PgConn().PID()
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	finished := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		finished <- execute(probeCtx, attempt)
	}()
	defer func() {
		cancel()
		<-exited
	}()
	testwait.Until(t, "the task run starts migration to yield to the existing reader", func() (bool, bool) {
		var queued bool
		if err := observer.QueryRow(probeCtx, `
			select exists (select 1 from pg_locks where pid = $1 and not granted
				and relation = 'public.artifact_version_forms'::regclass and mode = 'AccessExclusiveLock')
		`, attemptPID).Scan(&queued); err != nil {
			t.Fatalf("observe the migration's lock attempt: %v", err)
		}
		if queued {
			t.Fatal("the task run starts migration queued behind the open read")
		}
		select {
		case err := <-finished:
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("migration beside the open read returned %v, want lock not available", err)
			}
			return true, true
		default:
			return false, false
		}
	})
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatalf("roll back the contended migration: %v", err)
	}
	var freshID string
	if err := observer.QueryRow(probeCtx, readForm, formID).Scan(&freshID); err != nil || freshID != formID {
		t.Fatalf("read form %s while the original reader remains open: read %q, err=%v", formID, freshID, err)
	}
}

func versionFormSet(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	var set []pgmigrate.Migration
	for _, migration := range shippedMigrations(t) {
		if slices.Contains(versionFormMigrations, migration.Name) {
			set = append(set, migration)
		}
	}
	if len(set) != len(versionFormMigrations) {
		t.Fatalf("the embedded set holds %d of the version form migrations %v", len(set), versionFormMigrations)
	}
	return set
}

func shippedMigrationNamed(t *testing.T, name string) pgmigrate.Migration {
	t.Helper()
	for _, migration := range shippedMigrations(t) {
		if migration.Name == name {
			return migration
		}
	}
	t.Fatalf("the embedded set holds no migration %s", name)
	return pgmigrate.Migration{}
}

func shippedVersionBefore(t *testing.T, version int) int {
	t.Helper()
	before := 0
	for _, migration := range shippedMigrations(t) {
		if migration.Version < version {
			before = max(before, migration.Version)
		}
	}
	if before == 0 {
		t.Fatalf("the embedded set holds no migration below %d", version)
	}
	return before
}

func requireGivesUpBesideTheHeldWrites(t *testing.T, store *Store, migration pgmigrate.Migration, table string, holders []heldLock) {
	t.Helper()
	saved := store.locking
	t.Cleanup(func() { store.locking = saved })
	store.locking.Timeout = 500 * time.Millisecond
	store.locking.RetryBudget = 2 * time.Second
	err := store.MigrateThrough(context.Background(), migration.Version)
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || lockTimeout.Migration != migration.Name {
		t.Fatalf("the runner beside the held locks answered %v, want a lock timeout of %s", err, migration.Name)
	}
	wants := []string{"gave up waiting for ShareRowExclusiveLock on " + table, "it was queued behind"}
	for _, holder := range holders {
		if holder.table == table && holder.lockMode == "RowExclusiveLock" {
			wants = append(wants, fmt.Sprintf("pid %d (", holder.pid))
		}
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the runner's error lacks %q: %v", want, err)
		}
	}
	if slices.Contains(recordedVersions(t, store), migration.Version) {
		t.Errorf("the runner recorded %s, which gave up", migration.Name)
	}
	for _, problem := range heldLockProblems(t, store, holders) {
		t.Errorf("after the runner gave up: %s", problem)
	}
	t.Logf("%s gave up beside the previous release's held writes of %s: %v", migration.Name, table, err)
}

func freeVersionsBelow(t *testing.T, version, count int) []int {
	t.Helper()
	held := map[int]bool{}
	for _, migration := range shippedMigrations(t) {
		held[migration.Version] = true
	}
	var free []int
	for candidate := version - 1; len(free) < count && candidate > 0; candidate-- {
		if !held[candidate] {
			free = append(free, candidate)
		}
	}
	if len(free) < count {
		t.Fatalf("no %d free migration versions below %d", count, version)
	}
	return free
}

func previousReleaseStore(t *testing.T, first int) *Store {
	t.Helper()
	ctx := context.Background()
	shipped := shippedMigrations(t)
	below := 0
	for _, migration := range shipped {
		if migration.Version < first {
			below = migration.Version
		}
	}
	base := slices.DeleteFunc(slices.Clone(shipped), func(migration pgmigrate.Migration) bool {
		return slices.Contains(versionFormMigrations, migration.Name) || coversTheVersionForm(migration) || migration.Version >= readerGrantVersion
	})
	store := openMigratedTestStore(t, below)
	applyAbove(t, store, base, below, latestVersion)
	if _, err := store.Pool.Exec(ctx, `
		with project as (
			insert into projects (key, name, default_assignee) values ('LOCK', 'Locks', 'alice@example.com')
			returning key
		), document as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select key, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}' from project
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, '# Notes' from document`); err != nil {
		t.Fatalf("write a version of a document: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', 'build-before', '{K0}', $1)`, OwnerLockProtocol); err != nil {
		t.Fatalf("register a server process: %v", err)
	}
	return store
}

func coversTheVersionForm(migration pgmigrate.Migration) bool {
	if migration.Baseline == nil {
		return false
	}
	return slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool {
		return slices.Contains(versionFormMigrations, covered.Identity.Name)
	})
}

type relationLock struct {
	name, mode string
	existed    bool
}

func (l relationLock) String() string {
	if !l.existed {
		return fmt.Sprintf("%s on %s, which it creates", l.mode, l.name)
	}
	return fmt.Sprintf("%s on %s", l.mode, l.name)
}

func migrationLocks(t *testing.T, store *Store, migration pgmigrate.Migration) []relationLock {
	t.Helper()
	ctx := context.Background()
	rows, err := store.Pool.Query(ctx, "select oid from pg_class")
	if err != nil {
		t.Fatalf("read the relations before %s: %v", migration.Name, err)
	}
	oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the relations before %s: %v", migration.Name, err)
	}
	existed := make(map[uint32]bool, len(oids))
	for _, oid := range oids {
		existed[oid] = true
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", migration.Name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.locking.Exec(ctx, tx, migration, store.Pool.Config().BeforeConnect); err != nil {
		t.Fatalf("run %s's statements: %v", migration.Name, err)
	}
	rows, err = tx.Query(ctx, `
		select l.relation, l.relation::regclass::text, l.mode
		from pg_locks l
		where l.locktype = 'relation' and l.pid = pg_backend_pid()
			and l.relation <> 'pg_catalog.pg_locks'::regclass
		order by 2, 3`)
	if err != nil {
		t.Fatalf("read the locks of %s: %v", migration.Name, err)
	}
	var locks []relationLock
	for rows.Next() {
		var relation uint32
		var lock relationLock
		if err := rows.Scan(&relation, &lock.name, &lock.mode); err != nil {
			t.Fatalf("read the locks of %s: %v", migration.Name, err)
		}
		lock.existed = existed[relation]
		locks = append(locks, lock)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the locks of %s: %v", migration.Name, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll %s back: %v", migration.Name, err)
	}
	return locks
}

type lockFinding struct {
	lock   relationLock
	reason string
}

func (f lockFinding) String() string { return f.lock.String() + ", " + f.reason }

func heldTableLockFindings(locks []relationLock) []lockFinding {
	var findings []lockFinding
	for _, lock := range locks {
		switch {
		case slices.Contains(heldTables, lock.name) && lock.mode == "AccessExclusiveLock":
			findings = append(findings, lockFinding{lock, "which waits behind the previous release's open reads and writes of it"})
		case slices.Contains(heldTables, lock.name) && slices.Contains(heldTableModes, lock.mode):
			findings = append(findings, lockFinding{lock, "which waits behind the previous release's open writes of it"})
		case lock.existed && lock.mode == "AccessExclusiveLock":
			findings = append(findings, lockFinding{lock, "a relation that existed before the migration, which waits behind every open read of it"})
		}
	}
	return findings
}

type heldLock struct {
	table, lockMode string
	pid             uint32
}

func holdThePreviousReleasesLocks(t *testing.T, store *Store) []heldLock {
	t.Helper()
	holders := make([]heldLock, 0, len(previousReleaseLocks))
	for _, lock := range previousReleaseLocks {
		holders = append(holders, heldLock{table: lock.table, lockMode: lock.lockMode, pid: holdLock(t, store, lock.table, lock.mode)})
	}
	if problems := heldLockProblems(t, store, holders); len(problems) > 0 {
		t.Fatalf("the previous release's locks are not held: %s", strings.Join(problems, "; "))
	}
	return holders
}

func heldLockProblems(t *testing.T, store *Store, holders []heldLock) []string {
	t.Helper()
	var problems []string
	for _, holder := range holders {
		var state string
		var granted bool
		err := store.Pool.QueryRow(context.Background(), `
			select coalesce(a.state, ''), exists(select from pg_locks l where l.pid = a.pid and l.locktype = 'relation'
				and l.relation = $2::regclass and l.mode = $3 and l.granted)
			from pg_stat_activity a where a.pid = $1`, holder.pid, holder.table, holder.lockMode).Scan(&state, &granted)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			problems = append(problems, fmt.Sprintf("pid %d, which held %s on %s, has no session", holder.pid, holder.lockMode, holder.table))
		case err != nil:
			t.Fatalf("read the lock pid %d holds: %v", holder.pid, err)
		case !granted || state != "idle in transaction":
			problems = append(problems, fmt.Sprintf("pid %d is %q and holds %s on %s granted: %t, want idle in transaction and granted",
				holder.pid, state, holder.lockMode, holder.table, granted))
		}
	}
	return problems
}

func controlMigration(t *testing.T, name, statement string) pgmigrate.Migration {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/" + name: {Data: []byte(statement)}}, "migrations")
	if err != nil || len(migrations) != 1 {
		t.Fatalf("load %s: %v (%d migrations)", name, err, len(migrations))
	}
	return migrations[0]
}
