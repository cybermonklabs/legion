#!/usr/bin/env bash
# people-lostnext-plan.sh: the statement that records a session's use, with the condition named once and as it was: its plans and its answers
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cat > packages/envoy/internal/dispatch/store/session_use_plan_once_test.go <<'GO'
package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPlanOfTheSessionUseOnce(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	old := recordSessionUse
	for _, part := range [][2]string{
		{`case when excluded.used_without_list_by <> '{}'`, `case when cardinality($4::text[]) = 0 and not $6::boolean`},
		{`held.used_without_list_by || excluded.used_without_list_by`, `held.used_without_list_by || $2::text`},
		{`or excluded.used_without_list_by <> '{}' and`, `or cardinality($4::text[]) = 0 and not $6::boolean and`},
		{`held.used_without_list_by @> excluded.used_without_list_by`, `held.used_without_list_by @> array[$2::text]`},
	} {
		if strings.Count(old, part[0]) != 1 {
			t.Fatalf("the statement holds %q %d times", part[0], strings.Count(old, part[0]))
		}
		old = strings.Replace(old, part[0], part[1], 1)
	}
	statements := map[string]string{"new": recordSessionUse, "old": old}
	ctx := t.Context()
	in := func(run func(tx pgx.Tx)) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		run(tx)
	}
	exec := func(tx pgx.Tx, sql string, args ...any) {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, name := range []string{"old", "new"} {
			in(func(tx pgx.Tx) {
				exec(tx, `insert into agent_sessions (id) values ('known')`)
				exec(tx, `set local plan_cache_mode = `+mode)
				exec(tx, `prepare once_`+name+` (text, text, text, text[], boolean, boolean) as `+statements[name])
				rows, err := tx.Query(ctx, `explain (costs off) execute once_`+name+`('known', 'dave', '', '{}', true, false)`, pgx.QueryExecModeSimpleProtocol)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				for _, line := range lines {
					fmt.Printf("PLAN|%s|%s|%s\n", mode, name, line)
				}
				exec(tx, `deallocate once_`+name)
			})
		}
	}
	answers := 0
	for _, before := range []string{
		``, `insert into agent_sessions (id) values ('s')`,
		`insert into agent_sessions (id, person, used_without_list_by) values ('s', 'dave', '{}')`,
		`insert into agent_sessions (id, person, used_without_list_by) values ('s', 'dave', '{dave}')`,
		`insert into agent_sessions (id, person, used_without_list_by, target_project_keys) values ('s', 'erin', '{"",erin}', '{SEEDA}')`,
	} {
		for _, person := range []string{"dave", "erin", ""} {
			for _, projects := range [][]string{{}, {"SEEDA"}, {"SEEDA", "SEEDB"}} {
				for bits := range 8 {
					lost, broker, project := bits&1 != 0, bits&2 != 0, ""
					if bits&4 != 0 {
						project = "SEEDA"
					}
					told := map[string]string{}
					for name, statement := range statements {
						in(func(tx pgx.Tx) {
							if before != "" {
								exec(tx, before)
							}
							var settled bool
							if err := tx.QueryRow(ctx, statement, "s", person, project, projects, broker, lost).Scan(&settled); err != nil {
								t.Fatal(err)
							}
							var row string
							if err := tx.QueryRow(ctx, `select (to_jsonb(s) - 'first_at')::text from agent_sessions s where id = 's'`).Scan(&row); err != nil {
								t.Fatal(err)
							}
							told[name] = fmt.Sprint(settled, " ", row)
						})
					}
					if answers++; told["old"] != told["new"] {
						t.Errorf("%q then %q %v lost %t broker %t project %q:\n old %s\n new %s", before, person, projects, lost, broker, project, told["old"], told["new"])
					}
				}
			}
		}
	}
	fmt.Printf("ANSWERS|%d uses, each by both statements\n", answers)
}
GO
cd packages/envoy && go test -count=1 -v -run '^TestPlanOfTheSessionUseOnce$' ./internal/dispatch/store 2>&1 | grep -a '^PLAN\|^ANSWERS\|^ok\|FAIL\|_test.go\|^ old\|^ new\|^#' | cut -c1-400; rc=${PIPESTATUS[0]}
rm internal/dispatch/store/session_use_plan_once_test.go; exit "$rc"
