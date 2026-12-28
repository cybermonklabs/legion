package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// readerOpenValues says what the JSON and binary columns hold that the read login keeps. ReadLoginNamesSQL closes every
// other one, so such a column that a migration adds is closed until somebody has found that no actor, no stored event, no
// stored frame and no key of another project stands in it. The bytes of a live document are closed: a mark in them says
// who made a comment or a suggestion.
var readerOpenValues = map[string]string{
	"architecture_snapshots.files":                     "the paths of a repository's architecture notes",
	"artifact_version_forms.delta":                     "a document's changed text",
	"artifact_version_forms.task_run_starts":           "where a document's tasks start",
	"artifact_version_forms.text_sha256":               "a hash",
	"artifact_versions.content":                        "a file that somebody uploaded",
	"ask_rewrites.calls":                               "a model's calls and their cost",
	"ask_rewrites.original":                            "a question's words before its rewrite",
	"asks.anchor":                                      "a place in a document, which graph_edges reads",
	"asks.options":                                     "the answers that a question offers",
	"ci_check_maps.apps":                               "GitHub apps",
	"ci_check_maps.entries":                            "CI checks",
	"ci_check_maps.workflows":                          "CI workflows",
	"ci_lane_controls.control":                         "a setting of the CI intake",
	"comments.anchor":                                  "a place in a document, which graph_edges reads",
	"comments.suggestion":                              "a proposed text and whether it was taken",
	"dashboard_assets.content":                         "a file of the dashboard",
	"dashboard_assets.sha256":                          "a hash",
	"definitions.calls":                                "a model's calls and their cost",
	"definitions.definitions":                          "words and what they mean",
	"definitions.draft":                                "an unfinished definition",
	"delivery_runs.jobs_final_digest":                  "a hash",
	"graph_nodes.attributes":                           "a node's own words and settings; the login reads no node of a hidden agent",
	"issue_facts.bars":                                 "an issue's hours by phase",
	"issue_facts.growth":                               "counts of an issue's tree",
	"issue_facts.hours_by_phase":                       "hours",
	"issue_facts.idle_by_role":                         "hours",
	"merge_window_decisions.holders":                   "pull requests",
	"merge_window_events.holders":                      "pull requests",
	"merge_window_readiness_check_runs.witness":        "CI runs",
	"merge_window_readiness_policy_fences.witness":     "rules of a repository",
	"merge_window_repositories.required_check_apps":    "GitHub apps",
	"priority_nodes.attributes":                        "a priority's own words and settings",
	"pull_request_event_window_checks.settlement":      "CI runs",
	"pull_request_window_checks.settlement":            "CI runs",
	"pull_request_window_facts.approval_history":       "GitHub reviews",
	"pull_request_window_facts.github_readiness":       "CI results",
	"pull_request_window_facts.github_readiness_fence": "rules of a repository",
	"pull_request_window_facts.unread_causes":          "reasons",
	"user_issue_state.dismissed":                       "what a person took from their Inbox",
}

// readerAgentName matches the names under which a plain column holds an agent in every table.
const readerAgentName = `(^|_)sessions?(_id)?$|^actor_id$|^target$`

// readerKeyName matches the names under which a plain column holds the key of a project, or of an issue, which begins
// with its project's.
const readerKeyName = `(^|_)(projects?|issues?)(_keys?)?$|(^|_)(parent|root|target|from|to)_key$|(^|_)(branch|commit|only|title|trailer)_keys$`

// readerKeyColumns are the plain columns under other names in which the key of another issue or project can stand. The
// role of an issue's agent has the issue's key in its name, and anybody can write to a role. A CI run that Dispatch
// refuses to read can be of a repository of many projects, and the reason names each.
var readerKeyColumns = []string{
	"core_outage_effects.last_error",
	"core_outage_effects.subject",
	"embedding_issue_sources.source",
	"issue_resolved.component_owner",
	"issue_role_session_holders.claim",
	"kept_delivery_expiries.role",
	"messages.undelivered_role",
	"outbox_role_copy_expiries.role",
	"outbox_role_undelivered_notes.role",
	"spec_check_run_reads.reason",
}

// readerWordColumns are the columns that hold words of a comment or a message and do not say of which one, so that no rule
// can leave out the words of a post that the read login does not see.
var readerWordColumns = []string{
	"comments.replies_to_quote",
	"meaning_vectors.embedding",
	"meaning_vectors.embedding_prefix",
	"messages.replies_to_quote",
	"search_term_stats.lexeme",
}

// readerPostWords lists the columns by which a row that keeps words of a comment or a message names it: by its id, or by a
// kind and an address with the id in it.
var readerPostWords = map[string][][2]string{
	"comment_block_texts":  {{"", "comment_id"}},
	"comment_blocks":       {{"", "comment_id"}},
	"embeddings":           {{"kind", "id"}},
	"message_blocks":       {{"", "message_id"}},
	"post_body_history":    {{"", "comment_id"}, {"", "message_id"}},
	"refs":                 {{"from_kind", "from_id"}},
	"search_term_queue":    {{"kind", "item_id"}},
	"search_text_versions": {{"kind", "id"}},
}

// readerAgentColumns are the plain columns under other names in which an agent can stand: by its id, by an address or a
// topic with the id in it, or in a text of the server that names it.
var readerAgentColumns = []string{
	"backlink_counts.keys",
	"comment_deliveries.error",
	"comment_deliveries.resolve_error",
	"comment_fallback_copies.destination",
	"definitions.writer",
	"delivery_intents.addressee",
	"delivery_intents.dedupe_id",
	"delivery_intents.event_owner",
	"delivery_intents.last_error",
	"events.owed_keys",
	"events.publish_error",
	"events.published_destinations",
	"going_runs.caller_id",
	"graph_nodes.parties",
	"issues.route",
	"legion_event_parts.events",
	"message_deliveries.error",
	"outbox_role_copy_expiries.dedupe_key",
	"outbox_role_undelivered_notes.item_ref",
	"request_keys.path",
	"search_opened_hits.maker_key",
	"search_records.caller_id",
	"search_records.maker_key",
	"writing_check_events.detail",
}

// readerNamedAgents is the column by which each row of a table names an agent by its id, and that the read login keeps.
// The view graph_edges reads the followers of a question.
var readerNamedAgents = map[string]string{
	"artifacts":      "session_id",
	"ask_followers":  "session_id",
	"session_titles": "session_id",
}

// readerNamedAddresses is the column that holds the address of a row's document or block. The address of a document that
// an agent keeps has the agent's id in it.
var readerNamedAddresses = map[string]string{
	"block_refs":      "from_node",
	"document_blocks": "node_id",
}

// readerNamedIssues lists the columns by which a row names an issue that its stored keys do not come from, and that the
// read login keeps. The parent of an issue can be in another project.
var readerNamedIssues = map[string][]string{
	"comment_list_marks":   {"issue_key"},
	"core_outage_items":    {"dispatch_issue"},
	"events":               {"issue_key"},
	"issue_resolved":       {"priority_source"},
	"issues":               {"parent_key"},
	"legion_current":       {"issue_key"},
	"legion_observations":  {"issue_key"},
	"near_copy_checks":     {"issue_key", "parent_key"},
	"search_term_queue":    {"issue_key"},
	"search_text_versions": {"issue_key"},
	"user_threads":         {"issue_key"},
}

// agentOwned says whether each row of the table belongs to the agent that it names, so that the row is in that agent's
// project or in none.
func (t RowSecurityTable) agentOwned() bool {
	return len(t.Parents) > 0 && !t.Writer && !t.HasTargets() &&
		!slices.ContainsFunc(t.Parents, func(parent RowSecurityParent) bool { return parent.Table != "agent_sessions" })
}

// readerAgentRows are the columns that name an agent and stay open to the read login, because its rule for the table
// leaves out each row whose agent is in no public project.
func readerAgentRows(classes RowSecurityList) []string {
	columns := []string{"agent_sessions.id"}
	for name, table := range classes {
		if table.agentOwned() {
			columns = append(columns, name+".session_id")
		}
	}
	for name, nodes := range readerNamedNodes {
		for _, node := range nodes {
			columns = append(columns, name+"."+node[1])
		}
	}
	for _, named := range []map[string]string{readerNamedAgents, readerNamedAddresses} {
		for name, column := range named {
			columns = append(columns, name+"."+column)
		}
	}
	slices.Sort(columns)
	return columns
}

// secondProject is the column of a table, beside the row's own project, that holds a project of another meaning.
func (t RowSecurityTable) secondProject() string {
	if t.KeyColumn() == "subject_project" && t.Class != RowSecurityServer {
		return "project_key"
	}
	return ""
}

var (
	readerKey   = regexp.MustCompile(readerKeyName)
	columnNamed = regexp.MustCompile(`\bt\.(\w+)`)
)

// keyedColumns are the columns by which a row names the projects and issues whose keys its stored keys are sure to hold:
// what gives it its own project, and each of its targets where it keeps them all.
func (t RowSecurityTable) keyedColumns() []string {
	edges := t.Parents[:min(1, len(t.Parents))]
	if t.EachTarget || len(t.Targets) == 1 {
		edges = slices.Concat(edges, t.Targets)
	}
	var columns []string
	for _, edge := range edges {
		if edge.Table != "issues" && edge.Table != "projects" || strings.Contains(edge.On, "->") {
			continue
		}
		for _, column := range columnNamed.FindAllStringSubmatch(edge.On, -1) {
			if readerKey.MatchString(column[1]) && column[1] != t.secondProject() {
				columns = append(columns, column[1])
			}
		}
	}
	return columns
}

// readerKeyRows are the columns with a project's or an issue's key that stay open to the read login, because its rule
// for the table asks for that project: the row's own, its targets, what those are taken from, and what readerKeyPredicate
// asks for.
func readerKeyRows(classes RowSecurityList) []string {
	var columns []string
	for name, table := range classes {
		if name == "projects" || table.View || !table.Keyed() || table.Class == RowSecurityServer {
			continue
		}
		columns = append(columns, name+"."+table.KeyColumn())
		if table.HasTargets() {
			columns = append(columns, name+"."+table.TargetColumn())
		}
		for _, column := range table.keyedColumns() {
			columns = append(columns, name+"."+column)
		}
		if second := table.secondProject(); second != "" {
			columns = append(columns, name+"."+second)
		}
		for _, column := range readerNamedIssues[name] {
			columns = append(columns, name+"."+column)
		}
	}
	slices.Sort(columns)
	return slices.Compact(columns)
}

// readerKeyPredicate leaves out each row that names a second project, or an issue of a project, that is not public.
func readerKeyPredicate(table RowSecurityTable, name, projects string, column func(string) string) string {
	var predicate strings.Builder
	if second := table.secondProject(); second != "" {
		fmt.Fprintf(&predicate, " and coalesce(%s = any(%s), true)", column(second), projects)
	}
	for _, issue := range readerNamedIssues[name] {
		fmt.Fprintf(&predicate, " and coalesce(substring(%s from '^(.+)-[0-9]+$') = any(%s), true)", column(issue), projects)
	}
	return predicate.String()
}

// readerPublicAgent asks whether an agent is in a public project, and so says no of one of which nothing is known. The
// daemon of a project has the project's key in its id, and is judged by it.
func readerPublicAgent(agent, projects string) string {
	return fmt.Sprintf("coalesce(substring(%[1]s from '^%[3]s(.*)$') = any(%[2]s), exists (select from public.agent_sessions agent"+
		" join public.projects home on home.key = agent.project_key where agent.id = %[1]s and home.visibility = 'public'))", agent, projects, contracts.LegionDaemonSessionPrefix)
}

// readerRoleProject is the key of the project that the role of an issue's agent, or of a project's controller, names.
const readerRoleProject = "'^(?:role/)?legion-([a-z][a-z0-9]{1,9})-.'"

// readerAgentPredicate leaves out each row that names an agent of no public project, or a role of a project that is not
// public. The page of an agent or of a role has its id in its own.
func readerAgentPredicate(name, projects string, column func(string) string) string {
	var predicate strings.Builder
	public := func(agent string) {
		fmt.Fprintf(&predicate, " and (%s is null or %s)", agent, readerPublicAgent(agent, projects))
	}
	for _, node := range readerNamedNodes[name] {
		kind, id := column(node[0]), column(node[1])
		public("case when " + kind + " = 'session' then " + id + " when " + id + " like 'agent/%' or " + kind + " = 'page' and " + id + " like 'session/%' then split_part(" + id + ", '/', 2) end")
		fmt.Fprintf(&predicate, " and coalesce(upper(substring(case when %s in ('role', 'page') then %s end from %s)) = any(%s), true)", kind, id, readerRoleProject, projects)
	}
	if agent := readerNamedAgents[name]; agent != "" {
		public(column(agent))
	}
	if address := readerNamedAddresses[name]; address != "" {
		public("case when " + column(address) + " like 'agent/%' then split_part(" + column(address) + ", '/', 2) end")
	}
	return predicate.String()
}

// readerServerWords finds what a text of Dispatch's own can name: the project of an issue's agent by its role, the project
// of an issue by the issue's key, and an agent or a project by the address of a document that it keeps.
const readerServerWords = `'\mlegion-([a-z][a-z0-9]{1,9})-|\m([A-Z][A-Z0-9]{1,9})-[0-9]+\M|dispatch://(?:agent/([^/\s]+)|([A-Z][A-Z0-9]{1,9})/)'`

// readerPostPredicate leaves out each comment and message that Dispatch itself wrote and that names an agent or a project
// that is not public: nobody chose to show such a name to the readers of the issue. The merge bot writes for all of them,
// and its comments stay. A row that keeps words of a comment or a message goes with it. It asks for the post, and not who
// wrote it: a sub-select reads with the login's own rights, and the login reads no author.
func readerPostPredicate(name, projects string, column func(string) string) string {
	if name == "comments" || name == "messages" {
		return fmt.Sprintf(" and (%[1]s->>'kind' is distinct from 'system' or %[1]s->>'id' = 'merge-bot' or not exists (select from regexp_matches(%[2]s, %[3]s, 'g') named(words)"+
			" where case when words[3] is null then upper(coalesce(words[1], words[2], words[4])) <> all(%[4]s) else not %[5]s end))",
			column("author"), column("body"), readerServerWords, projects, readerPublicAgent("words[3]", projects))
	}
	var predicate strings.Builder
	for _, named := range readerPostWords[name] {
		for _, post := range []string{"comment", "message"} {
			id := column(named[1])
			switch {
			case named[0] != "":
				id = fmt.Sprintf("case when %s in ('%[2]s', '%[2]s_block') then substring(%[3]s::text from '[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}')::uuid end", column(named[0]), post, id)
			case named[1] != post+"_id":
				continue
			}
			fmt.Fprintf(&predicate, " and (%s is null or exists (select from public.%ss post where post.id = %s))", id, post, id)
		}
	}
	return predicate.String()
}

// readerClosedColumns is the condition under which the read login may not read a column a of a relation whose name, or
// whose partitioned table's name, is root.relname. A foreign key that holds the row's project beside an issue's key keeps
// the issue in that project.
func readerClosedColumns(classes RowSecurityList) string {
	among := func(names []string) string {
		return "root.relname || '.' || a.attname = any (array['" + strings.Join(names, "', '") + "'])"
	}
	return fmt.Sprintf(`case when %s then true
			when a.atttypid in ('json'::regtype, 'jsonb'::regtype, 'bytea'::regtype) then not %s
			when a.atttypid in ('text'::regtype, 'text[]'::regtype, 'varchar'::regtype) then
				(a.attname ~ '%s' or %s) and not %s
				or (a.attname ~ '%s' or %s) and not %s and not exists (select from pg_catalog.pg_constraint own
					where own.contype = 'f' and own.conrelid = root.oid and own.confrelid = 'public.issues'::regclass
					and pg_catalog.cardinality(own.conkey) = 2 and a.attnum = any (own.conkey))
			else false end`,
		among(readerWordColumns), among(slices.Sorted(maps.Keys(readerOpenValues))), readerAgentName, among(readerAgentColumns), among(readerAgentRows(classes)),
		readerKeyName, among(readerKeyColumns), among(readerKeyRows(classes)))
}

// ReadLoginNamesSQL renders what keeps from the read login the agents and the keys of private projects that a public row
// names. It closes each column in which one of them can stand, in every table, partition and view, so that a read of one
// answers SQLSTATE 42501, and makes the view that says who wrote an event. It finds the columns when it runs, and the
// login's role does not have to exist. The rules of ReadLoginSQL leave out the rows that name a hidden one in a column
// that stays, so the two go together.
func ReadLoginNamesSQL() (string, error) {
	mask, err := readerMaskDefinition(RowSecurityClasses)
	if err != nil {
		return "", err
	}
	return mask + readerColumnsSQL(RowSecurityClasses), nil
}

func readerColumnsSQL(classes RowSecurityList) string {
	return fmt.Sprintf(`do $names$
declare
	held record;
begin
	if pg_catalog.to_regrole('%[1]s') is null then
		return;
	end if;
	grant select (id, issue_key, seq, type, actor, created_at, artifact_id, project_key) on public.events_reader to %[1]s;
	for held in
		select format('public.%%I', c.relname) as relation, string_agg(quote_ident(a.attname), ', ' order by a.attnum) as columns
		from pg_catalog.pg_class c
		join pg_catalog.pg_class root on root.oid = coalesce(pg_catalog.pg_partition_root(c.oid), c.oid)
		join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and c.relname <> 'events_reader'
		and has_column_privilege('%[1]s', c.oid, a.attnum, 'select')
		and %[2]s
		group by c.relname
	loop
		execute format('revoke select (%%s) on %%s from %[1]s', held.columns, held.relation);
	end loop;
end
$names$;
`, readRole, readerClosedColumns(classes))
}
