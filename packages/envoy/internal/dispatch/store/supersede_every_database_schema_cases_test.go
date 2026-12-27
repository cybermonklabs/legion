package store

import "github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"

func supersedeSchemaCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	add := func(name string, change func(map[string]string, map[string]supersedecases.Entry), want ...string) {
		files, entries := supersedePair()
		change(files, entries)
		cases = append(cases, supersedeCraftedCase{
			name: name, files: files, entries: entries,
			tests: map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()},
			want:  want,
		})
	}
	add("a listed object present on every history is not a leftover", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects = append(entry.Objects, supersedecases.Object{
			Name:      "column public.t.body",
			RemoveSQL: "alter table t drop column if exists body",
			Reason:    "The head does not read this column.",
		})
		entries["0003_new.up.sql"] = entry
	}, "leftover", "column public.t.body", "every history")
	add("a removal cannot also drop body", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects[0].RemoveSQL = "alter table t drop column if exists old; alter table t drop column body"
		entries["0003_new.up.sql"] = entry
	}, "removal", "column public.t.body")
	add("a removal cannot use commented mixed-case CASCADE", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects[0].RemoveSQL = "alter table t drop column if exists old /* the column is unused */ cAsCaDe"
		entries["0003_new.up.sql"] = entry
	}, "removal", "CASCADE", "column public.t.old")
	add("N cannot invent a conditional leftover column", func(files map[string]string, entries map[string]supersedecases.Entry) {
		files["0003_new.up.sql"] += ` do $$begin
			if exists (select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old') then
				alter table t add column invented text;
			end if;
		end$$;`
		entry := entries["0003_new.up.sql"]
		entry.Objects = append(entry.Objects, supersedecases.Object{
			Name:      "column public.t.invented",
			RemoveSQL: "alter table t drop column if exists invented",
			Reason:    "Only the history that applied L holds this column.",
		})
		entries["0003_new.up.sql"] = entry
	}, "leftover", "column public.t.invented", "created or dropped by L")
	add("a listed object absent on every history is not a leftover", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects = append(entry.Objects, supersedecases.Object{
			Name:      "column public.t.absent",
			RemoveSQL: "alter table t drop column if exists absent",
			Reason:    "The head does not read this column.",
		})
		entries["0003_new.up.sql"] = entry
	}, "leftover", "column public.t.absent", "every history")
	add("a listed object name must be unique", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects = append(entry.Objects, entry.Objects[0])
		entries["0003_new.up.sql"] = entry
	}, "duplicate", "column public.t.old")
	add("a removal cannot change another definition", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects[0].RemoveSQL = "alter table t drop column if exists old; alter table t alter column body type varchar(100)"
		entries["0003_new.up.sql"] = entry
	}, "removal", "body")
	add("a removal must name its declared object", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects[0].RemoveSQL = "alter table t drop column if exists body"
		entries["0003_new.up.sql"] = entry
	}, "removal", "column public.t.old", "column public.t.body")
	add("a removal must handle an absent object", func(_ map[string]string, entries map[string]supersedecases.Entry) {
		entry := entries["0003_new.up.sql"]
		entry.Objects[0].RemoveSQL = "alter table t drop column old"
		entries["0003_new.up.sql"] = entry
	}, "removal", "column public.t.old", "absent")
	for _, declared := range []bool{true, false} {
		files := map[string]string{
			"0001_rows.up.sql": "create table t (id text primary key, body text, obsolete text);",
			"0002_drop.up.sql": "alter table t drop column obsolete;",
		}
		files["0003_leave.up.sql"] = supersedeDirective("0002_drop.up.sql", files["0002_drop.up.sql"]) + "select 1;"
		name := "a listed object dropped by mistake is allowed"
		var want []string
		if !declared {
			name = "a listed object dropped by L needs an explicit explanation"
			want = []string{"column public.t.obsolete", "0002_drop.up.sql", "dropped by mistake"}
		}
		cases = append(cases, supersedeCraftedCase{
			name:  name,
			files: files,
			entries: map[string]supersedecases.Entry{"0003_leave.up.sql": {
				Objects: []supersedecases.Object{{
					Name:             "column public.t.obsolete",
					RemoveSQL:        "alter table t drop column if exists obsolete",
					Reason:           "The head does not read it.",
					DroppedByMistake: declared,
				}},
			}},
			tests: map[string]supersedeTest{"0003_leave.up.sql": supersedeSharedTableProof()},
			want:  want,
		})
	}
	return cases
}
