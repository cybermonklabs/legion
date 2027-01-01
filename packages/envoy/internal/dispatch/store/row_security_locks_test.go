//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestEachBusyTableIsATableOfAMigration(t *testing.T) {
	names := slices.Sorted(maps.Keys(withMessages(RowSecurityClasses)))
	for index, busy := range busyTables {
		prefix, begins := strings.CutSuffix(busy, "*")
		if !slices.ContainsFunc(names, func(name string) bool { return name == busy || begins && strings.HasPrefix(name, prefix) }) {
			t.Errorf("busy_tables.txt names %s, which is no table", busy)
		}
		if slices.Contains(busyTables[:index], busy) {
			t.Errorf("busy_tables.txt names %s twice", busy)
		}
	}
	for name, want := range map[string]bool{"events": true, "merge_window_verdicts": true, "merge_windows": false, "people": false} {
		if busyTable(name) != want {
			t.Errorf("%s is busy = %t, want %t", name, !want, want)
		}
	}
}

func TestALockOnEveryTableOpensAFileOfTriggers(t *testing.T) {
	const (
		first  = "create or replace function public.first() returns trigger\nlanguage plpgsql as $$\nbegin\n  return new;\nend\n$$;\nrevoke all on function public.first() from public;\n"
		second = "create or replace function public.second() returns trigger\nlanguage plpgsql as $$\nbegin\n  return new;\nend\n$$;\n"
		onAsks = "create or replace trigger stamp before insert or update of \"issue_key\", \"on\" on public.asks for each row execute function public.first();\n"
		onDocs = "create constraint trigger proof after delete on public.artifacts\n  deferrable initially immediate for each row execute function public.second();\n"
		again  = "create trigger other after insert on public.asks for each row execute function public.second();\n"
		events = "create or replace trigger stamp before insert on public.events for each row execute function public.first();\n"
	)
	const lock = "lock table \"public\".\"events\",\n  \"public\".\"artifacts\",\n  \"public\".\"asks\"\n  in share row exclusive mode nowait;\n"
	const opening = "-- A header.\nset local lock_timeout = '500ms';\n"
	got := triggersAtOnce(opening + first + onAsks + onDocs + second + again + events)
	if want := opening + lock + first + second + onAsks + onDocs + again + events; got != want {
		t.Errorf("triggers behind one lock =\n%s\nwant\n%s", got, want)
	}
	if got := triggersAtOnce(first + second); got != first+second {
		t.Errorf("functions alone changed to\n%s", got)
	}
}

func TestNewFunctionsGoIntoTheFileAhead(t *testing.T) {
	const (
		opening = "-- A header.\n"
		added   = "create or replace function public.added() returns trigger language plpgsql as $$ begin return new; end $$;\nrevoke all on function public.added() from public;\n"
		stood   = "create or replace function public.stood() returns trigger language plpgsql as $$ begin return new; end $$;\nrevoke all on function public.stood() from public;\n"
		altered = "alter function public.reached() security definer;\nalter function public.reached() set search_path = pg_catalog, public, pg_temp;\n"
		last    = "create function public.last(id uuid) returns void language sql as 'select';\ngrant execute on function public.last(uuid) to dispatch_app;\n"
	)
	ahead, rest := functionsAhead(opening+added+altered+stood+last, []string{"stood"})
	if ahead != added+last || rest != opening+altered+stood {
		t.Errorf("the file ahead holds\n%s\nand the next one\n%s", ahead, rest)
	}
}

// TestTheFileAheadOfTheStampsChangesNoFunctionThatStands: a trigger that stands already runs whatever its function is by
// then. The next file holds its locks while it changes the functions that stand, so it makes none.
func TestTheFileAheadOfTheStampsChangesNoFunctionThatStands(t *testing.T) {
	t.Parallel()
	const ahead, stamps = 20261229080210, 20261229080211
	database := openMigratedTestStore(t, migrationBefore(t, ahead))
	functions := func() map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `select p.oid::regprocedure::text, concat_ws(' ', p.oid, p.prosecdef, p.proconfig, p.prosrc)
			from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, form string
		if _, err := pgx.ForEachRow(rows, []any{&name, &form}, func() error { held[name] = form; return nil }); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := functions()
	migrateAbove(t, database, migrationBefore(t, ahead), ahead)
	between := functions()
	for name, form := range before {
		if between[name] != form {
			t.Errorf("migration %d changes %s, which stands already: name it in contentReplacedFunctions", ahead, name)
		}
	}
	if len(between) == len(before) {
		t.Errorf("migration %d makes no function", ahead)
	}
	migrateAbove(t, database, ahead, stamps)
	changed := 0
	for name, form := range functions() {
		switch held, stands := between[name]; {
		case !stands:
			t.Errorf("migration %d makes %s while it holds its locks", stamps, name)
		case held != form:
			changed++
		}
	}
	if changed == 0 {
		t.Errorf("control: migration %d changes no function that stands, so the comparison sees none", stamps)
	}
}

func TestATableStageGivesEachBusyTableAFile(t *testing.T) {
	classes := RowSecurityList{
		"comments": {}, "events": {}, "merge_bot_runs": {}, "quiet_one": {}, "quiet_two": {}, "unchanged": {},
		"a_view": {View: true}, "whole": {}, "a_part": {PartitionOf: "whole"},
	}
	parts := map[string]string{"unchanged": ""}
	for _, name := range []string{"comments", "events", "merge_bot_runs", "quiet_one", "quiet_two", "a_view", "whole", "a_part"} {
		parts[name] = "change " + name + ";\n"
	}
	stage := tableStage{Step: "step", First: "20260101235958", Other: "20260101000000", Wait: "3s", About: "Only %s.", AboutOther: "The rest."}
	migrations, err := classes.tableMigrations(stage, parts)
	if err != nil {
		t.Fatal(err)
	}
	const alone, atOnce = "set local lock_timeout = '3s';\n", "set local lock_timeout = '500ms';\nlock table "
	want := []RowSecurityMigration{
		{Name: "20260101235958_step_merge_bot_runs", Up: "-- Only merge_bot_runs.\n" + alone + "change merge_bot_runs;\n"},
		{Name: "20260101235959_step_comments", Up: "-- Only comments.\n" + alone + "change comments;\n"},
		{Name: "20260102000000_step_events", Up: "-- Only events.\n" + alone + "change events;\n"},
		{Name: "20260102000001_step_a_view", Up: "-- Only a_view.\n" + alone + "change a_view;\n"},
		{Name: "20260102000002_step_whole", Up: "-- Only whole.\n" + atOnce + "\"public\".\"whole\"\n  in access exclusive mode nowait;\nchange a_part;\nchange whole;\n"},
		{Name: "20260101000000_step_other", Up: "-- The rest.\n" + atOnce + "\"public\".\"quiet_one\",\n  \"public\".\"quiet_two\"\n  in access exclusive mode nowait;\nchange quiet_one;\nchange quiet_two;\n"},
	}
	if !slices.Equal(migrations, want) {
		t.Errorf("migrations = %q\nwant %q", migrations, want)
	}
	stage.Other = ""
	if _, err := classes.tableMigrations(stage, parts); err == nil || !strings.Contains(err.Error(), "does not name quiet_one, quiet_two") {
		t.Errorf("a stage without a shared file answered %v, want a refusal of the two tables that need one", err)
	}
}
