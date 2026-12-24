package capabilitycensus

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// ControllerBinding is what the site stop of recheckAdmittedController's OAUTH_SCOPE_REQUIRED
// leans on, that no route the controller rule admits writes the project/session binding the
// recheck reads (project_controllers). Writers are the functions, by the census's name, whose
// statements may write it. Cascades are the foreign keys of the migrations through which a write
// of another table writes it, Functions the functions of the migrations whose body writes it,
// Tables the tables of the migrations whose trigger or rule writes it, and Cleared the functions
// of the migrations whose body writes no table of it and calls only built-ins readOnlyBuiltins,
// lockingFunctions or tablelessBuiltins names, functions of Census.ReadFunctions, and others of
// Cleared; a test holds each to the migrations. Unread are the statements whose SQL the census
// cannot read that cannot write it, by site, each with why and the code it pins.
type ControllerBinding struct {
	Writers   []string
	Cascades  []BindingCascade
	Functions []string
	Tables    []string
	Cleared   []string
	Unread    map[SiteKey]BindingRead
}

// BindingCascade is a foreign key of project_controllers, or of a table one cascades into, whose
// action writes project_controllers: where Delete, a delete or a truncate of Table, and an
// update of any of Columns of Table.
type BindingCascade struct {
	Table   string
	Delete  bool
	Columns []string
}

// BindingRead is a statement whose SQL the census cannot read (ControllerBinding.Unread): why it
// cannot write project_controllers, and the hash of the code that builds its text.
type BindingRead struct {
	Code, Reason string
}

var controllerBinding = ControllerBinding{
	Writers:  []string{"api.server.storeProjectController"},
	Cascades: []BindingCascade{{Table: "projects", Delete: true}},
	Cleared: []string{
		"artifact_deletions_question_revisions", "artifact_review_carried_version", "artifact_review_content_sha256_insert",
		"artifact_review_content_sha256_update", "artifact_review_named_version", "artifact_reviews_carries_version", "artifact_reviews_event_seq",
		"artifact_reviews_own_row", "artifact_version_search", "artifact_version_text", "artifact_version_text_sha256", "artifact_versions_document_search",
		"artifact_versions_file_text", "artifact_versions_issues_search", "artifact_versions_question_revisions", "artifact_versions_search",
		"artifact_versions_version_count",
		"artifacts_question_revisions", "artifacts_ref_key", "ask_search_suffix", "asks_approved_review_identity_readable",
		"asks_default_approval_requested_version", "asks_normalize_approval_documents", "asks_normalize_approved_carries_version",
		"asks_question_revisions", "asks_search", "asks_search_term_queue", "asks_written_version", "attribution_database_refusal", "attribution_keys",
		"attribution_reading", "backlink_ask_of_part", "backlink_count_epochs_rise", "backlink_counts_guard", "backlink_mark_artifacts",
		"backlink_mark_ask_block_refs", "backlink_mark_ask_blocks", "backlink_mark_block_refs", "backlink_mark_comment_block_refs",
		"backlink_mark_comment_blocks", "backlink_mark_document_blocks", "backlink_mark_graph_nodes", "backlink_mark_graph_tuples", "backlink_mark_links",
		"backlink_mark_message_block_refs", "backlink_mark_message_blocks", "backlink_mark_pending", "backlink_mark_refs", "backlink_mark_truncate",
		"block_grammar_owe", "block_id_key", "block_moved_to", "block_pointer_targets", "block_ref_listed", "block_schema_changed",
		"broker_revocations_notify", "check_states_head_holders", "check_states_issue_repo", "check_states_link_holders", "check_states_owe",
		"check_states_owe_check_block", "check_states_owe_commit", "check_states_owe_external_link", "check_states_owe_former_head",
		"check_states_owe_head", "check_states_owe_issue_tree", "check_states_owe_project", "check_states_owe_pull_request", "check_states_owe_result",
		"check_states_owe_retraction", "check_states_owed_notify_later", "check_states_rekey_former_heads", "check_states_repo_spellings",
		"ci_check_map_heads_owe", "ci_evidence_repository_id", "ci_suite_current", "ci_suite_newest_attempt", "ci_suite_short",
		"ci_window_evidence_current", "ci_window_evidence_stamp", "comment_list_mark", "comment_list_marks_guard", "comment_side_table_watermark",
		"comment_watermark_bump", "comment_watermarks_guard", "comments_question_revisions", "comments_search", "comments_search_term_queue",
		"comments_watermark", "comments_written_version", "dashboard_builds_last_live", "decisions_documents", "delivery_change_log",
		"delivery_change_log_pending", "delivery_changes_drain", "delivery_forget_title_only_keys", "delivery_intents_notify",
		"delivery_pull_requests_changed", "delivery_rank_advance_issue",
		"delivery_rank_advance_project", "delivery_rank_issue_revision", "delivery_rank_link_revision", "delivery_rank_setting_revision",
		"delivery_rank_visibility_revision", "delivery_run_jobs_changed", "delivery_runs_changed", "delivery_session_groups_changed",
		"delivery_settings_changed", "document_block_versions_owe", "document_blocks_question_revisions", "document_edit_notices_notify",
		"document_search_items_queue", "document_search_term_queue", "embeddings_enqueue", "embeddings_enqueue_issue", "embeddings_enqueue_issue_spec",
		"embeddings_enqueue_window", "embeddings_label_project_key", "embeddings_owner_project_key", "embeddings_write_counts_append",
		"events_issue_sessions_deleted",
		"events_issue_sessions_inserted", "events_issue_sessions_truncated", "events_issue_sessions_updated", "events_notify", "events_session_title",
		"github_rate_limits_write", "github_read_attempts_notify", "graph_nodes_question_revisions", "graph_tuples_question_revisions",
		"issue_components_issue_resolved", "issue_embedding_spec", "issue_embedding_text", "issue_facts_changed", "issue_filings_changed",
		"issue_resolved_recompute", "issue_search_vector", "issues_issue_resolved", "issues_open_notify", "issues_priority_members_delete",
		"issues_priority_members_fields", "issues_priority_members_pair", "issues_priority_members_rank", "issues_priority_members_recompute",
		"issues_search", "issues_search_items_queue", "issues_search_term_queue", "item_blocks_owe", "legion_observations_current",
		"meaning_vectors_embedding_clear_stmt", "meaning_vectors_embedding_delete_stmt", "meaning_vectors_embedding_insert",
		"meaning_vectors_embedding_truncate", "meaning_vectors_embedding_update", "meaning_vectors_fill_batch", "meaning_vectors_fill_progress",
		"meaning_vectors_owner", "meaning_vectors_owner_changed", "meaning_vectors_partition_name", "meaning_vectors_queue_owner_if_source",
		"meaning_vectors_repair_owner", "meaning_vectors_sync", "meaning_vectors_sync_owner", "merge_bot_claim_candidates", "merge_bot_claimed_heads",
		"merge_bot_claimed_issue", "merge_bot_index_staging_prefixes", "merge_bot_linked_issue", "merge_bot_mark_notice_told",
		"merge_window_design_gate_rows", "merge_window_dispatch_rows", "merge_window_event_rows", "merge_window_group_rows", "merge_window_issue_pulls",
		"merge_window_journal_claimed_dispatch_changes", "merge_window_journal_dispatch_changes", "merge_window_notify", "merge_window_workflow_rows",
		"messages_search", "messages_search_items_queue", "messages_search_term_queue", "moved_to_reach", "owner_lock", "owner_lock_fleet",
		"owner_lock_fleet_read", "owner_lock_legacy_arrival", "owner_lock_legacy_registration", "people_signin_epoch_advance", "priority_members_lock",
		"priority_members_lock_shared", "priority_members_mark_exclusive", "priority_members_recompute", "priority_members_trigger_lock",
		"priority_tuples_priority_members_recompute", "project_access_question_revisions", "projects_owner_from_default", "projects_owner_kept",
		"projects_question_revisions", "projects_session_projects_swept", "pull_request_event_window_checks_cause", "pull_request_former_heads_close",
		"pull_request_head_in_repo", "pull_request_heads_ci_record_expiry", "pull_request_heads_ci_version", "pull_request_heads_closed_at",
		"pull_request_heads_moves_to", "pull_request_heads_older_read", "pull_request_heads_unread_write", "pull_request_moves_owe",
		"pull_request_texts_keys", "pull_request_window_checks_cause", "pull_request_window_checks_version", "pull_request_window_unread_causes",
		"question_document_bump", "question_owner_bump", "question_project_bump", "question_version_bump", "recompute_issue_session",
		"record_project_made_private", "refs_decisions_forms_owe_inserted_ask_block_refs", "refs_decisions_forms_owe_inserted_block_refs",
		"refs_decisions_forms_owe_inserted_comment_block_refs", "refs_decisions_forms_owe_inserted_message_block_refs", "refs_decisions_forms_relay",
		"refs_excerpts_owed_notify", "refs_forms_owe", "refs_forms_owe_deleted", "refs_forms_owe_deleted_ask_block_refs",
		"refs_forms_owe_deleted_block_refs", "refs_forms_owe_deleted_comment_block_refs", "refs_forms_owe_deleted_message_block_refs",
		"refs_forms_owe_version", "refs_grammar_owe", "refs_grammar_owe_ask_scope", "refs_grammar_owe_version", "refs_result_forms_relay",
		"refs_store_forms_relay", "request_keys_wire_answer", "role_holders_mirror", "search_condition_words", "search_coverage_artifact_versions_refresh",
		"search_coverage_artifacts_refresh", "search_coverage_count_embeddings", "search_coverage_count_rows", "search_coverage_issue_classes",
		"search_coverage_issue_inputs", "search_coverage_issue_refresh", "search_coverage_issues_refresh", "search_coverage_truncated",
		"search_document_text", "search_items_bm25_config", "search_items_bm25_fieldnorm", "search_items_bm25_fingerprint", "search_items_bm25_min_bytes",
		"search_items_bm25_terms_of", "search_items_bm25_terms_write", "search_items_queue_by_id", "search_items_queue_notify", "search_text", "search_vector",
		"server_build_announcements_notify", "server_processes_membership_notify", "session_clause_visible", "session_content_visible",
		"sync_route_roster_session_projects", "task_progress_owe", "title_lexemes", "user_agent_thread_dismissed_clear", "user_threads_ask",
		"user_threads_comment", "user_threads_login", "user_threads_message", "user_threads_record",
	},
}

const (
	controllerRuleName       = "controllerRule"
	controllerTable          = "project_controllers"
	controllerStop           = "the function literal #1 in api.recheckAdmittedController"
	controllerStopCode       = "OAUTH_SCOPE_REQUIRED"
	controllerBindingSubject = "controller-binding"
	bindingEntryAdvice       = "send its SQL as a constant, build it from constant pieces alone, or name it in Census.ControllerBinding.Unread with why it " +
		"cannot write " + controllerTable + ", pinning the code that builds it"
)

func (r *run) controllerBindingFaults() []finding {
	if _, held := r.stops.site[controllerStop][controllerStopCode]; !held {
		return nil
	}
	binding := r.carry.table.ControllerBinding
	aside := r.aside()
	writers, orphans, faults := aside.bindingWriters(binding)
	faults = append(faults, aside.bindingValues(writers, orphans)...)
	return append(faults, aside.bindingRoutes(writers)...)
}

func (r *run) aside() *run {
	unread := *r.unread
	unread.shapes, unread.findings, unread.met, unread.unresolved = map[*call]*shape{}, map[finding]bool{}, map[string]bool{}, nil
	aside := *r
	aside.stops, aside.startupTypes, aside.unread = stops{}, nil, &unread
	return &aside
}

func (r *run) bindingFault(n *node, at place, message string) finding {
	found := r.c.findingAt(n, checkStop, message)
	found.subject = controllerBindingSubject
	if at.at.IsValid() || at.site.Path != "" {
		found.at, found.site = at.at, at.site
	}
	return found
}

func (r *run) placeOf(at place) string {
	if at.at.IsValid() {
		return r.c.place(at.at)
	}
	return at.site.Path + ":" + strconv.Itoa(at.site.Line)
}

type bindingUnread struct {
	fn     *node
	at     place
	why    string
	hash   string
	others map[*node]string
}

func (r *run) bindingWriters(binding ControllerBinding) (map[*node][]string, map[*node]bool, []finding) {
	w := r.c.newWritesWalk(r, r.carry.table, tablesWalk)
	w.scanned = r.carry.scanned
	for _, n := range r.c.all {
		if r.c.inProduction(n) {
			w.visit(n)
		}
	}
	w.settleRowReads()
	writers := map[*node][]string{}
	orphans := map[*node]bool{}
	unread := map[SiteKey]bindingUnread{}
	cache := bindingCache{built: map[*program.Text]boundRendering{}, arguments: map[string]bindingJudgement{}}
	for _, statement := range w.statements {
		if !r.c.inProduction(statement.fn) {
			continue
		}
		for _, at := range w.readings(statement) {
			if at.param && at.holder == nil {
				orphans[at.fn] = true
				continue
			}
			fn, key, judged := w.bindingRead(binding, statement, at, cache)
			switch {
			case judged.writes != "":
				writers[fn] = append(writers[fn], "at "+r.placeOf(at.at)+" "+judged.writes)
			case judged.why != "":
				each, held := unread[key]
				if !held {
					each = bindingUnread{fn: fn, at: at.at, why: judged.why, hash: judged.hash, others: map[*node]string{}}
				}
				each.others[fn] = "at " + r.placeOf(at.at) + " " + judged.why
				unread[key] = each
			}
		}
	}
	var faults []finding
	met := map[string]bool{}
	for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		listed := slices.Contains(binding.Writers, n.function())
		met[n.function()] = met[n.function()] || listed
		if !listed {
			faults = append(faults, r.bindingFault(n, place{}, n.function()+" "+strings.Join(writers[n], "; ")+
				", and Census.ControllerBinding.Writers does not name it: recheckAdmittedController's site stop holds only while every function that can write "+
				controllerTable+" is listed there and no route the controller rule admits reaches one; send the write from a listed writer, or list it"))
		}
	}
	for _, name := range binding.Writers {
		if !met[name] {
			faults = append(faults, r.c.staleAt(name, checkStop, "Census.ControllerBinding.Writers names "+name+", which sends no statement that writes "+controllerTable+
				": take it off"))
		}
	}
	reach := maps.Clone(writers)
	for _, key := range slices.SortedFunc(maps.Keys(unread), compareSites) {
		each := unread[key]
		entry, named := binding.Unread[key]
		fault := ""
		switch {
		case !named:
			advice := bindingEntryAdvice
			if each.hash != "" {
				advice += ", which hashes to " + each.hash
			}
			fault = each.fn.function() + " " + each.why + ", so the census cannot tell whether it writes " + controllerTable +
				", the binding recheckAdmittedController reads again before a controller-admitted write commits: " + advice
		case each.hash == "":
			fault = each.fn.function() + " " + each.why + ", and the census holds no text of the code that builds it, so its entry of " +
				"Census.ControllerBinding.Unread cannot pin it: send its SQL as a constant"
		case entry.Code != each.hash:
			fault = "Census.ControllerBinding.Unread pins the code that builds this statement as " + entry.Code + ", and that code now hashes to " + each.hash +
				": read the statement again and pin its hash where the entry's reason holds for it, or take the entry off"
		}
		if fault != "" {
			faults = append(faults, r.bindingFault(each.fn, each.at, fault))
			for fn, why := range each.others {
				reach[fn] = append(reach[fn], why)
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(binding.Unread), compareSites) {
		if _, met := unread[key]; !met {
			faults = append(faults, r.c.staleAt(key.Function, checkStop, "Census.ControllerBinding.Unread names its "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which is no statement of the production code whose SQL the census cannot read: take the entry off, or point it at the statement it names"))
		}
	}
	for fn, reasons := range reach {
		slices.Sort(reasons)
		reach[fn] = slices.Compact(reasons)
	}
	return reach, orphans, faults
}

type bindingJudgement struct {
	writes, why, hash string
}

type bindingCache struct {
	built     map[*program.Text]boundRendering
	arguments map[string]bindingJudgement
}

func (w *writesWalk) bindingRead(binding ControllerBinding, statement writeStatement, at reading, cache bindingCache) (*node, SiteKey, bindingJudgement) {
	switch statement.kind {
	case begins, commits, rollsBack, sendsBatch:
		return at.fn, statement.key, bindingJudgement{}
	case copies:
		return at.fn, statement.key, bindingJudgement{why: "sends a statement that copies rows into a table its SQL does not name"}
	}
	if at.holder != nil {
		return at.holder, SiteKey{Function: at.holder.name, Form: "value of " + at.fn.name, Ordinal: 1}, bindingJudgement{why: "hands " + at.fn.function() +
			" on as a value, so the census cannot read the statement a call through that value sends"}
	}
	texts := at.texts
	if at.known {
		texts = []string{at.text}
	}
	if at.fn == statement.fn {
		if len(texts) == 0 || w.builder(statement, nil).read {
			return at.fn, statement.key, w.bindingBuilt(binding, statement, cache)
		}
		for _, text := range texts {
			if writes, why := w.bindingText(binding, at, text); why == bindingUnparsed {
				return at.fn, statement.key, w.bindingBuilt(binding, statement, cache)
			} else if writes != "" || why != "" {
				return at.fn, statement.key, bindingJudgement{writes: writes, why: why}
			}
		}
		return at.fn, statement.key, bindingJudgement{}
	}
	key := SiteKey{Function: at.fn.name, Form: statement.key.Function + " " + statement.key.Form, Ordinal: statement.key.Ordinal}
	if len(texts) == 0 {
		return at.fn, key, w.bindingArgument(binding, at, cache)
	}
	for _, text := range texts {
		if writes, why := w.bindingText(binding, at, text); why == bindingUnparsed {
			return at.fn, key, w.bindingArgument(binding, at, cache)
		} else if writes != "" || why != "" {
			return at.fn, key, bindingJudgement{writes: writes, why: why}
		}
	}
	return at.fn, key, bindingJudgement{}
}

func (w *writesWalk) bindingArgument(binding ControllerBinding, at reading, cache bindingCache) bindingJudgement {
	const unread = "sends a statement whose SQL the census cannot read"
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	in, callee := w.c.code.funcs[textName(at.fn)], textName(at.callee)
	key := textName(at.fn) + "\x00" + callee + "\x00" + strconv.Itoa(at.arg)
	if judged, held := cache.arguments[key]; held {
		return judged
	}
	argument := &program.Text{Kind: program.TextAll}
	if in != nil {
		for _, call := range in.Calls {
			if call.Kind == program.TextCall && call.Name == callee && at.arg >= 0 && at.arg < len(call.Of) {
				argument.Of = append(argument.Of, call.Of[at.arg])
			}
		}
	}
	judged := bindingJudgement{why: unread + ", and the census holds no text of the argument it hands " + at.callee.function()}
	if len(argument.Of) > 0 {
		hash, others := w.c.code.closure(in, *argument)
		pieces := slices.Concat(in.Pieces, w.c.code.builtJoins(in, argument))
		judged = w.bindingJudge(binding, w.c.code.boundTexts(in, argument), others, pieces, hash)
	}
	cache.arguments[key] = judged
	return judged
}

const bindingUnparsed = "sends a statement whose text Postgres's parser does not read"

func (w *writesWalk) bindingText(binding ControllerBinding, at reading, text string) (writes, why string) {
	text = uncommented(text)
	if relations := w.relations(text); relations.parsed && !relations.unnamed && runtimeTable(at.fn, text) {
		return "", "sends a statement that writes a table its code names at run time"
	}
	return w.bindingSQL(binding, text)
}

func (w *writesWalk) bindingSQL(binding ControllerBinding, text string) (writes, why string) {
	read, relations := w.readSQL(text), w.relations(text)
	switch {
	case read.unread != "" || !relations.parsed:
		return "", bindingUnparsed
	case relations.unnamed:
		return "", "sends a statement that writes a relation Postgres's parser names none of"
	}
	drops, runs := bindingStatements(text)
	if runs != "" {
		return "", "sends a statement that " + runs
	}
	for _, dropped := range drops {
		if dropped == controllerTable || dropped == bindingSchema || slices.Contains(binding.Tables, dropped) {
			return "sends a statement that drops " + dropped, ""
		}
	}
	if writes := binding.writes(text, relations.writes, read.calls); writes != "" {
		return "sends a statement that " + writes, ""
	}
	if unlisted := binding.unlisted(read.unproven); len(unlisted) > 0 {
		return "", "sends a statement that calls " + strings.Join(unlisted, ", ") + ", which is neither a built-in the census lists as reading only nor a " +
			"function of the migrations Census.ControllerBinding.Cleared names"
	}
	return "", ""
}

const bindingSchema = "the schema public"

func bindingStatements(text string) (drops []string, runs string) {
	lower := strings.ToLower(text)
	if !slices.ContainsFunc([]string{"drop", "do", "execute", "load", "create", "extension"}, func(word string) bool { return strings.Contains(lower, word) }) {
		return nil, ""
	}
	defer func() {
		if recover() != nil {
			drops, runs = nil, "Postgres's parser does not read"
		}
	}()
	tree, err := pgquery.Parse(text)
	if err != nil {
		return nil, ""
	}
	for _, raw := range tree.GetStmts() {
		statement := raw.GetStmt()
		if explained := statement.GetExplainStmt(); explained != nil {
			statement = explained.GetQuery()
		}
		switch {
		case statement.GetDoStmt() != nil:
			runs = "runs a do block, whose code the census does not read"
		case statement.GetExecuteStmt() != nil:
			runs = "runs a prepared statement, whose SQL its text does not hold"
		case statement.GetLoadStmt() != nil:
			runs = "loads a library, whose code the census does not read"
		case statement.GetCreateExtensionStmt() != nil, statement.GetAlterExtensionStmt() != nil:
			runs = "creates or updates an extension, whose scripts the census does not read"
		case statement.GetCreateFunctionStmt() != nil, statement.GetCreateTrigStmt() != nil, statement.GetRuleStmt() != nil, statement.GetCreateEventTrigStmt() != nil:
			runs = "creates a function, a trigger or a rule, which the migrations' proof of the binding does not read"
		case statement.GetDropStmt() != nil:
			dropped := statement.GetDropStmt()
			for _, object := range dropped.GetObjects() {
				var names []string
				for _, each := range object.GetList().GetItems() {
					names = append(names, each.GetString_().GetSval())
				}
				if each := object.GetString_(); each != nil {
					names = append(names, each.GetSval())
				}
				switch kind := dropped.GetRemoveType(); {
				case len(names) == 0:
				case kind == pg_query.ObjectType_OBJECT_SCHEMA:
					if names[len(names)-1] == "public" {
						drops = append(drops, bindingSchema)
					}
				case kind == pg_query.ObjectType_OBJECT_TABLE, kind == pg_query.ObjectType_OBJECT_VIEW, kind == pg_query.ObjectType_OBJECT_MATVIEW,
					kind == pg_query.ObjectType_OBJECT_FOREIGN_TABLE:
					table := names[len(names)-1]
					if len(names) > 1 {
						table = tableName(names[len(names)-2], table)
					}
					drops = append(drops, table)
				}
			}
		}
	}
	return drops, runs
}

func (w *writesWalk) bindingRendered(binding ControllerBinding, text string) (writes, why string) {
	if !strings.Contains(text, builtNumber) && !strings.Contains(text, builtName) {
		return w.bindingSQL(binding, text)
	}
	names, why := runtimeNames(text)
	if why != "" {
		return "", "sends a statement whose text its code builds at run time, where " + why
	}
	writes, why = w.bindingSQL(binding, text)
	switch {
	case why == bindingUnparsed:
		return "", bindingUnparsed + ", with a part its code builds at run time"
	case writes != "" || why != "":
		return writes, strings.ReplaceAll(why, builtName, "a name its code builds at run time")
	}
	targets := []string{controllerTable}
	for _, cascade := range binding.Cascades {
		targets = append(targets, cascade.Table)
	}
	targets = append(targets, binding.Tables...)
	for index, name := range names {
		for _, table := range targets {
			if name.pattern != nil && !name.pattern.MatchString(table) {
				continue
			}
			var substituted strings.Builder
			from := 0
			for other, each := range names {
				substituted.WriteString(text[from:each.start])
				if other == index {
					substituted.WriteString(sanitized(table))
				} else {
					substituted.WriteString(sanitized("public"))
				}
				from = each.end
			}
			substituted.WriteString(text[from:])
			if writes, _ := w.bindingSQL(binding, substituted.String()); writes != "" {
				return "", writes + " where the name its code builds at run time is " + table
			}
		}
	}
	return "", ""
}

type runtimeName struct {
	start, end int
	pattern    *regexp.Regexp
}

func runtimeNames(text string) (names []runtimeName, why string) {
	defer func() {
		if recover() != nil {
			names, why = nil, "Postgres's scanner does not read the text"
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return nil, "Postgres's scanner does not read the text"
	}
	for _, token := range scanned.GetTokens() {
		start, end := int(token.GetStart()), int(token.GetEnd())
		word := text[start:end]
		number, name := strings.Contains(word, builtNumber), strings.Contains(word, builtName)
		if !number && !name {
			continue
		}
		switch token.GetToken() {
		case pg_query.Token_ICONST, pg_query.Token_FCONST, pg_query.Token_PARAM:
			switch {
			case name:
				return nil, "a name sits in a number"
			case start > 0 && text[start-1] == '-':
				return nil, "a number follows a minus, which a negative number would turn into a comment"
			}
		case pg_query.Token_SCONST, pg_query.Token_USCONST, pg_query.Token_BCONST, pg_query.Token_XCONST:
			if name {
				return nil, "a name sits in a string constant, which a quote in the name can end"
			}
		case pg_query.Token_C_COMMENT, pg_query.Token_SQL_COMMENT:
			if name {
				return nil, "a name sits in a comment, which the name can end"
			}
		case pg_query.Token_IDENT:
			if name {
				if word != sanitized(builtName) {
					return nil, "a name is part of a longer name"
				}
				names = append(names, runtimeName{start: start, end: end})
				continue
			}
			spelled := tokenName(text, token)
			if !strings.HasPrefix(word, `"`) {
				spelled = strings.ToLower(spelled)
			}
			names = append(names, runtimeName{start: start, end: end,
				pattern: regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(spelled), builtNumber, "[0-9]+") + "$")})
		default:
			return nil, "a part joins a token the census does not read"
		}
	}
	return names, ""
}

func (w *writesWalk) bindingBuilt(binding ControllerBinding, statement writeStatement, cache bindingCache) bindingJudgement {
	built := w.builder(statement, nil)
	if !built.read {
		return bindingJudgement{why: "sends a statement whose SQL the census cannot read"}
	}
	rendered, held := cache.built[built.text]
	if !held {
		rendered = w.c.code.boundTexts(built.in, built.text)
		cache.built[built.text] = rendered
	}
	return w.bindingJudge(binding, rendered, built.others, slices.Concat(built.pieces, w.c.code.builtJoins(built.in, built.text)), built.hash)
}

func (w *writesWalk) bindingJudge(binding ControllerBinding, rendered boundRendering, others, pieces []string, hash string) bindingJudgement {
	const unread = "sends a statement whose SQL the census cannot read"
	data := slices.ContainsFunc(rendered.texts, func(text string) bool { return strings.Contains(text, strings.TrimSpace(builtPart)) })
	switch {
	case rendered.more && len(others) > 0:
		return bindingJudgement{why: unread + ", built at run time into more than " + strconv.Itoa(maxBuiltTexts) + " texts", hash: hash}
	case data:
		leaves := rendered.data
		if len(leaves) == 0 {
			leaves = []string{"a part its code builds at run time"}
		}
		return bindingJudgement{why: unread + ", built from " + strings.Join(leaves, "; ") + ", which no constant holds", hash: hash}
	case !rendered.more:
		judged := true
		for _, text := range rendered.texts {
			writes, why := w.bindingRendered(binding, text)
			switch {
			case writes != "":
				return bindingJudgement{writes: writes}
			case why == bindingUnparsed:
				judged = false
			case why != "":
				return bindingJudgement{why: why, hash: hash}
			}
		}
		if judged {
			return bindingJudgement{}
		}
	}
	for _, name := range binding.named() {
		pattern := regexp.MustCompile(sqltext.TablePattern(name))
		if slices.ContainsFunc(pieces, pattern.MatchString) {
			return bindingJudgement{writes: unread + ", built from pieces that name " + name + " in texts Postgres's parser does not read"}
		}
	}
	if unlisted := binding.unlisted(w.unprovenPieces(pieces)); len(unlisted) > 0 {
		return bindingJudgement{why: unread + ", built from pieces that call " + strings.Join(unlisted, ", ") + ", which is neither a built-in the census lists as " +
			"reading only nor a function of the migrations Census.ControllerBinding.Cleared names", hash: hash}
	}
	return bindingJudgement{}
}

func (binding ControllerBinding) named() []string {
	names := []string{controllerTable}
	for _, cascade := range binding.Cascades {
		names = append(names, cascade.Table)
	}
	return slices.Concat(names, binding.Tables, binding.Functions)
}

var tablelessBuiltins = map[string]string{
	"pg_current_xact_id": "it assigns the transaction an id where it holds none, which writes no table",
}

func writesNoTable(name string) bool {
	_, tableless := tablelessBuiltins[name]
	return tableless || lockingFunction(name)
}

func (binding ControllerBinding) unlisted(unproven []string) []string {
	return slices.DeleteFunc(slices.Clone(unproven), func(name string) bool {
		return writesNoTable(name) || slices.Contains(binding.Cleared, name)
	})
}

func (binding ControllerBinding) writes(text string, writes, calls []string) string {
	for _, table := range writes {
		switch {
		case table == controllerTable:
			return "writes " + controllerTable
		case slices.Contains(binding.Tables, table):
			return "writes " + table + ", whose trigger or rule writes " + controllerTable
		}
	}
	for _, cascade := range binding.Cascades {
		if slices.Contains(writes, cascade.Table) && cascades(text, cascade) {
			return "writes " + cascade.Table + ", whose foreign key action writes " + controllerTable
		}
	}
	for _, name := range calls {
		if slices.Contains(binding.Functions, name) {
			return "calls " + name + ", whose body writes " + controllerTable
		}
	}
	return ""
}

func cascades(text string, cascade BindingCascade) bool {
	tree, err := pgquery.Parse(text)
	if err != nil {
		return true
	}
	updates := func(targets []*pg_query.Node) bool {
		return slices.ContainsFunc(targets, func(target *pg_query.Node) bool {
			return slices.Contains(cascade.Columns, target.GetResTarget().GetName())
		})
	}
	found := false
	var visit func(message protoreflect.Message)
	visit = func(message protoreflect.Message) {
		switch x := message.Interface().(type) {
		case *pg_query.DeleteStmt:
			found = found || cascade.Delete && relationName(x.GetRelation()) == cascade.Table
		case *pg_query.TruncateStmt:
			for _, relation := range x.GetRelations() {
				found = found || cascade.Delete && relationName(relation.GetRangeVar()) == cascade.Table
			}
		case *pg_query.UpdateStmt:
			found = found || relationName(x.GetRelation()) == cascade.Table && updates(x.GetTargetList())
		case *pg_query.InsertStmt:
			found = found || relationName(x.GetRelation()) == cascade.Table && updates(x.GetOnConflictClause().GetTargetList())
		case *pg_query.MergeStmt:
			for _, each := range x.GetMergeWhenClauses() {
				clause := each.GetMergeWhenClause()
				found = found || relationName(x.GetRelation()) == cascade.Table &&
					(cascade.Delete && clause.GetCommandType() == pg_query.CmdType_CMD_DELETE || updates(clause.GetTargetList()))
			}
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message())
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.ProtoReflect())
	return found
}

func (r *run) bindingMembers(writers map[*node][]string) map[*node]*node {
	var origins []*node
	for _, n := range r.c.all {
		if r.c.inProduction(n) {
			origins = append(origins, n)
		}
	}
	callers := map[*node][]*node{}
	for _, each := range r.walkFrom("", origins...).edges {
		callers[each.callee] = append(callers[each.callee], each.caller)
	}
	for _, n := range r.c.all {
		for _, literal := range n.literals {
			callers[literal] = append(callers[literal], n)
		}
	}
	reaches := map[*node]*node{}
	var queue []*node
	for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		reaches[n] = n
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, caller := range callers[n] {
			if _, held := reaches[caller]; !held && r.c.inProduction(caller) {
				reaches[caller] = reaches[n]
				queue = append(queue, caller)
			}
		}
	}
	return reaches
}

func (r *run) bindingValues(writers map[*node][]string, orphans map[*node]bool) []finding {
	if len(writers) == 0 && len(orphans) == 0 {
		return nil
	}
	members := r.bindingMembers(writers)
	for n := range orphans {
		if _, held := members[n]; !held {
			members[n] = n
		}
	}
	var faults []finding
	fault := func(n *node, at place, how string) {
		writes := "reaches " + members[n].function() + ", which writes " + controllerTable
		switch {
		case members[n] == n && writers[n] == nil:
			faults = append(faults, r.bindingFault(n, at, n.name+" sends a statement that is its parameter, which no call the census reads supplies, and "+how+
				", where the census cannot read the statement a call through it hands it: call it by name"))
			return
		case members[n] == n:
			writes = "writes " + controllerTable
		}
		faults = append(faults, r.bindingFault(n, at, n.name+" "+writes+", and "+how+", where the census cannot hold every call through it to a route the "+
			"controller rule admits: call it by name, or keep the write off it"))
	}
	info := r.c.pass.TypesInfo
	handlers := map[*ast.Ident]bool{}
	for _, each := range r.c.read.Declared {
		if handler := namingIdent(each.Fields[routes.FieldHandler]); handler != nil {
			handlers[handler] = true
		}
	}
	member := func(expression ast.Expr) *node {
		fn, _ := info.Uses[namingIdent(expression)].(*types.Func)
		if fn == nil {
			return nil
		}
		n := r.c.nodeOf(fn)
		if _, held := members[n]; !held {
			return nil
		}
		return n
	}
	for _, file := range r.c.files {
		called := map[*ast.Ident]bool{}
		invoked := map[*ast.FuncLit]bool{}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.GoStmt:
				if n := member(x.Call.Fun); n != nil {
					fault(n, place{at: x.Pos()}, "a go statement runs it")
				}
				if literal, ok := ast.Unparen(x.Call.Fun).(*ast.FuncLit); ok {
					if n := r.c.byLit[literal]; n != nil {
						if _, held := members[n]; held {
							fault(n, place{at: x.Pos()}, "a go statement runs it")
						}
					}
				}
			case *ast.CallExpr:
				fun := ast.Unparen(x.Fun)
				switch generic := fun.(type) {
				case *ast.IndexExpr:
					fun = generic.X
				case *ast.IndexListExpr:
					fun = generic.X
				}
				if ident := namingIdent(fun); ident != nil {
					called[ident] = true
				}
				if literal, ok := ast.Unparen(x.Fun).(*ast.FuncLit); ok {
					invoked[literal] = true
				}
			}
			return true
		})
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.Ident:
				if n := member(x); n != nil && !called[x] && !handlers[x] {
					fault(n, place{at: x.Pos()}, "its value is taken here")
				}
			case *ast.FuncLit:
				if n := r.c.byLit[x]; n != nil && !invoked[x] {
					if _, held := members[n]; held {
						fault(n, place{at: x.Pos()}, "it is a function literal whose value is taken")
					}
				}
			}
			return true
		})
	}
	for _, n := range slices.SortedFunc(maps.Keys(members), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api || n.fn == nil {
			continue
		}
		switch {
		case n.literal():
			fault(n, place{}, "it is a function literal whose value is taken")
		case r.c.takenAsValue(n):
			fault(n, place{}, "its package takes its value")
		}
		for _, c := range n.calls {
			if c.goes {
				for _, callee := range c.callees {
					if _, held := members[callee]; held {
						fault(callee, place{}, "a go statement of "+n.name+" runs it")
					}
				}
			}
		}
	}
	return faults
}

func (r *run) bindingRoutes(writers map[*node][]string) []finding {
	rule, _ := r.c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	if rule == nil {
		return nil
	}
	declared := map[*routes.Declaration]routes.Declared{}
	for _, each := range r.c.read.Declared {
		declared[each.Declaration] = each
	}
	var layers []*node
	if routeLayers := r.c.apiNode(routeLayersName); routeLayers != nil {
		layers = append(layers, routeLayers)
	}
	var assigned map[string]bool
	reached := map[*node][]string{}
	var faults []finding
	for _, route := range r.c.read.Table.Routes() {
		each, ok := declared[route.Declaration]
		if !ok {
			continue
		}
		fault := func(message string) {
			faults = append(faults, finding{at: each.Call.Pos(), check: checkStop, subject: controllerBindingSubject, message: route.Name() + ": " + message})
		}
		why := each.Alternatives.Unread
		for _, variable := range each.Alternatives.Through {
			if assigned == nil {
				assigned = assignedVars(r.c.prog)
			}
			if assigned[variable.Pkg().Path()+"."+variable.Name()] {
				why = "it takes them from " + variable.Name() + ", which a function assigns"
				break
			}
		}
		if !slices.ContainsFunc(each.Alternatives.Values, func(value constant.Value) bool { return constant.Compare(value, token.EQL, rule.Val()) }) {
			if why != "" {
				fault("the census cannot read whether the controller rule admits it, since " + why + ", so it cannot tell whether a route the rule admits writes " +
					controllerTable + ": write OAuthAlternative and each authority's Alternative as constants, and Authorities as a literal or a package-level " +
					"variable no function assigns")
			}
			continue
		}
		var handler *node
		if each.Handler != nil {
			handler = r.c.nodeOf(each.Handler)
		}
		if handler == nil {
			fault("the controller rule admits it, and the census cannot read its handler, so it cannot tell whether the route writes " + controllerTable)
			continue
		}
		found, read := reached[handler]
		if !read {
			visited := r.walkFrom(route.Name(), append([]*node{handler}, layers...)...).visited
			for _, n := range slices.SortedFunc(maps.Keys(writers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
				if visited[n] {
					found = append(found, n.function()+", which "+strings.Join(writers[n], "; "))
				}
			}
			reached[handler] = found
		}
		if len(found) > 0 {
			fault("the controller rule admits it, and the walk from its handler and its layers, every stop entered, reaches " + strings.Join(found, "; and ") +
				". recheckAdmittedController reads the route's binding in " + controllerTable + " again before the write commits and refuses " + controllerStopCode +
				" where it changed, and the site stop of capabilitycensus.Stops holds that refusal only while no route the rule admits reaches a writer of the " +
				"binding: take the call off the route or the route off the controller rule, or take the site stop off, and the census then holds the judges to the refusal")
		}
	}
	return faults
}
