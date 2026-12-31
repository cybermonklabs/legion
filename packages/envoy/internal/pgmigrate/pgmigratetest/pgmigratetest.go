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

var autovacuumBlockedModes = []string{"ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

func CheckFirstLocksAgainstLocks(ctx context.Context, conn *pgx.Conn, fsys fs.FS, dir string) error {
	return ProfileFirstLocksAgainstLocks(ctx, conn, fsys, dir, nil)
}

func ProfileFirstLocksAgainstLocks(ctx context.Context, conn *pgx.Conn, fsys fs.FS, dir string, log func(string, int, time.Duration)) error {
	var elapsed = make(map[string]time.Duration)
	var counts = make(map[string]int)
	mark := func(name string, start time.Time) {
		elapsed[name] += time.Since(start)
		counts[name]++
	}
	defer func() {
		if log != nil {
			for _, name := range slices.Sorted(maps.Keys(elapsed)) {
				log(name, counts[name], elapsed[name])
			}
		}
	}()
	started := time.Now()
	migrations, err := pgmigrate.Load(fsys, dir)
	mark("load-audit-migrations", started)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `create table public.schema_migrations (
		version bigint primary key,
		applied_at timestamptz not null default now(),
		`+pgmigrate.IdentityColumns+`)`); err != nil {
		return fmt.Errorf("create the replay's migration history: %w", err)
	}
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		if migration.NonTransactional {
			started := time.Now()
			if err := pgmigrate.ExecNonTransactional(ctx, conn, migration, nil); err != nil {
				return err
			}
			mark("nontransactional-audit-replay", started)
		} else if err := auditFirstLocks(ctx, conn, migration, mark); err != nil {
			return err
		}
		started := time.Now()
		if err := pgmigrate.Record(ctx, conn, "schema_migrations", migration); err != nil {
			return fmt.Errorf("record the replayed migration: %w", err)
		}
		mark("record-audited-migration", started)
	}
	return nil
}

func auditFirstLocks(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration, mark func(string, time.Time)) error {
	started := time.Now()
	before, err := schemaTables(ctx, conn)
	mark("pre-migration-table-catalog", started)
	if err != nil {
		return fmt.Errorf("migration %s: list tables before it: %w", migration.Name, err)
	}
	started = time.Now()
	tx, err := conn.Begin(ctx)
	mark("begin-audit", started)
	if err != nil {
		return fmt.Errorf("migration %s: begin: %w", migration.Name, err)
	}
	defer tx.Rollback(ctx)
	started = time.Now()
	firstLocks, err := pgmigrate.FirstLockTables(ctx, tx, migration.SQL)
	mark("resolve-first-locks", started)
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
		started = time.Now()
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
		mark("first-lock-descendants", started)
	}
	started = time.Now()
	if _, err := tx.Exec(ctx, migration.SQL); err != nil {
		return fmt.Errorf("migration %s: apply: %w", migration.Name, err)
	}
	mark("execute-audited-migration", started)
	started = time.Now()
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
	mark("observe-migration-locks", started)
	if len(missed) > 0 {
		name := slices.Sorted(maps.Keys(missed))[0]
		return fmt.Errorf("migration %s locks %s in %s, which an autovacuum blocks, and pgmigrate.FirstLockTables does not answer %s for it: the runner takes no first lock on %s, so the migration's statement can wait behind a routine autovacuum of it; either the patterns in touched.go do not read the statement's form, and then add the form to them and a row to TestTouchedTablesFindsEveryStatementFormTheMigrationsUse, or they read the statement and firstLockNames in touched.go, whose doc lists the tables it leaves out, does not add %s, and then add %s in firstLockNames",
			migration.Name, name, strings.Join(missed[name], " and "), name, name, name, name)
	}
	started = time.Now()
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migration %s: commit: %w", migration.Name, err)
	}
	mark("commit-audit", started)
	return nil
}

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
