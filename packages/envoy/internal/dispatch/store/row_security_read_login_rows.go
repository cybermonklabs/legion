//go:build testhooks

package store

import (
	"fmt"
	"strings"
)

// readLoginPostWords lists the columns by which a row that keeps words of a comment or a message names it: by its id, or by a
// kind and an address with the id in it.
var readLoginPostWords = map[string][][2]string{
	"comment_block_texts":  {{"", "comment_id"}},
	"comment_blocks":       {{"", "comment_id"}},
	"embeddings":           {{"kind", "id"}},
	"message_blocks":       {{"", "message_id"}},
	"post_body_history":    {{"", "comment_id"}, {"", "message_id"}},
	"search_text_versions": {{"kind", "id"}},
}

// readLoginNodes lists the columns by which a row names a graph node, by kind and id. A row of graph_nodes names itself.
var readLoginNodes = map[string][][2]string{
	"graph_nodes":        {{"kind", "id"}},
	"graph_tuples":       {{"from_kind", "from_id"}, {"to_kind", "to_id"}},
	"message_block_refs": {{"to_kind", "to_id"}},
	"workflow_tuples":    {{"to_kind", "to_id"}},
	"write_suggestions":  {{"suggested_kind", "suggested_id"}},
}

// readLoginAgents is the column by which each row of a table names an agent by its id, and that the read login keeps.
// The view graph_edges reads the followers of a question.
var readLoginAgents = map[string]string{
	"artifacts":      "session_id",
	"ask_followers":  "session_id",
	"session_titles": "session_id",
}

// readLoginAddresses is the column that holds the address of a row's document or block. The address of a document that
// an agent keeps has the agent's id in it.
var readLoginAddresses = map[string]string{
	"document_blocks": "node_id",
}

// readLoginIssues lists each column by which a row of a table that is judged by its keys names an issue. The stored key of
// the row can come from another item, as for the parent of an issue.
var readLoginIssues = map[string][]string{
	"artifact_reviews":            {"parent_issue_key"},
	"artifacts":                   {"issue_key"},
	"asks":                        {"issue_key"},
	"check_ins":                   {"issue_key"},
	"check_results":               {"issue_key", "check_issue_key"},
	"check_state_serials":         {"issue_key"},
	"check_state_sets":            {"issue_key"},
	"check_states":                {"issue_key"},
	"comment_list_marks":          {"issue_key"},
	"comment_watermarks":          {"issue_key"},
	"comments":                    {"issue_key"},
	"core_outage_items":           {"dispatch_issue"},
	"design_gate_changes":         {"issue"},
	"design_gate_publications":    {"issue"},
	"design_gates":                {"issue"},
	"event_write_ids":             {"issue_key"},
	"events":                      {"issue_key"},
	"handoffs":                    {"issue_key"},
	"issue_component_members":     {"issue_key"},
	"issue_components":            {"issue_key"},
	"issue_external_links":        {"issue_key"},
	"issue_facts":                 {"issue_key", "root_key"},
	"issue_filings":               {"issue_key", "filer_issue", "root_key"},
	"issue_links":                 {"issue_key", "target_key"},
	"issue_role_holder_revisions": {"issue_key"},
	"issue_role_holders":          {"issue_key"},
	"issue_role_session_holders":  {"issue_key"},
	"issue_sessions":              {"issue_key"},
	"issue_task_progress_rules":   {"issue_key"},
	"issues":                      {"parent_key"},
	"legion_current":              {"issue_key"},
	"legion_observations":         {"issue_key"},
	"messages":                    {"issue_key"},
	"near_copy_checks":            {"parent_key", "issue_key"},
	"question_owner_revisions":    {"issue_key"},
	"related_checks":              {"source_issue_key"},
	"search_text_versions":        {"issue_key"},
	"user_issue_state":            {"issue_key"},
	"user_threads":                {"issue_key"},
	"workflow_run_launch_seals":   {"issue_key"},
	"workflow_run_launches":       {"issue_key"},
	"workflow_run_reports":        {"issue_key"},
	"write_suggestions":           {"source_issue_key", "suggested_issue_key"},
}

// readLoginProjects lists each column, beside the stored keys of the row, that holds the key of a project. One whose name
// is a plural holds an array of them.
var readLoginProjects = map[string][]string{
	"agent_sessions":       {"target_project_keys"},
	"artifacts":            {"project_key"},
	"definitions":          {"project"},
	"embeddings":           {"project_key"},
	"events":               {"project_key"},
	"legion_reads":         {"projects"},
	"search_text_versions": {"project_key"},
	"user_threads":         {"project_key"},
	"word_questions":       {"project"},
	"write_suggestions":    {"suggested_project_key"},
}

// readLoginKeyRule leaves out each row that names an issue or a second project that is not public.
func readLoginKeyRule(name string, column func(string) string) string {
	var rule strings.Builder
	for _, project := range readLoginProjects[name] {
		operator := " = any"
		if strings.HasSuffix(project, "s") {
			operator = " <@ "
		}
		fmt.Fprintf(&rule, " and coalesce(%s%s%s, true)", column(project), operator, publicProjects)
	}
	for _, issue := range readLoginIssues[name] {
		fmt.Fprintf(&rule, " and coalesce(substring(%s from '^(.+)-[0-9]+$') = any%s, true)", column(issue), publicProjects)
	}
	return rule.String()
}

// readLoginNodeRule leaves out a node that its author keeps from everybody else, and each row that names a node of a kind
// that an author can keep, an agent of no public project, or a role of a project that is not public. The graph stores a
// lens's finding as a block whose id starts with the lens's, and a reference to it says lens_block. The page of an agent or
// of a role has its id in its own.
func readLoginNodeRule(name string, column func(string) string) string {
	var rule strings.Builder
	if name == "graph_nodes" {
		rule.WriteString(" and " + column("visibility") + " <> 'author'")
	}
	for _, node := range readLoginNodes[name] {
		kind, id := column(node[0]), column(node[1])
		if name != "graph_nodes" {
			fmt.Fprintf(&rule, " and %[1]s <> all (array['constraint', 'interaction', 'lens', 'lens_block', 'risk']) and (%[1]s <> 'block' or %[2]s not like 'lens/%%')", kind, id)
		}
		rule.WriteString(publicAgent("case when " + kind + " = 'session' then " + id + " when " + id + " like 'agent/%' or " + kind + " = 'page' and " + id + " like 'session/%' then split_part(" + id + ", '/', 2) end"))
		fmt.Fprintf(&rule, " and coalesce(upper(substring(case when %s in ('role', 'page') then %s end from '^(?:role/)?legion-([a-z][a-z0-9]{1,9})-.')) = any%s, true)", kind, id, publicProjects)
	}
	return rule.String()
}

func publicAgent(agent string) string {
	return " and (" + agent + " is null or public.dispatch_read_public_agent(" + agent + "))"
}

// readLoginAgentRule leaves out each row that names an agent of no public project.
func readLoginAgentRule(name string, column func(string) string) string {
	var rule string
	if agent := readLoginAgents[name]; agent != "" {
		rule += publicAgent(column(agent))
	}
	if address := readLoginAddresses[name]; address != "" {
		rule += publicAgent("case when " + column(address) + " like 'agent/%' then split_part(" + column(address) + ", '/', 2) end")
	}
	return rule
}

// namesInServerWords finds what a text of Dispatch's own can name: the project of an issue's agent by its role, the
// project of an issue by the issue's key, and an agent or a project by the address of a document that it keeps.
const namesInServerWords = `'\mlegion-([a-z][a-z0-9]{1,9})-|\m([A-Z][A-Z0-9]{1,9})-[0-9]+\M|dispatch://(?:agent/([^/\s]+)|([A-Z][A-Z0-9]{1,9})/)'`

// readLoginPostRule leaves out each comment and message that Dispatch itself wrote and that names an agent or a project
// that is not public: nobody chose to show such a name to the readers of the issue. The merge bot writes for all of them,
// and its comments stay. A row that keeps words of a comment or a message goes with it.
func readLoginPostRule(name string, column func(string) string) string {
	if name == "comments" || name == "messages" {
		return fmt.Sprintf(" and (%[1]s ->> 'kind' is distinct from 'system' or %[1]s ->> 'id' = 'merge-bot' or not exists (select from regexp_matches(%[2]s, %[3]s, 'g') named(words)"+
			" where case when words[3] is null then upper(coalesce(words[1], words[2], words[4])) <> all%[4]s else not public.dispatch_read_public_agent(words[3]) end))",
			column("author"), column("body"), namesInServerWords, publicProjects)
	}
	var rule strings.Builder
	for _, named := range readLoginPostWords[name] {
		id := column(named[1])
		kind := "'" + strings.TrimSuffix(named[1], "_id") + "'"
		if named[0] != "" {
			kind = "substring(" + column(named[0]) + " from '^(comment|message)(?:_block)?$')"
			id = "case when " + kind + " is not null then substring(" + id + " from '[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}')::uuid end"
		}
		fmt.Fprintf(&rule, " and (%[2]s is null or public.dispatch_read_post_shown(%[1]s, %[2]s))", kind, id)
	}
	return rule.String()
}
