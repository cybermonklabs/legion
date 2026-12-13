package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func ruleProjectCountFixture(t *testing.T, table string) *store.Store {
	t.Helper()
	return ruleProjectProducerFixture(t, table)
}

func testRuleProjectWholeTables(t *testing.T) {
	t.Run("deletion_mark_policy_controls", testDeletionMarkPolicyCalls)
	inventory := openRuleProjectInventory(t)
	tables := make([]string, 0, len(inventory.class))
	for _, table := range inventory.class {
		if _, left := leftOutOfTheClass[table]; !left {
			tables = append(tables, table)
		}
	}
	tables = append(tables, "graph_nodes", "embeddings", "going_requests")
	slices.Sort(tables)
	for _, table := range slices.Compact(tables) {
		t.Run(table, func(t *testing.T) {
			database := ruleProjectCountFixture(t, table)
			counter := newRuleProjectCounter(t, database)
			statement := "select count(*) from public." + pgx.Identifier{table}.Sanitize()
			var total int64
			if err := database.Pool.QueryRow(t.Context(), statement).Scan(&total); err != nil {
				t.Fatal(err)
			}
			if total == 0 {
				t.Fatal("the table has no real row to scan")
			}
			if table == "user_agent_thread_dismissed" {
				var held int64
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from user_agent_thread_dismissed where rule_project is not null or source_rule_project is not null`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if held != 0 {
					t.Fatal("the real user-root dismissal fixture unexpectedly has a project")
				}
			}
			budget := ruleProjectReaderBudget(t, database, table)
			var listed int64
			for _, viewer := range []model.Viewer{{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, {Person: "outsider@example.com", Open: true, AnyPrivate: true}} {
				ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
					counter.reset(t)
					var seen int64
					if err := tx.QueryRow(ctx, statement).Scan(&seen); err != nil {
						t.Fatal(err)
					}
					counts := counter.counts(t)
					ruleProjectCallsWithinBudget(t, table, counts, budget)
					if len(viewer.Sees) > 0 {
						listed = seen
						if seen == 0 {
							t.Fatal("the listed reader saw no seeded row")
						}
					}
					if len(viewer.Sees) == 0 && seen >= listed {
						t.Fatalf("the outsider saw %d rows, listed reader %d: no private target was refused", seen, listed)
					}
				})
			}
		})
	}
}

func testRuleProjectWriteCalls(t *testing.T) {
	for _, table := range copiedProjectChildTables {
		t.Run(table, func(t *testing.T) {
			database := ruleProjectCountFixture(t, table)
			budget := ruleProjectReaderBudget(t, database, table)
			counter := newRuleProjectCounter(t, database)
			name := "public." + pgx.Identifier{table}.Sanitize()
			rows, err := database.Pool.Query(t.Context(), `select a.attname::text,coalesce(a.attnum=any(i.indkey),false),a.attidentity='a'
				from pg_attribute a left join pg_index i on i.indrelid=a.attrelid and i.indisprimary
				where a.attrelid=$1::regclass and a.attnum>0 and not a.attisdropped and a.attgenerated=''
				and not a.attname=any(public.dispatch_rule_project_columns($2)) order by a.attnum`, name, table)
			if err != nil {
				t.Fatal(err)
			}
			var columns, keys []string
			column, overriding := "", ""
			for rows.Next() {
				var field string
				var key, always bool
				if err := rows.Scan(&field, &key, &always); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				if always {
					overriding = " overriding system value"
				}
				quoted := pgx.Identifier{field}.Sanitize()
				columns = append(columns, quoted)
				if key {
					keys = append(keys, quoted)
				} else if column == "" {
					column = quoted
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if column == "" {
				column = columns[0]
			}
			var value string
			held := ""
			if table == "graph_nodes" {
				held = " where (kind in ('issue','artifact','ask','comment','message','block') and project_key is not null) or (kind='result' and rule_project is not null and check_rule_project is not null)"
			}
			viewer := model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}}
			ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
				if err := tx.QueryRow(ctx, "select row_to_json(s)::text from (select "+strings.Join(columns, ",")+" from "+name+held+" order by ctid limit 1)s").Scan(&value); err != nil {
					t.Fatal(err)
				}
			})
			statements := []string{"update " + name + " set " + column + "=" + column + held}
			insert := "insert into " + name + "(" + strings.Join(columns, ",") + ")" + overriding + " select " + strings.Join(columns, ",") + " from jsonb_populate_record(null::" + name + ",$1::jsonb)"
			conflict := ""
			if len(keys) > 0 {
				conflict = "(" + strings.Join(keys, ",") + ")"
			}
			switch table {
			case "comment_watermarks":
				var owner struct {
					IssueKey *string `json:"issue_key"`
				}
				if err := json.Unmarshal([]byte(value), &owner); err != nil {
					t.Fatal(err)
				}
				conflict = "(artifact_id) where artifact_id is not null"
				if owner.IssueKey != nil {
					conflict = "(issue_key) where issue_key is not null"
				}
			case "doc_ask_block_authors":
				conflict = "(artifact_id, public.block_id_key(block_id))"
			case "going_events":
				conflict = "(request_id, sequence)"
			}
			if conflict != "" {
				statements = append(statements, insert+" on conflict "+conflict+" do update set "+column+"=excluded."+column)
			} else {
				statements = append(statements, insert)
			}
			for i, statement := range statements {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
						counter.reset(t)
						var args []any
						if strings.Contains(statement, "$1") {
							args = []any{value}
						}
						tag, err := tx.Exec(ctx, statement, args...)
						if err != nil {
							t.Fatal(err)
						}
						if tag.RowsAffected() == 0 {
							t.Fatal("the write exercised no row")
						}
						counts := counter.counts(t)
						ruleProjectCallsWithinBudget(t, table, counts, ruleProjectCallBudget{decisions: 3 * budget.decisions, projects: 3 * budget.projects})
					})
				})
			}
		})
	}
}

func testRuleProjectWorkflowCalls(t *testing.T) {
	database := ruleProjectCountFixture(t, "workflow_tuples")
	counter := newRuleProjectCounter(t, database)
	ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		if len(ruleProjectReadRows(t, tx, `select from_id,to_id from workflow_tuples`)) == 0 {
			t.Fatal("workflow tuple missing")
		}
		ruleProjectNoRowCalls(t, counter.counts(t))
	})
}

func testRuleProjectSchemaCalls(t *testing.T) {
	database := storetest.Open(t)
	ruleProjectAssertCopiedWrites(t, database, []string{"graph_tuples"})
	budget := ruleProjectReaderBudget(t, database, "graph_tuples")
	if budget.decisions == 0 {
		t.Fatal("the mixed schema corpus has no dynamic end to count")
	}
	const wholeTable = `select from_kind,from_id,to_kind,to_id from graph_tuples`
	const settingsOnly = wholeTable + ` where from_kind in ('supertag','attribute','lens_kind') and to_kind in ('supertag','attribute','lens_kind','value')`
	all := ruleProjectReadRows(t, database.Pool, wholeTable)
	settings := ruleProjectReadRows(t, database.Pool, settingsOnly)
	if len(settings) == 0 {
		t.Fatal("the intrinsic settings-only tuple subset is empty")
	}
	counter := newRuleProjectCounter(t, database)
	viewer := model.Viewer{Open: false, AnyPrivate: true, Person: "reader@example.com"}
	t.Run("whole_table", func(t *testing.T) {
		ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
			counter.reset(t)
			got := ruleProjectReadRows(t, tx, wholeTable)
			counts := counter.counts(t)
			ruleProjectSameRows(t, all, got)
			ruleProjectCallsWithinBudget(t, "graph_tuples", counts, budget)
			for name, calls := range counts {
				var want int64
				switch name {
				case "dispatch_viewer_projects":
					continue
				case "dispatch_tuple_end_visible", "dispatch_node_visible":
					want = budget.decisions
				}
				if calls != want {
					t.Errorf("%s=%d, want %d for the mixed schema corpus", name, calls, want)
				}
			}
		})
	})
	t.Run("intrinsic_settings_only", func(t *testing.T) {
		ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
			counter.reset(t)
			got := ruleProjectReadRows(t, tx, settingsOnly)
			counts := counter.counts(t)
			ruleProjectSameRows(t, settings, got)
			ruleProjectNoRowCalls(t, counts)
		})
	})
}

func testRuleProjectNonProjectCalls(t *testing.T) {
	database := storetest.Open(t)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event) values ('person','reader@example.com','person','public','live',now(),'{}',0)`)
	counter := newRuleProjectCounter(t, database)
	ruleProjectAs(t, database, model.Viewer{Person: "reader@example.com", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		if len(ruleProjectReadRows(t, tx, `select id from graph_nodes where kind='person' and id='reader@example.com'`)) != 1 {
			t.Fatal("person node missing")
		}
		if got := counter.counts(t)["dispatch_node_visible"]; got != 1 {
			t.Fatalf("person decision calls=%d, want 1", got)
		}
	})
}

func testRuleProjectEmptyCalls(t *testing.T) {
	database := ruleProjectCountFixture(t, "comments")
	copiedProjectExec(t, database.Pool, `alter table comments disable trigger user`)
	copiedProjectExec(t, database.Pool, `update comments set rule_project=null`)
	copiedProjectExec(t, database.Pool, `alter table comments enable trigger user`)
	counter := newRuleProjectCounter(t, database)
	var all int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		rows := ruleProjectReadRows(t, tx, `select id from comments`)
		if len(rows) == 0 {
			t.Fatal("empty-copy fallback hid the comment")
		}
		if got := counter.counts(t)["dispatch_issue_or_document_visible"]; got != all {
			t.Fatalf("empty rows=%d, fallback calls=%d", all, got)
		}
	})
}
