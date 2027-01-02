package pgmigratetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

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

// Gaps names the versions below a numbered set's highest that it may leave without a file.
type Gaps struct {
	// Withdrawn versions are taken by a migration the set held and took out: a database that ran it
	// records it and refuses another file of that version, so no file may take it again
	// (cmd/edited-migrations keeps it taken too), and the next file takes the number after it.
	Withdrawn []int
	// Pending versions are held by a migration of a change that has not merged yet, which the owner
	// of the set's numbers gave that number: the set may go on past one without its file, and the
	// file may take it when that change merges.
	Pending []int
}

// CheckNumberedOneToN holds a numbered set to the rule pgmigrate.Load states: every version from 1
// to the highest is taken once, except the gaps named.
func CheckNumberedOneToN(fsys fs.FS, dir string, gaps Gaps) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	gone := make(map[int]bool, len(gaps.Withdrawn))
	for _, version := range gaps.Withdrawn {
		gone[version] = true
	}
	pending := make(map[int]bool, len(gaps.Pending))
	for _, version := range gaps.Pending {
		pending[version] = true
	}
	next := 1
	for _, migration := range migrations {
		if gone[migration.Version] {
			return fmt.Errorf(
				"migration %s is numbered %d, which stays taken by a migration this set withdrew: a database that ran that one records the version and refuses another file of it; take the next free number on main",
				migration.Name, migration.Version)
		}
		for gone[next] || (pending[next] && migration.Version != next) {
			next++
		}
		if migration.Version != next {
			return fmt.Errorf(
				"migration %s is numbered %d where %d comes next: every version from 1 to the highest is taken once, or a lower number could merge after a higher one and run after it in production, before it everywhere else; take the next free number on main",
				migration.Name, migration.Version, next)
		}
		next++
	}
	return nil
}

var (
	createTable         = regexp.MustCompile(`(?is)\bcreate\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	renameTable         = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\s+rename\s+to\s+([a-z_][a-z0-9_]*)`)
	versionControlNames = []string{".git", ".hg", ".svn", ".bzr"}
)

func CheckTouchedTablesAreKnown(fsys fs.FS, dir string, outside ...string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, table := range outside {
		known[table] = true
	}
	lacksFiles := len(pgmigrate.CoveredWithoutFile(migrations)) > 0
	for _, migration := range migrations {
		if migration.Baseline == nil || !lacksFiles {
			continue
		}
		for _, match := range createTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[1])] = true
		}
	}
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		for _, match := range createTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[1])] = true
		}
		for _, match := range renameTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[2])] = true
		}
		for _, table := range pgmigrate.TouchedTables(migration.SQL) {
			if !known[table] {
				return fmt.Errorf("migration %s touches %q, which no migration up to it creates: either the migration names a table that does not exist, or pgmigrate.TouchedTables misread a statement and then the extractor's patterns in touched.go need fixing, or a deployment's database holds the table and no migration made it, and then the check's caller names it among the outside tables", migration.Name, table)
			}
		}
	}
	return nil
}

// Through selects the versions of migrations up to target. Where migrations lacks a file that its
// newest baseline covers, it also selects each baseline that covers no held file above target: an
// empty database can start from nothing else, and the runner starts from a baseline only beside
// every version that it covers and every older baseline.
func Through(migrations []pgmigrate.Migration, target int) func(version int) bool {
	if len(pgmigrate.CoveredWithoutFile(migrations)) == 0 {
		return pgmigrate.Through(target)
	}
	var above, starts []int
	for _, m := range migrations {
		if m.Baseline == nil && m.Version > target {
			above = append(above, m.Version)
		}
	}
	late := pgmigrate.BaselinesCovering(migrations, above...)
	for _, m := range migrations {
		if m.Baseline != nil && !slices.Contains(late, m.Name) {
			starts = append(starts, m.Version)
		}
	}
	return func(version int) bool { return version <= target || slices.Contains(starts, version) }
}

var autovacuumBlockedModes = []string{"ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

func CheckFirstLocksAgainstLocks(ctx context.Context, conn *pgx.Conn, fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `create table public.schema_migrations (
		version bigint primary key,
		applied_at timestamptz not null default now(),
		`+pgmigrate.IdentityColumns+`)`); err != nil {
		return fmt.Errorf("create the replay's migration history: %w", err)
	}
	if len(pgmigrate.CoveredWithoutFile(migrations)) > 0 {
		plan := pgmigrate.PlanRun(migrations, nil, Through(migrations, 0))
		if plan.Baseline == nil {
			return errors.New("the set lacks files that its newest baseline covers, and no baseline covers missing files alone, so the replay has no start")
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := (pgmigrate.Locking{}).ExecBaseline(ctx, tx, *plan.Baseline, nil); err != nil {
				return err
			}
			_, err := pgmigrate.RecordBaseline(ctx, tx, "schema_migrations", migrations, *plan.Baseline)
			return err
		}); err != nil {
			return fmt.Errorf("start the replay from baseline %s: %w", plan.Baseline.Name, err)
		}
	}
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		if migration.NonTransactional {
			if err := pgmigrate.ExecNonTransactional(ctx, conn, migration, nil); err != nil {
				return err
			}
		} else if err := auditFirstLocks(ctx, conn, migration); err != nil {
			return err
		}
		if err := pgmigrate.Record(ctx, conn, "schema_migrations", migration); err != nil {
			return fmt.Errorf("record the replayed migration: %w", err)
		}
	}
	return nil
}

func auditFirstLocks(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("migration %s: begin: %w", migration.Name, err)
	}
	defer tx.Rollback(ctx)
	// Pin gives tx the settings that Exec gives it below, so the tables listed before the migration
	// and the first lock's tables resolve their names under the search_path that the migration runs
	// under.
	if err := pgmigrate.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	before, err := schemaTables(ctx, tx)
	if err != nil {
		return fmt.Errorf("migration %s: list tables before it: %w", migration.Name, err)
	}
	firstLocks, err := pgmigrate.FirstLockTables(ctx, tx, migration.SQL)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	firstLocked := make(map[uint32]bool, len(firstLocks))
	oids := make([]uint32, 0, len(firstLocks))
	for _, table := range firstLocks {
		firstLocked[table.OID] = true
		if !table.Only {
			oids = append(oids, table.OID)
		}
	}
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
	// Exec applies the migration as a runner does. Its first lock waits for a routine autovacuum,
	// which PostgreSQL cancels once it holds up the wait longer than deadlock_timeout; the
	// migration's own LOCK TABLE … NOWAIT alone is refused behind one at once. Each error of Exec
	// names the migration.
	if err := (pgmigrate.Locking{}).Exec(ctx, tx, migration, nil); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		select distinct coalesce(i.indrelid, l.relation), l.mode
		from pg_locks l left join pg_index i on i.indexrelid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
			and l.database = (select oid from pg_database where datname = current_database())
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

func schemaTables(ctx context.Context, tx pgx.Tx) (map[uint32]string, error) {
	rows, err := tx.Query(ctx, "select oid, relname from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')")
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
