package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ruleProjectCounter struct {
	database *store.Store
	names    []string
}

func newRuleProjectCounter(t *testing.T, database *store.Store) *ruleProjectCounter {
	t.Helper()
	counter := &ruleProjectCounter{database: database}
	copiedProjectExec(t, database.Pool, `create sequence public.rp_party_session_inputs`)
	counter.names = wrapRuleProjectCounterFunctions(t, database, func(name string) string {
		sequence := "rp_calls_" + name
		copiedProjectExec(t, database.Pool, "create sequence public."+pgx.Identifier{sequence}.Sanitize())
		record := fmt.Sprintf("perform nextval('public.%s');", sequence)
		if name == "dispatch_party_visible" {
			record += "perform nextval('public.rp_party_session_inputs') from unnest($1) party where party like 'session:%';"
		}
		return record
	})
	return counter
}

func wrapRuleProjectCounterFunctions(t *testing.T, database *store.Store, record func(string) string) []string {
	t.Helper()
	names := []string{"dispatch_viewer_projects", "dispatch_party_visible", "dispatch_session_content_visible", "dispatch_message_visible", "dispatch_message_source_visible", "dispatch_message_party_visible", "dispatch_node_source_visible", "dispatch_result_missing_visible", "dispatch_block_address_visible", "dispatch_event_session_visible", "dispatch_role_visible"}
	for name, kind := range policyFunctionKinds {
		if kind == kindParentProject || kind == kindProjectRule || kind == kindOtherRule {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, name := range names {
		var definition, arguments, result string
		var count int
		var cost float64
		err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(p.oid),pg_get_function_arguments(p.oid),pg_get_function_result(p.oid),p.pronargs,p.procost
			from pg_proc p where p.pronamespace='public'::regnamespace and p.proname=$1 and p.prokind='f'`, name).Scan(&definition, &arguments, &result, &count, &cost)
		if err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		original := "rp_original_" + name
		copiedProjectExec(t, database.Pool, strings.Replace(definition, "public."+name+"(", "public."+original+"(", 1))
		var parameters []string
		for i := range count {
			parameters = append(parameters, "$"+strconv.Itoa(i+1))
		}
		copiedProjectExec(t, database.Pool, fmt.Sprintf(`create or replace function public.%s(%s) returns %s
			language plpgsql stable security definer cost %g set search_path=pg_catalog,public as $counter$
			begin %s return public.%s(%s); end $counter$`,
			name, arguments, result, cost, record(name), original, strings.Join(parameters, ",")))
	}
	return names
}

func (c *ruleProjectCounter) reset(t *testing.T) {
	t.Helper()
	for _, name := range c.names {
		copiedProjectExec(t, c.database.Pool, `select setval($1::regclass,1,false)`, "public.rp_calls_"+name)
	}
	copiedProjectExec(t, c.database.Pool, `select setval('public.rp_party_session_inputs',1,false)`)
}

func (c *ruleProjectCounter) counts(t *testing.T) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, name := range c.names {
		var count int64
		if err := c.database.Pool.QueryRow(t.Context(), "select case when is_called then last_value else 0 end from public."+pgx.Identifier{"rp_calls_" + name}.Sanitize()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		counts[name] = count
	}
	var sessions int64
	if err := c.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from public.rp_party_session_inputs`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	counts["party_session_inputs"] = sessions
	return counts
}

func ruleProjectNoRowCalls(t *testing.T, counts map[string]int64) {
	t.Helper()
	for _, finding := range ruleProjectHeldProjectCalls(counts) {
		t.Error(finding)
	}
}

func ruleProjectHeldProjectCalls(counts map[string]int64) []string {
	var findings []string
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		if name != "dispatch_viewer_projects" && counts[name] != 0 {
			findings = append(findings, fmt.Sprintf("%s called %d times for held projects", name, counts[name]))
		}
	}
	return findings
}

func ruleProjectReadRows(t *testing.T, q store.Queryer, statement string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	defer rows.Close()
	var answer []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		answer = append(answer, string(body))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(answer)
	return answer
}

func ruleProjectAs(t *testing.T, database *store.Store, viewer model.Viewer, run func(context.Context, pgx.Tx)) {
	t.Helper()
	request := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), viewer)
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	run(ctx, tx)
}

func testRuleProjectPolicyCalls(t *testing.T) {
	t.Run("the_viewer_set_runs_once_per_scan", testRuleProjectInitPlanCalls)
	t.Run("each_table_read_whole", testRuleProjectWholeTables)
	t.Run("custom_and_generic_plans", func(t *testing.T) {
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			t.Run(mode, func(t *testing.T) {
				database := storetest.Open(t)
				seedCopiedProjectOwners(t, database)
				copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='ACME'`)
				copiedProjectExec(t, database.Pool, `insert into issue_links(issue_key,target_key,kind) values ('ACME-1','BETA-1','blocked_by')`)
				counter := newRuleProjectCounter(t, database)
				ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
					copiedProjectExec(t, tx, "set local plan_cache_mode="+mode)
					for range 6 {
						counter.reset(t)
						if len(ruleProjectReadRows(t, tx, `select issue_key,target_key from issue_links where issue_key=$1`, "ACME-1")) != 1 {
							t.Fatal("held link missing")
						}
						ruleProjectNoRowCalls(t, counter.counts(t))
					}
				})
			})
		}
	})
	t.Run("the_base_calls_for_each_row", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='ACME'`)
		copiedProjectExec(t, database.Pool, `insert into comments(issue_key,author,body) select 'ACME-1','{}','counted' from generate_series(1,9)`)
		counter := newRuleProjectCounter(t, database)
		for _, control := range []string{"base", "per_row_project"} {
			t.Run(control, func(t *testing.T) {
				ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
					copiedProjectExec(t, tx, `set local role none`)
					copiedProjectExec(t, tx, `drop policy viewer_project on comments`)
					copiedProjectExec(t, tx, `drop policy viewer_project_gate on comments`)
					if control == "per_row_project" {
						copiedProjectExec(t, tx, `alter policy viewer on comments using (public.dispatch_sees_project(rule_project)) with check (public.dispatch_sees_project(rule_project))`)
					}
					copiedProjectExec(t, tx, `set local role dispatch_app`)
					counter.reset(t)
					if got := len(ruleProjectReadRows(t, tx, `select id from comments`)); got != 9 {
						t.Fatalf("rows=%d", got)
					}
					name := "dispatch_issue_or_document_visible"
					if control == "per_row_project" {
						name = "dispatch_sees_project"
					}
					if got := counter.counts(t)[name]; got != 9 {
						t.Fatalf("negative control %s=%d, want 9", name, got)
					}
				})
			})
		}
	})
	t.Run("writes_check_no_function", testRuleProjectWriteCalls)
	t.Run("a_workflow_tuple_with_its_copy_calls_nothing", testRuleProjectWorkflowCalls)
	t.Run("schema_tuples_call_nothing", testRuleProjectSchemaCalls)
	t.Run("non_project_kinds_call", testRuleProjectNonProjectCalls)
	t.Run("rows_without_a_project_call_once_each", testRuleProjectEmptyCalls)
	t.Run("a_link_calls_once_for_each_empty_end", testRuleProjectMixedCallCounts)
	t.Run("held_source_projects_keep_their_non_project_decisions", testRuleProjectSourceCallCounts)
	t.Run("conditional_source_resolver_keeps_the_call_budget", testCopiedSourceResolverCalls)
	t.Run("dispatch_block_address_visible_is_the_base_arm", testRuleProjectBlockAddressCalls)
	t.Run("the_closure_and_the_loader", testRuleProjectClosureCalls)
	t.Run("each_owner_read", testRuleProjectEachOwnerCalls)
	t.Run("correlated_owner_item_matches_keep_one_viewer_set", testRuleProjectCorrelatedOwnerCalls)
}

func testRuleProjectInitPlanCalls(t *testing.T) {
	t.Run("refs_passes_one_cached_set_to_its_block_fallback", testRuleProjectRefInitPlanCalls)
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='ACME'`)
	counter := newRuleProjectCounter(t, database)
	for _, statement := range []string{
		`select issue_key from issue_links`,
		`select l.issue_key from issue_links l join comments c on c.issue_key=l.issue_key`,
		`insert into issue_links(issue_key,target_key,kind) select 'BETA-1','ACME-'||n,'blocked_by' from generate_series(1,$1::int)n`,
		`update issue_links set kind=kind where issue_key in (select issue_key from issue_links order by issue_key limit $1)`,
		`delete from issue_links where issue_key in (select issue_key from issue_links order by issue_key limit $1)`,
		`insert into comment_watermarks(issue_key,seq) select 'ACME-'||n,1 from generate_series(1,$1::int) n on conflict(issue_key) where issue_key is not null do update set seq=excluded.seq`,
	} {
		t.Run(strings.Fields(statement)[0]+"_"+strconv.Itoa(len(statement)), func(t *testing.T) {
			var small int64
			for _, size := range []int{1, 7} {
				ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
					copiedProjectExec(t, tx, `set local role none`)
					copiedProjectExec(t, tx, `insert into issues(key,project_key,number,title,created_by,rank) select 'ACME-'||n,'ACME',n,'probe','{}','a'||n from generate_series(2,8)n on conflict do nothing`)
					copiedProjectExec(t, tx, `insert into issue_links(issue_key,target_key,kind) select 'ACME-'||n,'BETA-1','blocked_by' from generate_series(1,$1::int)n`, size)
					copiedProjectExec(t, tx, `insert into comments(issue_key,author,body) select 'ACME-1','{}','seed' from generate_series(1,8)`)
					copiedProjectExec(t, tx, `set local role dispatch_app`)
					counter.reset(t)
					var args []any
					if strings.Contains(statement, "$1") {
						args = []any{size}
					}
					ruleProjectReadRows(t, tx, statement, args...)
					calls := counter.counts(t)["dispatch_viewer_projects"]
					if calls == 0 {
						t.Fatal("no viewer-set InitPlan ran")
					}
					if size == 1 {
						small = calls
					} else if calls != small {
						t.Fatalf("viewer-set calculations grew from %d to %d", small, calls)
					}
				})
			}
		})
	}
}

func ruleProjectSameRows(t *testing.T, want, got []string) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("rows changed\nbase: %v\ncopy: %v", want, got)
	}
}

func ruleProjectAllowPartyDecisions(t *testing.T, counts map[string]int64, rows int64) {
	t.Helper()
	for _, name := range []string{"dispatch_message_party_visible", "dispatch_message_visible", "dispatch_party_visible"} {
		if counts[name] > rows {
			t.Errorf("%s=%d, want at most %d non-project row decisions", name, counts[name], rows)
		}
		delete(counts, name)
	}
	for _, name := range []string{"dispatch_session_visible", "dispatch_session_content_visible"} {
		if counts[name] > counts["party_session_inputs"] {
			t.Errorf("%s=%d exceeds %d session parties", name, counts[name], counts["party_session_inputs"])
		}
		delete(counts, name)
	}
	delete(counts, "party_session_inputs")
}

func ruleProjectAllowEmptyMessageDecisions(t *testing.T, counts map[string]int64, rows int64) {
	t.Helper()
	for _, name := range []string{"dispatch_message_id_visible", "dispatch_message_row_visible", "dispatch_message_source_visible"} {
		if counts[name] > rows {
			t.Errorf("%s=%d, want at most %d empty-copy decisions", name, counts[name], rows)
		}
		delete(counts, name)
	}
}
