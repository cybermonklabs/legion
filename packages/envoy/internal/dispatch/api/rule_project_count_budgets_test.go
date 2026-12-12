package api

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ruleProjectCallBudget struct{ decisions, projects int64 }

func ruleProjectReaderBudget(t *testing.T, database *store.Store, table string) ruleProjectCallBudget {
	t.Helper()
	var columns []string
	if err := database.Pool.QueryRow(t.Context(), `select dispatch_rule_project_columns($1)`, table).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	primary := "rule_project"
	if table == "embeddings" {
		primary = "project_key"
		columns = []string{primary}
	}
	if table == "going_requests" {
		primary = "nullif(project,'')"
		columns = []string{primary}
	}
	if table == "workflow_tuples" {
		primary = "from_rule_project"
		columns = []string{primary}
	}
	var missing []string
	for _, column := range columns {
		missing = append(missing, column+" is null")
	}
	project := "case when " + strings.Join(missing, " and ") + " then 1 else 0 end"
	decision := "case when " + primary + " is null then 1 else 0 end"
	switch table {
	case "messages":
		project = "case when rule_project is null and (issue_key is not null or source_project is null) then 1 else 0 end"
	case "issue_links":
		decision = "(case when rule_project is null then 1 else 0 end)+(case when target_rule_project is null then 1 else 0 end)"
		project = decision
	case "priority_tuples":
		decision = "(case when from_kind='issue' and from_rule_project is null then 1 else 0 end)+(case when to_kind='issue' and to_rule_project is null then 1 else 0 end)"
		project = decision
	case "graph_tuples":
		var ends, projects []string
		for _, side := range []string{"from", "to"} {
			settings := side + "_kind in ('supertag','attribute','lens_kind')"
			if side == "to" {
				settings += " or to_kind='value'"
			}
			ends = append(ends, "case when "+settings+" then 0 when "+side+"_kind='result' then case when "+side+"_rule_project is null or "+side+"_check_rule_project is null then 1 else 0 end when "+side+"_rule_project is not null then 0 else 1 end")
			projects = append(projects, "case when "+settings+" then 0 when "+side+"_kind='result' then (case when "+side+"_rule_project is null then 1 else 0 end)+(case when "+side+"_check_rule_project is null then 1 else 0 end) when "+side+"_rule_project is null and "+side+"_source_rule_project is null then 1 else 0 end")
		}
		decision = "(" + strings.Join(ends, ") + (") + ")"
		project = "(" + strings.Join(projects, ") + (") + ")"
	case "refs":
		decision = "(case when from_kind not in ('artifact','ask','comment','message') or from_rule_project is not null then 0 else 1 end)+(case when to_kind not in ('issue','artifact','ask','comment','message','block','component','comment_block','ask_block','message_block','result') then 0 when to_kind='result' then case when to_rule_project is null or to_check_rule_project is null then 1 else 0 end when to_rule_project is not null then 0 else 1 end)"
		project = "(case when from_kind in ('artifact','ask','comment','message') and from_rule_project is null and from_source_rule_project is null then 1 else 0 end)+(case when to_kind='result' then (case when to_rule_project is null then 1 else 0 end)+(case when to_check_rule_project is null then 1 else 0 end) when to_kind in ('issue','artifact','ask','comment','message','block','component','comment_block','ask_block','message_block') and to_rule_project is null and to_source_rule_project is null then 1 else 0 end)"
	case "pull_request_attribution_moves":
		project = "(case when from_key is not null and from_rule_project is null then 1 else 0 end)+(case when to_key is not null and to_rule_project is null then 1 else 0 end)"
		decision = "case when from_key is null and to_key is null then 1 else " + project + " end"
	case "graph_nodes":
		decision = "case when kind in ('supertag','attribute','lens_kind','component') then 0 when kind in ('issue','artifact','ask','comment','message','block','lens','risk','constraint','interaction') and project_key is not null then 0 when kind='interaction' and project_key is null then 0 when kind='constraint' and project_key is null and parties is null then 0 when kind='result' and rule_project is not null and check_rule_project is not null then 0 when kind in ('ask_block','comment_block','message_block') and rule_project is not null then 0 else 1 end"
		project = "case when kind='result' then (case when rule_project is null then 1 else 0 end)+(case when check_rule_project is null then 1 else 0 end) when kind='message' and project_key is null and source_rule_project is null then 1 when kind in ('ask_block','comment_block','message_block') and rule_project is null and source_rule_project is null then 1 else 0 end"
	}
	var budget ruleProjectCallBudget
	statement := "select coalesce(sum(" + decision + "),0),coalesce(sum(" + project + "),0) from public." + pgx.Identifier{table}.Sanitize()
	if err := database.Pool.QueryRow(t.Context(), statement).Scan(&budget.decisions, &budget.projects); err != nil {
		t.Fatal(err)
	}
	return budget
}

func ruleProjectCallsWithinBudget(t *testing.T, table string, counts map[string]int64, budget ruleProjectCallBudget) {
	t.Helper()
	if budget.decisions == 0 && budget.projects == 0 {
		ruleProjectNoRowCalls(t, counts)
		return
	}
	if table != "embeddings" && counts["dispatch_sees_project"] != 0 {
		t.Errorf("%s: dispatch_sees_project=%d, want 0 for held-project corpus", table, counts["dispatch_sees_project"])
	}
	if counts["dispatch_sees_project"] > budget.projects {
		t.Errorf("%s: dispatch_sees_project=%d exceeds %d empty required project copies", table, counts["dispatch_sees_project"], budget.projects)
	}
	if counts["dispatch_issue_visible"] > budget.projects {
		t.Errorf("%s: dispatch_issue_visible=%d exceeds %d empty required project copies", table, counts["dispatch_issue_visible"], budget.projects)
	}
	sessionBound := budget.decisions + counts["party_session_inputs"]
	for _, name := range []string{"dispatch_session_visible", "dispatch_session_content_visible"} {
		if counts[name] > sessionBound {
			t.Errorf("%s: %s=%d exceeds %d eligible session checks", table, name, counts[name], sessionBound)
		}
	}
	for _, name := range []string{"dispatch_artifact_visible", "dispatch_artifact_row_visible", "dispatch_issue_or_document_visible", "dispatch_ask_visible", "dispatch_comment_visible", "dispatch_message_id_visible", "dispatch_message_row_visible", "dispatch_message_visible", "dispatch_message_source_visible", "dispatch_message_party_visible", "dispatch_node_source_visible", "dispatch_result_missing_visible", "dispatch_event_visible", "dispatch_event_row_visible", "dispatch_event_session_visible", "dispatch_going_request_visible", "dispatch_going_request_id_visible", "dispatch_embedding_visible", "dispatch_embedding_window_visible", "dispatch_node_visible", "dispatch_tuple_end_visible", "dispatch_ref_from_visible", "dispatch_ref_to_visible", "dispatch_block_address_visible", "dispatch_workflow_node_visible", "dispatch_workflow_tuple_visible", "dispatch_check_result_visible", "dispatch_issue_or_repo_visible", "dispatch_pull_request_visible", "dispatch_repo_visible", "dispatch_role_visible", "dispatch_party_visible"} {
		if counts[name] > budget.decisions {
			t.Errorf("%s: %s=%d exceeds %d empty/non-project row or end decisions", table, name, counts[name], budget.decisions)
		}
	}
	if table == "refs" && counts["dispatch_ref_visible"] != 0 {
		t.Error("refs evaluated the whole-row rule after its end decisions")
	}
	if table == "priority_tuples" && counts["dispatch_priority_tuple_visible"] != 0 {
		t.Error("priority tuples evaluated the whole-row rule after its end decisions")
	}
	t.Logf("%s: empty/non-project decisions=%d empty required projects=%d calls=%v", table, budget.decisions, budget.projects, counts)
}
