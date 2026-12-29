package store

import (
	"maps"
	"slices"
	"strings"
)

var searchRecordKeyColumns = []RowSecurityColumn{
	{Name: "filter_project_keys", Type: "text[]"},
	{Name: "filter_projects_truncated", Type: "boolean"},
	{Name: "maker_key", Type: "text"},
	{Name: "maker_project_key", Type: "text"},
}

var contentMigrationRegistry RowSecurityList

// contentInstalledRegistry is what every content stage together installs. Another surface changes RowSecurityClasses after
// it, so a content stage that renders from RowSecurityClasses would differ between two branches.
var contentInstalledRegistry RowSecurityList

// ownerlessEventTypes are the types of the events that may stand without an issue, a document or a project of their own.
// Each is about no project, or an edge of the events entry finds what it is about. An event of any other type that stands
// alone can name a hidden item, so it takes the marker for every project.
var ownerlessEventTypes = []string{
	"access_group.changed", "github_repository.invalidated", "message.accepted", "message.answered", "message.created",
	"message.deleted", "message.delivery", "message.edited", "message.withdrawn", "plan.recorded", "priority.updated",
	"references.published", "step.recorded", "user_agent_state.updated",
}

var contentRelations = []string{
	"agent_sessions", "answer_agreements", "architecture_snapshots", "architecture_sources",
	"artifact_deletions", "artifact_retirements", "artifact_reviews", "artifact_version_counts",
	"artifact_version_forms", "artifact_versions", "artifacts", "ask_block_state", "ask_block_texts",
	"ask_blocks", "ask_followers", "ask_rewrites", "asks", "broadcasts", "check_result_retractions",
	"check_results", "check_state_serials", "check_state_sets", "check_states", "comment_block_state",
	"comment_block_texts", "comment_blocks", "comment_deliveries", "comment_fallback_copies",
	"comment_list_marks", "comment_mentions", "comment_thread_follows", "comment_watermarks", "comments",
	"component_depends", "component_facts", "components", "decision_keeps", "definitions", "delivery_intents",
	"doc_ask_block_authors", "doc_checkpoints", "doc_closed_edit_sources", "doc_conditional_edit_queue",
	"doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", "doc_snapshots",
	"doc_updates", "document_block_texts", "document_block_versions", "document_blocks", "document_edit_notices",
	"document_indexed_versions", "document_search", "embedding_issue_sources", "embedding_window_states",
	"embeddings", "event_write_ids", "events", "file_text", "going_events", "going_plan_landings", "going_plan_rows", "going_plans",
	"going_request_posts", "going_request_sources", "going_requests", "going_run_events", "going_run_steps", "going_runs", "handoffs",
	"issue_component_members", "issue_components", "issue_external_links", "issue_facts", "issue_filings",
	"issue_links", "issue_role_holders", "issue_role_session_holders", "issue_task_progress_rules",
	"item_person_mentions", "kept_delivery_expiries",
	"meaning_vectors", "meaning_vectors_default", "message_block_state", "message_blocks", "message_deliveries",
	"message_send_request_keys", "messages", "outbox_role_copy_expiries", "post_body_history",
	"question_document_revisions", "question_owner_revisions", "question_project_revisions", "question_version_revisions",
	"reference_excerpt_freshness", "reference_excerpt_owed", "route_roster", "search_coverage_issues",
	"search_opened_hits", "search_records", "search_term_queue", "search_term_stats", "search_term_totals",
	"search_text_versions", "search_text_versions_spec", "session_owners", "session_titles", "spec_check_results",
	"spec_check_run_reads", "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state",
	"user_agent_thread_dismissed", "user_ask_snooze", "user_document_reads", "word_questions", "write_suggestions",
	"block_grammar_owed", "check_states_owed", "doc_compaction_owed", "doc_settlements_pending",
	"going_run_grants", "key_fills", "meaning_vectors_fill", "meaning_vectors_owner_repairs",
	"dpop_proofs", "podview_metric_cache", "podview_metric_refreshes", "reference_excerpt_backoff", "search_coverage_counts", "search_coverage_deltas",
	"search_items", "search_items_bm25_terms", "search_items_bm25_terms_fill",
	"search_items_queue", "server_process_excerpts_owed_by_document",
	"user_threads", "push_waits", "push_deliveries", "push_subscriptions", "request_keys", "request_key_steps",
	"projects", "project_access", "project_access_changes", "project_controllers", "project_privacy_acks",
	"project_privacy_preparations", "project_rank_orders", "project_role_holder_marks",
	"legion_current", "legion_event_cursors", "legion_event_parts", "legion_observations", "legion_reads", "legion_settings",
	"design_gate_changes", "design_gate_publications", "design_gates", "core_outage_effects", "core_outage_items",
	"user_issue_state",
	"issue_sessions", "spec_sources", "near_copy_checks", "related_checks",
	"session_moves", "text_tree_rebuild", "text_trees", "text_trees_legacy",
	"word_records_cursor", "writing_check_events",
	"session_projects", "session_reached_projects", "route_roster_session_projects",
}

func searchItemParents() from {
	return from{
		rowOf("issues", "t.kind = 'issue' and p.key = t.id"),
		rowOf("artifacts", "t.kind = 'document' and p.id::text = t.id"),
		rowOf("comments", "t.kind = 'comment' and p.id::text = t.id"),
		rowOf("asks", "t.kind = 'ask' and p.id::text = t.id"),
		rowOf("messages", "t.kind = 'message' and p.id::text = t.id"),
	}
}

func init() {
	for _, name := range contentRelations {
		table := RowSecurityClasses[name]
		table.Unkeyed, table.Surface, table.Activated = false, "content", true
		RowSecurityClasses[name] = table
	}
	for _, name := range []string{"message_block_state", "message_blocks", "message_send_request_keys", "item_person_mentions", "kept_delivery_expiries", "post_body_history", "outbox_role_copy_expiries", "user_agent_thread_dismissed"} {
		table := RowSecurityClasses[name]
		table.Class, table.EachTarget = RowSecurityLink, true
		table.giveTargets(name, secondProjectsOf(table.Parents))
		RowSecurityClasses[name] = table
	}
	for _, name := range []string{"decision_keeps", "user_document_reads"} {
		table := RowSecurityClasses[name]
		person := "t.kept_by"
		if name == "user_document_reads" {
			person = "t.login"
		}
		table.WriterActor = "jsonb_build_object('kind', 'user', 'id', " + person + ")"
		RowSecurityClasses[name] = table
	}
	messages := RowSecurityClasses["messages"]
	messages.Changes = append(messages.Changes, rowOf("messages", "p.in_reply_to = t.id and p.project_key is null"))
	RowSecurityClasses["messages"] = messages
	for _, name := range []string{"user_agent_state", "user_agent_read", "user_agent_pin", "user_agent_reply_read"} {
		table := RowSecurityClasses[name]
		table.Parents, table.Owner = nil, "'person:' || t.login"
		RowSecurityClasses[name] = table
	}
	threads := RowSecurityClasses["user_threads"]
	threads.Class, threads.Key, threads.Owner = RowSecurityLink, "subject_project", "'person:' || t.login"
	threads.Parents = from{
		rowOf("asks", "t.kind = 'ask' and p.id = t.thread_id"),
		rowOf("comments", "t.kind = 'comment' and p.id = t.thread_id"),
		rowOf("messages", "t.kind = 'message' and p.id = t.thread_id"),
		rowOf("projects", "p.key = t.project_key"),
	}
	threads.Unfound = "its project places it where its item is gone"
	threads.Targets, threads.EachTarget = secondProjectsOf(from{rowOf("messages", "t.kind = 'message' and p.id = t.thread_id")}), true
	RowSecurityClasses["user_threads"] = threads
	for name, columns := range map[string][]string{
		"messages":           {"in_reply_to", "replies_to_quote", "replies_to_block"},
		"comment_deliveries": {"comment_id"},
		"message_deliveries": {"message_id"},
		"delivery_intents":   {"post_kind", "post_id"},
	} {
		table := RowSecurityClasses[name]
		table.CopyChanges = columns
		RowSecurityClasses[name] = table
	}
	runs := RowSecurityClasses["going_runs"]
	runs.Parents = from{
		rowOf("issues", "p.key = t.context ->> 'issue' and "+visibleToWriter("p.project_key")),
		rowOf("projects", "p.key = t.context ->> 'project' and "+visibleToWriter("p.key")),
	}
	RowSecurityClasses["going_runs"] = runs
	requests := RowSecurityClasses["going_requests"]
	requests.Parents = from{rowOf("projects", "p.key = t.project and "+visibleToWriter("p.key"))}
	RowSecurityClasses["going_requests"] = requests
	runEvents := RowSecurityClasses["going_run_events"]
	plan := rowOf("going_plans", "t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan'")
	runEvents.Targets = append(runEvents.Targets, copiedRowOf(plan), copiedRowOf(secondProjectOf(plan)))
	RowSecurityClasses["going_run_events"] = runEvents
	replay := RowSecurityClasses["request_keys"]
	replay.Source, replay.Key, replay.EachTarget, replay.Owner = true, "subject_project", true, deploymentOwned
	replay.Unfound = "once anything is private, the server repeats a kept answer only after it finds the item that the answer names"
	for _, name := range []string{"going_request_sources", "going_events"} {
		table := RowSecurityClasses[name]
		if name == "going_request_sources" {
			table.CopyChanges = []string{"kind", "item_id"}
		} else {
			table.CopyChanges = []string{"name", "data -> 'kind'", "data -> 'id'"}
		}
		for _, parent := range searchItemParents() {
			if name == "going_request_sources" {
				parent.On = strings.ReplaceAll(parent.On, "t.id", "t.item_id")
			} else {
				parent.On = "t.name = 'item' and " + strings.ReplaceAll(strings.ReplaceAll(parent.On,
					"t.kind", "(t.data ->> 'kind')"), "t.id", "(t.data ->> 'id')")
			}
			table.Targets = append(table.Targets, parent, secondProjectOf(parent),
				copiedRowOf(parent), copiedRowOf(secondProjectOf(parent)))
		}
		RowSecurityClasses[name] = table
	}
	posts := RowSecurityClasses["going_request_posts"]
	posts.CopyChanges = []string{"comment_id", "message_id"}
	for _, parent := range slices.Clone(posts.Targets) {
		parent.Copy = false
		posts.Targets = append(posts.Targets, parent)
	}
	RowSecurityClasses["going_request_posts"] = posts
	replay.Parents = copiedRowsOf(from{
		rowOf("messages", "p.id::text = t.recovery ->> 'message_id'"),
		rowOf("comments", "p.id::text = t.recovery ->> 'comment_id'"),
		rowOf("broadcasts", uuidNamed("id", "t.recovery ->> 'broadcast_id'")),
		rowOf("artifact_versions", uuidNamed("artifact_id", "t.recovery ->> 'artifact_id'")+" and "+numberNamed("number", "t.recovery ->> 'version'")),
		rowOf("artifacts", "p.id::text = t.recovery ->> 'artifact_id'"),
		rowOf("definitions", uuidNamed("id", "t.recovery ->> 'definition_id'")),
		rowOf("issues", "p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue'"),
		rowOf("projects", "p.key = t.recovery -> 'answer' ->> 'project'"),
	})
	identities := map[string]string{
		"messages":       "p.id::text = t.source_id",
		"comments":       "p.id::text = t.source_id",
		"asks":           "p.id::text = t.source_id",
		"broadcasts":     uuidNamed("id", "t.source_id"),
		"artifacts":      "p.id::text = t.source_id",
		"definitions":    uuidNamed("id", "t.source_id"),
		"issues":         "p.key = t.source_id",
		"projects":       "p.key = t.source_id",
		"check_results":  "p.id::text = t.source_id",
		"handoffs":       uuidNamed("id", "t.source_id"),
		"going_requests": uuidNamed("id", "t.source_id"),
		"going_runs":     uuidNamed("id", "t.source_id"),
	}
	for _, relation := range slices.Sorted(maps.Keys(identities)) {
		replay.Parents = append(replay.Parents, copiedRowOf(rowOf(relation, "t.source_relation = '"+relation+"' and "+identities[relation])))
	}
	replay.giveTargets("request_keys", append(copiedRowsOf(secondProjectsOf(replay.Parents)), secondProjectOf(rowOf("request_key_steps", "p.login = t.login and p.idempotency_key = t.idempotency_key"))))
	RowSecurityClasses["request_keys"] = replay
	steps := RowSecurityClasses["request_key_steps"]
	steps.Source, steps.EachTarget = true, true
	steps.Parents = copiedRowsOf(from{rowOf("issues", "p.key = t.entry ->> 'key'")})
	steps.giveTargets("request_key_steps", steps.Parents)
	steps.Changes = from{rowOf("request_keys", "p.login = t.login and p.idempotency_key = t.idempotency_key")}
	RowSecurityClasses["request_key_steps"] = steps
	event := RowSecurityClasses["events"]
	event.WriterActor, event.EachTarget = "t.actor", true
	comment := rowOf("comments", "t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')")
	message := rowOf("messages", "t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')")
	event.Parents = append(copiedRowsOf(from{comment, message}), event.Parents...)
	ask := rowOf("asks", "t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')")
	event.Parents = append(copiedRowsOf(from{ask}), event.Parents...)
	undelivered := requiredRowOf("events", "p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end", "t.type = 'role.undelivered'")
	event.Targets = append(event.Targets, rowOf("agent_sessions", "t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')"))
	event.Targets = append(event.Targets, copiedRowsOf(from{
		rowOf("issues", "t.type in ('result.recorded', 'result.retracted') and p.key = t.payload ->> 'issue'"),
		secondProjectOf(message),
		secondProjectOf(rowOf("message_deliveries", "t.type = 'message.delivery' and "+uuidNamed("message_id", "t.payload ->> 'message_id'")+" and p.attempt::text = t.payload ->> 'attempt'")),
		secondProjectOf(rowOf("comment_deliveries", "t.type = 'comment.delivery' and "+uuidNamed("comment_id", "t.payload ->> 'comment_id'")+" and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target'")),
		undelivered,
		secondProjectOf(undelivered),
	})...)
	event.EveryProjectWhen = "t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array[" + QuoteLiterals(ownerlessEventTypes) + "])"
	event.EveryProjectReader = true
	RowSecurityClasses["events"] = event
	contentMigrationRegistry = beforeJoinedStage(RowSecurityClasses)
	documentRevisionSources(RowSecurityClasses)
	for _, name := range []string{"issue_sessions", "search_coverage_issues"} {
		table := RowSecurityClasses[name]
		table.ParentGuard = true
		RowSecurityClasses[name] = table
	}
	contentInstalledRegistry = beforeJoinedStage(RowSecurityClasses)
}

// beforeJoinedStage gives the classes without what the joined stage changes in a table of the content stages. The files of
// those stages belong to a release of their own, so what they render has to stay as it is.
func beforeJoinedStage(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	components, versions, suggestions := classes["components"], classes["artifact_versions"], classes["write_suggestions"]
	components.FixedKeys, components.StoredAgain, versions.ConversationFileLock, suggestions.OneArtifactSearch = "", false, false, true
	classes["components"], classes["artifact_versions"], classes["write_suggestions"] = components, versions, suggestions
	return classes
}

func contentSQLTables() []string {
	return slices.DeleteFunc(slices.Clone(contentRelations), func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}

// RowSecurityRelations lists the canonical relations owned by a work surface.
func RowSecurityRelations(surface string) []string {
	var names []string
	for name, table := range RowSecurityClasses {
		if table.Surface == surface {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

var rowSecurityInitialActivation = func() map[string]bool {
	initial := make(map[string]bool, len(RowSecurityClasses))
	for name, table := range RowSecurityClasses {
		initial[name] = table.Unkeyed
	}
	return initial
}()

// RegisterRowSecuritySurface activates the relations annotated with surface after its migration is included.
func RegisterRowSecuritySurface(classes RowSecurityList, surface string) {
	for name, table := range classes {
		if table.Surface == surface {
			table.Unkeyed, table.Activated = table.TargetOnly, true
			classes[name] = table
		}
	}
}

// RowSecuritySurfaceActive reports whether a migration registered the surface's stored-row contract.
func RowSecuritySurfaceActive(surface string) bool {
	for _, table := range RowSecurityClasses {
		if table.Surface == surface && table.Activated {
			return true
		}
	}
	return false
}

func contentOnlyRegistry(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		surface := RowSecurityClasses[name].Surface
		if surface != "" && surface != "content" {
			table.Activated, table.TargetOnly = false, false
			if initial, ok := rowSecurityInitialActivation[name]; ok {
				table.Unkeyed = initial
			} else {
				table.Unkeyed = true
			}
			classes[name] = table
		}
	}
	return classes
}

func contentSQLRegistry() RowSecurityList {
	return contentOnlyRegistry(contentMigrationRegistry)
}

func contentFinalRegistry() RowSecurityList {
	return contentOnlyRegistry(contentInstalledRegistry)
}

func activePropagationTables(classes RowSecurityList) []string {
	var active []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			active = append(active, name)
		}
	}
	return active
}

func cloneRowSecurityClasses(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for name, table := range classes {
		table.Parents = slices.Clone(table.Parents)
		table.Targets = slices.Clone(table.Targets)
		table.Changes = slices.Clone(table.Changes)
		table.CustomKeyColumns = slices.Clone(table.CustomKeyColumns)
		table.CopyChanges = slices.Clone(table.CopyChanges)
		table.KeyOrder = slices.Clone(table.KeyOrder)
		classes[name] = table
	}
	return classes
}

// RowSecurityContentSQL renders every content stage in migration order.
func RowSecurityContentSQL() (string, error) {
	rendered, err := RowSecurityContentMigrations()
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, migration := range rendered {
		sql.WriteString(migration.Up)
	}
	return sql.String(), nil
}

func visibleToWriter(column string) string {
	return "(" + viewerAbsent + " or " + column + " = any((select public.dispatch_viewer_projects())::text[]))"
}

const fullMemberOfEveryProject = `((select public.dispatch_viewer_open()) and (select public.dispatch_search_sees_every_project()))`

// goingEvidenceConditions are what a row of a run's evidence needs beside its keys, since it copies words of other rows:
// a request reads it once its targets are known, or as a full member of every project, and a read-only login reads it
// only to dump the database. A post needs its run as well, which the reader sees by the rule of going_requests. The
// deployment's scripts find the tables that a read-only login reads in part by the literal
// 'dispatch_row_limited' in a policy, so that name stays in this text and out of a function.
func goingEvidenceConditions(name string) (complete, limited string, found bool) {
	switch name {
	case "going_request_sources", "going_request_posts", "going_events":
	default:
		return "", "", false
	}
	complete = `("target_project_keys" is not null and array_position("target_project_keys", null) is null
		and "target_owner_required" is not null and "target_parties" is not null) or ` + fullMemberOfEveryProject
	limited = `(select coalesce(pg_has_role(current_user, to_regrole('dispatch_dump_reader')::oid, 'USAGE'), false)
		or (not pg_has_role(current_user, 'dispatch_row_limited', 'USAGE')
			and not coalesce(pg_has_role(current_user, to_regrole('dispatch_reader')::oid, 'USAGE'), false)))`
	switch name {
	case "going_events":
		complete = `"name" <> 'item' or (` + complete + `)`
		limited = `"name" <> 'item' or ` + limited
	case "going_request_posts":
		complete = `(` + complete + `) and exists (select from public.going_requests r where r.id = "request_id")`
	}
	return complete, limited, true
}

func goingEvidenceSourcePresent(classes RowSecurityList, name string, read *stampSourceCache) string {
	var sources []string
	for _, parent := range classes[name].Targets {
		if !parent.Copy || parent.Second || parent.Table == "going_requests" {
			continue
		}
		exists := "exists (select from public." + parent.Table + " p where " + parent.On + ")"
		if read != nil {
			exists = read.exists(parent, "")
		}
		sources = append(sources, exists)
	}
	present := "(" + strings.Join(sources, " or ") + ")"
	if name == "going_events" {
		present = "t.name <> 'item' or " + present
	}
	return present
}
