package main

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An added migration changes no object of another owner, and a statement whose
// reach the check cannot read is refused, as TRUNCATE CASCADE is. Inheritance
// makes another owner's table the parent of a new child, whose rows that
// owner's reads, updates and deletes then reach. A CASCADE drops the objects
// that depend on its target, other owners' columns, constraints and tables
// among them. DROP OWNED and REASSIGN OWNED reach every object the role owns.
// An index maintenance function changes the index it names, and a publication
// publishes the changes of each table it names. PostgreSQL runs a domain's
// check wherever it makes a value of the domain, and a type's own functions
// wherever it makes a value of the type: an added migration creates and alters
// no domain and uses none, information_schema's among them, which every
// database holds, through a type built on one too, a view's row type, a
// column's %TYPE and a relation's %ROWTYPE among them; it creates no base type
// nor the shell one completes, and no range type that names a CANONICAL or
// SUBTYPE_DIFF function. An enum, a composite type, a range type with neither
// function and a table's row type of plain fields pass.
func TestAnAddedMigrationReachesNoOtherOwnersObject(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql string
		refusal   []string // Words the one refusal holds, in any case; none means the migration passes.
	}{
		{"child of a foreign table", `create table scratch () inherits (events);`, []string{`"events"`, `"platform"`}},
		{"foreign parent added to an own table", `create table scratch (id int); alter table scratch inherit events;`, []string{`"events"`, `"platform"`}},
		{"child of an own table", `create table scratch_parent (id int); create table scratch () inherits (scratch_parent);`, nil},
		{"drop schema cascade", `drop schema public cascade;`, []string{"cascade"}},
		{"drop extension cascade", `drop extension if exists vector cascade;`, []string{"cascade"}},
		{"drop own constraint cascade", `alter table issues drop constraint issues_pkey cascade;`, []string{"cascade"}},
		{"drop own constraint", `alter table issues add constraint scratch_unique unique (title); alter table issues drop constraint scratch_unique;`, nil},
		{"drop everything the role owns", `drop owned by current_user;`, []string{"owned"}},
		{"reassign everything the role owns", `reassign owned by current_user to postgres;`, []string{"owned"}},
		{"summarize a foreign index", `select brin_summarize_new_values('events_person_words_destinations');`, []string{`"events_person_words_destinations"`, `"platform"`}},
		{"desummarize a foreign index", `select brin_desummarize_range('events_person_words_destinations', 0);`, []string{`"events_person_words_destinations"`, `"platform"`}},
		{"publish a foreign table", `create publication scratch for table events;`, []string{`"events"`}},
		{"create a domain", `create domain public.issues_positive as int check (value > 0);`, []string{`create domain "issues_positive"`, "uses no domain"}},
		{"add a constraint to a domain every database holds", `alter domain information_schema.cardinal_number add constraint issues_small check (value < 10);`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"validate a constraint of a domain every database holds", `alter domain information_schema.cardinal_number validate constraint cardinal_number_domain_check;`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"rename a domain every database holds", `alter domain information_schema.cardinal_number rename to issues_number;`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"rename a domain constraint", `alter domain information_schema.cardinal_number rename constraint cardinal_number_domain_check to issues_number_check;`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"move a domain to another schema", `alter domain information_schema.cardinal_number set schema public;`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"change a domain's owner", `alter domain information_schema.cardinal_number owner to current_user;`, []string{`alter domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"cast to a domain", `select 1::information_schema.cardinal_number;`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a column of a domain", `create table public.issues_x (n information_schema.cardinal_number);`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a function whose result is a domain", `create function public.issues_f() returns information_schema.cardinal_number language sql as $$ select 1 $$;`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a function whose argument is a domain", `create function public.issues_g(n information_schema.cardinal_number) returns int language sql as $$ select 1 $$;`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a PL/pgSQL block that declares a variable of a domain", `do $$ declare n information_schema.cardinal_number; begin null; end $$;`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a column of an array of a domain", `create table public.issues_y (n information_schema.cardinal_number[]);`, []string{`use domain "information_schema.cardinal_number"`, "uses no domain"}},
		{"a column of a view's row type with fields of domains", `create table public.issues_z (r information_schema.tables);`, []string{`use domain "information_schema.sql_identifier" through type "information_schema.tables"`, "uses no domain"}},
		{"a PL/pgSQL variable of a view column's %TYPE", `do $$ declare v information_schema.tables.table_name%TYPE; begin null; end $$;`, []string{`use domain "information_schema.sql_identifier"`, "uses no domain"}},
		{"a PL/pgSQL variable of a view's %ROWTYPE", `do $$ declare r information_schema.tables%ROWTYPE; begin null; end $$;`, []string{`use domain "information_schema.sql_identifier" through type "information_schema.tables"`, "uses no domain"}},
		{"a function whose argument is a view column's %TYPE", `create function public.issues_h(n information_schema.tables.table_name%TYPE) returns int language sql as $$ select 1 $$;`, []string{`use domain "information_schema.sql_identifier"`, "uses no domain"}},
		{"a column of a table's row type of plain fields", `create table public.issues_w (r public.issues);`, nil},
		{"a PL/pgSQL variable of a table column's %TYPE", `do $$ declare v public.issues.key%TYPE; begin null; end $$;`, nil},
		{"a shell type", `create type public.issues_shell;`, []string{`create shell type "issues_shell"`, "creates no base type"}},
		{"a base type", `create type public.issues_base (input = int4in, output = int4out);`, []string{`create base type "issues_base"`, "creates no base type"}},
		{"a range type with a canonical function", `create type public.issues_range as range (subtype = int8, canonical = int8range_canonical);`, []string{`range type "issues_range" with a canonical function`}},
		{"a range type with a subtype difference function", `create type public.issues_range as range (subtype = int8, subtype_diff = int8range_subdiff);`, []string{`range type "issues_range" with a subtype_diff function`}},
		{"an enum type", `create type public.issues_state as enum ('a', 'b');`, nil},
		{"a composite type", `create type public.issues_pair as (a int, b text);`, nil},
		{"a range type with neither function", `create type public.issues_span as range (subtype = int8);`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			migrations := loadTestMigrations(t, map[string]string{testFile: "-- owner: issues\n" + row.sql})
			result := checkAddedMigrations(t.Context(), testDir, history, migrations, records, records, treeBaselines, nil)
			if len(row.refusal) == 0 {
				if len(result.refusals) != 0 {
					t.Fatalf("refusals = %v, want %s accepted", result.refusals, testFile)
				}
				return
			}
			if len(result.refusals) != 1 || !strings.Contains(result.refusals[0].Error(), testFile+":") {
				t.Fatalf("refusals = %v, want one refusal naming %s", result.refusals, testFile)
			}
			text := strings.ToLower(result.refusals[0].Error())
			for _, word := range row.refusal {
				if !strings.Contains(text, strings.ToLower(word)) {
					t.Errorf("refusal %q does not say %s", result.refusals[0], word)
				}
			}
		})
	}
}
