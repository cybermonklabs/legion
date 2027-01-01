package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	keyFillPlanted    = 256
	keyFillDearest    = keyFillPlanted + 1
	keyFillLarge      = keyFillPlanted + 2
	keyFillScale      = 100
	keyFillLargeScale = 1000
	keyFillPosts      = 15 * contracts.GoingSearchMax
	keyFillWords      = `repeat(md5(n::text), 12)`
	keyFillIssue      = `'FILL-' || n`
	keyFillProject    = `'F' || n`
	keyFillRepository = `'fill/source'`
	keyFillFork       = `'fill/fork-' || n`
)

type keyFillClone struct {
	relation string
	row      map[string]string
	rows     int
}

type keyFillFixture struct {
	row     map[string]string
	beside  []keyFillClone
	dearest map[string]string
	named   []keyFillClone
	sources int
	repairs int
	clear   string
	guard   string
	cleanup string
	inPlace bool
	keyed   bool
	scaled  bool
}

func keyFillID(name, place string) string {
	return `md5('key-fill-` + name + `-' || ` + place + `)::uuid`
}

func keyFillCommit(place string) string { return "lpad(to_hex((" + place + ")::bigint), 40, '0')" }

func keyFillSource(relation, place string) string { return keyFillID("source-"+relation, place) }

func keyFillSourceRows() []keyFillClone {
	sources := []keyFillClone{
		{relation: "issues", rows: keyFillLargeScale, row: map[string]string{"key": keyFillIssue, "number": `3000000 + n`}},
		{relation: "projects", row: map[string]string{"key": keyFillProject}},
		{relation: "artifacts", row: map[string]string{"id": keyFillSource("artifacts", "n"), "slug": `'source-' || n`, "ref_key": `'KEYCASE-1/source-' || n`, "is_primary": `false`, "role": `null`}},
		{relation: "artifact_versions", row: map[string]string{"id": keyFillSource("artifact_versions", "n"), "artifact_id": keyFillSource("artifacts", "n"), "number": `1`}},
		{relation: "events", row: map[string]string{"id": `3000000 + n`, "seq": `3000000 + n`}},
		{relation: "going_plan_rows", row: map[string]string{"row": `2000000 + n`}},
		{relation: "search_text_versions", row: map[string]string{"kind": `'issue'`, "id": `'KEYCASE-1'`, "issue_key": `'KEYCASE-1'`, "project_key": `'SEEDA'`, "event_seq": `2000000 + n`}},
	}
	sources = append(sources,
		keyFillClone{relation: "pull_request_items", rows: keyFillLargeScale, row: map[string]string{"repo": keyFillRepository, "number": `n`}},
		keyFillClone{relation: "pull_request_item_heads", row: map[string]string{"repo": keyFillRepository, "number": `n`, "head_sha": keyFillCommit("n"), "head_ref": `''`, "read_via": keyFillFork}})
	for _, relation := range []string{"asks", "comments", "messages", "check_results", "definitions", "going_requests"} {
		row := map[string]string{"id": keyFillSource(relation, "n")}
		if relation == "check_results" {
			row["commit_sha"], row["verdict"] = keyFillCommit("n"), `'pass'`
		}
		sources = append(sources, keyFillClone{relation: relation, row: row})
	}
	return sources
}

var keyFillNodesGone = fmt.Sprintf(`delete from public.graph_nodes held using generate_series(1, %d) n where held.kind = 'comment' and held.id = %s::text`, keyFillDearest, keyFillSource("comments", "n"))

func keyFillFixtureOf(fill keyFill, place int) keyFillFixture {
	scale := keyFillScale
	if place == keyFillLarge {
		scale = keyFillLargeScale
	}
	fixture := keyFillFixture{sources: min(1, len(RowSecurityClasses[fill.over].edges()))}
	event := map[string]string{
		"id":          `nextval('events_id_seq')`,
		"seq":         `(select coalesce(max(held.seq), 0) from public.events held) + n`,
		"issue_key":   `'KEYCASE-1'`,
		"artifact_id": `null`,
		"project_key": `null`,
		"type":        `'message.created'`,
		"actor":       `jsonb_build_object('kind', 'session', 'id', 'fill-timing-' || n)`,
		"created_at":  `'2020-01-01'::timestamptz`,
		"payload":     `jsonb_build_object('id', ` + keyFillSource("messages", "n") + `, 'title', 'Key fill measurement', 'body', ` + keyFillWords + `)`,
	}
	switch fill.progress {
	case "agent_sessions":
		fixture.row = event
		fixture.dearest = map[string]string{"actor": `jsonb_build_object('kind', 'session', 'id', 'fill-timing-' || n, 'act', jsonb_build_object('session', 'fill-timing-act-' || n))`}
		fixture.sources = 2
		fixture.repairs = 2
	case "agent_sessions_projects":
		const silent = 1000
		placed := fmt.Sprintf(`'fill-placed-%d'`, place)
		fixture.row = map[string]string{"id": `'fill-placed-' || n`, "project_key": `null`, "placed_by_broker": `null`, "person": `null`, "target_project_keys": `'{SEEDA}'::text[]`}
		noted := maps.Clone(event)
		noted["actor"] = `jsonb_build_object('kind', 'session', 'id', 'fill-placed-' || n, 'project', 'SEEDA')`
		quiet := maps.Clone(event)
		quiet["created_at"] = `'2019-01-01'::timestamptz + n * interval '1 second'`
		quiet["actor"] = `jsonb_build_object('kind', 'session', 'id', ` + placed + `)`
		fixture.beside = []keyFillClone{{relation: "events", row: noted}}
		fixture.named = []keyFillClone{{relation: "events", rows: silent, row: quiet}}
		fixture.sources = silent + 1
	case "agent_sessions_keys":
		fixture.row = map[string]string{"project_key": `null`, "placed_by_broker": `null`, "person": `'carol'`}
	case "session_titles_writer":
		fixture.row = map[string]string{"session_id": `'fill-titled-' || n`, "title": `'Key fill title ' || n`, "titled_at": `'2020-01-01'::timestamptz`, "writer_actor": `null`}
		fixture.beside = []keyFillClone{{relation: "events", row: map[string]string{
			"id":         `4000000 + n`,
			"seq":        `4000000 + n`,
			"type":       `'session.updated'`,
			"created_at": `'2020-01-01'::timestamptz`,
			"actor":      `jsonb_build_object('kind', 'session', 'id', 'fill-titled-' || n, 'project', 'SEEDA', 'origin', jsonb_build_object('session_title', 'Key fill title ' || n))`,
		}}}
		fixture.sources = 1
	case "session_titles":
		fixture.row = map[string]string{"writer_actor": `jsonb_build_object('kind', 'user', 'id', 'carol', 'project', 'SEEDA')`}

	case "artifact_deletions", "artifact_retirements", "artifact_version_counts", "file_text", "doc_checkpoints", "doc_closed_edit_sources", "doc_room_state",
		"document_block_versions", "document_edit_notices", "document_search", "reference_excerpt_freshness", "reference_excerpt_owed":
		fixture.row = map[string]string{"artifact_id": keyFillSource("artifacts", "n")}
	case "document_indexed_versions":
		fixture.row = map[string]string{"artifact_id": keyFillSource("artifacts", "n"), "version": `1`}
	case "artifact_version_forms":
		fixture.row = map[string]string{"version_id": keyFillSource("artifact_versions", "n")}
	case "doc_ask_block_authors":
		fixture.row = map[string]string{"block_id": `'fill-' || n`}
	case "artifacts":
		fixture.row = map[string]string{"id": keyFillID("artifacts", "n"), "slug": `'fill-' || n`, "ref_key": `'KEYCASE-1/fill-' || n`, "is_primary": `false`, "role": `null`}
		fixture.named = []keyFillClone{{relation: "artifact_versions", rows: 1, row: map[string]string{
			"id":          keyFillID("newest-version", "n"),
			"artifact_id": keyFillID("artifacts", fmt.Sprint(place)),
			"number":      `1`,
		}}}
		fixture.sources = 1

	case "check_ins", "check_state_serials", "issue_components", "issue_role_holder_revisions", "issue_task_progress_rules":
		fixture.row = map[string]string{"issue_key": keyFillIssue}
	case "design_gate_publications", "design_gates":
		fixture.row = map[string]string{"issue": keyFillIssue}
	case "embedding_issue_sources", "search_coverage_issues":
		fixture.row = map[string]string{"key": keyFillIssue}
	case "issue_folds", "issues_never_appended":
		fixture.row = map[string]string{"key": keyFillIssue}
		fixture.clear = fmt.Sprintf(`delete from public.%s held using generate_series(1, %d) n where held.key = %s`, fill.table, keyFillDearest, keyFillIssue)
	case "workflow_run_reports":
		fixture.row = map[string]string{"run_id": keyFillID("workflow_run_reports-run", "n")}
	case "comment_watermarks":
		fixture.row = map[string]string{"issue_key": keyFillIssue, "artifact_id": `null`}
		fixture.guard = "comment_watermarks_guard"
	case "issue_facts":
		fixture.row = map[string]string{"issue_key": keyFillIssue}
		fixture.sources = 2
	case "issue_filings":
		fixture.row = map[string]string{"issue_key": keyFillIssue}
		fixture.dearest = map[string]string{"root_key": `'FILL-1'`}
		fixture.sources = 3
	case "issue_links":
		fixture.row = map[string]string{"target_key": keyFillIssue}
		fixture.sources = 2
	case "search_text_versions_spec":
		fixture.row = map[string]string{"id": `'KEYCASE-1'`, "event_seq": `2000000 + n`}

	case "legion_event_cursors", "legion_settings":
		fixture.row = map[string]string{"project": keyFillProject}
	case "legion_fences", "project_controllers", "project_rank_orders", "project_role_holder_marks":
		fixture.row = map[string]string{"project_key": keyFillProject}
	case "projects":
		fixture.row = map[string]string{"key": `'G' || n`}
	case "project_access_changes":
		fixture.row = map[string]string{"event_id": `3000000 + n`}
	case "core_outage_items":
		fixture.row = map[string]string{"ended": `true`}

	case "pull_request_heads_item_claims":
		fixture.row = map[string]string{"repo": `'fill/claims'`, "number": `n`, "head_sha": keyFillCommit("n"), "item_claim_issue_keys": `null`, "item_claims_unread": `null`, "item_own_claimed": `null`, "item_words_unread": `null`}
		fixture.dearest = map[string]string{"commit_keys": fmt.Sprintf(`(select jsonb_agg('FILL-' || place) from generate_series(1, %d) place)`, scale)}
		fixture.sources = scale
		fixture.keyed, fixture.scaled = true, true
	case "delivery_pull_requests_item_claims":
		fixture.row = map[string]string{"repo": `'fill/delivered'`, "number": `n`, "item_claim_issue_keys": `null`, "item_claims_unread": `null`, "item_own_claimed": `null`, "item_words_unread": `null`}
		for _, column := range []string{"attribution_title_keys", "attribution_cited_issues", "attribution_branch_keys", "attribution_commit_keys"} {
			fixture.row[column] = `'[]'::jsonb`
		}
		fixture.dearest = map[string]string{"attribution_commit_keys": fmt.Sprintf(`(select jsonb_agg('FILL-' || place) from generate_series(1, %d) place)`, scale)}
		fixture.sources = scale
		fixture.keyed, fixture.scaled = true, true
	case "events_source_rule":
		fixture.row = maps.Clone(event)
		fixture.row["type"] = `'issue.pull_request_closed'`
		fixture.row["payload"] = `jsonb_build_object('repo', ` + keyFillRepository + `, 'number', n)`
		fixture.row["target_project_keys"], fixture.row["source_rule_required"], fixture.row["words_unread"] = `'{}'::text[]`, `null`, `null`
		fixture.dearest = map[string]string{
			"type":    `'merge_window.stack_lending_changed'`,
			"payload": fmt.Sprintf(`jsonb_build_object('repo', %s, 'lending', (select jsonb_agg(jsonb_build_object('lower', place, 'lender', 1)) from generate_series(1, %d) place))`, keyFillRepository, scale),
		}
		fixture.sources = scale + 1
		fixture.keyed, fixture.scaled = true, true
	case "priority_members", "issue_resolved":
		fixture.row = map[string]string{"issue_key": keyFillIssue}
	case "graph_tuples":
		node := map[string]string{
			"kind": `'comment'`, "id": keyFillSource("comments", "n"), "project_key": `'SEEDB'`, "subject_project": `'SEEDB'`,
			"target_project_keys": `'[]'::jsonb`, "target_owner_required": `false`, "target_parties": `'[]'::jsonb`,
			"copied_project_keys": `'[]'::jsonb`, "copied_owner_required": `false`, "copied_parties": `'[]'::jsonb`,
		}
		fixture.row = map[string]string{"from_kind": node["kind"], "from_id": node["id"], "kind": `'mentions'`, "to_kind": `'issue'`, "to_id": `'KEYCASE-1'`}
		fixture.beside = []keyFillClone{{relation: "graph_nodes", row: node}}
		fixture.sources = 2
		fixture.cleanup = fmt.Sprintf(`delete from public.graph_tuples held using generate_series(1, %d) n where held.from_kind = 'comment' and held.from_id = %s::text; `, keyFillDearest, keyFillSource("comments", "n")) + keyFillNodesGone
	case "graph_nodes":
		fixture.row = map[string]string{"kind": `'comment'`, "id": keyFillSource("comments", "n"), "project_key": `'SEEDB'`}
		fixture.sources = 2
		fixture.cleanup = keyFillNodesGone
	case "workflow_nodes":
		fixture.row = map[string]string{"kind": `'workflow_run'`, "id": `'fill-' || n`}
		fixture.beside = []keyFillClone{{relation: "workflow_tuples", row: map[string]string{
			"seq":       `4000000 + n`,
			"from_kind": `'workflow_run'`,
			"from_id":   `'fill-' || n`,
			"kind":      `'part_of'`,
			"to_kind":   `'issue'`,
			"to_id":     keyFillIssue,
		}}}
	case "workflow_tuples":
		fixture.row = map[string]string{"from_kind": `'workflow_run'`, "from_id": `'fill-tuple-' || n`, "kind": `'part_of'`, "to_kind": `'issue'`, "to_id": keyFillIssue}
		fixture.beside = []keyFillClone{{relation: "workflow_nodes", row: map[string]string{"kind": `'workflow_run'`, "id": `'fill-tuple-' || n`}}}
		fixture.sources = 2
	case "refs":
		fixture.row = map[string]string{"from_kind": `'comment'`, "from_id": keyFillSource("comments", "n"), "to_kind": `'issue'`, "to_id": keyFillIssue}
		fixture.sources = 2
	case "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs":
		fixture.sources = 2

	case "pull_request_items":
		fixture.row = map[string]string{"repo": `'fill/items'`, "number": `n`}
		fixture.dearest = map[string]string{"item_claim_issue_keys": fmt.Sprintf(`(select jsonb_agg('FILL-' || place) from generate_series(1, %d) place)`, scale)}
		fixture.sources = scale
		fixture.scaled = true
	case "pull_request_item_heads":
		fixture.row = map[string]string{"repo": keyFillRepository, "number": `n`, "head_sha": keyFillCommit("5000000 + n")}
	case "merge_bot_outcomes", "merge_bot_tells", "merge_window_events", "merge_window_label_writes", "pull_request_event_window_checks", "pull_request_former_heads",
		"pull_request_reviews", "pull_request_window_check_first_reads", "pull_request_window_checks", "pull_request_window_facts",
		"pull_request_window_files":
		fixture.row = map[string]string{"repo": keyFillRepository, "number": `n`}
	case "ci_merged_head_runs":
		fixture.row = map[string]string{"repo": keyFillRepository, "pull_request": `n`, "head_sha": keyFillCommit("n")}
	case "branch_commits", "commit_pull_reads":
		fixture.row = map[string]string{"repo": keyFillRepository, "sha": keyFillCommit("n")}
	case "commit_holds":
		fixture.row = map[string]string{"repo": keyFillRepository, "commit_sha": keyFillCommit("n"), "merge_sha": keyFillCommit("n - 1")}
		fixture.sources = 2
	case "ci_check_map_heads":
		fixture.row = map[string]string{"repo": keyFillFork, "commit_sha": keyFillCommit("n"), "map_id": `1`}
	case "ci_check_maps":
		fixture.row = map[string]string{"repo": keyFillRepository, "commit_sha": keyFillCommit("n"), "blob_sha": keyFillCommit("n")}
	case "ci_check_runs":
		fixture.row = map[string]string{"repo": keyFillRepository, "head_sha": keyFillCommit("n")}
	case "ci_check_suites":
		fixture.row = map[string]string{"repo": keyFillRepository, "head_sha": keyFillCommit("n"), "check_suite_id": `1000000 + n`}
	case "delivery_changes":
		fixture.row = map[string]string{"repo": keyFillRepository, "kind": `'pull_request'`, "ref": `n::text`}
	case "delivery_runs":
		fixture.row = map[string]string{"repo": keyFillRepository, "run_id": `1000000 + n`, "pr_number": `n`}
	case "delivery_run_warnings":
		fixture.row = map[string]string{"repo": keyFillRepository, "run_id": `5000000 + n`}
		fixture.beside = []keyFillClone{{relation: "delivery_runs", row: map[string]string{"repo": keyFillRepository, "run_id": `5000000 + n`}}}
	case "merge_bot_pull_request_claims":
		fixture.row = map[string]string{"repo": keyFillRepository, "number": `n`, "body_issue_key": keyFillIssue}
		fixture.sources = 2
	case "merge_bot_staging_left":
		fixture.row = map[string]string{"repo": keyFillRepository, "number": `n`, "issue_key": keyFillIssue}
		fixture.sources = 2
	case "merge_window_stack_lending":
		fixture.row = map[string]string{"repo": keyFillRepository, "lower_pr": `n`, "lower_issue": keyFillIssue, "lender_pr": `n + 1`, "lender_issue": `'FILL-' || n + 1`}
		fixture.sources = 4
	case "merge_window_merge_groups":
		fixture.row = map[string]string{"repo": keyFillRepository, "head_sha": keyFillCommit("n"), "base_sha": `''`,
			"head_ref": `'refs/heads/gh-readonly-queue/main/pr-' || n || '-' || ` + keyFillCommit("n")}
		fixture.sources = 2
		fixture.cleanup = fmt.Sprintf(`delete from public.merge_window_merge_groups held using generate_series(1, %d) n where held.repo = %s`, keyFillDearest, keyFillRepository)
	case "merge_bot_stagings":
		fixture.row = map[string]string{"repo": keyFillRepository, "id": keyFillID(fill.progress, "n"), "sha": keyFillCommit("n"), "ended_at": `now()`,
			"members": `jsonb_build_array(jsonb_build_object('number', n))`}
		fixture.dearest = map[string]string{"members": fmt.Sprintf(`(select jsonb_agg(jsonb_build_object('number', place)) from generate_series(1, %d) place)`, keyFillScale)}
		fixture.sources = keyFillScale + 1
		fixture.cleanup = fmt.Sprintf(`delete from public.merge_bot_stagings held using generate_series(1, %d) n where held.repo = %s`, keyFillDearest, keyFillRepository)
	case "merge_bot_run_causes":
		fixture.row = map[string]string{"repo": keyFillRepository, "run": `6000000 + n`, "group_sha": keyFillCommit("n"), "verdict": `'splits'`, "named": `jsonb_build_array(n)`}
		fixture.dearest = map[string]string{"named": fmt.Sprintf(`(select jsonb_agg(place) from generate_series(1, %d) place)`, keyFillScale)}
		fixture.sources = keyFillScale + 1
	case "merge_bot_staging_cancels", "merge_bot_staging_pushes":
		staging := keyFillID("staging-"+fill.progress, "n")
		fixture.row = map[string]string{"repo": keyFillRepository, "staging": staging, "run": `7000000 + n`}
		if fill.progress == "merge_bot_staging_pushes" {
			fixture.row["ref"] = `'refs/heads/fill-' || n`
		}
		fixture.beside = []keyFillClone{{relation: "merge_bot_stagings", row: map[string]string{"repo": keyFillRepository, "id": staging, "ended_at": `now()`}}}
	case "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs":
		fixture.row = map[string]string{"repo": keyFillRepository, "head_sha": keyFillCommit("n")}
	case "merge_bot_tree_checks":
		fixture.row = map[string]string{"repo": keyFillRepository, "id": keyFillID(fill.progress, "n"), "head_sha": keyFillCommit("n"), "number": `n`, "members": `'[]'::jsonb`}
		fixture.dearest = map[string]string{"members": fmt.Sprintf(`(select jsonb_agg(jsonb_build_object('number', place)) from generate_series(1, %d) place)`, keyFillScale)}
		fixture.sources = keyFillScale + 2
	case "deploys":
		fixture.row = map[string]string{"repo": keyFillRepository, "source": `'delivery_run'`, "run_id": `4000000 + n`, "generation": `null`}
		fixture.beside = []keyFillClone{{relation: "delivery_runs", row: map[string]string{"repo": keyFillRepository, "run_id": `4000000 + n`}}}

	case "ask_block_state", "ask_rewrites":
		fixture.row = map[string]string{"ask_id": keyFillSource("asks", "n")}
	case "ask_blocks":
		fixture.row = map[string]string{"block_id": `'fill-' || n`, "node_id": `'ask/' || (original.value ->> 'ask_id') || '#fill-' || n`}
	case "asks":
		fixture.row = map[string]string{"question": keyFillWords}
	case "comment_block_state":
		fixture.row = map[string]string{"comment_id": keyFillSource("comments", "n")}
	case "comment_list_marks":
		fixture.row = map[string]string{"comment_id": keyFillSource("comments", "n"), "issue_key": `'KEYCASE-1'`, "artifact_id": `null`}
		fixture.guard = "comment_list_marks_guard"
		fixture.clear = fmt.Sprintf(`delete from public.comment_list_marks held using generate_series(1, %d) n where held.comment_id = %s`, keyFillDearest, keyFillSource("comments", "n"))
	case "comments":
		fixture.row = map[string]string{"body": keyFillWords}
	case "message_block_state", "message_send_request_keys":
		fixture.row = map[string]string{"message_id": keyFillSource("messages", "n")}
	case "message_deliveries":
		fixture.row = map[string]string{"accepted_at": `null`, "accepted_as": `null`, "command_outcome": `null`, "command_outcome_at": `null`}
	case "comment_deliveries_error_author", "message_deliveries_error_author":
		const silent = 1000
		written := errorReceipts[fill.table]
		posts := strings.TrimSuffix(written.post, "_id") + "s"
		words := `'Words of the agent ' || n`
		fixture.row = map[string]string{written.post: keyFillSource(posts, "n"), "attempt": `1`, "state": `'failed'`, "error": words, "error_author": `null`}
		if written.post == "comment_id" {
			fixture.row["target"] = `'role:tester'`
		}
		receipt := maps.Clone(event)
		receipt["type"] = QuoteLiteral(written.events[0])
		receipt["payload"] = `jsonb_build_object('` + written.post + `', ` + keyFillSource(posts, "n") + `, 'target', 'role:tester', 'attempt', 1, 'error', ` + words + `)`
		later := maps.Clone(receipt)
		later["payload"] = `jsonb_build_object('` + written.post + `', ` + keyFillSource(posts, fmt.Sprint(place)) + `, 'target', 'role:tester', 'attempt', 1)`
		fixture.beside = []keyFillClone{{relation: "events", row: receipt}}
		fixture.named = []keyFillClone{{relation: "events", rows: silent, row: later}}
		fixture.sources = 1
	case replyPreviewsStep:
		const silent = 1000
		reply := keyFillID(fill.progress, "n")
		fixture.row = map[string]string{"id": reply, "in_reply_to": keyFillSource("messages", "n"), "body": keyFillWords}
		shows := maps.Clone(event)
		shows["type"] = `'message.answered'`
		shows["payload"] = `jsonb_build_object('id', ` + reply + `, 'in_reply_to', ` + keyFillSource("messages", "n") + `, 'reply_body', ` + keyFillWords + `)`
		shows["subject_project"], shows["copied_project_keys"], shows["target_project_keys"] = `'SEEDB'`, `'{}'::text[]`, `'{}'::text[]`
		edited := maps.Clone(shows)
		edited["type"] = `'message.edited'`
		edited["payload"] = `jsonb_build_object('id', ` + keyFillID(fill.progress, fmt.Sprint(place)) + `, 'body', ` + keyFillWords + `)`
		fixture.beside = []keyFillClone{{relation: "events", row: shows}}
		fixture.named = []keyFillClone{{relation: "events", rows: silent, row: edited}}
		fixture.sources = 1
	case directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep:
		const nothing = `'{}'::text[]`
		sent := keyFillID(fill.progress+"-broadcast", "n")
		fixture.row = map[string]string{"id": keyFillID(fill.progress, "n"), "issue_key": `null`, "artifact_id": `null`, "direct_session_id": `'fill-direct'`,
			"broadcast_id": sent, "broadcast_position": `0`, "project_key": `'SEEDA'`, "owner": `null`, "parties": `null`}
		keys := func(projects string) map[string]string {
			return map[string]string{"copied_project_keys": projects, "target_project_keys": projects, "copied_owner_required": `false`, "target_owner_required": `false`,
				"copied_parties": nothing, "target_parties": nothing}
		}
		broadcast := keys(nothing)
		broadcast["id"] = sent
		switch fill.progress {
		case directPostBroadcastsStep:
			fixture.beside = []keyFillClone{{relation: "broadcasts", row: broadcast}}
		case directPostRequestKeysStep:
			maps.Copy(broadcast, keys(`'{SEEDA}'::text[]`))
			kept := keys(nothing)
			kept["idempotency_key"], kept["recovery"] = `'fill-direct-' || n`, `jsonb_build_object('broadcast_id', `+sent+`)`
			fixture.beside = []keyFillClone{{relation: "broadcasts", row: broadcast}, {relation: "request_keys", row: kept}}
		case directPostsStep:
			fixture.row["broadcast_id"], fixture.row["broadcast_position"] = `null`, `null`
			told := maps.Clone(event)
			maps.Copy(told, keys(nothing))
			told["type"], told["issue_key"], told["actor"] = `'comment.created'`, `null`, `'{"kind":"user","id":"carol"}'::jsonb`
			told["payload"] = `jsonb_build_object('id', ` + fixture.row["id"] + `)`
			told["subject_project"], told["target_project_keys"] = `null`, `'{*}'::text[]`
			fixture.beside = []keyFillClone{{relation: "events", row: told}}
		}
		fixture.sources = 1
	case "definitions_answer_author":
		agent := `'fill-answers-' || n`
		fixture.row = map[string]string{"writer": agent, "agent_question": `'What is it?'`, "agent_answer": keyFillWords,
			"copied_project_keys": `'{SEEDB}'::text[]`}
		fixture.beside = []keyFillClone{{relation: "agent_sessions", row: map[string]string{"id": agent, "project_key": `'SEEDA'`, "placed_by_broker": `true`}}}
		fixture.keyed = true
		fixture.sources = 1
	case "comment_deliveries_error_receipts", "message_deliveries_error_receipts":
		const silent = 1000
		written := errorReceipts[fill.over]
		posts := strings.TrimSuffix(written.post, "_id") + "s"
		words := `'Words of the agent ' || n`
		fixture.row = map[string]string{written.post: keyFillSource(posts, "n"), "attempt": `2`, "state": `'failed'`, "error": words,
			"copied_project_keys": `'{SEEDB}'::text[]`, "target_project_keys": `'{SEEDB}'::text[]`}
		if written.post == "comment_id" {
			fixture.row["target"] = `'role:tester'`
		} else {
			maps.Copy(fixture.row, map[string]string{"accepted_at": `null`, "accepted_as": `null`, "command_outcome": `null`, "command_outcome_at": `null`})
		}
		receipt := maps.Clone(event)
		receipt["type"] = QuoteLiteral(written.events[0])
		receipt["payload"] = `jsonb_build_object('` + written.post + `', ` + keyFillSource(posts, "n") + `, 'target', 'role:tester', 'attempt', 2, 'error', ` + words + `)`
		receipt["copied_project_keys"], receipt["target_project_keys"] = `'{}'::text[]`, `'{}'::text[]`
		later := maps.Clone(receipt)
		later["payload"] = `jsonb_build_object('` + written.post + `', ` + keyFillSource(posts, fmt.Sprint(place)) + `, 'target', 'role:tester', 'attempt', 2)`
		fixture.beside = []keyFillClone{{relation: "events", row: receipt}}
		fixture.named = []keyFillClone{{relation: "events", rows: silent, row: later}}
		fixture.sources = 1
	case "messages":
		fixture.row = map[string]string{"body": keyFillWords}
		fixture.dearest = map[string]string{"in_reply_to": keyFillSource("messages", "1"), "replies_to_quote": `'quoted words'`, "target": `'session:catalog-session'`}
		fixture.sources = 2
	case "item_person_mentions", "session_owners":
		fixture.row = map[string]string{"login": `'fill-' || n`}
	case "delivery_intents":
		fixture.row = map[string]string{"post_kind": `'message'`, "post_id": keyFillSource("messages", "n")}
	case "user_threads":
		fixture.sources = 2
	case "broadcasts":
		fixture.row = map[string]string{"id": keyFillID("broadcasts", "n"), "body": keyFillWords}
		fixture.named = []keyFillClone{{relation: "messages", rows: contracts.MaxBroadcastRecipients, row: map[string]string{
			"id":           keyFillID("broadcast-messages", "n"),
			"broadcast_id": keyFillID("broadcasts", fmt.Sprint(place)),
		}}}
		fixture.sources = contracts.MaxBroadcastRecipients
	case "events":
		fixture.row = event
		fixture.dearest = map[string]string{"type": `'comment.delivery'`, "payload": `jsonb_build_object('id', ` + keyFillSource("comments", "1") + `, 'comment_id', ` + keyFillSource("comments", "1") + `, 'attempt', 1000001, 'target', 'person:dave')`}
		fixture.named = []keyFillClone{{relation: "comment_deliveries", rows: 1, row: map[string]string{
			"comment_id": keyFillSource("comments", "n"),
			"target":     `'person:dave'`,
			"attempt":    `1000001`,
		}}}
		fixture.sources = 3

	case "check_states", "check_state_sets":
		fixture.sources = 2
	case "check_results":
		fixture.row = map[string]string{"id": keyFillID(fill.progress, "n")}
		fixture.dearest = map[string]string{
			"check_issue_key": `'FILL-1'`,
			"carried_from":    keyFillCommit("1"),
			"created_at":      `now() + interval '1 day'`,
			"event_seq":       `null`,
		}
		fixture.sources = 4
	case "check_result_retractions":
		fixture.row = map[string]string{"result_id": keyFillSource("check_results", "n")}
	case "check_result_supersessions":
		fixture.row = map[string]string{"later_result_id": keyFillSource("check_results", "n"), "earlier_result_id": keyFillSource("check_results", "case n when 1 then 2 else 1 end")}
		fixture.sources = 2
	case "write_suggestions":
		fixture.dearest = map[string]string{
			"source_kind":           `'ask'`,
			"source_ask_id":         keyFillSource("asks", "1"),
			"suggested_kind":        `'comment'`,
			"suggested_id":          keyFillSource("comments", "1"),
			"suggested_issue_key":   `'FILL-1'`,
			"suggested_project_key": `'SEEDB'`,
		}
		fixture.sources = 5
	case "word_questions":
		fixture.row = map[string]string{"text_key": `'define:' || ` + keyFillSource("definitions", "n"), "project": `null`}
	case "embeddings":
		fixture.row = map[string]string{"kind": `'message_block'`, "id": `'message/' || ` + keyFillSource("messages", "n") + ` || '#b1'`, "text_snapshot": keyFillWords}
	case "embedding_window_states":
		fixture.row = map[string]string{"kind": `'message_block'`, "owner_key": `'message/' || ` + keyFillSource("messages", "n") + ` || '#b1'`}
	case "search_items":
		fixture.row = map[string]string{"kind": `'message'`, "id": keyFillSource("messages", "n"), "node_kind": `'message'`, "node_id": keyFillSource("messages", "n"), "text": keyFillWords}
	case "search_text_versions":
		fixture.dearest = map[string]string{"kind": `'message'`, "id": keyFillSource("messages", "1")}
		fixture.sources = 2
	case "search_records":
		fixture.row = map[string]string{"caller_kind": `'user'`, "caller_id": `'carol'`, "filters": `jsonb_build_object('projects', jsonb_build_array('ALPHA', 'BETA'), 'number_project', 'ALPHA', 'project_count', 3)`}
		fixture.dearest = map[string]string{"caller_kind": `'session'`, "caller_id": `'catalog-session'`}
		fixture.sources = 1
	case "search_opened_hits":
		fixture.sources = 1
	case "route_roster":
		fixture.inPlace = true

	case "request_keys":
		fixture.row = map[string]string{"idempotency_key": `'fill-timing-' || n`, "path": `'/api/v2/messages/' || ` + keyFillWords, "recovery": `jsonb_build_object('message_id', ` + keyFillSource("messages", "n") + `)`}
		fixture.dearest = map[string]string{
			"recovery":        `jsonb_build_object('message_id', ` + keyFillSource("messages", "1") + `, 'comment_id', ` + keyFillSource("comments", "1") + `, 'broadcast_id', (select held.id from public.broadcasts held limit 1), 'artifact_id', ` + keyFillSource("artifacts", "1") + `, 'version', 1, 'definition_id', ` + keyFillSource("definitions", "1") + `, 'issue', jsonb_build_object('key', 'FILL-1'), 'answer', jsonb_build_object('issue', 'FILL-2', 'project', 'SEEDB'))`,
			"source_relation": `'check_results'`,
			"source_id":       keyFillSource("check_results", "1"),
		}
		fixture.named = []keyFillClone{{relation: "request_key_steps", rows: scale, row: map[string]string{
			"id":                    `2000000 + n`,
			"idempotency_key":       fmt.Sprintf(`'fill-timing-%d'`, place),
			"entry":                 `jsonb_build_object('key', 'KEYCASE-1', 'step', n)`,
			"project_key":           `'SEEDA'`,
			"owner":                 `null`,
			"parties":               `null`,
			"target_project_keys":   `jsonb_build_array('SEEDA')`,
			"target_owner_required": `false`,
			"target_parties":        `'[]'::jsonb`,
			"copied_project_keys":   `jsonb_build_array('SEEDA')`,
			"copied_owner_required": `false`,
			"copied_parties":        `'[]'::jsonb`,
		}}}
		fixture.sources = 10 + scale
		fixture.scaled = true
	case "request_key_steps":
		fixture.row = map[string]string{"id": `1000000 + n`, "idempotency_key": `'fill-step-' || n`, "entry": `jsonb_build_object('key', 'KEYCASE-1', 'step', ` + keyFillWords + `)`}
		fixture.beside = []keyFillClone{{relation: "request_keys", row: map[string]string{
			"idempotency_key": `'fill-step-' || n`,
			"recovery":        `jsonb_build_object('message_id', ` + keyFillSource("messages", "n") + `)`,
		}}}
		fixture.cleanup = `delete from public.request_keys where idempotency_key like 'fill-step-%'`

	case "going_events":
		fixture.row = map[string]string{"request_id": keyFillSource("going_requests", "n"), "name": `'item'`, "data": `jsonb_build_object('kind', 'message', 'id', ` + keyFillSource("messages", "n") + `, 'text', ` + keyFillWords + `)`}
		fixture.sources = 2
	case "going_request_sources":
		fixture.row = map[string]string{"request_id": keyFillSource("going_requests", "n"), "kind": `'message'`, "item_id": keyFillSource("messages", "n")}
		fixture.sources = 2
	case "going_request_posts":
		fixture.row = map[string]string{"request_id": keyFillSource("going_requests", "n"), "comment_id": `null`, "message_id": keyFillSource("messages", "n")}
		fixture.sources = 2
	case "going_requests":
		fixture.row = map[string]string{"id": keyFillID("going_requests", "n"), "words": keyFillWords}
		fixture.named = []keyFillClone{{relation: "going_request_posts", rows: keyFillPosts, row: map[string]string{
			"request_id": keyFillID("going_requests", fmt.Sprint(place)),
			"comment_id": `null`,
			"message_id": keyFillSource("messages", "n"),
		}}}
		fixture.sources = 1 + keyFillPosts
	case "going_plan_landings":
		fixture.row = map[string]string{"row": `2000000 + n`}
	case "going_runs":
		fixture.dearest = map[string]string{
			"context":   `jsonb_build_object('issue', 'KEYCASE-1', 'project', 'SEEDB')`,
			"issues":    fmt.Sprintf(`(select jsonb_agg('FILL-' || place) from generate_series(1, %d) place)`, scale),
			"continues": `(select held.id from public.going_runs held limit 1)`,
		}
		fixture.sources = 3 + scale
		fixture.scaled = true
	case "going_run_events":
		fixture.dearest = map[string]string{"name": `'plan'`, "data": `(select jsonb_build_object('plan', held.plan) from public.going_plans held where held.run_id = (original.value ->> 'run_id')::uuid limit 1)`}
		fixture.sources = 2
	}
	return fixture
}

func keyFillIdentity(t *testing.T, database *Store, fill keyFill, given map[string]string) map[string]string {
	t.Helper()
	class := RowSecurityClasses[fill.over]
	named := []string{class.KeyColumn()}
	for _, edge := range class.edges() {
		columns, err := columnsRead(edge.On, "t")
		if err != nil {
			t.Fatal(err)
		}
		named = append(named, columns...)
	}
	read, err := database.Pool.Query(t.Context(), `select
			array(select a.attname::text from unnest(i.indkey) with ordinality k(attnum, place)
				join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum order by k.place),
			array(select format_type(a.atttypid, null) from unnest(i.indkey) with ordinality k(attnum, place)
				join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum order by k.place)
		from pg_index i
		where i.indrelid = ('public.' || $1)::regclass and i.indisunique and i.indpred is null and i.indexprs is null
		order by i.indexrelid`, fill.over)
	if err != nil {
		t.Fatal(err)
	}
	type uniqueIndex struct{ Columns, Types []string }
	indexes, err := pgx.CollectRows(read, pgx.RowToStructByPos[uniqueIndex])
	if err != nil {
		t.Fatalf("read the unique indexes of %s: %v", fill.over, err)
	}
	values := []struct{ kind, value string }{
		{"bigint", `1000000 + n`},
		{"integer", `1000000 + n`},
		{"uuid", keyFillID(fill.progress, "n")},
		{"timestamp with time zone", `'2020-01-01'::timestamptz + n * interval '1 second'`},
		{"text", `'fill-' || n`},
	}
	row := map[string]string{}
	maps.Copy(row, given)
	for _, index := range indexes {
		varied := slices.ContainsFunc(index.Columns, func(column string) bool { return row[column] != "" })
		for _, value := range values {
			for at, column := range index.Columns {
				if !varied && index.Types[at] == value.kind && !slices.Contains(named, column) && !strings.HasSuffix(column, "kind") {
					row[column], varied = value.value, true
				}
			}
		}
		if !varied {
			t.Fatalf("a row of %s is unique by %v, which its sources give it: the fill %s needs a fixture that gives each row a source of its own", fill.over, index.Columns, fill.progress)
		}
	}
	return row
}

func cloneKeyFillRows(ctx context.Context, tx pgx.Tx, clone keyFillClone, first, last int) error {
	read, err := tx.Query(ctx, `select attname::text from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = '' order by attnum`, clone.relation)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		return err
	}
	columns, copied := make([]string, len(names)), make([]string, len(names))
	for index, name := range names {
		columns[index] = pgx.Identifier{name}.Sanitize()
		copied[index] = "copy." + columns[index]
	}
	var changes []string
	for _, column := range slices.Sorted(maps.Keys(clone.row)) {
		changes = append(changes, QuoteLiteral(column)+", "+clone.row[column])
	}
	table := pgx.Identifier{"public", clone.relation}.Sanitize()
	tag, err := tx.Exec(ctx, `insert into `+table+` (`+strings.Join(columns, ", ")+`) overriding system value
		select `+strings.Join(copied, ", ")+` from (select to_jsonb(t) as value from `+table+` t limit 1) original,
		generate_series($1::int, $2::int) n,
		lateral jsonb_populate_record(null::`+table+`, original.value || jsonb_build_object(`+strings.Join(changes, ", ")+`)) copy`, first, last)
	if err != nil {
		return fmt.Errorf("copy a stored row of %s: %w", clone.relation, err)
	}
	if want := int64(last - first + 1); tag.RowsAffected() != want {
		return fmt.Errorf("copying a stored row of %s made %d rows, want %d", clone.relation, tag.RowsAffected(), want)
	}
	return nil
}

// endStepsBeforeDirectPosts lets the last step of the direct posts run by itself.
func endStepsBeforeDirectPosts(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()
		on conflict (table_name) do update set started_at = coalesce(key_fills.started_at, now()), done_at = now()`, append(RowSecurityClasses.stepsBeforeDirectPosts(), MovedPostWritersStep))
}
