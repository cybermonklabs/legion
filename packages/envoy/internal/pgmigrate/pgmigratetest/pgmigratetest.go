// Package pgmigratetest holds the shared checks of Envoy's migration sets: embedding the whole
// directory, numbering the broker's set, recognizing the tables a migration touches, and holding
// the runner's first lock to the locks each migration takes (CheckFirstLocksAgainstLocks).
package pgmigratetest

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// CheckEmbedsEveryFile reports an error unless embedded holds, in dir, every entry the directory
// dir holds on disk, read from the test's working directory, the store's package directory.
//
// This is where the stores' embed rule is stated. pgmigrate.Load refuses a file named any other way
// than a migration, but only a file it is given, and a //go:embed pattern can leave an entry out
// without an error. A directory pattern without all: drops every name beginning with _ or ., so
// both stores embed all:migrations; beyond that, no directive embeds a symlink, a version-control
// name (.git, .hg, .svn, .bzr), a directory it takes nothing from (an empty one, for instance), a
// file that is not regular (a FIFO, socket or device), or a hidden name Go's module paths refuse
// (one holding a colon, for instance), all: included. A migration file left out would go
// unapplied while it sits in the tree, and a directory left out is an entry Load never judges,
// though it refuses any directory it is given. On today's tree the all: prefix changes nothing,
// since neither directory holds a _ or . name. This check fails for each of those causes and
// names it: a _ or . name, a symlink, a version-control name, a directory, and a file that is not
// regular, falling back to the store's pattern for anything else.
func CheckEmbedsEveryFile(embedded fs.FS, dir string) error {
	onDisk, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list %s on disk: %w", dir, err)
	}
	inBinary, err := fs.ReadDir(embedded, dir)
	if err != nil {
		return fmt.Errorf("list embedded %s: %w", dir, err)
	}
	embeddedNames := make([]string, len(inBinary))
	for i, entry := range inBinary {
		embeddedNames[i] = entry.Name()
	}
	for _, entry := range onDisk {
		name := entry.Name()
		if slices.Contains(embeddedNames, name) {
			continue
		}
		path := dir + "/" + name
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink, which no //go:embed directive embeds, so no runner would see it; replace it with the file it points to, or remove it (an editor's lock file, such as Emacs's .#<file>, is one)", path)
		case slices.Contains(versionControlNames, name):
			return fmt.Errorf("%s is a version-control name, which no //go:embed directive embeds, all: included; remove it", path)
		case entry.IsDir():
			return fmt.Errorf("%s is a directory //go:embed took nothing from (an empty one, for instance), and a migrations directory holds files alone; remove it", path)
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file (a FIFO, socket or device), which no //go:embed directive embeds; remove it", path)
		case strings.HasPrefix(name, "_") || strings.HasPrefix(name, "."):
			return fmt.Errorf("%s is on disk but not embedded, so no runner would see it; embed the directory with all:, or rename it if all: is already there, since Go's module paths refuse some names (one holding a colon, for instance)", path)
		}
		return fmt.Errorf("%s is on disk but not embedded, so no runner would see it; check the store's //go:embed pattern", path)
	}
	return nil
}

// CheckNumberedOneToN reports an error unless the set pgmigrate.Load reads from dir in fsys is
// numbered 1 to N with no number missing. It reads file names alone, so it needs no database.
//
// pgmigrate.Load does not require this, since a runner does not depend on it: a set with a gap
// applies as written. The repository requires it because a gap is how one migration comes to run
// in two orders. A branch that takes a number ahead of one not yet on main (0054 while another pull
// request holds 0053) passes every other check; if it merges first, production applies 0054, and
// the 0053 merged after it runs after 0054 there while every fresh database runs it before. Holding
// every set to 1 to N keeps such a branch red until the lower number lands, which is the price of
// every database applying one order.
func CheckNumberedOneToN(fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	for i, migration := range migrations {
		if migration.Version != i+1 {
			return fmt.Errorf(
				"migration %s is numbered %d where %d comes next: every version from 1 to the highest is taken once, or a lower number could merge after a higher one and run after it in production, before it everywhere else; take the next free number on main",
				migration.Name, migration.Version, i+1)
		}
	}
	return nil
}

var (
	createTable = regexp.MustCompile(`(?is)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	renameTable = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\s+rename\s+to\s+([a-z_][a-z0-9_]*)`)
	// versionControlNames are the names cmd/go's embed walk skips under every pattern, all:
	// included (isBadEmbedName), which CheckEmbedsEveryFile names as such.
	versionControlNames = []string{".git", ".hg", ".svn", ".bzr"}
)

// CheckTouchedTablesAreKnown reports an error unless every table pgmigrate.TouchedTables finds in
// a migration is one the set creates in that migration or an earlier one. It reads file text
// alone and needs no database, so a store's plain unit tests, run without a test database, still
// catch a name the extractor misread. It does not catch a statement form the extractor misses;
// CheckFirstLocksAgainstLocks catches one whose table the runner's first lock needs, where a
// database is at hand.
func CheckTouchedTablesAreKnown(fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, migration := range migrations {
		for _, match := range createTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[1])] = true
		}
		for _, match := range renameTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[2])] = true
		}
		for _, table := range pgmigrate.TouchedTables(migration.SQL) {
			if !known[table] {
				return fmt.Errorf("migration %s touches %q, which no migration up to it creates: either the migration names a table that does not exist or pgmigrate.TouchedTables misread a statement; fix the extractor's patterns in touched.go", migration.Name, table)
			}
		}
	}
	return nil
}

// ConcurrentIndexAuditQuery reads the (relation oid, mode) rows captured by the event triggers
// InstallConcurrentIndexAudit installs: the table of each index CREATE INDEX builds, as
// IndexTarget, and each relation lock the session of a DROP INDEX holds when sql_drop fires, by
// its mode.
const ConcurrentIndexAuditQuery = "select relation, mode from pgmigrate_audit_locks"

// concurrentIndexAuditCleanupTimeout bounds the drop InstallConcurrentIndexAudit's cleanup runs,
// so a wedged connection cannot hold the caller's deferred cleanup until the test binary times out.
const concurrentIndexAuditCleanupTimeout = 5 * time.Second

// ownSessionRelationLocks is the filter of pg_locks, aliased l, to the granted relation locks of
// the calling session in its own database: the locks both InstallConcurrentIndexAudit's sql_drop
// trigger and auditFirstLocks' transactional read record.
const ownSessionRelationLocks = `l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
	and l.database = (select oid from pg_database where datname = current_database())`

// InstallConcurrentIndexAudit installs a temporary table and two event triggers on conn. The
// ddl_command_end trigger records the table OID of each index created by CREATE INDEX (including
// CONCURRENTLY, whose table lock is released before the statement returns). The sql_drop trigger
// records the granted relation locks of conn's own session when DROP INDEX drops an index: a
// concurrent drop still holds its table's SHARE UPDATE EXCLUSIVE in its last transaction, where
// sql_drop fires. Call the returned cleanup function once done reading ConcurrentIndexAuditQuery
// or ReadConcurrentIndexTargets.
func InstallConcurrentIndexAudit(ctx context.Context, conn *pgx.Conn) (func(), error) {
	if _, err := conn.Exec(ctx, `create temp table pgmigrate_audit_locks (relation oid, mode text);
		create function pg_temp.pgmigrate_audit_locks() returns event_trigger language plpgsql as $body$
		begin insert into pgmigrate_audit_locks
			select i.indrelid, 'IndexTarget' from pg_event_trigger_ddl_commands() d
			join pg_index i on i.indexrelid = d.objid where d.classid = 'pg_class'::regclass;
		end $body$;
		create event trigger pgmigrate_audit_locks on ddl_command_end when tag in ('CREATE INDEX')
		execute function pg_temp.pgmigrate_audit_locks();
		create function pg_temp.pgmigrate_audit_drop_locks() returns event_trigger language plpgsql as $body$
		begin insert into pgmigrate_audit_locks
			select l.relation, l.mode from pg_locks l
			where `+ownSessionRelationLocks+`;
		end $body$;
		create event trigger pgmigrate_audit_drop_locks on sql_drop when tag in ('DROP INDEX')
		execute function pg_temp.pgmigrate_audit_drop_locks()`); err != nil {
		return nil, fmt.Errorf("install concurrent lock audit: %w", err)
	}
	return func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), concurrentIndexAuditCleanupTimeout)
		defer cancel()
		_, _ = conn.Exec(cleanCtx, `drop event trigger if exists pgmigrate_audit_locks; drop event trigger if exists pgmigrate_audit_drop_locks;
			drop function if exists pg_temp.pgmigrate_audit_locks(); drop function if exists pg_temp.pgmigrate_audit_drop_locks();
			drop table if exists pgmigrate_audit_locks`)
	}, nil
}

// ReadConcurrentIndexTargets returns the distinct table OIDs of the indexes CREATE INDEX built on
// conn since InstallConcurrentIndexAudit ran: its IndexTarget rows, and none of the locks a DROP
// INDEX's session held, which ConcurrentIndexAuditQuery reads with their modes.
func ReadConcurrentIndexTargets(ctx context.Context, conn *pgx.Conn) ([]uint32, error) {
	rows, err := conn.Query(ctx, "select distinct relation from pgmigrate_audit_locks where mode = 'IndexTarget'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var oids []uint32
	for rows.Next() {
		var oid uint32
		if err := rows.Scan(&oid); err != nil {
			return nil, err
		}
		oids = append(oids, oid)
	}
	return oids, rows.Err()
}

// autovacuumBlockedModes are the table lock modes, as pg_locks names them, that conflict with the
// SHARE UPDATE EXCLUSIVE an autovacuum holds on the table it works on: a statement that asks for
// one of them waits for a routine autovacuum of that table, which the runner's first lock is
// there to outwait (pgmigrate.FirstLockTimeout).
var autovacuumBlockedModes = []string{"ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

// CheckFirstLocksAgainstLocks applies every migration of the set in fsys, in version order, on
// conn's database, which holds none of the set's tables yet, and holds the runner's first lock to
// what each transactional migration locks. The first lock is the tables pgmigrate.FirstLockTables
// answers, which Locking.Exec takes SHARE UPDATE EXCLUSIVE on before a transactional migration's
// own statements run. For each such migration the check reads that answer on the database as the
// earlier migrations left it, applies the migration's text in a transaction of its own, and reads
// the relation locks its backend holds before it commits, an index's lock counted as its table's.
// It reports an error naming the migration and the table where a table that existed before the
// migration is held in a mode an autovacuum blocks (autovacuumBlockedModes) and is not in that
// answer. A partition or inheritance child of a table in the answer, as the inheritance stands
// before the migration's statements run, counts as in it: Locking.Exec's LOCK TABLE names no
// ONLY, so it locks every descendant of each table it names too. A table that is not in the answer
// has one of two causes, which the error names with the remedy of each. Either the statement that
// locks it has a form touched.go's patterns do not read: add the form to them, and a row to
// TestTouchedTablesFindsEveryStatementFormTheMigrationsUse. Or the patterns read the statement and
// firstLockNames, whose doc lists the tables it leaves out, does not add the table it locks: add
// that table in firstLockNames. Either way the runner takes no first lock on it, and the statement
// can wait behind a routine autovacuum of it. A table the migration creates is not held to this: no
// autovacuum can hold it before the migration runs, and the first lock skips it too. The check
// applies the migration's text itself, not through Locking.Exec, whose own first lock would show
// in pg_locks as the very lock the check looks for.
//
// A table the migration only writes rows to (ROW EXCLUSIVE: an insert, an update, a delete, and
// the rows a foreign key cascades into), only checks rows against (ROW SHARE: a foreign key's
// check) or only reads (ACCESS SHARE) is not required. No autovacuum blocks those modes, and
// firstLockNames in touched.go leaves such a table out on purpose: a first lock on it would only
// hold up a concurrent ANALYZE or index build of it. The check is one-sided: a table in the answer
// that the migration takes no lock on passes. Such a table costs the runner a needless SHARE
// UPDATE EXCLUSIVE wait, never a missed one, and a DO block's branch that the check's database
// does not take leaves a table it names unlocked here, though the runner must first-lock that
// table on a database whose rows take the branch. A name the patterns misread into no table at
// all is CheckTouchedTablesAreKnown's to catch.
//
// A non-transactional migration (-- pgmigrate:non-transactional) is applied with
// pgmigrate.ExecNonTransactional, so the later migrations see its schema, and nothing is checked
// for it, since the runner takes no first lock for it: only Locking.Exec takes one, and it refuses
// such a migration. A lock is held until the transaction that took it ends, and a concurrent
// build or drop cannot run inside a transaction block.
func CheckFirstLocksAgainstLocks(ctx context.Context, conn *pgx.Conn, fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	for _, migration := range migrations {
		if migration.NonTransactional {
			if err := pgmigrate.ExecNonTransactional(ctx, conn, migration, nil); err != nil {
				return err
			}
			continue
		}
		if err := auditFirstLocks(ctx, conn, migration); err != nil {
			return err
		}
	}
	return nil
}

// auditFirstLocks applies the transactional migration on conn in a transaction of its own and
// commits it once every table that existed before it and that it holds in a mode of
// autovacuumBlockedModes is one pgmigrate.FirstLockTables answers for it or a partition or
// inheritance child of one, both read in that transaction before its statements run
// (CheckFirstLocksAgainstLocks says why).
func auditFirstLocks(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration) error {
	before, err := schemaTables(ctx, conn)
	if err != nil {
		return fmt.Errorf("migration %s: list tables before it: %w", migration.Name, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("migration %s: begin: %w", migration.Name, err)
	}
	defer tx.Rollback(ctx)
	firstLocks, err := pgmigrate.FirstLockTables(ctx, tx, migration.SQL)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	firstLocked := make(map[uint32]bool, len(firstLocks))
	oids := make([]uint32, len(firstLocks))
	for i, table := range firstLocks {
		firstLocked[table.OID] = true
		oids[i] = table.OID
	}
	// LOCK TABLE without ONLY locks every table below each one it names in pg_inherits, each
	// partition and inheritance child at any depth, so the first lock takes those too. They are
	// read before the migration's statements run, as the runner's LOCK TABLE finds them: a table
	// the migration attaches (attach partition, inherit) was not under that lock, and one it
	// detaches (detach partition, no inherit) was.
	if len(oids) > 0 {
		rows, err := tx.Query(ctx, `
			with recursive descendants(oid) as (
				select inhrelid from pg_inherits where inhparent = any($1::oid[])
				union
				select i.inhrelid from pg_inherits i join descendants d on i.inhparent = d.oid
			)
			select oid from descendants`, oids)
		if err != nil {
			return fmt.Errorf("migration %s: read the first-locked tables' descendants: %w", migration.Name, err)
		}
		var descendant uint32
		if _, err := pgx.ForEachRow(rows, []any{&descendant}, func() error {
			firstLocked[descendant] = true
			return nil
		}); err != nil {
			return fmt.Errorf("migration %s: read the first-locked tables' descendants: %w", migration.Name, err)
		}
	}
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		return fmt.Errorf("migration %s: apply: %w", migration.Name, err)
	}
	// An index's lock is read as its table's, through its pg_index row: an alter index locks the
	// index alone, and the first lock takes the index's table for it. An index the migration
	// dropped has no pg_index row left in its transaction, so its own lock names no table of the
	// schema; a drop index locks the table itself too, and that lock is read.
	rows, err := tx.Query(ctx, `
		select distinct coalesce(i.indrelid, l.relation), l.mode
		from pg_locks l left join pg_index i on i.indexrelid = l.relation
		where `+ownSessionRelationLocks+`
			and l.mode = any($1)
		order by 1, 2`, autovacuumBlockedModes)
	if err != nil {
		return fmt.Errorf("migration %s: read its locks: %w", migration.Name, err)
	}
	missed := map[string][]string{}
	var relation uint32
	var mode string
	if _, err := pgx.ForEachRow(rows, []any{&relation, &mode}, func() error {
		if name, existed := before[relation]; existed && !firstLocked[relation] {
			missed[name] = append(missed[name], mode)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("migration %s: read its locks: %w", migration.Name, err)
	}
	if len(missed) > 0 {
		name := slices.Sorted(maps.Keys(missed))[0]
		return fmt.Errorf("migration %s locks %s in %s, which an autovacuum blocks, and pgmigrate.FirstLockTables does not answer %s for it: the runner takes no first lock on %s, so the migration's statement can wait behind a routine autovacuum of it; either the patterns in touched.go do not read the statement's form, and then add the form to them and a row to TestTouchedTablesFindsEveryStatementFormTheMigrationsUse, or they read the statement and firstLockNames in touched.go, whose doc lists the tables it leaves out, does not add %s, and then add %s in firstLockNames",
			migration.Name, name, strings.Join(missed[name], " and "), name, name, name, name)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migration %s: commit: %w", migration.Name, err)
	}
	return nil
}

// schemaTables maps each ordinary or partitioned table of the schema the connection creates
// tables in (current_schema(): public for Dispatch's tests, a schema of its own for the broker's)
// to its name.
func schemaTables(ctx context.Context, conn *pgx.Conn) (map[uint32]string, error) {
	rows, err := conn.Query(ctx, "select oid, relname from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')")
	if err != nil {
		return nil, err
	}
	tables := map[uint32]string{}
	var oid uint32
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&oid, &name}, func() error {
		tables[oid] = name
		return nil
	}); err != nil {
		return nil, err
	}
	return tables, nil
}
