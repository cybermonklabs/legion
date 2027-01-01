package store

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
)

var retainedDocumentRevisionTables = []string{
	"question_document_revisions",
	"question_version_revisions",
	"question_owner_revisions",
}

func documentRevisionRemovalSource() string {
	return "exists (select from public.question_document_removals removed where removed.artifact_id = t.artifact_id)"
}

func documentRevisionSources(classes RowSecurityList) {
	for _, name := range retainedDocumentRevisionTables {
		table := classes[name]
		table.Parents = append([]RowSecurityParent(nil), table.Parents...)
		for index, parent := range table.Parents {
			if parent.Table == "artifacts" && parent.On == "p.id = t.artifact_id" {
				parent.Required = "t.artifact_id is not null and not (" + documentRevisionRemovalSource() + ")"
				table.Parents[index] = parent
			}
		}
		table.Owner = "case when t.artifact_id is not null and not exists (select from public.artifacts live where live.id = t.artifact_id) and " + documentRevisionRemovalSource() + " then 'deployment' end"
		table.Unfound = "only the revisions of a removed document fall to the deployment, and they hold its id and no words"
		classes[name] = table
	}
}

const documentRoomState = "doc_room_state"

var itemTables = []string{"artifact_versions", "artifacts", "asks", "comments", "definitions", "events", "graph_nodes", "issues", "messages"}

const roleHolderRevisions = "issue_role_holder_revisions"

// firstOnePlanFunctions is the list of 20261231060000_one_plan alone. A deployed database does not run that file again, so a
// later function stands in onePlanFunctions and not here.
var firstOnePlanFunctions = []string{
	"agent_sessions_row_security_stamp()",
	"answer_agreements_row_security_stamp()",
	"artifact_deletions_row_security_stamp()",
	"artifact_retirements_row_security_stamp()",
	"artifact_reviews_row_security_stamp()",
	"artifact_version_counts_row_security_stamp()",
	"artifact_version_forms_row_security_stamp()",
	"artifact_versions_row_security_stamp()",
	"artifacts_row_security_stamp()",
	"ask_block_state_row_security_stamp()",
	"ask_block_texts_row_security_stamp()",
	"ask_blocks_row_security_stamp()",
	"ask_followers_row_security_stamp()",
	"ask_rewrites_row_security_stamp()",
	"asks_row_security_stamp()",
	"broadcasts_row_security_stamp()",
	"check_result_retractions_row_security_stamp()",
	"check_results_row_security_stamp()",
	"check_state_serials_row_security_stamp()",
	"check_state_sets_row_security_stamp()",
	"check_states_row_security_stamp()",
	"comment_block_state_row_security_stamp()",
	"comment_block_texts_row_security_stamp()",
	"comment_blocks_row_security_stamp()",
	"comment_deliveries_row_security_stamp()",
	"comment_fallback_copies_row_security_stamp()",
	"comment_list_marks_row_security_stamp()",
	"comment_mentions_row_security_stamp()",
	"comment_thread_follows_row_security_stamp()",
	"comment_watermarks_row_security_stamp()",
	"comments_row_security_stamp()",
	"decision_keeps_row_security_stamp()",
	"definitions_row_security_stamp()",
	"delivery_intents_row_security_stamp()",
	"design_gate_changes_row_security_stamp()",
	"design_gate_publications_row_security_stamp()",
	"design_gates_row_security_stamp()",
	"dispatch_recipient_keys(text, boolean)",
	"dispatch_title_writer_keys(jsonb, text, text, boolean, text, text)",
	"dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, text)",
	"doc_ask_block_authors_row_security_stamp()",
	"doc_checkpoints_row_security_stamp()",
	"doc_closed_edit_sources_row_security_stamp()",
	"doc_conditional_edit_queue_row_security_stamp()",
	"doc_guarded_ranges_row_security_stamp()",
	"doc_pending_authors_row_security_stamp()",
	"doc_refused_clients_row_security_stamp()",
	"doc_retired_clients_row_security_stamp()",
	"doc_room_state_row_security_stamp()",
	"doc_snapshots_row_security_stamp()",
	"doc_updates_row_security_stamp()",
	"document_block_texts_row_security_stamp()",
	"document_block_versions_row_security_stamp()",
	"document_blocks_row_security_stamp()",
	"document_edit_notices_row_security_stamp()",
	"document_indexed_versions_row_security_stamp()",
	"document_search_row_security_stamp()",
	"embedding_issue_sources_row_security_stamp()",
	"embedding_window_states_row_security_stamp()",
	"embeddings_row_security_stamp()",
	"event_write_ids_row_security_stamp()",
	"events_row_security_stamp()",
	"file_text_row_security_stamp()",
	"going_events_row_security_stamp()",
	"going_plan_landings_row_security_stamp()",
	"going_plans_row_security_stamp()",
	"going_request_posts_row_security_stamp()",
	"going_request_sources_row_security_stamp()",
	"going_requests_row_security_stamp()",
	"going_run_events_row_security_stamp()",
	"going_run_steps_row_security_stamp()",
	"going_runs_row_security_stamp()",
	"handoffs_row_security_stamp()",
	"issue_components_row_security_stamp()",
	"issue_external_links_row_security_stamp()",
	"issue_facts_row_security_stamp()",
	"issue_filings_row_security_stamp()",
	"issue_links_row_security_stamp()",
	"issue_role_holder_revisions_row_security_stamp()",
	"issue_role_holders_row_security_stamp()",
	"issue_role_session_holders_row_security_stamp()",
	"issue_sessions_row_security_stamp()",
	"issue_task_progress_rules_row_security_stamp()",
	"issues_never_appended_row_security_stamp()",
	"item_person_mentions_row_security_stamp()",
	"kept_delivery_expiries_row_security_stamp()",
	"message_block_state_row_security_stamp()",
	"message_blocks_row_security_stamp()",
	"message_deliveries_row_security_stamp()",
	"message_send_request_keys_row_security_stamp()",
	"messages_row_security_stamp()",
	"outbox_role_copy_expiries_row_security_stamp()",
	"post_body_history_row_security_stamp()",
	"project_access_changes_row_security_stamp()",
	"push_waits_row_security_stamp()",
	"question_document_revisions_row_security_stamp()",
	"question_owner_revisions_row_security_stamp()",
	"question_version_revisions_row_security_stamp()",
	"reference_excerpt_freshness_row_security_stamp()",
	"reference_excerpt_owed_row_security_stamp()",
	"request_key_steps_row_security_stamp()",
	"request_keys_row_security_stamp()",
	"route_roster_row_security_stamp()",
	"search_coverage_issues_row_security_stamp()",
	"search_items_row_security_stamp()",
	"search_text_versions_row_security_stamp()",
	"session_owners_row_security_stamp()",
	"session_titles_row_security_stamp()",
	"user_agent_pin_row_security_stamp()",
	"user_agent_read_row_security_stamp()",
	"user_agent_reply_read_row_security_stamp()",
	"user_agent_state_row_security_stamp()",
	"user_agent_thread_dismissed_row_security_stamp()",
	"user_ask_snooze_row_security_stamp()",
	"user_document_reads_row_security_stamp()",
	"user_issue_state_row_security_stamp()",
	"user_threads_row_security_stamp()",
	"word_questions_row_security_stamp()",
	"workflow_run_launch_seals_row_security_stamp()",
	"workflow_run_launches_row_security_stamp()",
	"workflow_run_reports_row_security_stamp()",
	"write_suggestions_row_security_stamp()",
}

// onePlanFunctions are all functions with onePlanSettings: those of 20261231060000_one_plan, and each later one, which names them
// in its own text.
//
// Only a function that writes nothing may stand here. A setting of a function also holds for the triggers that its writes
// fire, and a trigger of others would keep a plan made under it.
var onePlanFunctions = slices.Concat(firstOnePlanFunctions, []string{})

func stampTables(functions []string) []string {
	var tables []string
	for _, function := range functions {
		if name, found := strings.CutSuffix(function, "_row_security_stamp()"); found {
			tables = append(tables, name)
		}
	}
	return tables
}

func markOnePlan(classes RowSecurityList, marked bool) {
	for _, name := range stampTables(onePlanFunctions) {
		table := classes[name]
		table.onePlan = marked
		classes[name] = table
	}
}

func markPrimaryKeyRead(classes RowSecurityList, marked bool) {
	for _, name := range stampTables(firstOnePlanFunctions) {
		table := classes[name]
		table.primaryKeyRead = marked
		classes[name] = table
	}
}

const keyFillTable = "dispatch.key_fill"

const keysPassed = "dispatch.keys_passed_"

const keysStrayed = "dispatch.keys_strayed_"

var lookupHints = []struct {
	on   *regexp.Regexp
	hint string
}{
	{regexp.MustCompile(`p\.kind = case t\.(\w+) when 'lens_block' then 'block' else t\.\w+ end`),
		`t.${1} <> 'value' and t.${1} = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)`},
	{regexp.MustCompile(`p\.ref_key = split_part\(t\.(\w+), '#', 1\)`),
		`split_part(t.${1}, '#', 1) collate "C" = p.ref_key and t.${1} collate "C" >= p.ref_key and t.${1} collate "C" < p.ref_key || '$$'`},
	{regexp.MustCompile(`t\.(\w+) like '(\w+)/%' and p\.id::text = split_part\(split_part\(`),
		`split_part(t.${1}, '#', 1) collate "C" >= '${2}/' || p.id::text and split_part(t.${1}, '#', 1) collate "C" < '${2}/' || p.id::text || '0'` +
			` and t.${1} collate "C" >= '${2}/' || p.id::text and t.${1} collate "C" < '${2}/' || p.id::text || '0'`},
	{regexp.MustCompile(`\(p\.ref_key = t\.(\w+) or p\.id::text = t\.\w+\)`), `t.${1} = any(array[p.ref_key, p.id::text])`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.id,`), `split_part(t.id, '#', 1) = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = '(\w+)_(?:block|part)' and p\.id::text = split_part\(split_part\(t\.owner_key,`), `t.owner_key = '${1}/' || p.id::text`},
	{regexp.MustCompile(`t\.kind = 'document_block' and p\.id::text = split_part\(t\.owner_key,`), `t.owner_key = p.id::text`},
	{regexp.MustCompile(`^p\.kind = t\.from_kind and p\.id = t\.from_id$`), `(t.to_kind <> 'value' or t.to_kind = 'value')`},
	{regexp.MustCompile(`^p\.kind = t\.to_kind and p\.id = t\.to_id$`), `t.to_kind <> 'value'`},
}

func lookupCondition(edges []RowSecurityParent) string {
	conditions := make([]string, len(edges))
	for index, edge := range edges {
		var terms []string
		if edge.Lookup != "" {
			terms = append(terms, edge.Lookup)
		}
		for _, hint := range lookupHints {
			if found := hint.on.FindStringSubmatchIndex(edge.On); found != nil {
				terms = append(terms, string(hint.on.ExpandString(nil, hint.hint, edge.On, found)))
			}
		}
		conditions[index] = strings.Join(append(terms, edge.On), " and ")
	}
	if len(conditions) == 1 {
		return conditions[0]
	}
	return "(" + strings.Join(conditions, ") or (") + ")"
}

func conjuncts(on string) []string {
	unquoted := sqlString.ReplaceAllStringFunc(on, func(literal string) string { return strings.Repeat("_", len(literal)) })
	var terms []string
	start, depth := 0, 0
	for _, at := range conditionWord.FindAllStringIndex(unquoted, -1) {
		switch unquoted[at[0]:at[1]] {
		case "(", "case":
			depth++
		case ")", "end":
			depth--
		case "and":
			if depth == 0 {
				terms = append(terms, strings.TrimSpace(on[start:at[0]]))
				start = at[1]
			}
		default:
			if depth == 0 {
				return []string{on}
			}
		}
	}
	return append(terms, strings.TrimSpace(on[start:]))
}

func joinedColumns(on, row string) []string {
	var pairs []string
	for _, term := range conjuncts(on) {
		sides := columnsEqual.FindStringSubmatch(term)
		switch {
		case sides == nil || sides[1] == sides[3]:
			return nil
		case sides[1] == row:
			pairs = append(pairs, sides[2]+" "+sides[4])
		default:
			pairs = append(pairs, sides[4]+" "+sides[2])
		}
	}
	slices.Sort(pairs)
	return slices.Compact(pairs)
}

type propagationStep struct {
	table, on string
	edges     []RowSecurityParent
	above     bool
	inserted  string
}

func (l RowSecurityList) passesTo(parent, child string) []RowSecurityParent {
	current, found := l[child]
	if found && !slices.ContainsFunc(slices.Concat(current.Parents, current.Targets), func(edge RowSecurityParent) bool { return !edge.Copy }) {
		return nil
	}
	return l.liveEdges(parent, child)
}

func (l RowSecurityList) propagationSteps(parent string, installed []string) []propagationStep {
	var changes []RowSecurityParent
	if slices.Contains(installed, parent) {
		changes = slices.DeleteFunc(slices.Clone(l[parent].Changes), func(changed RowSecurityParent) bool { return !l[changed.Table].installed() })
	}
	var steps []propagationStep
	for _, child := range slices.Sorted(maps.Keys(l)) {
		if !slices.Contains(installed, child) {
			continue
		}
		edges := slices.DeleteFunc(l.passesTo(parent, child), func(edge RowSecurityParent) bool {
			joined := joinedColumns(edge.On, "t")
			return len(joined) != 0 && slices.ContainsFunc(changes, func(changed RowSecurityParent) bool {
				return changed.Table == child && slices.Equal(joined, joinedColumns(changed.On, "p"))
			})
		})
		if len(edges) == 0 {
			continue
		}
		step := propagationStep{table: child, on: lookupCondition(edges), edges: edges}
		if late := slices.DeleteFunc(slices.Clone(edges), func(edge RowSecurityParent) bool {
			return !edge.Late && parent != "agent_sessions"
		}); len(late) != 0 {
			for index, edge := range late {
				if edge.LateWhen != "" {
					late[index].On += " and " + edge.LateWhen
				}
			}
			step.inserted = lookupCondition(late)
		}
		steps = append(steps, step)
	}
	for _, changed := range changes {
		steps = append(steps, propagationStep{table: changed.Table, on: changed.On, edges: from{changed}, above: true, inserted: changed.On})
	}
	slices.SortStableFunc(steps, func(a, b propagationStep) int { return cmp.Compare(l[a.table].place(), l[b.table].place()) })
	return steps
}

func (t RowSecurityTable) place() int { return cmp.Or(t.LockOrder, math.MaxInt) }

var conditionWord = regexp.MustCompile(`[()]|\b(?:case|end|and|or|between)\b`)

var columnsEqual = regexp.MustCompile(`^([pt])\.(\w+) = ([pt])\.(\w+)$`)

func (t RowSecurityTable) passesKeys() bool {
	return t.Keyed() && (!t.Unkeyed || t.TargetOnly) && !t.View && t.PartitionOf == "" && len(t.CustomKeyColumns) == 0
}

func (l RowSecurityList) liveEdges(parent, child string) []RowSecurityParent {
	above, below := l[parent], l[child]
	if !above.passesKeys() || !below.Keyed() || below.View || below.PartitionOf != "" || len(below.CustomKeyColumns) != 0 {
		return nil
	}
	var edges []RowSecurityParent
	for _, edge := range below.edges() {
		if edge.Table != parent || edge.Copy || above.FixedKeys != "" && !edge.Late || above.TargetOnly && !edge.Second ||
			slices.ContainsFunc(edges, func(held RowSecurityParent) bool { return held.On == edge.On }) {
			continue
		}
		edges = append(edges, edge)
	}
	return edges
}

// RowSecurityColumn is one stored protection column and its PostgreSQL type.
type RowSecurityColumn struct {
	Name string
	Type string
}

// RowSecurityColumns describes the stored protection columns from the canonical inventory.
func RowSecurityColumns(classes RowSecurityList, name string) []RowSecurityColumn {
	table := classes[name]
	if len(table.CustomKeyColumns) != 0 {
		return slices.Clone(table.CustomKeyColumns)
	}
	columns := classes.KeyColumns(name)
	result := make([]RowSecurityColumn, len(columns))
	for i, name := range columns {
		kind := "text"
		if name == table.PartiesColumn() || name == "target_project_keys" || name == "target_parties" {
			kind = "text[]"
		}
		if name == "target_owner_required" || name == "source_rule_required" || name == "words_unread" {
			kind = "boolean"
		}
		result[i] = RowSecurityColumn{Name: name, Type: kind}
	}
	return result
}

func (l RowSecurityList) unfilledRow(name, row string) string {
	unfilled := l.unfilledKeys(name, row)
	switch table := l[name]; {
	case table.SourceRuleFor != "":
		unfilled = "(" + unfilled + ") or " + l.lacksSourceRule(name, func(column string) string { return row + "." + column })
	case table.SourceRule:
		unfilled = "(" + unfilled + ") or " + row + ".source_rule_required is null or " + row + ".words_unread is null"
	}
	return unfilled
}

func (l RowSecurityList) unfilledKeys(name, row string) string {
	table := l[name]
	if table.TargetOnly {
		return row + "." + table.TargetColumn() + " is null"
	}
	unfilled := row + "." + table.KeyColumn() + " is null"
	if l.HoldsOwner(name) {
		unfilled += " and " + row + "." + table.OwnerColumn() + " is null"
	}
	if table.HasTargets() {
		unfilled = "(" + unfilled + ") or " + row + "." + table.TargetColumn() + " is null"
	}
	return unfilled
}

var namedParentID = regexp.MustCompile(`\bp\.id = (\(t\.[a-z_]+ ->> '(?:[^']|'')+'\)|t\.[a-z_]+)(?:$|[[:space:]]+and\b|[[:space:]]+or\b)`)

func namedSession(edge RowSecurityParent) (named, session string, err error) {
	match := namedParentID.FindStringSubmatchIndex(edge.On)
	if match == nil {
		return "", "", fmt.Errorf("row security: the edge to %s on %q does not say which session it names", edge.Table, edge.On)
	}
	session = edge.On[match[2]:match[3]]
	named = edge.On[:match[0]] + session + " is not null" + edge.On[match[3]:]
	named = strings.ReplaceAll(named, "p.kind = ", "'session' = ")
	if left, err := columnsRead(named, "p"); err != nil || len(left) != 0 {
		return "", "", fmt.Errorf("row security: the edge to %s on %q names a session through %v (%v)", edge.Table, edge.On, left, err)
	}
	return named, session, nil
}

var markerVariables = map[string]string{NobodyTarget: "marked_nobody", EveryProjectTarget: "marked_every_project"}

type stampFactKind uint8

const (
	stampHome stampFactKind = iota
	stampProjects
	stampPeople
	stampParties
	stampExists
)

const viewerAbsent = "nullif(current_setting('dispatch.viewer_open', true), '') is null"

var recipientDecisionColumns = []RowSecurityColumn{{"recipient_person", "text"}, {"recipient_decided", "text"}}

// stampReader names what a stamp has read of a source once, where a statement without one reads the source in place.
type stampReader interface {
	home(edge RowSecurityParent, project, owner, parties, predicate string) (homeProject, homeOwner, homeParties, rows string)
	rows(edge RowSecurityParent, expression, column, predicate string, kind stampFactKind) string
	present(edge RowSecurityParent) string
	exists(edge RowSecurityParent, predicate string) string
	ownerValue(owner string) string
}
