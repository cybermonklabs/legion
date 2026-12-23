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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// versionFormMigrations are the migrations that keep the stored form of each document version
// (artifact_version_forms), the SQL functions that read it, and the version forms each server
// process reads (server_process_version_forms), in version order. A deploy applies them while the
// processes of the release before them still read and write artifact_versions and
// server_processes.
var versionFormMigrations = []string{
	"20261222010748_artifact_versions_text_form.up.sql",
	"20261222010749_artifact_version_text_functions.up.sql",
	"20261222010750_server_processes_version_forms.up.sql",
}

// versionPassMigrations are the migrations of the version pass (versions.Pass), in version order:
// the text function that reads a run of equal versions in one step, the pass's tables, and the
// functions that mark a document owed on each version write and skip a demotion. A deploy applies
// them while the processes of the release before them still read and write artifact_versions and
// server_processes.
var versionPassMigrations = []string{
	"20261222142144_artifact_version_text_runs.up.sql",
	"20261222142145_artifact_version_pass.up.sql",
	"20261222142146_artifact_version_pass_marks.up.sql",
}

// heldTables are the tables the previous release's processes read and write while a deploy
// applies versionFormMigrations: each read of a document version reads artifact_versions, and
// every page reads server_processes and every heartbeat writes it.
var heldTables = []string{"artifact_versions", "server_processes"}

// heldTableModes are the modes no migration of versionFormMigrations may take on a table of
// heldTables. Each conflicts with the ROW EXCLUSIVE an open write holds, and ACCESS EXCLUSIVE with
// an open read's ACCESS SHARE too, so the migration waits behind them and every read and write
// that comes after it waits behind the migration. SHARE is what create index takes, SHARE ROW
// EXCLUSIVE what create trigger and a foreign key take, and ACCESS EXCLUSIVE what alter table add
// column takes.
var heldTableModes = []string{"ShareLock", "ShareRowExclusiveLock", "AccessExclusiveLock"}

// previousReleaseLocks are the locks an open request of the previous release holds on each of
// heldTables: a read's ACCESS SHARE and a write's ROW EXCLUSIVE, as lock table names them (mode)
// and as pg_locks names them (lockMode).
var previousReleaseLocks = []struct{ table, mode, lockMode string }{
	{"artifact_versions", "access share", "AccessShareLock"},
	{"artifact_versions", "row exclusive", "RowExclusiveLock"},
	{"server_processes", "access share", "AccessShareLock"},
	{"server_processes", "row exclusive", "RowExclusiveLock"},
}

// migrationLockSet is a set of migrations a deploy applies beside the previous release's open reads
// and writes: the set; after, the migrations above it that the previous release's store leaves out
// too, since they replace what the set creates, and that the runner applies after it; the locks no
// migration of the set may take (findings); and the controls that show the test fails on a
// migration that waits.
type migrationLockSet struct {
	migrations []string
	after      []string
	findings   func([]relationLock) []lockFinding
	controls   []lockControl
}

// lockControl is a migration that waits behind the previous release's open writes of table: its
// statement takes mode on the table, which waits behind each held lock of blockedBy's modes, and
// left answers whether the statement's change is on it.
type lockControl struct {
	name, table, statement, mode, left string
	blockedBy                          []string
}

// addColumnControl is the control that runs alter table table add column, which takes ACCESS
// EXCLUSIVE on it and so waits behind an open read as well as an open write.
func addColumnControl(table string) lockControl {
	return lockControl{
		name:      table + "_add_column",
		table:     table,
		statement: "alter table " + table + " add column lock_control integer",
		mode:      "AccessExclusiveLock",
		left: `select exists(select from information_schema.columns
			where table_name = '` + table + `' and column_name = 'lock_control')`,
		blockedBy: []string{"AccessShareLock", "RowExclusiveLock"},
	}
}

// createTriggerControl is the control that runs create trigger on artifact_versions, which takes
// SHARE ROW EXCLUSIVE on it and so waits behind an open write.
var createTriggerControl = lockControl{
	name:      "artifact_versions_create_trigger",
	table:     "artifact_versions",
	statement: "create trigger lock_control after insert on artifact_versions for each row execute function document_block_versions_owe()",
	mode:      "ShareRowExclusiveLock",
	left:      `select exists(select from pg_trigger where tgname = 'lock_control')`,
	blockedBy: []string{"RowExclusiveLock"},
}

// No migration of versionFormMigrations takes a lock that waits behind the previous release's
// reads or writes of artifact_versions or server_processes (heldTableLockFindings), and the runner
// applies them, and versionPassMigrations after them, while those reads and writes stay open.
func TestTheVersionFormMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites(t *testing.T) {
	t.Parallel()
	requireTheSetAppliesBesideThePreviousRelease(t, migrationLockSet{
		migrations: versionFormMigrations,
		after:      versionPassMigrations,
		findings:   heldTableLockFindings,
		controls:   []lockControl{addColumnControl("artifact_versions"), addColumnControl("server_processes")},
	})
}

// No migration of versionPassMigrations holds a relation lock of any mode on artifact_versions or
// server_processes (heldTableAnyLockFindings), so none adds a column, a constraint or a trigger to
// either, and the runner applies them while the previous release's reads and writes stay open.
func TestTheVersionPassMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites(t *testing.T) {
	t.Parallel()
	requireTheSetAppliesBesideThePreviousRelease(t, migrationLockSet{
		migrations: versionPassMigrations,
		findings:   heldTableAnyLockFindings,
		controls:   []lockControl{addColumnControl("artifact_versions"), addColumnControl("server_processes"), createTriggerControl},
	})
}

// requireTheSetAppliesBesideThePreviousRelease holds no migration of set to take a lock its
// findings name, and the runner to apply it beside the previous release's open reads and writes.
// Each of its two databases is migrated by every embedded migration but those of set and its
// after, a superset of the previous release's set, and holds a document version and a registered
// server process (previousReleaseStore).
//
// Each migration's statements run as the runner runs them, in a transaction that reads its own
// backend's relation locks from pg_locks and then rolls back (migrationLocks). It logs every lock,
// one line each, and fails on each lock the set's findings name.
// A migration's statements can read what an earlier one of the set creates (the functions read
// artifact_version_forms), so these reads run on a database of their own, which the runner moves
// forward past each migration once its locks are read (MigrateThrough), as a deploy leaves the
// migrations before the next. On the other database, sessions of their own hold each of
// previousReleaseLocks, each idle in its open transaction, and Migrate, the runner a boot runs,
// applies the pending migrations, the set and then its after, under production's lock discipline,
// while every held lock stays granted.
//
// The controls show it fails on a migration that waits, each numbered below the set, so the runner
// meets it before any of them still pending, at the highest version below them that no embedded
// migration holds (freeVersionsBelow): the runner refuses two migrations of one version, and the
// versions just below the set can be another change's migrations.
// The lock read names the control's lock on its table, and the runner, beside the
// same held locks, queues behind them and gives up after its last attempt, naming the lock and
// the sessions holding it. A control's store runs under a lock timeout of controlLockTimeout on a
// fake clock, as TestMigrateBoundsTheWaitForALockAnotherTransactionHolds runs under production's:
// the error's lock and holders are what the lock watch read during a wait, a reading that must land
// before Postgres ends that wait, and the runner's pauses between attempts run on the fake, which
// the test moves past (everyAttemptTimesOut). Each control's store retries under threeAttempts, so
// its runner gives up after three attempts rather than go on for production's three minutes
// (pgmigrate.LockTimeoutRetryBudget). It gives up threeAttemptCount waits of controlLockTimeout
// after its first wait began, 3 s, and takes no pause on the wall clock; the control
// fails a runner that gives up sooner.
func requireTheSetAppliesBesideThePreviousRelease(t *testing.T, set migrationLockSet) {
	t.Helper()
	ctx := context.Background()
	migrations := embeddedSet(t, set.migrations)
	leftOut := slices.Concat(set.migrations, set.after)
	read := previousReleaseStore(t, leftOut)
	for _, migration := range migrations {
		locks := migrationLocks(t, read, migration)
		for _, lock := range locks {
			t.Logf("%s takes %s", migration.Name, lock)
		}
		for _, finding := range set.findings(locks) {
			t.Errorf("%s takes %s", migration.Name, finding)
		}
		if err := read.MigrateThrough(ctx, migration.Version); err != nil {
			t.Fatalf("apply %s once its locks are read: %v", migration.Name, err)
		}
	}

	store := previousReleaseStore(t, leftOut)

	t.Run("Migrate applies them beside the held locks", func(t *testing.T) {
		holders := holdThePreviousReleasesLocks(t, store)
		before := recordedVersions(t, store)
		start := time.Now()
		err := store.Migrate(ctx)
		took := time.Since(start)
		if err != nil {
			t.Fatalf("Migrate beside the held locks returned after %s: %v", took.Round(time.Millisecond), err)
		}
		after := recordedVersions(t, store)
		var applied []string
		for _, migration := range shippedMigrations(t) {
			if slices.Contains(after, migration.Version) && !slices.Contains(before, migration.Version) {
				applied = append(applied, migration.Name)
			}
		}
		if !slices.Equal(applied, leftOut) {
			t.Errorf("Migrate applied %v, want %v", applied, leftOut)
		}
		for _, problem := range heldLockProblems(t, store, holders) {
			t.Errorf("after Migrate: %s", problem)
		}
		t.Logf("Migrate applied %d migrations in %s: %s", len(applied), took.Round(time.Millisecond), strings.Join(applied, ", "))
		for _, holder := range holders {
			t.Logf("pid %d held %s on %s through the run, idle in its open transaction", holder.pid, holder.lockMode, holder.table)
		}
	})

	controlVersions := freeVersionsBelow(t, migrations[0].Version, len(set.controls))
	const controlLockTimeout = time.Second
	for i, c := range set.controls {
		t.Run("control: "+c.statement, func(t *testing.T) {
			name := fmt.Sprintf("%d_control_%s.up.sql", controlVersions[i], c.name)
			control := controlMigration(t, name, c.statement)
			store.locking = threeAttempts
			fake := underLocking(store, controlLockTimeout)

			locks := migrationLocks(t, store, control)
			for _, lock := range locks {
				t.Logf("%s takes %s", name, lock)
			}
			findings := set.findings(locks)
			for _, finding := range findings {
				t.Logf("the lock read fails %s: it takes %s", name, finding)
			}
			if !slices.ContainsFunc(findings, func(finding lockFinding) bool {
				return finding.lock.name == c.table && finding.lock.mode == c.mode
			}) {
				t.Errorf("the lock read of %s found %v, want %s on %s among them", name, findings, c.mode, c.table)
			}

			withControl := migrationsThrough(t, latestVersion)
			withControl["migrations/"+name] = &fstest.MapFile{Data: []byte(c.statement)}
			holders := holdThePreviousReleasesLocks(t, store)
			runCtx, cancel := context.WithCancel(ctx)
			migrated := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				migrated <- store.migrate(runCtx, withControl)
			}()
			// A failure before the runner returns ends its run here, before the holders' sessions
			// close and before the next control's runner asks for the migration key.
			t.Cleanup(func() {
				testwait.Returns(t, "the control's runner to return once its context is cancelled", func() {
					cancel()
					<-done
				})
			})
			// The first attempt's wait for the table, which the runner's pause after it, or the
			// runner's return, says is over.
			pause := fake.Now().Add(retryPause(1))
			began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
			everyAttemptTimesOut(t, store, fake, c.table, c.mode)
			err := testwait.Receive(t, "the runner to give up on "+name+" after its last attempt", migrated)
			waited := waitedSince(t, store, began)

			var lockTimeout *pgmigrate.LockTimeoutError
			if !errors.As(err, &lockTimeout) || lockTimeout.Migration != name {
				t.Fatalf("the runner beside the held locks answered %v, want a lock timeout of %s", err, name)
			}
			wants := []string{
				fmt.Sprintf("after %d attempts:", threeAttemptCount),
				"gave up waiting for " + c.mode + " on " + c.table,
				"it was queued behind",
			}
			for _, holder := range holders {
				if holder.table == c.table && slices.Contains(c.blockedBy, holder.lockMode) {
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
			var left bool
			if err := store.Pool.QueryRow(ctx, c.left).Scan(&left); err != nil {
				t.Fatalf("look for the control's change: %v", err)
			}
			if left {
				t.Errorf("%s left its change on %s, having given up", name, c.table)
			}
			for _, problem := range heldLockProblems(t, store, holders) {
				t.Errorf("after the runner gave up: %s", problem)
			}
			t.Logf("the runner gave up on %s %s after its first wait for the lock began, on the database's clock: %v", name, waited.Round(time.Millisecond), err)
		})
	}
}

// embeddedSet is the embedded migrations names names, in version order. It fails t when the
// embedded set lacks one, since the test would then hold nothing about it.
func embeddedSet(t *testing.T, names []string) []pgmigrate.Migration {
	t.Helper()
	var set []pgmigrate.Migration
	for _, migration := range shippedMigrations(t) {
		if slices.Contains(names, migration.Name) {
			set = append(set, migration)
		}
	}
	if len(set) != len(names) {
		t.Fatalf("the embedded set holds %d of the migrations %v", len(set), names)
	}
	return set
}

// freeVersionsBelow is the count highest versions below version that no embedded migration holds,
// highest first.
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

// previousReleaseStore is a database of the test's own migrated by every embedded migration but
// leftOut: a copy of the template migrated through the last migration below the lowest of them
// (openMigratedTestStore), moved forward by the rest of that set (applyAbove).
// The previous release's set is a subset of it. It holds a version of a project document and a
// registered server process: a row of each of the two tables the previous release reads.
func previousReleaseStore(t *testing.T, leftOut []string) *Store {
	t.Helper()
	ctx := context.Background()
	shipped := shippedMigrations(t)
	first := embeddedSet(t, leftOut)[0].Version
	below := 0
	for _, migration := range shipped {
		if migration.Version < first {
			below = migration.Version
		}
	}
	base := slices.DeleteFunc(slices.Clone(shipped), func(migration pgmigrate.Migration) bool {
		return slices.Contains(leftOut, migration.Name)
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

// relationLock is one lock a backend holds on a relation, as pg_locks gives it: the relation's
// name (regclass), the mode, and whether the relation existed before the transaction that took the
// lock began.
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

// migrationLocks runs migration's statements on store's database as the runner runs them
// (Locking.Exec: its pin, its SHARE UPDATE EXCLUSIVE first lock on each existing table the
// migration locks in a mode an autovacuum blocks, then the statements), reads every relation lock
// that transaction's backend then holds from pg_locks, before any commit, and rolls the
// transaction back, leaving the database as it found it. Each lock says whether its relation was in
// pg_class before the transaction began. The read's own ACCESS SHARE lock on the pg_locks view is
// left out: the migration does not take it.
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

// lockFinding is a lock no migration of versionFormMigrations may take, and why.
type lockFinding struct {
	lock   relationLock
	reason string
}

func (f lockFinding) String() string { return f.lock.String() + ", " + f.reason }

// heldTableLockFindings are the locks of locks that wait behind the previous release's open reads
// or writes: a mode of heldTableModes on a table of heldTables, and ACCESS EXCLUSIVE on any
// relation that existed before the migration, which waits behind every open read of it.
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

// heldTableAnyLockFindings are heldTableLockFindings and every other lock of locks, of any mode, on
// a table of heldTables: a migration that holds none waits on no read or write of them.
func heldTableAnyLockFindings(locks []relationLock) []lockFinding {
	findings := heldTableLockFindings(locks)
	for _, lock := range locks {
		if slices.Contains(heldTables, lock.name) && !slices.ContainsFunc(findings, func(finding lockFinding) bool { return finding.lock == lock }) {
			findings = append(findings, lockFinding{lock, "a lock on a table the previous release reads and writes"})
		}
	}
	return findings
}

// heldLock is a session of its own, idle in an open transaction that holds lockMode on table
// (holdLock), and its backend's pid.
type heldLock struct {
	table, lockMode string
	pid             uint32
}

// holdThePreviousReleasesLocks takes each of previousReleaseLocks in a session of its own, idle in
// its open transaction until t ends (holdLock), and answers the holders once pg_locks shows each
// lock granted (heldLockProblems).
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

// heldLockProblems reads, for each of holders, whether its session is still idle in its open
// transaction and whether pg_locks still shows its lock granted, and answers a line for each that
// is not.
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

// controlMigration is the migration of the file name holding statement, as the runner loads it.
func controlMigration(t *testing.T, name, statement string) pgmigrate.Migration {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/" + name: {Data: []byte(statement)}}, "migrations")
	if err != nil || len(migrations) != 1 {
		t.Fatalf("load %s: %v (%d migrations)", name, err, len(migrations))
	}
	return migrations[0]
}
