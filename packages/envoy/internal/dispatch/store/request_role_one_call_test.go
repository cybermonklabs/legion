//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"
)

const requestRoleStateSQL = `
	select 'relation ' || c.relname || ' ' || array(select held::text from unnest(c.relacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'S')
	union all
	select 'column ' || c.relname || '.' || a.attname || ' ' || array(select held::text from unnest(a.attacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid = a.attrelid
	where c.relnamespace = 'public'::regnamespace and a.attacl::text ~ '[{,]dispatch_(app|open)=' and not a.attisdropped
	union all
	select 'function ' || p.oid::regprocedure || ' ' || array(select held::text from unnest(p.proacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace
	union all
	select format('policy %s on %s for %s to %s using (%s) check (%s)', rule.polname, rule.polrelid::regclass, rule.polcmd,
		array(select role::regrole::text from unnest(rule.polroles) role order by 1), pg_get_expr(rule.polqual, rule.polrelid), pg_get_expr(rule.polwithcheck, rule.polrelid))
	from pg_catalog.pg_policy rule join pg_catalog.pg_class c on c.oid = rule.polrelid where c.relnamespace = 'public'::regnamespace`

// TestOneCallAtTheEndLeavesTheRightsThatACallAfterEachFileLeaves: a new database makes the two roles of a request equal
// once, after its last file, and a database that a release upgrades does so after each file.
func TestOneCallAtTheEndLeavesTheRightsThatACallAfterEachFileLeaves(t *testing.T) {
	t.Parallel()
	once := readNames(t, openTestStore(t).Pool, requestRoleStateSQL)
	differences := func(t *testing.T, change string) (found []string) {
		t.Helper()
		before := migrationBefore(t, openRoleMigration)
		database := openMigratedTestStore(t, before)
		migrations := shippedMigrations(t)
		if _, err := database.prepareVersionTable(t.Context(), migrations); err != nil {
			t.Fatal(err)
		}
		for _, migration := range migrations {
			if migration.Version <= before {
				continue
			}
			if err := database.applyMigration(t.Context(), migrations, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			if migration.Version == openRoleMigration && change != "" {
				changeRow(t, database, change)
			}
		}
		each := readNames(t, database.Pool, requestRoleStateSQL)
		for _, state := range once {
			if _, held := slices.BinarySearch(each, state); !held {
				found = append(found, "only after one call: "+state)
			}
		}
		for _, state := range each {
			if _, held := slices.BinarySearch(once, state); !held {
				found = append(found, "only after a call for each file: "+state)
			}
		}
		return found
	}
	t.Run("as the runner applies them", func(t *testing.T) {
		t.Parallel()
		if found := differences(t, ""); len(found) != 0 {
			t.Errorf("%d differences:\n%s", len(found), strings.Join(found, "\n"))
		}
	})
	t.Run("control: the calls after the files do nothing", func(t *testing.T) {
		t.Parallel()
		if found := differences(t, keepRolesApart); len(found) == 0 {
			t.Error("the rights are the same without the calls, so the comparison sees nothing")
		}
	})
}
