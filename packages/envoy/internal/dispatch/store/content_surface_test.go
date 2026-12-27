package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func init() {
	registerRowSecurityKeyCases("content", contentRowSecurityKeyCases)
}

func contentRowSecurityKeyCases(t *testing.T, database *Store) []rowSecurityKeyCase {
	t.Helper()
	relatedChecks := contentInsertOnlyCatalogKeyCase("recorded-related-checks", "related_checks", nil,
		"api.server.recordRelatedChecks writes relatedCheckInsert with ON CONFLICT (id) DO NOTHING; no production writer updates an existing check.")
	relatedChecks.MoveNotApplicable = "A related check states the project recorded when the check ran, and no writer updates a stored check."
	pushWaits := contentInsertOnlyCatalogKeyCase("push-waits", "push_waits", nil,
		"push.Sender.reconcile in push/deliveries.go and pushstore.seedWaits in push/pushstore/subscriptions.go insert new waits and delete ended waits; neither updates an existing push_waits row.")
	pushWaits.MoveNotApplicable = "No request gives an ask another issue or document, so its waits keep its project."
	cases := []rowSecurityKeyCase{
		contentWriterKeyCase(),
		contentConversationFileKeyCase(),
		contentCopiedSourceKeyCase(),
		contentSearchRecordKeyCase(),
		contentIndexedVersionKeyCase(),
<<<<<<< 05a4f6ee
		contentRetainedSearchQueueKeyCase(),
		contentRetainedSpecMarkerKeyCase(),
		contentInboxThreadKeyCase(),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		contentRetainedSearchQueueKeyCase(),
=======
		contentSearchQueueKeyCase(),
>>>>>>> origin/legion/i19-e812
		contentNearCopyCheckKeyCase(),
		relatedChecks,
		contentSessionOwnersKeyCase(),
		contentInsertOnlyCatalogKeyCase("recorded-command-posts", "going_request_posts", moveContentCatalogRuns,
			"api.server.recordGoingPosts inserts each source post identity; it never updates a recorded post row."),
		contentInsertOnlyCatalogKeyCase("recorded-command-sources", "going_request_sources", moveContentCatalogRuns,
			"api.server.recordGoingSources inserts each model input identity with ON CONFLICT DO NOTHING; no production writer updates an existing source row."),
		pushWaits,
		contentIssueChildrenKeyCase(),
		contentIssueTargetsKeyCase(),
	}
	for _, family := range []contentCatalogFamily{
		{"self-stated-projects", []string{"architecture_snapshots", "architecture_sources", "component_depends", "component_facts", "components", "core_outage_effects", "core_outage_items", "legion_current", "legion_event_cursors", "legion_event_parts", "legion_observations", "legion_reads", "legion_settings", "meaning_vectors", "meaning_vectors_default", "project_access", "project_controllers", "project_privacy_acks", "project_privacy_preparations", "project_rank_orders", "project_role_holder_marks", "projects", "question_project_revisions", "search_term_stats", "search_term_totals", "search_text_versions", "spec_check_results", "spec_check_run_reads", "spec_sources"}, contentSeedOverrides, nil, "These rows state the project in their original project identity column; no parent or writing credential can move that identity.", ""},
<<<<<<< 05a4f6ee
		{"fixed-issue-and-project-document-parents", []string{"artifact_reviews", "artifact_version_forms", "check_result_retractions", "check_results", "check_state_serials", "check_state_sets", "check_states", "decision_keeps", "design_gate_changes", "design_gate_publications", "design_gates", "embedding_issue_sources", "embeddings", "event_write_ids", "handoffs", "issue_component_members", "issue_components", "issue_sessions", "question_owner_revisions", "search_coverage_issues", "user_document_reads", "user_issue_state"}, contentSeedOverrides, nil, "No request changes the project of an issue or of a project's document, so a row below one keeps the project it was written with.", ""},
		{"live-message-parents", []string{"message_block_state", "message_blocks", "message_send_request_keys", "user_agent_thread_dismissed"}, contentSeedOverrides, moveContentCatalogMessages, "", ""},
		{"live-conversation-document-parents", []string{"artifact_deletions", "artifact_retirements", "artifact_version_counts", "comment_watermarks", "doc_ask_block_authors", "doc_closed_edit_sources", "doc_conditional_edit_queue", "doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", "document_block_versions", "document_edit_notices", "embedding_window_states", "file_text", "question_document_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed", "write_suggestions"}, conversationSeedOverrides, moveContentConversationDocument, "", ""},
		{"live-conversation-post-parents", []string{"answer_agreements", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_list_marks", "comment_mentions", "comment_thread_follows", "definitions", "item_person_mentions", "kept_delivery_expiries", "user_ask_snooze", "word_questions"}, conversationSeedOverrides, moveContentConversationPosts, "", ""},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		{"fixed-issue-message-and-project-document-parents", []string{"artifact_reviews", "artifact_version_forms", "check_result_retractions", "check_results", "check_state_serials", "check_state_sets", "check_states", "decision_keeps", "design_gate_changes", "design_gate_publications", "design_gates", "embedding_issue_sources", "embeddings", "event_write_ids", "handoffs", "issue_component_members", "issue_components", "issue_sessions", "message_block_state", "message_blocks", "message_send_request_keys", "question_owner_revisions", "search_coverage_issues", "user_agent_thread_dismissed", "user_document_reads", "user_issue_state", "user_threads"}, contentSeedOverrides, nil, "No request changes the project of an issue, of a message or of a project's document, so a row below one keeps the project it was written with.", ""},
		{"live-conversation-document-parents", []string{"artifact_deletions", "artifact_retirements", "artifact_version_counts", "comment_watermarks", "doc_ask_block_authors", "doc_closed_edit_sources", "doc_conditional_edit_queue", "doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", "document_block_versions", "document_edit_notices", "embedding_window_states", "file_text", "question_document_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed", "write_suggestions"}, conversationSeedOverrides, moveContentConversationDocument, "", ""},
		{"live-conversation-post-parents", []string{"answer_agreements", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_list_marks", "comment_mentions", "comment_thread_follows", "definitions", "item_person_mentions", "kept_delivery_expiries", "user_ask_snooze", "word_questions"}, conversationSeedOverrides, moveContentConversationPosts, "", ""},
		{"retained-issue-history-markers", []string{"search_text_versions_spec"}, contentSeedOverrides, nil, "A spec-vector marker takes the project of its exact issue history row, and no request changes that row's project.", ""},
=======
		{"fixed-issue-message-and-project-document-parents", []string{"artifact_reviews", "artifact_version_forms", "check_result_retractions", "check_results", "check_state_serials", "check_state_sets", "check_states", "decision_keeps", "design_gate_changes", "design_gate_publications", "design_gates", "embedding_issue_sources", "embeddings", "event_write_ids", "handoffs", "issue_component_members", "issue_components", "issue_sessions", "message_block_state", "message_blocks", "message_send_request_keys", "question_owner_revisions", "search_coverage_issues", "user_agent_thread_dismissed", "user_document_reads", "user_issue_state", "user_threads"}, contentSeedOverrides, nil, "No request changes the project of an issue, of a message or of a project's document, so a row below one keeps the project it was written with.", ""},
		{"live-conversation-document-parents", []string{"artifact_deletions", "artifact_retirements", "artifact_version_counts", "doc_ask_block_authors", "doc_closed_edit_sources", "doc_conditional_edit_queue", "doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", "document_block_versions", "document_edit_notices", "embedding_window_states", "file_text", "question_document_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed"}, conversationSeedOverrides, moveContentConversationDocument, "", ""},
		{"fixed-post-parents", []string{"answer_agreements", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_list_marks", "comment_mentions", "comment_thread_follows", "comment_watermarks", "definitions", "item_person_mentions", "kept_delivery_expiries", "user_ask_snooze", "word_questions", "write_suggestions"}, contentSeedOverrides, nil, "No request gives a comment, an ask or a message another issue or document, so what is made from one keeps its project.", ""},
		{"retained-issue-history-markers", []string{"search_text_versions_spec"}, contentSeedOverrides, nil, "A spec-vector marker takes the project of its exact issue history row, and no request changes that row's project.", ""},
>>>>>>> origin/legion/i19-e812
		{"copied-document-and-post-history", []string{"doc_checkpoints", "doc_snapshots", "doc_updates", "outbox_role_copy_expiries", "post_body_history", "project_access_changes"}, contentSeedOverrides, nil, "Document checkpoints, snapshots and updates retain the document protection stamped with their stored bytes; body history retains its post protection, and event-derived rows follow the event's immutable copied home, not a later source move.", ""},
		{"command-runs-and-plans", []string{"going_events", "going_plan_landings", "going_plan_rows", "going_plans", "going_requests", "going_run_events", "going_run_steps", "going_runs"}, contentSeedOverrides, moveContentCatalogRuns, "", ""},
		{"personal-state", []string{"user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state"}, contentSeedOverrides, nil, "Personal agent state belongs to its login, not to any project of the session named in its address.", "person:carol"},
		{"deployment-roster", []string{"route_roster"}, contentSeedOverrides, nil, "The roster is deployment-owned and has no project parent or writing credential.", "deployment"},
		{"broadcast-writing-credential", []string{"broadcasts"}, contentSeedOverrides, moveContentCatalogBroadcast, "", ""},
	} {
		cases = append(cases, contentCatalogKeyCase(family))
	}
	return cases
}

type contentCatalogFamily struct {
	name   string
	tables []string
	seeds  func(string) map[string]string
	move   func(*testing.T, *Store) map[string]string
	reason string
	owner  string
}

func contentCatalogKeyCase(family contentCatalogFamily) rowSecurityKeyCase {
	tables, owner := family.tables, family.owner
	var identities, written map[string]string
	fixture := rowSecurityKeyCase{
		Name:              family.name,
		Tables:            tables,
		MoveNotApplicable: family.reason,
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			seedContentRows(t, database, tables, family.seeds)
			if slices.Contains(tables, "question_document_revisions") {
				contentExec(t, database, `update question_document_revisions set weight = 7`)
			}
			identities = contentCatalogIdentities(t, database, tables, owner)
		},
		WriteOld: func(t *testing.T, database *Store) {
			for _, table := range tables {
				if RowSecurityClasses[table].PartitionOf != "" {
					continue
				}
				assignment, found := contentOldAssignments[table]
				if !found {
					t.Fatalf("%s has no real old-style writer UPDATE", table)
				}
				statement := "update " + pgx.Identifier{"public", table}.Sanitize() + " t set " + assignment
				if table == "asks" {
					var writtenAt string
					var rows int
					if err := database.Pool.QueryRow(context.Background(), "with written as ("+statement+
						" returning 1) select to_jsonb(now())::text, count(*) from written").Scan(&writtenAt, &rows); err != nil || rows == 0 {
						t.Fatalf("the old ask edit wrote %d rows (%v)", rows, err)
					}
					written = contentAskEdit(writtenAt)
					continue
				}
				contentExec(t, database, statement)
			}
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			wantProject := "SEEDA"
			if phase == "moved" {
				wantProject = "SEEDB"
			}
			for _, table := range tables {
				key := pgx.Identifier{RowSecurityClasses[table].KeyColumn()}.Sanitize()
				placement, want := "t."+key+" = $2", wantProject
				if owner != "" {
					placement, want = "t."+key+" is null and t.owner = $2", owner
				}
				identity, data := "(seeded.identity -> 'key')", "((seeded.identity -> 'data') || $3::jsonb)"
				if table == "asks" && written[table] != "" {
					question := "(seeded.identity -> 'data' ->> 'question') || ' writer update'"
					search := "public.search_vector('', public.search_text((" + question +
						") || ' ' || public.ask_search_suffix(seeded.identity -> 'data' -> 'options', seeded.identity -> 'data' -> 'answer')))"
					data = "(" + data + " || jsonb_build_object('question', " + question + ", 'search', " + search + "))"
				}
				if phase == "moved" && table == "question_document_revisions" {
					identity += " - 'xid'"
					data += " - 'xid'"
					placement += " and t.xid::xid = (select a.xmin from public.artifacts a where a.id = t.artifact_id)" +
						" and t.xid > (seeded.identity -> 'data' ->> 'xid')::xid8"
				}
				var missing int
				statement := "select count(*) from (select identity, count(*) as seeded_count from " +
					"jsonb_array_elements($1::jsonb) seeded(identity) group by identity) seeded where " +
					"(select count(*) from " + pgx.Identifier{"public", table}.Sanitize() +
					" t where to_jsonb(t) @> (" + identity + ") and " +
					"to_jsonb(t) @> (" + data + ") and (" + placement + ")) < seeded.seeded_count"
				if err := database.Pool.QueryRow(context.Background(), statement, identities[table], want, cmp.Or(written[table], "{}")).Scan(&missing); err != nil || missing != 0 {
					t.Errorf("%s has %d seeded identities missing their expected data and literal placement %s in phase %s (%v)", table, missing, want, phase, err)
				}
				if table == "question_document_revisions" {
					wantWeight := "7"
					if phase == "moved" || phase == "old-write" {
						wantWeight = "8"
					}
					contentWant(t, database, `select coalesce(string_agg(weight::text, ','), '') from question_document_revisions`, wantWeight)
				}
			}
		},
	}
	if family.move != nil {
		fixture.Move = func(t *testing.T, database *Store) { written = family.move(t, database) }
	}
	return fixture
}

func contentAskEdit(writtenAt string) map[string]string {
	return map[string]string{
		"asks":            `{"edited_at":` + writtenAt + `}`,
		"ask_block_state": `{"owed_at":` + writtenAt + `,"windows_owed_at":` + writtenAt + `}`,
	}
}

func contentInsertOnlyCatalogKeyCase(name, table string, move func(*testing.T, *Store) map[string]string, writerReason string) rowSecurityKeyCase {
	fixture := contentCatalogKeyCase(contentCatalogFamily{name: name, tables: []string{table}, seeds: contentSeedOverrides, move: move})
	fixture.WriteOld = nil
	fixture.WriteOldNotApplicable = writerReason
	return fixture
}

var contentOldAssignments = map[string]string{
	"answer_agreements":            "agreed_at = agreed_at + interval '1 microsecond'",
	"architecture_snapshots":       "files = files || '{\"writer_update\":true}'::jsonb",
	"architecture_sources":         "last_error = 'writer update'",
	"artifact_deletions":           "delete_count = delete_count + 1",
	"artifact_retirements":         "updates_through = updates_through + 1",
	"artifact_reviews":             "reason = 'writer update'",
	"artifact_version_counts":      "version_count = version_count + 1",
	"artifact_version_forms":       "schema_version = coalesce(schema_version, 1) + 1",
	"ask_block_state":              "next_block = next_block + 1",
	"ask_block_texts":              "text = coalesce(text, '') || ' writer update'",
	"ask_blocks":                   "excerpt = excerpt || ' writer update'",
	"ask_followers":                "since = since + interval '1 microsecond'",
	"ask_rewrites":                 "reason = 'writer update'",
	"asks":                         "question = question || ' writer update', options = options, multiple = multiple, urgency = urgency, edited_at = now()",
	"broadcasts":                   "body = body || ' writer update'",
	"check_result_retractions":     "reason = reason || ' writer update'",
	"check_results":                "observed = observed || ' writer update'",
	"check_state_serials":          "serial = serial + 1",
	"check_state_sets":             "checks = array_append(checks, 'writer update')",
	"check_states":                 "reason = reason || ' writer update'",
	"comment_block_state":          "next_block = next_block + 1",
	"comment_block_texts":          "text = coalesce(text, '') || ' writer update'",
	"comment_blocks":               "excerpt = excerpt || ' writer update'",
	"comment_fallback_copies":      "attempt_count = attempt_count + 1",
	"comment_list_marks":           "seq = seq + 1",
	"comment_mentions":             "resolved_session_id = 'updated-recipient'",
	"comment_thread_follows":       "follows = not follows",
	"comment_watermarks":           "seq = seq + 1",
	"component_depends":            "kind = case when kind = 'runtime' then 'build' else 'runtime' end",
	"component_facts":              "digest = 'writer update'",
	"components":                   "title = title || ' writer update'",
	"core_outage_effects":          "last_error = last_error || ' writer update'",
	"core_outage_items":            "dispatch_issue = dispatch_issue || ' writer update'",
	"decision_keeps":               "kept_at = kept_at + interval '1 microsecond'",
	"definitions":                  "failure = 'writer update'",
	"design_gate_changes":          "changed_at = changed_at + interval '1 microsecond'",
	"design_gate_publications":     "published_at = published_at + interval '1 microsecond'",
	"design_gates":                 "artifact_id = artifact_id || '-updated'",
	"doc_ask_block_authors":        "recorded_at = recorded_at + interval '1 microsecond'",
	"doc_checkpoints":              "ceiling = ceiling + 1",
	"doc_closed_edit_sources":      "last_actor = '{\"kind\":\"user\",\"id\":\"dave\"}'",
	"doc_conditional_edit_queue":   "queued = queued + 1",
	"doc_guarded_ranges":           "length = length + 1",
	"doc_pending_authors":          "written_through = written_through + 1",
	"doc_refused_clients":          "cause = cause || ' writer update'",
	"doc_retired_clients":          "client = client + 100",
	"doc_snapshots":                "state = state || decode('01','hex')",
	"doc_updates":                  "content_changed = not content_changed",
	"document_block_versions":      "store_owed_rule = store_owed_rule + 1",
	"document_edit_notices":        "to_version = to_version + 1",
	"embedding_issue_sources":      "source = source || ' writer update'",
	"embedding_window_states":      "block_state = block_state || ' writer update'",
	"embeddings":                   "attempt_count = attempt_count + 1",
	"event_write_ids":              "created_at = created_at + interval '1 microsecond'",
	"file_text":                    "failures = failures + 1",
	"going_events":                 "data = data || '{\"writer_update\":true}'::jsonb",
	"going_plan_landings":          "reversal = '{\"plan\":1,\"row\":0,\"fields\":[]}'::jsonb",
	"going_plan_rows":              "shown = json_build_object('writer_update', true)",
	"going_plans":                  "summary = summary || ' writer update'",
	"going_requests":               "words = words || ' writer update'",
	"going_run_events":             "data = data || '{\"writer_update\":true}'::jsonb",
	"going_run_steps":              "note = note || ' writer update'",
	"going_runs":                   "words = words || ' writer update'",
	"handoffs":                     "body = body || ' writer update'",
	"issue_component_members":      "component_id = component_id || '-updated'",
	"issue_components":             "reason = 'writer update'",
	"issue_sessions":               "first_at = first_at - interval '1 microsecond'",
	"item_person_mentions":         "writer = '{\"kind\":\"user\",\"id\":\"dave\"}'",
	"kept_delivery_expiries":       "forward_unconfirmed = not forward_unconfirmed",
	"legion_current":               "value = value || '{\"writer_update\":true}'::jsonb",
	"legion_event_cursors":         "read_holds = read_holds + 1",
	"legion_event_parts":           "events = events || ' writer update'",
	"legion_observations":          "value = value || '{\"writer_update\":true}'::jsonb",
	"legion_reads":                 "bytes = bytes + 1",
	"legion_settings":              "state_url = state_url || '/updated'",
	"meaning_vectors":              "model = model || '-updated'",
	"message_block_state":          "body_sha256 = 'writer update'",
	"message_blocks":               "excerpt = excerpt || ' writer update'",
	"message_send_request_keys":    "send_request_key = send_request_key || '-updated'",
	"outbox_role_copy_expiries":    "attempt_count = attempt_count + 1",
	"post_body_history":            "body = body || ' writer update'",
	"project_access":               "added_at = added_at + interval '1 microsecond'",
	"project_access_changes":       "principal = principal || '-updated'",
	"project_controllers":          "session = 'updated-controller'",
	"project_privacy_acks":         "acked_at = acked_at + interval '1 microsecond'",
	"project_privacy_preparations": "asked_at = asked_at + interval '1 microsecond'",
	"project_rank_orders":          "rank_order = 'board_rank_alone'",
	"project_role_holder_marks":    "marked_at = marked_at + interval '1 microsecond'",
	"projects":                     "name = name || ' writer update'",
	"question_document_revisions":  "weight = weight + 1",
	"question_owner_revisions":     "weight = weight + 1",
	"question_project_revisions":   "weight = weight + 1",
	"question_version_revisions":   "weight = weight + 1",
	"reference_excerpt_freshness":  "version = version + 1",
	"reference_excerpt_owed":       "version = version + 1",
	"route_roster":                 "reason = reason || ' writer update'",
	"search_coverage_issues":       "inputs = inputs || ' writer update'",
	"search_term_stats":            "ndoc = ndoc + 1",
	"search_term_totals":           "items = items + 1",
	"search_text_versions":         "body = body || ' writer update'",
	"search_text_versions_spec":    "spec_vector_bytes = coalesce(spec_vector_bytes, 0) + 1",
	"spec_check_results":           "attestation = attestation || '{\"writer_update\":true}'::jsonb",
	"spec_check_run_reads":         "read_at = read_at + interval '1 microsecond'",
	"spec_sources":                 "branch = 'updated-branch'",
	"user_agent_pin":               "pinned_at = pinned_at + interval '1 microsecond'",
	"user_agent_read":              "read_through = read_through + interval '1 microsecond'",
	"user_agent_reply_read":        "reply_id = '55000000-0000-4000-8000-000000000001'",
	"user_agent_state":             "cleared_before = cleared_before + interval '1 microsecond'",
	"user_agent_thread_dismissed":  "dismissed_at = dismissed_at + interval '1 microsecond'",
	"user_ask_snooze":              "snoozed_until = snoozed_until + interval '1 microsecond'",
	"user_document_reads":          "version = version + 1",
	"user_issue_state":             "pinned = not pinned",
	"user_threads":                 "read_through = read_through + interval '1 microsecond'",
	"word_questions":               "attempts = attempts + 1",
	"write_suggestions":            "swept = true",
}

func contentCatalogIdentities(t *testing.T, database *Store, tables []string, owner string) map[string]string {
	t.Helper()
	identities := map[string]string{}
	for _, table := range tables {
		columns, _ := rowSecurityStoredProtection(t, database, table)
		assignment := contentOldAssignments[table]
		if RowSecurityClasses[table].PartitionOf != "" {
			assignment = contentOldAssignments[RowSecurityClasses[table].PartitionOf]
		}
		if column, _, found := strings.Cut(assignment, " = "); found && table != "asks" {
			columns = append(columns, column)
		}
		key := pgx.Identifier{RowSecurityClasses[table].KeyColumn()}.Sanitize()
		placement, want := "t."+key+" = $2", "SEEDA"
		if owner != "" {
			placement, want = "t."+key+" is null and t.owner = $2", owner
		}
		identity := "to_jsonb(t) - $1::text[]"
		switch table {
		case "going_requests", "going_runs", "broadcasts", "asks":
			identity = "jsonb_build_object('id', t.id)"
		case "ask_block_state":
			identity = "jsonb_build_object('ask_id', t.ask_id)"
		case "comment_block_state":
			identity = "jsonb_build_object('comment_id', t.comment_id)"
		}
		var encoded string
		statement := "select coalesce(jsonb_agg(jsonb_build_object('key', " + identity + ", 'data', to_jsonb(t) - $1::text[])), '[]'::jsonb)::text from " +
			pgx.Identifier{"public", table}.Sanitize() + " t where " + placement
		if err := database.Pool.QueryRow(context.Background(), statement, columns, want).Scan(&encoded); err != nil {
			t.Fatalf("record seeded identities of %s: %v", table, err)
		}
		var rows []json.RawMessage
		if err := json.Unmarshal([]byte(encoded), &rows); err != nil || len(rows) == 0 {
			t.Fatalf("%s has no seeded identity in literal placement %s: %s (%v)", table, want, encoded, err)
		}
		identities[table] = encoded
	}
	return identities
}

func moveContentCatalogMessages(t *testing.T, database *Store) map[string]string {
	contentExec(t, database, `update messages set issue_key = 'KEYCASE-2' where issue_key = 'KEYCASE-1'`)
	return nil
}

func moveContentConversationDocument(t *testing.T, database *Store) map[string]string {
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 2, 'replacement words', '[{"kind":"user","id":"carol","project":"SEEDB"}]' from artifacts`)
	return nil
}

func moveContentCatalogRuns(t *testing.T, database *Store) map[string]string {
	contentExec(t, database, `update going_requests set project = 'SEEDB'`)
	contentExec(t, database, `update going_runs set context = '{"project":"SEEDB"}'`)
	return map[string]string{"going_requests": `{"project":"SEEDB"}`, "going_runs": `{"context":{"project":"SEEDB"}}`}
}

func contentSessionOwnersKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:                  "first-session-placement-session_owners",
		Tables:                []string{"session_owners"},
		WriteOldNotApplicable: "access.TieSession inserts a broker-proven session/person tie only when absent; it never updates the first-at timestamp or an existing tie.",
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			// A tie copies its session's parties, and a session gives its person as one only once its history is complete.
			setSessionHistory(t, database, "-infinity")
			if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "catalog-session", Person: "carol"}); err != nil {
				t.Fatal(err)
			}
			contentExec(t, database, `insert into session_owners (session_id, login, first_at) values ('catalog-session', 'carol', '2026-01-02')`)
		},
		Move: func(t *testing.T, database *Store) {
			if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "catalog-session", Person: "carol", Project: "SEEDB", Projects: []string{"SEEDB"}, Broker: true}); err != nil {
				t.Fatal(err)
			}
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "session:catalog-session {person:carol}"
			if phase == "moved" {
				want = "SEEDB"
			}
			contentWant(t, database, `select coalesce(project_key, owner || ' ' || parties::text) from session_owners where session_id = 'catalog-session'`, want)
			contentWant(t, database, `select login || ' ' || (first_at = '2026-01-02'::timestamptz)::text from session_owners where session_id = 'catalog-session'`, "carol true")
		},
	}
}

<<<<<<< 05a4f6ee
func contentPushWaitsKeyCase() rowSecurityKeyCase {
	const publicAsk = "43000000-0000-4000-8000-000000000001"
	const privateAsk = "43000000-0000-4000-8000-000000000002"
	const personalAsk = "43000000-0000-4000-8000-000000000003"
	const personalFile = "44000000-0000-4000-8000-000000000001"
	return rowSecurityKeyCase{
		Name:   "push-waits",
		Tables: []string{"push_waits"},
		Seed: func(t *testing.T, database *Store) {
			contentExec(t, database, `insert into people (email) values ('alice'), ('bob'), ('carol')`)
			contentExec(t, database, `insert into projects (key, name, owner, visibility, default_assignee)
				values ('PUB', 'Public', 'alice', 'public', 'alice'), ('PRIV', 'Private', 'alice', 'private', 'alice')`)
			contentExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
				values ('PUB-1', 'PUB', 1, 'Public release', '{"kind":"user","id":"alice"}', 'U'),
					('PRIV-1', 'PRIV', 1, 'Private release', '{"kind":"user","id":"alice"}', 'U')`)
			contentExec(t, database, `insert into asks (id, issue_key, author, question, reader_person)
				values ($1, 'PUB-1', '{"kind":"user","id":"alice"}', 'Public?', null),
					($2, 'PRIV-1', '{"kind":"user","id":"alice"}', 'Private?', 'alice')`, publicAsk, privateAsk)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'push-protection-session', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, personalFile)
			contentExec(t, database, `insert into asks (id, artifact_id, author, question)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'Personal?')`, personalAsk, personalFile)
			contentExec(t, database, `insert into push_waits (ask_id, login, found_at)
				select unnest($1::text[])::uuid, 'bob', '2026-01-02T00:00:00Z'::timestamptz`,
				[]string{publicAsk, privateAsk, personalAsk})
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update asks set issue_key = 'PRIV-1' where id = $1`, publicAsk)
			contentExec(t, database, `update asks set author = '{"kind":"user","id":"carol"}' where id = $1`, personalAsk)
		},
		WriteOld:              nil,
		WriteOldNotApplicable: "push.Sender.reconcile in push/deliveries.go and pushstore.seedWaits in push/pushstore/subscriptions.go insert new waits and delete ended waits; neither updates an existing push_waits row.",
		Verify: func(t *testing.T, database *Store, phase string) {
			publicKeys := "PUB <none> <none> <none>"
			personalKeys := "<none> person:alice {person:alice} <none>"
			if phase == "moved" {
				publicKeys = "PRIV <none> <none> <none>"
				personalKeys = "<none> person:carol {person:carol} <none>"
			}
			for _, row := range []struct{ id, keys string }{
				{publicAsk, publicKeys},
				{privateAsk, "PRIV <none> <none> alice"},
				{personalAsk, personalKeys},
			} {
				contentWant(t, database, `select coalesce(project_key, '<none>') || ' ' ||
					coalesce(owner, '<none>') || ' ' || coalesce(parties::text, '<none>') || ' ' ||
					coalesce(reader_person, '<none>') from push_waits where ask_id = '`+row.id+`' and login = 'bob'`, row.keys)
			}
			contentWant(t, database, `select count(*)::text from push_waits`, "3")
			contentWant(t, database, `select count(*)::text from push_waits
				where login = 'bob' and found_at = '2026-01-02T00:00:00Z'::timestamptz`, "3")
			contentWant(t, database, `select count(*)::text from push_waits w join asks a on a.id = w.ask_id
				where (w.project_key, w.owner, w.parties, w.reader_person)
					is distinct from (a.project_key, a.owner, a.parties, a.reader_person)`, "0")
			contentWant(t, database, `select count(*)::text from push_waits
				where ('person:' || login) = any(parties)`, "0")
		},
	}
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
func contentPushWaitsKeyCase() rowSecurityKeyCase {
	const publicAsk = "43000000-0000-4000-8000-000000000001"
	const privateAsk = "43000000-0000-4000-8000-000000000002"
	const personalAsk = "43000000-0000-4000-8000-000000000003"
	const projectAsk = "43000000-0000-4000-8000-000000000004"
	const personalFile = "44000000-0000-4000-8000-000000000001"
	return rowSecurityKeyCase{
		Name:   "push-waits",
		Tables: []string{"push_waits"},
		Seed: func(t *testing.T, database *Store) {
			contentExec(t, database, `insert into people (email) values ('alice'), ('bob'), ('carol')`)
			contentExec(t, database, `insert into projects (key, name, owner, visibility, default_assignee)
				values ('PUB', 'Public', 'alice', 'public', 'alice'), ('PRIV', 'Private', 'alice', 'private', 'alice')`)
			contentExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
				values ('PUB-1', 'PUB', 1, 'Public release', '{"kind":"user","id":"alice"}', 'U'),
					('PRIV-1', 'PRIV', 1, 'Private release', '{"kind":"user","id":"alice"}', 'U')`)
			contentExec(t, database, `insert into asks (id, issue_key, author, question, reader_person)
				values ($1, 'PUB-1', '{"kind":"user","id":"alice"}', 'Public?', null),
					($2, 'PRIV-1', '{"kind":"user","id":"alice"}', 'Private?', 'alice')`, publicAsk, privateAsk)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'push-protection-session', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, personalFile)
			contentExec(t, database, `insert into asks (id, artifact_id, author, question)
				values ($1, $3, '{"kind":"user","id":"alice"}', 'Personal?'),
					($2, $3, '{"kind":"user","id":"alice","project":"PUB"}', 'From the project?')`, personalAsk, projectAsk, personalFile)
			contentExec(t, database, `insert into push_waits (ask_id, login, found_at)
				select unnest($1::text[])::uuid, 'bob', '2026-01-02T00:00:00Z'::timestamptz`,
				[]string{publicAsk, privateAsk, personalAsk, projectAsk})
		},
		Move: func(t *testing.T, database *Store) {
			contentCredentialWrite(t, database, "alice", "PRIV", `update asks set question = 'For the project now?', edited_at = now() where id = $1`, personalAsk)
			contentCredentialWrite(t, database, "alice", "", `update asks set question = 'Personal now?', edited_at = now() where id = $1`, projectAsk)
		},
		WriteOld:              nil,
		WriteOldNotApplicable: "push.Sender.reconcile in push/deliveries.go and pushstore.seedWaits in push/pushstore/subscriptions.go insert new waits and delete ended waits; neither updates an existing push_waits row.",
		Verify: func(t *testing.T, database *Store, phase string) {
			const personal = "<none> person:alice {person:alice} <none>"
			personalKeys, projectKeys := personal, "PUB <none> <none> <none>"
			if phase == "moved" {
				personalKeys, projectKeys = "PRIV <none> <none> <none>", personal
			}
			for _, row := range []struct{ id, keys string }{
				{publicAsk, "PUB <none> <none> <none>"},
				{privateAsk, "PRIV <none> <none> alice"},
				{personalAsk, personalKeys},
				{projectAsk, projectKeys},
			} {
				contentWant(t, database, `select coalesce(project_key, '<none>') || ' ' ||
					coalesce(owner, '<none>') || ' ' || coalesce(parties::text, '<none>') || ' ' ||
					coalesce(reader_person, '<none>') from push_waits where ask_id = '`+row.id+`' and login = 'bob'`, row.keys)
			}
			contentWant(t, database, `select count(*)::text from push_waits`, "4")
			contentWant(t, database, `select count(*)::text from push_waits
				where login = 'bob' and found_at = '2026-01-02T00:00:00Z'::timestamptz`, "4")
			contentWant(t, database, `select count(*)::text from push_waits w join asks a on a.id = w.ask_id
				where (w.project_key, w.owner, w.parties, w.reader_person)
					is distinct from (a.project_key, a.owner, a.parties, a.reader_person)`, "0")
			contentWant(t, database, `select count(*)::text from push_waits
				where ('person:' || login) = any(parties)`, "0")
		},
	}
}

=======
>>>>>>> origin/legion/i19-e812
func contentIndexedVersionKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:                  "immutable-indexed-version-markers",
		Tables:                []string{"document_indexed_versions"},
		Seed:                  contentConversationFileKeyCase().Seed,
		MoveNotApplicable:     "An indexed-version marker copies its version writer's protection and cannot follow a later version-writer change.",
		WriteOldNotApplicable: "refs.BlockIndexing.Queue inserts (artifact_id, version) with ON CONFLICT DO NOTHING; the marker has no mutable data and the writer never updates its identity.",
		Verify: func(t *testing.T, database *Store, phase string) {
			contentWant(t, database, `select project_key from document_indexed_versions where artifact_id = '20000000-0000-4000-8000-000000000001' and version = 1`, "ALPHA")
			contentWant(t, database, `select project_key from document_indexed_versions where artifact_id = '20000000-0000-4000-8000-000000000001' and version = 2`, "BETA")
			contentWant(t, database, `select count(*)::text from document_indexed_versions where artifact_id = '20000000-0000-4000-8000-000000000001'`, "2")
		},
	}
}

<<<<<<< 05a4f6ee
func contentRetainedSearchQueueKeyCase() rowSecurityKeyCase {
	const quoted = "45000000-0000-4000-8000-000000000001"
	const replacement = "45000000-0000-4000-8000-000000000002"
	const reply = "45000000-0000-4000-8000-000000000003"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func contentRetainedSearchQueueKeyCase() rowSecurityKeyCase {
	const file = "45000000-0000-4000-8000-000000000001"
	const quoted = "45000000-0000-4000-8000-000000000002"
	const reply = "45000000-0000-4000-8000-000000000003"
=======
func contentSearchQueueKeyCase() rowSecurityKeyCase {
>>>>>>> origin/legion/i19-e812
	var captured string
	return rowSecurityKeyCase{
		Name:                  "queued-old-search-words",
		Tables:                []string{"search_term_queue"},
<<<<<<< 05a4f6ee
		MoveNotApplicable:     "A queued vector retains the actual before/after source protection captured when it was appended; later source moves cannot move that capture.",
		WriteOldNotApplicable: "The source search-term triggers append through dispatch_search_term_enqueue; api.searchTermStatsStep, searchTermStatsRebuild and sweepSearchTermQueue delete consumed rows and never update old_search or an existing queue identity.",
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		MoveNotApplicable:     "A queued vector retains the actual before/after source protection captured when it was appended; a later edit of the source cannot change that capture.",
		WriteOldNotApplicable: "The source search-term triggers append through dispatch_search_term_enqueue; api.searchTermStatsStep, searchTermStatsRebuild and sweepSearchTermQueue delete consumed rows and never update old_search or an existing queue identity.",
=======
		MoveNotApplicable:     "A queued row retains the protection of its item when the words were queued, and no request moves an issue, a post or a project's document.",
		WriteOldNotApplicable: "The search_term_queue triggers of issues, comments, asks, messages and document_search only insert; api.searchTermStatsStep, searchTermStatsRebuild and sweepSearchTermQueue only delete.",
>>>>>>> origin/legion/i19-e812
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
<<<<<<< 05a4f6ee
			contentExec(t, database, `insert into messages (id, target, author, body) values
				($1, 'person:dave', '{"kind":"user","id":"carol","project":"ALPHA"}', 'captured quote'),
				($2, 'person:dave', '{"kind":"user","id":"carol","project":"GAMMA"}', 'replacement quote')`, quoted, replacement)
			contentExec(t, database, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
				values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'retained queue words', $2, 'captured quote')`, reply, quoted)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'conversation', 'queue-file', 'queue file', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, file)
			contentExec(t, database, `insert into asks (id, artifact_id, author, question)
				values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'captured quote')`, quoted, file)
			contentExec(t, database, `insert into comments (id, artifact_id, author, body, ask_id, replies_to_quote)
				values ($1, $2, '{"kind":"user","id":"carol","project":"BETA"}', 'retained queue words', $3, 'captured quote')`, reply, file, quoted)
=======
			contentExec(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'queued comment words')`)
>>>>>>> origin/legion/i19-e812
			contentExec(t, database, `delete from search_term_queue`)
<<<<<<< 05a4f6ee
			contentExec(t, database, `select public.dispatch_search_term_enqueue('message', m.issue_key, null::uuid,
				m.id, coalesce(m.search, ''::tsvector), to_jsonb(m), null::jsonb)
				from public.messages m where m.id = $1`, reply)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentExec(t, database, `select public.dispatch_search_term_enqueue('comment', c.issue_key, c.artifact_id,
				c.id, coalesce(c.search, ''::tsvector), to_jsonb(c), null::jsonb)
				from public.comments c where c.id = $1`, reply)
=======
			contentExec(t, database, `update comments set body = 'edited comment words'`)
			contentExec(t, database, `insert into messages (target, author, body) values ('person:dave', '{"kind":"user","id":"carol"}', 'direct words')`)
>>>>>>> origin/legion/i19-e812
			captured = rowSecurityContentRows(t, database, []string{"search_term_queue"})["search_term_queue"]
<<<<<<< 05a4f6ee
			contentExec(t, database, `update messages set issue_key = 'KEYCASE-2', in_reply_to = $2, replies_to_quote = 'replacement quote'
				where id = $1`, reply, replacement)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comments`, "BETA {ALPHA}")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comment_block_state`, "BETA {ALPHA}")
			contentCredentialWrite(t, database, "carol", "GAMMA", `update comments set body = 'edited queue words', edited_at = now() where id = $1`, reply)
			contentExec(t, database, `delete from search_term_queue where id <> (select min(id) from search_term_queue)`)
=======
>>>>>>> origin/legion/i19-e812
		},
		Verify: func(t *testing.T, database *Store, phase string) {
<<<<<<< 05a4f6ee
			contentWant(t, database, `select count(*)::text from search_term_queue`, "1")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from search_term_queue`, "SEEDA {ALPHA}")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from messages where id = '`+reply+`'`, "SEEDB {ALPHA,GAMMA}")
			contentWant(t, database, `select body from messages where id = '`+reply+`'`, "retained queue words")
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentWant(t, database, `select count(*)::text from search_term_queue`, "1")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from search_term_queue`, "BETA {ALPHA}")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comments`, "GAMMA {ALPHA}")
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comment_block_state`, "GAMMA {ALPHA}")
			contentWant(t, database, `select body from comments`, "edited queue words")
=======
			contentWant(t, database, `select string_agg(kind || ' ' || coalesce(project_key, owner || ' ' || parties::text), ', ' order by kind) from search_term_queue`,
				"comment SEEDA, message person:carol {person:carol,person:dave}")
>>>>>>> origin/legion/i19-e812
			if got := rowSecurityContentRows(t, database, []string{"search_term_queue"})["search_term_queue"]; got != captured {
				t.Errorf("queued identities and data changed in phase %s\ncaptured: %s\nheld: %s", phase, captured, got)
			}
		},
	}
}

func contentRetainedSpecMarkerKeyCase() rowSecurityKeyCase {
	fixture := contentCatalogKeyCase(contentCatalogFamily{
		name:   "retained-issue-history-markers",
		tables: []string{"search_text_versions_spec"},
		seeds:  retainedSpecMarkerSeedOverrides,
		reason: "A spec-vector marker takes the project of its exact retained issue history row, not the issue's current project.",
	})
	seed := fixture.Seed
	fixture.Seed = func(t *testing.T, database *Store) {
		seed(t, database)
		contentWant(t, database, `select project_key from issues where key = 'KEYCASE-2'`, "SEEDB")
		contentWant(t, database, `select project_key from search_text_versions where kind = 'issue' and id = 'KEYCASE-2' and event_seq = 1`, "SEEDA")
	}
	return fixture
}

func retainedSpecMarkerSeedOverrides(table string) map[string]string {
	row := contentSeedOverrides(table)
	if table == "search_text_versions" || table == "search_text_versions_spec" {
		row["id"] = "'KEYCASE-2'"
	}
	return row
}

func contentInboxThreadKeyCase() rowSecurityKeyCase {
	fixture := contentCatalogKeyCase(contentCatalogFamily{
		name:   "inbox-thread-parents",
		tables: []string{"user_threads"},
		seeds:  contentSeedOverrides,
		move:   moveContentThreadParents,
	})
	verify := fixture.Verify
	fixture.Verify = func(t *testing.T, database *Store, phase string) {
		verify(t, database, phase)
		home, other := "SEEDA", "SEEDB"
		if phase == "moved" {
			home, other = other, home
		}
		for project, want := range map[string]string{home: "ask,comment,message", other: ""} {
			var kinds string
			if err := contentIssueRequest(t.Context(), database, project, func(tx pgx.Tx) error {
				return tx.QueryRow(t.Context(), `select coalesce(string_agg(kind, ',' order by kind), '') from user_threads where login = 'carol'`).Scan(&kinds)
			}); err != nil || kinds != want {
				t.Errorf("a reader of %s sees the threads %q in phase %s (%v), want %q", project, kinds, phase, err, want)
			}
		}
	}
	return fixture
}

func moveContentThreadParents(t *testing.T, database *Store) map[string]string {
	for _, parent := range []string{"asks", "comments", "messages"} {
		contentExec(t, database, `update `+parent+` set issue_key = 'KEYCASE-2' where issue_key = 'KEYCASE-1'`)
	}
	return nil
}

func moveContentCatalogBroadcast(t *testing.T, database *Store) map[string]string {
	contentExec(t, database, `update broadcasts set author = '{"kind":"user","id":"carol","project":"SEEDB"}'`)
	return map[string]string{"broadcasts": `{"author":{"kind":"user","id":"carol","project":"SEEDB"}}`}
}

func contentWriterKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:          "writing-credential-and-recipient",
		Tables:        []string{"agent_sessions", "messages", "session_titles"},
		MoveUnchanged: map[string]string{"agent_sessions": "A later writing credential cannot change a session's first held project."},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			for _, use := range []SessionUse{
				{Session: "writer", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true},
				{Session: "recipient", Person: "dave", Project: "BETA", Projects: []string{"BETA"}, Broker: true},
			} {
				if _, err := RecordSessionUse(context.Background(), database.Pool, use); err != nil {
					t.Fatal(err)
				}
			}
			contentExec(t, database, `insert into messages (id, target, author, body) values
				('10000000-0000-4000-8000-000000000001', 'session:recipient', '{"kind":"session","id":"writer","project":"GAMMA"}', 'credential words'),
				('10000000-0000-4000-8000-000000000002', 'person:dave', '{"kind":"user","id":"carol"}', 'owner words'),
				('10000000-0000-4000-8000-000000000003', 'person:dave', 'null', 'unknown writer words')`)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq, created_at)
				values ('session.updated', '{"kind":"session","id":"writer","project":"GAMMA","origin":{"session_title":"credential title"}}',
					'{}', false, 1, clock_timestamp())`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update messages set author = '{"kind":"session","id":"writer","project":"BETA"}' where id = '10000000-0000-4000-8000-000000000001'`)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq, created_at)
				values ('session.updated', '{"kind":"session","id":"writer","project":"BETA","origin":{"session_title":"moved title"}}',
					'{}', false, 2, greatest(clock_timestamp(), (select titled_at + interval '1 microsecond' from session_titles where session_id = 'writer')))`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update messages set body = body || ' updated'`)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq, created_at)
				values ('session.updated', '{"kind":"session","id":"writer","project":"GAMMA","origin":{"session_title":"updated title"}}',
					'{}', false, 3, greatest(clock_timestamp(), (select titled_at + interval '1 microsecond' from session_titles where session_id = 'writer')))`)
			if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "writer", Person: "eve", Projects: []string{"GAMMA"}}); err != nil {
				t.Fatal(err)
			}
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "GAMMA"
			if phase == "moved" {
				want = "BETA"
			}
			contentWant(t, database, `select project_key from messages where id = '10000000-0000-4000-8000-000000000001'`, want)
			contentWant(t, database, `select project_key from session_titles where session_id = 'writer'`, want)
			title := "credential title"
			if phase == "moved" {
				title = "moved title"
			} else if phase == "old-write" {
				title = "updated title"
			}
			contentWant(t, database, `select title from session_titles where session_id = 'writer'`, title)
			contentWant(t, database, `select project_key from agent_sessions where id = 'writer'`, "ALPHA")
			contentWant(t, database, `select owner || ' ' || parties::text from messages where id = '10000000-0000-4000-8000-000000000002'`, "person:carol {person:carol,person:dave}")
			contentWant(t, database, `select writer_project_known::text from messages where id = '10000000-0000-4000-8000-000000000003'`, "false")
			body := "credential words"
			if phase == "old-write" {
				body += " updated"
			}
			contentWant(t, database, `select body from messages where id = '10000000-0000-4000-8000-000000000001'`, body)
			contentWant(t, database, `select body from messages where id = '10000000-0000-4000-8000-000000000003'`, map[bool]string{false: "unknown writer words", true: "unknown writer words updated"}[phase == "old-write"])
		},
	}
}

func contentConversationFileKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:          "conversation-current-and-historical-text",
		Tables:        []string{"artifacts", "artifact_versions", "document_blocks", "document_block_texts", "document_search"},
		MoveUnchanged: map[string]string{"document_block_texts": "Each version's block text retains the version writer's original key."},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ('20000000-0000-4000-8000-000000000001', 'conversation', 'note', 'conversation note', 'doc', '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, `insert into artifact_versions (id, artifact_id, number, markdown, authors) values
				('21000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', 1, 'first text', '[{"kind":"user","id":"carol","project":"ALPHA"}]'),
				('21000000-0000-4000-8000-000000000002', '20000000-0000-4000-8000-000000000001', 2, 'current text', '[{"kind":"user","id":"dave","project":"BETA"}]')`)
			contentExec(t, database, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position) values ('20000000-0000-4000-8000-000000000001', 'key-block', 'agent/conversation/note#key-block', 'paragraph', 'block-control', 'current text', 2, '2026-01-02', 1)`)
			contentExec(t, database, `insert into document_block_texts (artifact_id, block_id, version, text) values ('20000000-0000-4000-8000-000000000001', 'key-block', 1, 'first text'), ('20000000-0000-4000-8000-000000000001', 'key-block', 2, 'current text')`)
			contentExec(t, database, `insert into document_indexed_versions (artifact_id, version) values ('20000000-0000-4000-8000-000000000001', 1), ('20000000-0000-4000-8000-000000000001', 2)`)
			contentExec(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', '20000000-0000-4000-8000-000000000001#key-block', 'current text', 'block-control')`)
			contentExec(t, database, `insert into question_owner_revisions (artifact_id, weight) values ('20000000-0000-4000-8000-000000000001', 1)`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update artifact_versions set authors = '[{"kind":"user","id":"eve","project":"GAMMA"}]' where number = 2`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update artifact_versions set markdown = markdown || ' updated'`)
			contentExec(t, database, `update artifacts set name = 'updated conversation note'`)
			contentExec(t, database, `update document_blocks set excerpt = excerpt || ' updated'`)
			contentExec(t, database, `update document_block_texts set text = text || ' updated'`)
			contentExec(t, database, `update document_search set search = to_tsvector('simple', 'updated search control')`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			current := "BETA"
			if phase == "moved" {
				current = "GAMMA"
			}
			contentWant(t, database, `select subject_project from artifacts where id = '20000000-0000-4000-8000-000000000001'`, current)
			contentWant(t, database, `select project_key from document_blocks where block_id = 'key-block'`, current)
			contentWant(t, database, `select project_key from embeddings where kind = 'document_block'`, current)
			contentWant(t, database, `select project_key from question_owner_revisions where artifact_id = '20000000-0000-4000-8000-000000000001'`, current)
			contentWant(t, database, `select project_key from artifact_versions where number = 1`, "ALPHA")
			contentWant(t, database, `select project_key from document_block_texts where version = 1`, "ALPHA")
			contentWant(t, database, `select project_key from document_block_texts where version = 2`, "BETA")
			if phase == "moved" {
				contentWant(t, database, `select project_key from document_indexed_versions where version = 2`, "BETA")
			}
			text := "first text"
			if phase == "old-write" {
				text += " updated"
			}
			contentWant(t, database, `select text from document_block_texts where version = 1`, text)
		},
	}
}

func contentCopiedSourceKeyCase() rowSecurityKeyCase {
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	const file = "32000000-0000-4000-8000-000000000001"
	const quoted = "33000000-0000-4000-8000-000000000001"
	const reply = "31000000-0000-4000-8000-000000000001"
=======
	const file = "32000000-0000-4000-8000-000000000001"
	const comment = "31000000-0000-4000-8000-000000000001"
	const reply = "30000000-0000-4000-8000-000000000003"
>>>>>>> origin/legion/i19-e812
	return rowSecurityKeyCase{
<<<<<<< 05a4f6ee
		Name:          "copied-words-live-index-and-party-intersection",
		Tables:        []string{"comments", "comment_deliveries", "message_deliveries", "events", "delivery_intents", "search_items", "request_keys", "request_key_steps"},
		MoveUnchanged: map[string]string{"comment_deliveries": "A delivery retains the source comment's copied home.", "message_deliveries": "A delivery retains the source message's copied home and quote targets.", "events": "An event retains its copied payload protection.", "delivery_intents": "A delivery intent retains its copied post protection.", "request_keys": "A keyed answer retains its copied response protection.", "request_key_steps": "A recorded step retains the issue protection copied when it was written."},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		Name:          "copied-words-live-index-and-party-intersection",
		Tables:        []string{"comments", "comment_deliveries", "message_deliveries", "events", "delivery_intents", "search_items", "request_keys", "request_key_steps"},
		MoveUnchanged: map[string]string{"comment_deliveries": "A delivery retains the source comment's copied home and quote targets.", "message_deliveries": "No request changes the keys of a written message, and its delivery retains the copied home and quote targets.", "events": "An event retains its copied payload protection.", "delivery_intents": "A delivery intent retains its copied post protection.", "request_keys": "A keyed answer retains its copied response protection.", "request_key_steps": "A recorded step retains the issue protection copied when it was written."},
=======
		Name:   "copied-words-live-index-and-party-intersection",
		Tables: []string{"comments", "comment_deliveries", "message_deliveries", "events", "delivery_intents", "search_items", "request_keys", "request_key_steps"},
		MoveUnchanged: map[string]string{
			"comments":           "No request gives a comment another issue or document.",
			"comment_deliveries": "A delivery retains the source comment's copied home.",
			"message_deliveries": "No request changes the keys of a written message, and its delivery retains the copied home and quote targets.",
			"events":             "An event retains its copied payload protection.",
			"delivery_intents":   "A delivery intent retains its copied post protection.",
			"request_keys":       "A keyed answer retains its copied response protection.",
			"request_key_steps":  "A recorded step retains the issue protection copied when it was written.",
		},
>>>>>>> origin/legion/i19-e812
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into messages (id, target, author, body) values ('30000000-0000-4000-8000-000000000001', 'person:dave', '{"kind":"user","id":"carol","project":"ALPHA"}', 'copied source'), ('30000000-0000-4000-8000-000000000002', 'person:dave', '{"kind":"user","id":"carol"}', 'owner source')`)
<<<<<<< 05a4f6ee
			contentExec(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote) values ('30000000-0000-4000-8000-000000000003', 'person:eve', '{"kind":"user","id":"carol","project":"BETA"}', 'copied reply', '30000000-0000-4000-8000-000000000001', 'copied source'), ('30000000-0000-4000-8000-000000000004', 'person:eve', '{"kind":"user","id":"carol"}', 'owner reply', '30000000-0000-4000-8000-000000000002', 'owner source')`)
			contentExec(t, database, `insert into comments (id, issue_key, author, body) values ('31000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'comment words')`)
			contentExec(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('31000000-0000-4000-8000-000000000001', 'person:dave', 1, 'btw', 'sent')`)
			contentExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ('30000000-0000-4000-8000-000000000003', 1, 'btw', 'recipient', 'sent')`)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.created', '{"kind":"user","id":"carol","project":"BETA"}', '{"id":"30000000-0000-4000-8000-000000000003"}', false, 1)`)
			contentExec(t, database, `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery, state) values ('message', '30000000-0000-4000-8000-000000000003', 'person:dave', 1, 'person:dave', 'surface-delivery', 'mention', 'btw', 'pending')`)
			contentExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search) values ('message', '30000000-0000-4000-8000-000000000003', '2026-01-02', 'message', '30000000-0000-4000-8000-000000000003', 'reply marker', 'copied reply', to_tsvector('simple', 'copied reply'))`)
			contentExec(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id) values ('carol', 'surface-copy', 'surface-digest', 'POST', '/api/v2/messages', '{"message_id":"30000000-0000-4000-8000-000000000003"}', 'messages', '30000000-0000-4000-8000-000000000003')`)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentExec(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote) values ('30000000-0000-4000-8000-000000000003', 'person:eve', '{"kind":"user","id":"carol","project":"BETA"}', 'copied reply', '30000000-0000-4000-8000-000000000001', 'copied source'), ('30000000-0000-4000-8000-000000000004', 'person:eve', '{"kind":"user","id":"carol"}', 'owner reply', '30000000-0000-4000-8000-000000000002', 'owner source')`)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'conversation', 'copied-source', 'copied source', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, file)
			contentExec(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"user","id":"carol","project":"ALPHA"}', 'quoted question')`, quoted, file)
			contentExec(t, database, `insert into comments (id, artifact_id, author, body, ask_id, replies_to_quote) values ($1, $2, '{"kind":"user","id":"carol","project":"BETA"}', 'comment words', $3, 'quoted question')`, reply, file, quoted)
			contentExec(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'person:dave', 1, 'btw', 'sent')`, reply)
			contentExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ('30000000-0000-4000-8000-000000000003', 1, 'btw', 'recipient', 'sent')`)
			contentExec(t, database, `insert into events (artifact_id, type, actor, payload, notify, seq) values ($1, 'comment.created', '{"kind":"user","id":"carol","project":"BETA"}', jsonb_build_object('id', $2::text), false, 1)`, file, reply)
			contentExec(t, database, `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery, state) values ('comment', $1, 'person:dave', 1, 'person:dave', 'surface-delivery', 'mention', 'btw', 'pending')`, reply)
			contentExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search) values ('comment', $1::text, '2026-01-02', 'comment', $1::text, 'reply marker', 'comment words', to_tsvector('simple', 'comment words'))`, reply)
			contentExec(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id) values ('carol', 'surface-copy', 'surface-digest', 'POST', '/api/v2/comments', jsonb_build_object('comment_id', $1::text), 'comments', $1::text)`, reply)
=======
			contentExec(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote) values ($1, 'person:eve', '{"kind":"user","id":"carol","project":"BETA"}', 'copied reply', '30000000-0000-4000-8000-000000000001', 'copied source'), ('30000000-0000-4000-8000-000000000004', 'person:eve', '{"kind":"user","id":"carol"}', 'owner reply', '30000000-0000-4000-8000-000000000002', 'owner source')`, reply)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'conversation', 'indexed-file', 'indexed file', 'doc', '{"kind":"user","id":"carol","project":"ALPHA"}')`, file)
			contentExec(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'comment words')`, comment)
			contentExec(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'person:dave', 1, 'btw', 'sent')`, comment)
			contentExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, reply)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.created', '{"kind":"user","id":"carol","project":"BETA"}', jsonb_build_object('id', $1::text), false, 1)`, reply)
			contentExec(t, database, `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery, state) values ('message', $1, 'person:dave', 1, 'person:dave', 'surface-delivery', 'mention', 'btw', 'pending')`, reply)
			contentExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search) values
				('message', $1::text, '2026-01-02', 'message', $1::text, 'reply marker', 'copied reply', to_tsvector('simple', 'copied reply')),
				('document', $2::text, '2026-01-02', 'document', $2::text, 'file marker', 'indexed words', to_tsvector('simple', 'indexed words'))`, reply, file)
			contentExec(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id) values ('carol', 'surface-copy', 'surface-digest', 'POST', '/api/v2/messages', jsonb_build_object('message_id', $1::text), 'messages', $1::text)`, reply)
>>>>>>> origin/legion/i19-e812
			contentExec(t, database, `insert into request_key_steps (login, idempotency_key, entry) values ('carol', 'surface-copy', '{"key":"KEYCASE-1","step":"copied step"}')`)
		},
		Move: func(t *testing.T, database *Store) {
<<<<<<< 05a4f6ee
			contentExec(t, database, `update messages set author = '{"kind":"user","id":"carol","project":"GAMMA"}' where id in ('30000000-0000-4000-8000-000000000001', '30000000-0000-4000-8000-000000000003')`)
			contentExec(t, database, `update comments set issue_key = 'KEYCASE-2' where id = '31000000-0000-4000-8000-000000000001'`)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentCredentialWrite(t, database, "carol", "GAMMA", `update asks set question = 'edited question', edited_at = now() where id = $1`, quoted)
			contentCredentialWrite(t, database, "carol", "GAMMA", `update comments set body = 'edited comment words', edited_at = now() where id = $1`, reply)
=======
			contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'indexed words', '[{"kind":"user","id":"carol","project":"GAMMA"}]')`, file)
>>>>>>> origin/legion/i19-e812
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update comments set body = body || ' updated'`)
			contentExec(t, database, `update message_deliveries set state = 'failed', error = 'writer error'`)
			contentExec(t, database, `update comment_deliveries set state = 'failed'`)
			contentExec(t, database, `update events set payload = payload || '{"writer_update":true}'`)
			contentExec(t, database, `update delivery_intents set state = 'sent'`)
			contentExec(t, database, `update search_items set name = 'updated ' || name`)
			contentExec(t, database, `update request_key_steps set moved = '{"updated":true}'`)
			contentExec(t, database, `update request_keys set attempt = attempt + 1`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from message_deliveries`, "BETA {ALPHA}")
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from events`, "BETA {ALPHA}")
<<<<<<< 05a4f6ee
			contentWant(t, database, `select project_key from comment_deliveries`, "SEEDA")
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comment_deliveries`, "BETA {ALPHA}")
=======
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comment_deliveries`, "SEEDA {}")
>>>>>>> origin/legion/i19-e812
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from delivery_intents`, "BETA {ALPHA}")
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from request_keys`, "BETA {ALPHA,SEEDA}")
			contentWant(t, database, `select project_key from request_key_steps`, "SEEDA")
<<<<<<< 05a4f6ee
			live := "BETA {ALPHA}"
			if phase == "moved" {
				live = "GAMMA {ALPHA}"
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			source, live, words := "ALPHA", "BETA {ALPHA}", "comment words"
			switch phase {
			case "moved":
				source, live, words = "GAMMA", "GAMMA {ALPHA}", "edited comment words"
			case "old-write":
				words += " updated"
=======
			indexed, words := "ALPHA {}", "comment words"
			switch phase {
			case "moved":
				indexed = "GAMMA {}"
			case "old-write":
				words += " updated"
>>>>>>> origin/legion/i19-e812
			}
<<<<<<< 05a4f6ee
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from search_items`, live)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentWant(t, database, `select project_key from asks`, source)
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from comments`, live)
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from search_items`, live)
			contentWant(t, database, `select body from comments`, words)
=======
			contentWant(t, database, `select project_key from comments`, "SEEDA")
			contentWant(t, database, `select body from comments`, words)
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from search_items where kind = 'message'`, "BETA {ALPHA}")
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from search_items where kind = 'document'`, indexed)
>>>>>>> origin/legion/i19-e812
			contentWant(t, database, `select parties::text || ' ' || target_parties::text from messages where id = '30000000-0000-4000-8000-000000000004'`, "{person:carol,person:dave,person:eve} {person:carol,person:dave}")
<<<<<<< 05a4f6ee
			contentWant(t, database, `select body from messages where id = '30000000-0000-4000-8000-000000000003'`, "copied reply")
			if phase == "old-write" {
				contentWant(t, database, `select body from comments`, "comment words updated")
			}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			contentWant(t, database, `select body from messages where id = '30000000-0000-4000-8000-000000000003'`, "copied reply")
=======
			contentWant(t, database, `select body from messages where id = '`+reply+`'`, "copied reply")
>>>>>>> origin/legion/i19-e812
		},
	}
}

func contentNearCopyCheckKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:              "near-copy-refusal-replacement",
		Tables:            []string{"near_copy_checks"},
		MoveNotApplicable: "A near-copy check retains the project of the create it records; its conditional refusal replacement changes the outcome, not that original project identity.",
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into near_copy_checks
				(id, created_at, project_key, actor_kind, actor_id, outcome, force, title, spec, spec_sha256,
				 candidates, refuse_score, nudge_score, read_ms, read_stage)
				values ('42000000-0000-4000-8000-000000000001', '2026-01-02', 'SEEDA', 'user', 'carol',
					'refused', false, 'near-copy title control', 'refused spec control',
					'577f590a03de3e4c9b3f31280b852fa9d699c882f97363d33da2828ad278869a', '[]', 0.9, 0.8, 1, 'connect')`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update near_copy_checks set outcome = 'passed', reason = null, spec = null,
				issue_key = 'KEYCASE-1', candidates = '[]'
				where id = '42000000-0000-4000-8000-000000000001' and outcome = 'refused'`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			contentWant(t, database, `select project_key || ' ' || actor_kind || ' ' || actor_id || ' ' || title
				from near_copy_checks where id = '42000000-0000-4000-8000-000000000001'`, "SEEDA user carol near-copy title control")
			want := "refused refused spec control <none>"
			if phase == "old-write" {
				want = "passed <none> KEYCASE-1"
			}
			contentWant(t, database, `select outcome || ' ' || coalesce(spec, '<none>') || ' ' || coalesce(issue_key, '<none>')
				from near_copy_checks where id = '42000000-0000-4000-8000-000000000001'`, want)
			contentWant(t, database, `select spec_sha256 || ' ' || candidates::text || ' ' || force::text || ' ' ||
				refuse_score::text || ' ' || nudge_score::text || ' ' || read_ms::text || ' ' || read_stage
				from near_copy_checks where id = '42000000-0000-4000-8000-000000000001'`,
				"577f590a03de3e4c9b3f31280b852fa9d699c882f97363d33da2828ad278869a [] false 0.9 0.8 1 connect")
			contentWant(t, database, `select (created_at = '2026-01-02'::timestamptz and reason is null and parent_key is null and build_commit is null)::text
				from near_copy_checks where id = '42000000-0000-4000-8000-000000000001'`, "true")
			contentWant(t, database, `select count(*)::text from near_copy_checks`, "1")
		},
	}
}

func contentSearchRecordKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:   "search-filter-maker-and-opened-hit",
		Tables: []string{"search_records", "search_opened_hits"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version) values ('40000000-0000-4000-8000-000000000001', '2026-01-02', '/api/v2/search-results', 'user', 'carol', 'surface-client', 'needle words', false, '{"projects":["ALPHA","BETA"],"number_project":"ALPHA","project_count":3}', true, 10, 0, 1, false, 'surface-shape', '{issue}', '{KEYCASE-1}', '[]', 12, 'ok', 'surface-pipeline')`)
			contentExec(t, database, `insert into search_opened_hits (search_id, rank, kind, item_id) values ('40000000-0000-4000-8000-000000000001', 1, 'issue', 'KEYCASE-1')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set filters = '{"projects":["GAMMA"],"project_count":1}', caller_id = 'dave'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set words = 'updated needle words'`)
			contentExec(t, database, `update search_opened_hits set rank = 2`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "{ALPHA,BETA} true person:carol"
			if phase == "moved" {
				want = "{GAMMA} false person:dave"
			}
			for _, table := range []string{"search_records", "search_opened_hits"} {
				contentWant(t, database, `select filter_project_keys::text || ' ' || filter_projects_truncated::text || ' ' || maker_key from `+table, want)
			}
			words := "needle words"
			if phase == "old-write" {
				words = "updated needle words"
			}
			contentWant(t, database, `select words from search_records`, words)
			contentWant(t, database, `select item_id from search_opened_hits`, "KEYCASE-1")
		},
	}
}

func seedContentProjects(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'alpha control', 'carol'), ('BETA', 'beta control', 'carol'), ('GAMMA', 'gamma control', 'carol'), ('SEEDA', 'seed alpha', 'carol'), ('SEEDB', 'seed beta', 'carol')`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-1', 'SEEDA', 1, 'catalog source control', '00000000000000000001', '{"kind":"user","id":"carol"}'), ('KEYCASE-2', 'SEEDB', 2, 'other source control', '00000000000000000002', '{"kind":"user","id":"dave"}')`)
}

func contentExec(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("content write affected %d rows: %s (%v)", tag.RowsAffected(), statement, err)
	}
}

func contentWant(t *testing.T, database *Store, statement, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(context.Background(), statement).Scan(&got); err != nil || got != want {
		t.Errorf("%s = %q (%v), want %q", statement, got, err, want)
	}
}

func seedContentCatalog(t *testing.T, database *Store, allocated []string) {
	t.Helper()
	seedContentRows(t, database, allocated, contentSeedOverrides)
}

func seedContentRows(t *testing.T, database *Store, allocated []string, overrides func(string) map[string]string) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tables, err := seedTables(ctx, conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	needed := map[string]*seedTable{}
	var add func(string)
	add = func(name string) {
		if needed[name] != nil || tables[name] == nil {
			return
		}
		table := *tables[name]
		table.columns = slices.Clone(table.columns)
		needed[name] = &table
		for _, key := range table.keys {
			add(key.parent)
		}
		if entry, ok := RowSecurityClasses[name]; ok {
			for _, parent := range slices.Concat(entry.Parents, entry.Targets) {
				if !RowSecurityClasses[parent.Table].View {
					add(parent.Table)
				}
			}
		}
	}
	parents := []string{"projects", "issues", "agent_sessions", "artifacts", "artifact_versions", "asks", "comments", "messages", "broadcasts", "definitions", "events", "going_requests", "going_runs", "going_plans", "check_results"}
	for _, name := range append(slices.Clone(allocated), parents...) {
		add(name)
	}
	for name, table := range needed {
		entry, found := RowSecurityClasses[name]
		if !found || !entry.Keyed() || entry.Unkeyed {
			continue
		}
		_, stripped := rowSecurityStoredProtection(t, database, name)
		table.columns = slices.DeleteFunc(table.columns, func(column seedColumn) bool { return slices.Contains(stripped, column.name) })
	}
	order, err := seedOrder(needed)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range parents {
		if table := needed[name]; table != nil {
			if err := seedContentTable(t, ctx, conn.Conn(), table, overrides); err != nil {
				t.Fatalf("seed content source %s: %v", name, err)
			}
		}
	}
	var refusals []error
	for _, table := range order {
		if err := seedContentTable(t, ctx, conn.Conn(), table, overrides); err != nil {
			refusals = append(refusals, err)
		}
	}
	for _, name := range allocated {
		var count int
		if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()).Scan(&count); err != nil || count == 0 {
			t.Errorf("content fixture %s rows=%d (%v); seed refusals: %v", name, count, err, refusals)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func seedContentTable(t *testing.T, ctx context.Context, conn *pgx.Conn, table *seedTable, overrides func(string) map[string]string) error {
	t.Helper()
	var held int
	if err := conn.QueryRow(ctx, "select count(*) from "+table.name).Scan(&held); err != nil || held > 0 {
		return err
	}
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil}
	}
	rows = rows[:1]
	parents := map[string][][]string{}
	for _, key := range table.keys {
		if key.parent != table.name {
			read, err := parentKeys(ctx, conn, key)
			if err != nil {
				return err
			}
			parents[key.name] = read
		}
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for i, values := range rows {
			row := maps.Clone(values)
			if row == nil {
				row = map[string]string{}
			}
			maps.Copy(row, overrides(table.name))
			statement, args, err := seedInsert(table, row, i+1, parents)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, statement, args...)
			if err != nil {
				state := ReadSQLState(err)
				if state.Is(pgerrcode.UniqueViolation) {
					return fmt.Errorf("seed duplicate %s: %w", table.name, err)
				}
				return fmt.Errorf("seed %s: %w", table.name, err)
			}
		}
		return nil
	})
}

func contentSeedOverrides(table string) map[string]string {
	issue := "'KEYCASE-1'"
	artifact := "(select id from artifacts order by id limit 1)"
	message := "(select id from messages order by id limit 1)"
	comment := "(select id from comments order by id limit 1)"
	ask := "(select id from asks order by id limit 1)"
	overrides := map[string]map[string]string{
		"agent_sessions":              {"id": "'catalog-session'", "person": "'carol'", "project_key": "'SEEDA'", "placed_by_broker": "true"},
		"artifacts":                   {"project_key": "'SEEDA'", "session_id": "null", "issue_key": issue, "created_by": `'{"kind":"user","id":"carol"}'`},
		"artifact_versions":           {"artifact_id": artifact, "authors": `'[{"kind":"user","id":"carol"}]'`},
		"artifact_version_forms":      {"version_id": "(select id from artifact_versions order by id limit 1)"},
		"artifact_reviews":            {"version": "1", "actor": `'{"kind":"user","id":"carol"}'`, "content_sha256": "null", "content_sha256_source": "null", "carries_version": "null", "event_seq": "null", "ask_id": "null"},
		"asks":                        {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`, "node_kind": "null", "node_address": "null", "block_artifact_id": "null", "block_id": "null"},
		"comments":                    {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`, "reply_to": "null", "answers": "null", "ask_id": "null", "turn": "null", "node_kind": "null", "node_address": "null"},
		"comment_fallback_copies":     {"comment_id": comment},
		"comment_list_marks":          {"comment_id": comment, "issue_key": issue, "artifact_id": "null"},
		"comment_watermarks":          {"issue_key": issue, "artifact_id": "null"},
		"messages":                    {"issue_key": issue, "target": "null", "author": `'{"kind":"user","id":"carol"}'`, "broadcast_id": "null", "in_reply_to": "null"},
		"message_send_request_keys":   {"message_id": message},
		"broadcasts":                  {"author": `'{"kind":"user","id":"carol","project":"SEEDA"}'`, "delivery": "'btw'"},
		"events":                      {"issue_key": issue, "artifact_id": "null", "project_key": "null", "type": "'issue.updated'", "actor": `'{"kind":"user","id":"carol"}'`, "seq": "1"},
		"event_write_ids":             {"issue_key": issue},
		"issue_sessions":              {"issue_key": issue, "session_id": "'catalog-session'", "first_at": "'2026-01-02'"},
		"issue_external_links":        {"issue_key": issue, "url": "'https://example.test/SEEDA/external'", "kind": "'url'"},
		"issue_facts":                 {"project_key": "'SEEDA'", "issue_key": issue, "root_key": issue},
		"issue_filings":               {"project_key": "'SEEDA'", "issue_key": issue, "filer_issue": issue, "root_key": issue, "filed_at": "'2026-01-02'", "filer_role": "'implementer'", "class": "'in_tree_at_design'"},
		"issue_role_holders":          {"issue_key": issue, "role": "'implementer'", "session": "'catalog-session'"},
		"issue_role_session_holders":  {"issue_key": issue, "role": "'implementer'", "session": "'catalog-session'"},
		"issue_task_progress_rules":   {"issue_key": issue, "counted_version": "1", "rule": "'paragraph-task-markers-v1'"},
		"issue_links":                 {"issue_key": issue, "kind": "'blocked_by'", "target_key": "'KEYCASE-2'"},
		"definitions":                 {"person": "'carol'", "project": "null", "artifact_id": artifact, "ask_id": "null"},
		"going_requests":              {"project": "'SEEDA'", "author": `'{"kind":"user","id":"carol"}'`},
		"going_runs":                  {"context": `'{"issue":"KEYCASE-1"}'`, "author_login": "'carol'", "continues": "null", "issues": "'{}'"},
		"going_plans":                 {"approver_kind": "'sign_in'", "approver_generation": "1", "approver_expires_at": "'2026-01-02'"},
		"going_request_posts":         {"comment_id": "null", "message_id": message},
		"going_request_sources":       {"kind": "'issue'", "item_id": issue},
		"going_plan_landings":         {"answer": `'{"ok":true,"body":"saved landing answer"}'`, "effect": `'{"kind":"patch","item":"KEYCASE-1","fields":["title"],"before":{"title":"before"},"after":{"title":"after"},"sequence":1}'`, "reversal": "null"},
		"document_blocks":             {"artifact_id": artifact, "node_id": "(select ref_key from artifacts order by id limit 1) || '#seed-1'", "block_id": "'seed-1'", "parent_block_id": "null"},
		"document_block_texts":        {"artifact_id": artifact, "version": "1"},
		"document_indexed_versions":   {"artifact_id": artifact, "version": "1"},
		"ask_followers":               {"node_kind": "null", "node_address": "null"},
		"embedding_window_states":     {"kind": "'document_block'", "owner_key": artifact + "::text"},
		"embeddings":                  {"kind": "'issue'", "id": issue, "embedding": "null", "project_key": "'SEEDA'"},
		"meaning_vectors":             {"project_key": "'SEEDA'", "kind": "'issue'", "id": issue},
		"meaning_vectors_default":     {"project_key": "'SEEDA'", "kind": "'issue'", "id": issue},
		"search_items":                {"kind": "'issue'", "id": issue},
		"search_text_versions":        {"kind": "'issue'", "id": issue, "event_seq": "1"},
		"search_text_versions_spec":   {"id": issue, "event_seq": "1"},
		"search_coverage_issues":      {"key": issue},
		"related_checks":              {"source_kind": "'issue'", "source_issue_key": issue, "source_artifact_id": "null", "source_ask_id": "null", "source_block_id": "null", "actor_kind": "'user'", "actor_id": "'carol'", "outcome": "'found'", "search": "'meaning_and_keywords'", "reason": "null", "terms": "'{catalog,control}'", "keyword_ms": "1", "meaning_ms": "2", "total_ms": "3", "related_count": "1"},
		"spec_sources":                {"repo": "'example/specs'", "branch": "'main'", "created_by": `'{"kind":"user","id":"carol"}'`},
		"embedding_issue_sources":     {"key": issue},
		"issues_never_appended":       {"key": issue},
		"workflow_run_launch_seals":   {"issue_key": issue},
		"workflow_run_launches":       {"issue_key": issue},
		"workflow_run_reports":        {"issue_key": issue},
		"word_questions":              {"source": "'define'", "event_id": "null", "state": "'pending'", "verdict": "null", "text_key": "'define:' || (select id::text from definitions order by id limit 1)", "project": "null"},
		"write_suggestions":           {"source_kind": "'issue'", "source_issue_key": issue, "source_artifact_id": "null", "source_ask_id": "null", "actor_kind": "'user'", "actor_id": "'carol'", "suggested_kind": "'issue'", "suggested_id": issue, "suggested_issue_key": issue, "suggested_project_key": "'SEEDA'"},
		"user_threads":                {"kind": "'comment'", "thread_id": comment, "project_key": "'SEEDA'", "login": "'carol'"},
		"user_agent_thread_dismissed": {"message_id": message},
		"user_agent_pin":              {"login": "'carol'"}, "user_agent_read": {"login": "'carol'"}, "user_agent_reply_read": {"login": "'carol'"}, "user_agent_state": {"login": "'carol'"},
		"session_owners":              {"session_id": "'catalog-session'", "login": "'carol'"},
		"kept_delivery_expiries":      {"post_kind": "'message'", "post_id": message},
		"item_person_mentions":        {"comment_id": comment, "ask_id": "null", "message_id": "null"},
		"question_document_revisions": {"artifact_id": artifact},
		"question_owner_revisions":    {"issue_key": issue, "artifact_id": "null"},
		"question_version_revisions":  {"artifact_id": artifact},
		"reference_excerpt_freshness": {"artifact_id": artifact},
		"reference_excerpt_owed":      {"artifact_id": artifact},
		"post_body_history":           {"comment_id": comment, "message_id": "null"},
		"file_text":                   {"state": "'text'", "text": "'file text control'"},
		"check_states":                {"check_artifact_id": artifact},
		"check_state_sets":            {"check_artifact_id": artifact},
		"push_waits":                  {"ask_id": ask},
	}
	row := overrides[table]
	if row == nil {
		row = map[string]string{}
	}
	entry := RowSecurityClasses[table]
	if entry.Keyed() && statesItsOwnKey(table) && entry.KeyColumn() != "key" && table != "agent_sessions" && table != "word_questions" {
		row[entry.KeyColumn()] = "'SEEDA'"
	}
	return row
}

func conversationSeedOverrides(table string) map[string]string {
	writer := `{"kind":"user","id":"carol","project":"SEEDA"}`
	row := contentSeedOverrides(table)
	maps.Copy(row, map[string]map[string]string{
		"artifacts":         {"project_key": "null", "issue_key": "null", "session_id": "'conversation'", "role": "null", "created_by": "'" + writer + "'"},
		"artifact_versions": {"authors": "'[" + writer + "]'"},
	}[table])
	return row
}
