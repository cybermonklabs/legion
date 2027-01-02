//go:build testhooks

package delivery

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	claimFunction = regexp.MustCompile(`(?ms)^create (?:or replace )?function public\..*?^(?:end )?\$\$;$`)
	claimTrigger  = regexp.MustCompile(`(?m)^create trigger [^;]*;\n`)
)

// TestTheDatabaseHoldsTheClaimsThatTheRenderersGive compares each function and trigger of the claims in a migrated
// database with its renderer. The control empties one of them there, and the comparison names it alone.
func TestTheDatabaseHoldsTheClaimsThatTheRenderersGive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rendered := ItemClaimSQL()
	functions, triggers := claimFunction.FindAllString(rendered, -1), claimTrigger.FindAllString(rendered, -1)
	if len(functions) == 0 || len(triggers) == 0 {
		t.Fatalf("the renderers give %d functions and %d triggers", len(functions), len(triggers))
	}
	const definitions = `select coalesce(jsonb_object_agg(named.name, named.definition), '{}') from (
		select 'function ' || p.oid::regprocedure::text as name, pg_get_functiondef(p.oid) as definition from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
			and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		union all
		select 'trigger ' || g.tgname || ' on ' || g.tgrelid::regclass::text, pg_get_triggerdef(g.oid) from pg_trigger g where not g.tgisinternal) named`
	unlike := func(change string) (names []string) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		claimMarkExec(t, tx, change)
		var held, given map[string]string
		if err := tx.QueryRow(t.Context(), definitions).Scan(&held); err != nil {
			t.Fatal(err)
		}
		for _, function := range functions {
			claimMarkExec(t, tx, strings.Replace(function, "create function", "create or replace function", 1))
		}
		for _, trigger := range triggers {
			claimMarkExec(t, tx, strings.Replace(trigger, "create trigger", "create or replace trigger", 1))
		}
		if err := tx.QueryRow(t.Context(), definitions).Scan(&given); err != nil {
			t.Fatal(err)
		}
		for name, definition := range given {
			if held[name] != definition {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	if names := unlike(`select`); len(names) != 0 {
		t.Errorf("the database holds others than the renderers give: %q", names)
	}
	const emptied = `create or replace function public.projects_item_claims() returns trigger language plpgsql security definer
		set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$`
	if names := unlike(emptied); !slices.Equal(names, []string{"function projects_item_claims()"}) {
		t.Errorf("control: with that function emptied the comparison names %q", names)
	}
}

func TestTheItemClaimTriggersLockTheirTablesAndNoOther(t *testing.T) {
	t.Parallel()
	for _, file := range []struct{ name, mode, statement string }{
		{"up", "share row exclusive", "create"},
		{"down", "access exclusive", "drop"},
	} {
		t.Run(file.name, func(t *testing.T) {
			t.Parallel()
			held, err := fs.ReadFile(store.Migrations(), "migrations/20261229080705_pull_request_item_claim_triggers."+file.name+".sql")
			if err != nil {
				t.Fatal(err)
			}
			tables := func(named *regexp.Regexp, text string) []string {
				var names []string
				for _, found := range named.FindAllStringSubmatch(text, -1) {
					names = append(names, found[1])
				}
				slices.Sort(names)
				return slices.Compact(names)
			}
			locks, triggers, one := strings.Cut(string(held), "in "+file.mode+" mode nowait;\n")
			if !one || strings.Count(locks, "lock table ") != 1 {
				t.Fatalf("the migration does not begin with one lock of its tables in %s mode", file.mode)
			}
			locked := tables(regexp.MustCompile(`"public"\."(\w+)"`), locks)
			triggered := tables(regexp.MustCompile(`(?m)^`+file.statement+` trigger [^;]*? on public\.(\w+)`), triggers)
			if len(locked) == 0 || !slices.Equal(locked, triggered) {
				t.Errorf("the migration locks %v and %ss triggers on %v, want the same tables", locked, file.statement, triggered)
			}
		})
	}
}
