package store

import (
	"maps"
	"slices"
	"testing"
)

const ciObjects = `
	select 'function ' || p.oid::regprocedure::text, pg_get_functiondef(p.oid) || coalesce(p.proacl::text, '')
	from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and p.proname ~ '^ci_'
	union all
	select 'view ' || c.relname, concat_ws(E'\n', c.reloptions::text, c.relacl::text, pg_get_viewdef(c.oid))
	from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'v' and c.relname ~ '^ci_'
	union all
	select 'trigger ' || t.tgname || ' on ' || t.tgrelid::regclass, pg_get_triggerdef(t.oid)
	from pg_trigger t where not t.tgisinternal and t.tgrelid::regclass::text ~ '^ci_'
	union all
	select 'column ' || table_name || '.' || column_name, concat_ws(' ', data_type, is_nullable, column_default)
	from information_schema.columns where table_schema = 'public' and table_name ~ '^ci_'
	union all
	select 'index ' || indexname, indexdef from pg_indexes where schemaname = 'public' and tablename ~ '^ci_'`

// Two changes of the CI record each wrote functions and views of the other, and a database can have run
// the files of either one first. Whichever it was, it ends with the objects of a new database, also where
// it ran the earlier text of ci_receipt_settlements, which left ci_receipt_uncovered without its option.
// The files that build on both stay out: ci_held_heads writes ci_receipt_uncovered again, with the option.
// Mutant: ci_status_gap_rules leaves out ci_window_evidence_current or the option of ci_receipt_uncovered
// (an order ends with the object of one change alone; fails).
func TestEachOrderOfTheTwoCIGapChangesEndsWithTheSameObjects(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cover := []string{"20261228151437_ci_lane_gap_cover.up.sql", "20261228151438_ci_receipt_debts_earlier_claims.up.sql",
		"20261230065626_ci_receipt_settlements.up.sql"}
	proof := []string{"20261230040353_ci_receipt_claim_lease.up.sql", "20261230040354_ci_repair_outbox.up.sql",
		"20261230050800_ci_status_gap_proof.up.sql", "20261230052500_ci_repair_passes.up.sql", "20261230123000_ci_repair_gap_reads.up.sql"}
	joined := []string{"20261231034500_ci_status_gap_rules.up.sql"}
	all := slices.Concat(cover, proof, joined)
	later := []string{"20261231120000_ci_held_heads.up.sql", "20261231120001_ci_check_runs_other_apps.up.sql",
		"20261231120002_ci_check_runs_head_suite_created.up.sql"}
	templates := previousReleaseTemplates(t, slices.Concat(all, later))
	admin := adminDatabaseURL(t)
	before := templates.migrations(t)
	template := templates.template(t, admin, before[len(before)-1].Version)
	objects := func(groups ...[]string) map[string]string {
		t.Helper()
		store := openTemplateCopy(t, admin, template)
		for _, group := range groups {
			if slices.Equal(group, joined) {
				if _, err := store.Pool.Exec(ctx, `alter view ci_receipt_uncovered reset (security_invoker)`); err != nil {
					t.Fatal(err)
				}
			}
			set := embeddedSet(t, group)
			for _, migration := range set {
				if err := applyForTemplate(store, ctx, set, migration); err != nil {
					t.Fatalf("apply %s: %v", migration.Name, err)
				}
			}
		}
		rows, err := store.Pool.Query(ctx, ciObjects)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		held := map[string]string{}
		for rows.Next() {
			var name, definition string
			if err := rows.Scan(&name, &definition); err != nil {
				t.Fatal(err)
			}
			held[name] = definition
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return held
	}
	want := objects(all)
	for _, name := range []string{"view ci_repair_needs", "view ci_receipt_uncovered", "function ci_window_evidence_current(text,text,jsonb)",
		"function ci_status_gap_proved_at(ci_commit_statuses,boolean)"} {
		if want[name] == "" {
			t.Fatalf("control: a new database holds no %s", name)
		}
	}
	for order, groups := range map[string][][]string{
		"the covered gaps first": {cover, proof, joined},
		"the proof first":        {proof, cover, joined},
	} {
		got := objects(groups...)
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if got[name] != want[name] {
				t.Errorf("with %s, %s is\n%s\nwant\n%s", order, name, got[name], want[name])
			}
		}
		for name := range got {
			if _, ok := want[name]; !ok {
				t.Errorf("with %s the database holds %s, which a new one does not", order, name)
			}
		}
	}
}
