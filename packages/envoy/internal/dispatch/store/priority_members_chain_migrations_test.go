package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The three migrations of the chain of projects each row of priority_members stores: the column,
// the recompute that writes it and the owner's rights of the table's keeping functions, then the
// project trigger on issues and its twin, then the chain fill's progress row.
const (
	priorityMembersChainVersion          = 20261207080700
	priorityMembersProjectTriggerVersion = 20261207080701
	priorityMembersChainFillVersion      = 20261207080702
)

// priorityMembersChainMigrationFiles are the three migrations of the chain, in the order a runner
// applies them: the column's migration takes ACCESS EXCLUSIVE on priority_members for its catalog
// write and alters the keeping functions, which locks no table, the trigger's takes SHARE ROW
// EXCLUSIVE on issues, and the fill's progress row locks no existing table.
var priorityMembersChainMigrationFiles = []migrationLockSpec{
	{"20261207080700_priority_members_chain_projects.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}},
		"set and alter table and create function and alter function", []string{"priority_members"}},
	{"20261207080701_priority_members_project_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"issues"}},
	{"20261207080702_priority_members_chain_fill.up.sql", map[string][]string{}, "", []string{"priority_members_chain_fill"}},
}

// TestPriorityMembersChainMigrationsLockOneTableEach proves that each of the three migrations of
// the chain locks one existing table at most above ACCESS SHARE, and waits for no reader of issues
// or priority_tuples, the tables every writer of priority_members writes first: by reading
// pg_locks while a reader holds the two, and by pgmigrate's own census under a 1-byte table limit
// (requireMigrationsTakeNoAccessExclusiveLock says how). It holds the modes above ACCESS SHARE on
// each existing table to the migration's exact set: ACCESS EXCLUSIVE on priority_members for
// 20261207080700, which adds its column in the catalog alone, replaces the recompute and gives the
// other keeping functions their owner's rights with alter function, SHARE ROW EXCLUSIVE on issues
// for 20261207080701, and none for 20261207080702. The census exempts the first two as
// catalog-only, alter function among their statements.
//
// Negative control: the project trigger created in 20261207080700 beside the column, in place of
// 20261207080701, and the test fails with `20261207080700_priority_members_chain_projects.up.sql
// locked existing table issues with [ShareRowExclusiveLock], want []`: that migration would hold
// priority_members while it waits for a writer of issues, which waits for priority_members at its
// commit.
func TestPriorityMembersChainMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, priorityMembersChainVersion, priorityMembersChainFillVersion,
		priorityMembersChainMigrationFiles, []string{"issues", "priority_tuples"})
}

// censusStatements is a census file's text with its comments and its line breaks taken out: what
// the census runs.
func censusStatements(text string) string {
	var statements []string
	for _, line := range strings.Split(text, "\n") {
		code, _, _ := strings.Cut(line, "--")
		if code = strings.TrimSpace(code); code != "" {
			statements = append(statements, code)
		}
	}
	return strings.Join(statements, " ")
}

// chainTrigger is one trigger on issues as TestThePriorityMembersChainMigrationsStandAtTheirVersions
// reads it: the function it runs, the columns of an update it fires on, its WHEN condition as
// pg_get_triggerdef deparses it, its tgtype, and whether it is a constraint trigger and deferred.
type chainTrigger struct {
	function, when       string
	columns              []string
	timing               int16
	constraint, deferred bool
}

// TestThePriorityMembersChainMigrationsStandAtTheirVersions reads each of the chain's migrations
// at its version. Each census is `select 0;` besides its comments: none of the three reads, refuses
// or rewrites a row. Through 20261207080700, priority_members has its column chain_projects, a
// nullable text[] with no default, so the column's add writes the catalog alone, and issues has
// neither project trigger. Through 20261207080701, issues has issues_priority_members_project, a
// deferred constraint trigger after an update of project_key that changes it, which runs
// issues_priority_members_project, and its immediate twin issues_priority_members_project_exclusive
// on the same writes, which runs priority_members_mark_exclusive; the fill's progress table does
// not stand yet. Through 20261207080702, priority_members_chain_fill has the shape of
// priority_members_fields_fill and one row, not done, its cursor empty, never completed, with a
// migration_xid.
//
// Negative control: 20261207080701 without the twin, and the test fails with `through
// 20261207080701, issues has no trigger issues_priority_members_project_exclusive`.
func TestThePriorityMembersChainMigrationsStandAtTheirVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, spec := range priorityMembersChainMigrationFiles {
		if _, err := migrationFiles.ReadFile("migrations/" + spec.file); err != nil {
			t.Errorf("read %s: %v", spec.file, err)
		}
		censusFile := strings.TrimSuffix(spec.file, ".up.sql") + ".census.sql"
		text, err := migrationFiles.ReadFile("migrations/" + censusFile)
		if err != nil {
			t.Errorf("read %s: %v", censusFile, err)
			continue
		}
		if got := censusStatements(string(text)); got != "select 0;" {
			t.Errorf("%s runs %q, want select 0;", censusFile, got)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	triggers := func(t *testing.T, db *Store) map[string]chainTrigger {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select t.tgname, p.proname,
			       array(select a.attname::text from pg_attribute a
			             where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr) order by a.attname::text),
			       pg_get_triggerdef(t.oid), t.tgtype, t.tgconstraint <> 0, t.tgdeferrable and t.tginitdeferred
			from pg_trigger t
			join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = 'public.issues'::regclass and not t.tgisinternal
			  and t.tgname in ('issues_priority_members_project', 'issues_priority_members_project_exclusive')`)
		if err != nil {
			t.Fatalf("read the project triggers: %v", err)
		}
		found := map[string]chainTrigger{}
		var name, definition string
		var trigger chainTrigger
		if _, err := pgx.ForEachRow(rows, []any{&name, &trigger.function, &trigger.columns, &definition, &trigger.timing, &trigger.constraint, &trigger.deferred}, func() error {
			trigger.when = ""
			if when := triggerWhen.FindStringSubmatch(definition); when != nil {
				trigger.when = when[1]
			}
			found[name] = trigger
			return nil
		}); err != nil {
			t.Fatalf("read the project triggers: %v", err)
		}
		return found
	}
	fillTable := func(t *testing.T, db *Store) bool {
		t.Helper()
		var exists bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass('public.priority_members_chain_fill') is not null`).Scan(&exists); err != nil {
			t.Fatalf("read whether priority_members_chain_fill stands: %v", err)
		}
		return exists
	}

	t.Run("20261207080700", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, priorityMembersChainVersion)
		var columnType string
		var notNull, hasDefault bool
		err := db.Pool.QueryRow(ctx, `
			select format_type(atttypid, atttypmod), attnotnull, atthasdef
			from pg_attribute
			where attrelid = 'public.priority_members'::regclass and attname = 'chain_projects' and not attisdropped`).
			Scan(&columnType, &notNull, &hasDefault)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			t.Fatal("through 20261207080700, priority_members has no column chain_projects")
		case err != nil:
			t.Fatalf("read the column chain_projects: %v", err)
		}
		if columnType != "text[]" || notNull || hasDefault {
			t.Errorf("through 20261207080700, chain_projects is %s, not null %t, with a default %t, want a nullable text[] with no default",
				columnType, notNull, hasDefault)
		}
		if found := triggers(t, db); len(found) != 0 {
			t.Errorf("through 20261207080700, issues already has the project triggers %v, which are 20261207080701's", slices.Sorted(maps.Keys(found)))
		}
	})

	t.Run("20261207080701", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, priorityMembersProjectTriggerVersion)
		found := triggers(t, db)
		// pg_trigger.tgtype stores the row, timing and event flags as a bit mask: a row trigger (1)
		// after an update (16).
		const afterUpdateRow = 1 | 16
		for _, want := range []struct {
			name                 string
			function             string
			constraint, deferred bool
		}{
			{"issues_priority_members_project", "issues_priority_members_project", true, true},
			{"issues_priority_members_project_exclusive", "priority_members_mark_exclusive", false, false},
		} {
			got, ok := found[want.name]
			if !ok {
				t.Errorf("through 20261207080701, issues has no trigger %s", want.name)
				continue
			}
			if got.function != want.function || got.constraint != want.constraint || got.deferred != want.deferred || got.timing != afterUpdateRow {
				t.Errorf("through 20261207080701, %s runs %s, a constraint trigger %t, deferred %t, tgtype %d; want %s, %t, %t, %d",
					want.name, got.function, got.constraint, got.deferred, got.timing, want.function, want.constraint, want.deferred, afterUpdateRow)
			}
			if !slices.Equal(got.columns, []string{"project_key"}) || !strings.Contains(got.when, "old.project_key IS DISTINCT FROM new.project_key") {
				t.Errorf("through 20261207080701, %s fires on an update of %v when %q, want of [project_key] when old.project_key is distinct from new.project_key",
					want.name, got.columns, got.when)
			}
		}
		project, twin := found["issues_priority_members_project"], found["issues_priority_members_project_exclusive"]
		if !slices.Equal(project.columns, twin.columns) || project.when != twin.when {
			t.Errorf("through 20261207080701, the twin fires on an update of %v when %s, its trigger on an update of %v when %s, want the same writes",
				twin.columns, twin.when, project.columns, project.when)
		}
		if fillTable(t, db) {
			t.Error("through 20261207080701, priority_members_chain_fill already stands, which is 20261207080702's")
		}
	})

	t.Run("20261207080702", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, priorityMembersChainFillVersion)
		if !fillTable(t, db) {
			t.Fatal("through 20261207080702, priority_members_chain_fill does not stand")
		}
		shape := func(table string) string {
			t.Helper()
			var columns string
			if err := db.Pool.QueryRow(ctx, `
				select string_agg(attname || ' ' || format_type(atttypid, atttypmod) || case when attnotnull then ' not null' else '' end,
				                  ', ' order by attnum)
				from pg_attribute
				where attrelid = $1::regclass and attnum > 0 and not attisdropped`, table).Scan(&columns); err != nil {
				t.Fatalf("read the columns of %s: %v", table, err)
			}
			return columns
		}
		if got, want := shape("public.priority_members_chain_fill"), shape("public.priority_members_fields_fill"); got != want {
			t.Errorf("through 20261207080702, priority_members_chain_fill has the columns %s, want priority_members_fields_fill's %s", got, want)
		}
		var rows int
		var pristine bool
		if err := db.Pool.QueryRow(ctx, `
			select count(*), coalesce(bool_and(not done and cursor = '' and completed_at is null and migration_xid is not null), false)
			from public.priority_members_chain_fill`).Scan(&rows, &pristine); err != nil {
			t.Fatalf("read the progress row of the chain fill: %v", err)
		}
		if rows != 1 || !pristine {
			t.Errorf("through 20261207080702, priority_members_chain_fill holds %d rows, each not done with an empty cursor, no completion and a migration_xid: %t; want one such row",
				rows, pristine)
		}
	})
}
