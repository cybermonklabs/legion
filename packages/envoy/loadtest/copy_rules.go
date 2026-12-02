package main

// copyRuleKind classifies how loadgen copy handles each base table of the Dispatch schema.
type copyRuleKind string

const (
	copyRuleReplicate copyRuleKind = "replicate"
	copyRuleGlobal    copyRuleKind = "global"
	copyRuleDerived   copyRuleKind = "derived"
	copyRuleCache     copyRuleKind = "cache"
	copyRuleOmit      copyRuleKind = "omit"
)

// copyTableRule describes how loadgen copy handles one base table in public.
type copyTableRule struct {
	Table copyRuleKind
	// ProjectKeyCol names the column holding a project key directly, if any.
	ProjectKeyCol string
	// IssueKeyCol names the column holding an issue key directly, if any.
	IssueKeyCol string
	// KeyCols are issue/project/link key-named columns classified by this rule.
	KeyCols []string
	// UUIDCols are uuid columns remapped per replica via md5(id || ':' || r)::uuid.
	UUIDCols []string
	// IDCols are non-uuid identifier columns (slugs, session ids, graph addresses, polymorphic
	// entity ids) handled structurally by the copy.
	IDCols []string
	// EventIDCols are columns referencing events.id.
	EventIDCols []string
	// TextCols are text-bearing columns holding private/project text that step 3 replaces for
	// private projects and author-visibility rows, and step 4 remaps references in.
	TextCols []string
	// MetaTextCols are text-bearing columns that hold structural/enum/non-prose metadata (status,
	// kind, visibility, actor JSON, digests, trigger-maintained tsvector/lexemes) or binary state
	// rebuilt structurally (such as Yjs doc_updates/doc_snapshots/doc_checkpoints, which step 3/4
	// delete and reseed via docs.CopySeedUpdate). Every text-bearing column on a replicate table
	// must appear in TextCols, KeyCols, IDCols, or MetaTextCols so no column escapes classification.
	MetaTextCols []string
	// OwnerJoin, required for any replicate table with TextCols that lacks both ProjectKeyCol and
	// IssueKeyCol, is a SQL FROM/JOIN clause from alias `t` that binds `owner_project_key` (or
	// joins to an owner table exposing `project_key` / `issue_key`).
	OwnerJoin string
	// PrivateScrubWhere, when non-empty, is a SQL predicate (with table alias `t` and `$1::text[]`
	// as the private project keys) selecting rows of `t` that belong to a private project or have
	// an author-visibility graph node.
	PrivateScrubWhere string
	// PKCols lists primary key columns used to update rows in place during private scrubbing.
	PKCols []string
	// Why explains global, derived, cache, or omit classification (required for omit).
	Why string
}

// copyRules maps every base table of the migrated public schema at HEAD to its copy rule.
// Every table in information_schema.tables (table_schema='public', table_type='BASE TABLE') must
// have an entry here; TestEveryTableOfTheSchemaHasACopyRule enforces full table and column
// coverage. Note: graph_edges is a SQL view, not a base table.
var copyRules = map[string]copyTableRule{
	// -------------------------------------------------------------------------
	// Global tables (copied once, shared across replicas)
	// -------------------------------------------------------------------------
	"schema_migrations": {
		Table: copyRuleGlobal,
		Why:   "migration version ledger, kept once",
	},
	"projects": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "key",
		KeyCols:       []string{"key"},
		TextCols:      []string{"name", "default_repo", "slack_channels"},
		PKCols:        []string{"key"},
		Why:           "decision 3 keeps each project once and multiplies issues inside it; next_number advances past multiplied issues; private project display fields scrubbed",
	},
	"people": {
		Table: copyRuleGlobal,
		Why:   "registered people accounts, shared once across replicas",
	},
	"access_groups": {
		Table: copyRuleGlobal,
		Why:   "access control groups, shared once across replicas",
	},
	"access_group_members": {
		Table: copyRuleGlobal,
		Why:   "access control group memberships, shared once across replicas",
	},
	"project_access": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		Why:           "project ACL memberships, shared once per project (probe projects add their own rows in step 6)",
	},
	"delivery_settings": {
		Table: copyRuleGlobal,
		Why:   "singleton deployment delivery settings",
	},
	"repo_projects": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		TextCols:      []string{"repo", "renamed_to"},
		PKCols:        []string{"repo"},
		Why:           "repository-to-project configuration mapping",
	},
	"spec_sources": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"repo", "branch"},
		PKCols:        []string{"project_key", "repo"},
		Why:           "per-project specification source configuration",
	},
	"architecture_sources": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"repo", "branch", "last_commit", "last_error", "last_tree_sha"},
		PKCols:        []string{"project_key", "id"},
		Why:           "per-project architecture source configuration",
	},
	"legion_settings": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		TextCols:      []string{"state_url"},
		PKCols:        []string{"project"},
		Why:           "per-project Legion state URL configuration",
	},
	"delivery_session_groups": {
		Table: copyRuleGlobal,
		Why:   "shared delivery session group definitions",
	},
	"delivery_session_group_members": {
		Table: copyRuleGlobal,
		Why:   "shared delivery session group memberships",
	},
	"deploys": {
		Table: copyRuleGlobal,
		Why:   "global deployment log entries",
	},
	"broadcasts": {
		Table: copyRuleGlobal,
		Why:   "global broadcast records referenced by messages.broadcast_id",
	},
	"priority_nodes": {
		Table: copyRuleGlobal,
		Why:   "priorities are fixed per deployment rather than multiplied (cmd/dispatch-seed/sizes.go)",
	},
	"workflow_nodes": {
		Table: copyRuleGlobal,
		Why:   "workflow definition nodes, global per deployment",
	},
	"workflow_tuples": {
		Table: copyRuleGlobal,
		Why:   "workflow definition tuples, global per deployment",
	},

	// -------------------------------------------------------------------------
	// Cache tables (emptied by the copy and rebuilt on read by the server)
	// -------------------------------------------------------------------------
	"text_trees": {
		Table: copyRuleCache,
		Why:   "content-keyed display tree cache with no project/issue key; emptied by the copy and rebuilt on read from stored text",
	},

	// -------------------------------------------------------------------------
	// Derived tables (emptied by the copy and rebuilt by the server / seed-finish)
	// -------------------------------------------------------------------------
	"document_search": {
		Table: copyRuleDerived,
		Why:   "search projection rebuilt from artifact_versions by the server's search indexers",
	},
	"search_coverage_counts": {
		Table: copyRuleDerived,
		Why:   "derived coverage count base rebuilt by embedqueue.FillCoverage",
	},
	"search_coverage_deltas": {
		Table: copyRuleDerived,
		Why:   "derived coverage trigger deltas rebuilt by embedqueue.FillCoverage",
	},
	"search_coverage_filled": {
		Table: copyRuleDerived,
		Why:   "derived coverage fill marker reset so the server recounts coverage",
	},
	"search_coverage_issues": {
		Table: copyRuleDerived,
		Why:   "derived per-issue coverage state rebuilt by embedqueue",
	},
	"search_term_queue": {
		Table: copyRuleDerived,
		Why:   "derived term-stats update queue emptied before rebuild",
	},
	"search_term_stats": {
		Table: copyRuleDerived,
		Why:   "derived per-project BM25 term frequencies rebuilt by search indexers",
	},
	"search_term_totals": {
		Table: copyRuleDerived,
		Why:   "derived per-project BM25 item totals rebuilt by search indexers",
	},
	"search_text_versions": {
		Table: copyRuleDerived,
		Why:   "derived historical search text versions rebuilt from events/items",
	},
	"search_text_versions_fill": {
		Table: copyRuleDerived,
		Why:   "derived fill cursor for search_text_versions",
	},
	"embedding_issue_sources": {
		Table: copyRuleDerived,
		Why:   "derived issue embedding source text cache rebuilt by embedqueue",
	},
	"embedding_window_states": {
		Table: copyRuleDerived,
		Why:   "derived embedding window state tracking rebuilt by embedqueue",
	},
	"session_projects": {
		Table: copyRuleDerived,
		Why:   "derived session-to-project projection rebuilt from events",
	},
	"session_projects_filled": {
		Table: copyRuleDerived,
		Why:   "derived fill marker for session_projects",
	},
	"session_reached_projects": {
		Table: copyRuleDerived,
		Why:   "derived session reached-project projection rebuilt from events",
	},
	"document_indexed_versions": {
		Table: copyRuleDerived,
		Why:   "derived block-index progress tracking rebuilt by block indexers",
	},
	"document_block_versions": {
		Table: copyRuleDerived,
		Why:   "derived document block-index version/owed state rebuilt by block indexers",
	},
	"comment_block_state": {
		Table: copyRuleDerived,
		Why:   "derived comment block-index state rebuilt by block indexers",
	},
	"ask_block_state": {
		Table: copyRuleDerived,
		Why:   "derived ask block-index state rebuilt by block indexers",
	},
	"message_block_state": {
		Table: copyRuleDerived,
		Why:   "derived message block-index state rebuilt by block indexers",
	},
	"comment_watermarks": {
		Table: copyRuleDerived,
		Why:   "derived comment sequence watermarks",
	},
	"user_threads": {
		Table: copyRuleDerived,
		Why:   "derived user thread inbox projection kept by triggers",
	},
	"text_tree_rebuild": {
		Table: copyRuleDerived,
		Why:   "derived background backfill cursor for text_trees",
	},

	// -------------------------------------------------------------------------
	// Omit tables (emptied on copy; transient runtime state, leases, tokens,
	// idempotency keys, process rows, background cursors, external poll caches)
	// -------------------------------------------------------------------------
	"access_events_scrubbed": {
		Table: copyRuleOmit,
		Why:   "one-time historical scrub marker table",
	},
	"agent_read_tokens": {
		Table: copyRuleOmit,
		Why:   "production read tokens are credentials not carried into load-test copies",
	},
	"agent_tokens": {
		Table: copyRuleOmit,
		Why:   "production agent tokens are credentials not carried into load-test copies",
	},
	"block_grammar_owed": {
		Table: copyRuleOmit,
		Why:   "transient background block-grammar backfill queue",
	},
	"block_index_event_cursors": {
		Table: copyRuleOmit,
		Why:   "per-build background block-index event cursor",
	},
	"branch_commits": {
		Table: copyRuleOmit,
		Why:   "external GitHub branch-membership poll cache",
	},
	"broker_revocations": {
		Table: copyRuleOmit,
		Why:   "transient broker credential revocation queue",
	},
	"ci_reconcile_passes": {
		Table: copyRuleOmit,
		Why:   "transient CI reconciler pass telemetry",
	},
	"commit_holds": {
		Table: copyRuleOmit,
		Why:   "external GitHub commit-hold poll cache",
	},
	"commit_pull_reads": {
		Table: copyRuleOmit,
		Why:   "external GitHub commit pull-request read throttle state",
	},
	"dashboard_assets": {
		Table: copyRuleOmit,
		Why:   "server-populated static dashboard asset registry",
	},
	"dashboard_build_assets": {
		Table: copyRuleOmit,
		Why:   "server-populated static dashboard build-asset map",
	},
	"dashboard_builds": {
		Table: copyRuleOmit,
		Why:   "live/historical server dashboard build registry",
	},
	"delivery_changes": {
		Table: copyRuleOmit,
		Why:   "transient delivery intake change feed",
	},
	"delivery_reconcile_progress": {
		Table: copyRuleOmit,
		Why:   "transient delivery reconciler progress cursors",
	},
	"delivery_run_jobs": {
		Table: copyRuleOmit,
		Why:   "external GitHub workflow job telemetry",
	},
	"delivery_run_warnings": {
		Table: copyRuleOmit,
		Why:   "external GitHub workflow warning telemetry",
	},
	"delivery_runs": {
		Table: copyRuleOmit,
		Why:   "external GitHub workflow run telemetry",
	},
	"doc_closed_edit_sources": {
		Table: copyRuleOmit,
		Why:   "transient closed-issue document edit source state",
	},
	"doc_compaction_owed": {
		Table: copyRuleOmit,
		Why:   "transient document compaction queue",
	},
	"doc_conditional_edit_queue": {
		Table: copyRuleOmit,
		Why:   "per-process live conditional edit queue",
	},
	"doc_pending_authors": {
		Table: copyRuleOmit,
		Why:   "transient unsettled document author attributions cleared on room reseed",
	},
	"doc_retired_clients": {
		Table: copyRuleOmit,
		Why:   "transient retired Yjs client ids cleared on room reseed",
	},
	"doc_settlements_pending": {
		Table: copyRuleOmit,
		Why:   "transient pending document settlements cleared on room reseed",
	},
	"document_edit_notices": {
		Table: copyRuleOmit,
		Why:   "transient pending human edit notices (cleared so server boot does not emit stale events)",
	},
	"document_search_backfill": {
		Table: copyRuleOmit,
		Why:   "one-time search backfill progress cursor",
	},
	"dpop_proofs": {
		Table: copyRuleOmit,
		Why:   "short-lived DPoP replay prevention nonces",
	},
	"duty_holds": {
		Table: copyRuleOmit,
		Why:   "live process duty leases",
	},
	"duty_passes": {
		Table: copyRuleOmit,
		Why:   "live process duty pass timestamps",
	},
	"embedder_active": {
		Table: copyRuleOmit,
		Why:   "active embedder identity tracking; set by the target server",
	},
	"embeddings_project_key_backfill": {
		Table: copyRuleOmit,
		Why:   "one-time embeddings project_key backfill cursor",
	},
	"embeddings_rate_limit": {
		Table: copyRuleOmit,
		Why:   "transient embedder token bucket state",
	},
	"event_horizon": {
		Table: copyRuleOmit,
		Why:   "live safe event horizon cursor recomputed by the running server",
	},
	"github_rate_limits": {
		Table: copyRuleOmit,
		Why:   "transient GitHub API rate-limit backoff state",
	},
	"github_read_attempts": {
		Table: copyRuleOmit,
		Why:   "transient GitHub API read attempt telemetry",
	},
	"going_events": {
		Table: copyRuleOmit,
		Why:   "transient 'going' stream events",
	},
	"going_request_posts": {
		Table: copyRuleOmit,
		Why:   "transient 'going' request post links",
	},
	"going_requests": {
		Table: copyRuleOmit,
		Why:   "transient 'going' prompt requests",
	},
	"graph_backfill_horizon": {
		Table: copyRuleOmit,
		Why:   "background graph backfill horizon cursor",
	},
	"legion_event_cursors": {
		Table: copyRuleOmit,
		Why:   "live Legion intake poll cursors and leases",
	},
	"legion_event_parts": {
		Table: copyRuleOmit,
		Why:   "raw external Legion state event chunks (may carry private project state)",
	},
	"legion_reads": {
		Table: copyRuleOmit,
		Why:   "transient Legion intake read telemetry",
	},
	"machine_login_revocations": {
		Table: copyRuleOmit,
		Why:   "transient machine login revocation queue",
	},
	"merge_window_merge_groups": {
		Table: copyRuleOmit,
		Why:   "transient GitHub merge-queue group cache",
	},
	"merge_window_repositories": {
		Table: copyRuleOmit,
		Why:   "transient GitHub merge-queue repository cache",
	},
	"outbox_kept_expiry_cursor": {
		Table: copyRuleOmit,
		Why:   "live outbox expiry cursor",
	},
	"outbox_role_copy_expiries": {
		Table: copyRuleOmit,
		Why:   "transient outbox role-copy expiry tracking",
	},
	"outbox_role_undelivered_notes": {
		Table: copyRuleOmit,
		Why:   "transient outbox undelivered role notes",
	},
	"owner_lock_legacy_mark": {
		Table: copyRuleOmit,
		Why:   "one-time fleet owner-lock rollout mark",
	},
	"parent_status_fix": {
		Table: copyRuleOmit,
		Why:   "one-time historical parent-status migration marker",
	},
	"project_role_holder_marks": {
		Table: copyRuleOmit,
		Why:   "transient project role-holder sweep marks",
	},
	"pull_request_attribution_moves": {
		Table: copyRuleOmit,
		Why:   "transient PR attribution move queue",
	},
	"pull_request_reads_owed": {
		Table: copyRuleOmit,
		Why:   "transient GitHub PR read queue",
	},
	"pull_request_reviews": {
		Table: copyRuleOmit,
		Why:   "external GitHub PR review cache",
	},
	"pull_request_texts": {
		Table: copyRuleOmit,
		Why:   "external GitHub PR title/body/commit text cache (may carry private repo prose)",
	},
	"pull_request_window_checks": {
		Table: copyRuleOmit,
		Why:   "transient GitHub merge-window check cache",
	},
	"pull_request_window_facts": {
		Table: copyRuleOmit,
		Why:   "transient GitHub merge-window facts cache",
	},
	"reference_excerpt_backoff": {
		Table: copyRuleOmit,
		Why:   "transient reference-excerpt retry backoff",
	},
	"refs_forms_owed": {
		Table: copyRuleOmit,
		Why:   "transient reference-form backfill queue",
	},
	"refs_grammar_owed": {
		Table: copyRuleOmit,
		Why:   "transient reference-grammar backfill queue",
	},
	"request_key_steps": {
		Table: copyRuleOmit,
		Why:   "request idempotency step log (plan: omit request keys)",
	},
	"request_keys": {
		Table: copyRuleOmit,
		Why:   "request idempotency responses holding raw HTTP bodies (plan: omit request keys)",
	},
	"route_roster": {
		Table: copyRuleOmit,
		Why:   "ephemeral Envoy listener session roster cache, refreshed from live listener",
	},
	"route_roster_session_projects": {
		Table: copyRuleOmit,
		Why:   "ephemeral Envoy listener session-project roster cache",
	},
	"server_build_announcements": {
		Table: copyRuleOmit,
		Why:   "live process build announcements (plan: omit process rows)",
	},
	"server_processes": {
		Table: copyRuleOmit,
		Why:   "live server process heartbeat rows (plan: omit process rows)",
	},
	"session_titles_backfill": {
		Table: copyRuleOmit,
		Why:   "one-time session titles backfill cursor",
	},
	"suggestion_outcome_cursor": {
		Table: copyRuleOmit,
		Why:   "transient write-suggestion outcome sweep cursor",
	},
	"user_sessions": {
		Table: copyRuleOmit,
		Why:   "live user browser login session generations",
	},

	// -------------------------------------------------------------------------
	// Replicate tables (multiplied m times; private project & author-visibility
	// text columns scrubbed in step 3)
	// -------------------------------------------------------------------------
	"issues": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "key",
		KeyCols:       []string{"key", "project_key", "parent_key"},
		TextCols:      []string{"title", "labels", "repo"},
		MetaTextCols:  []string{"status", "route", "created_by", "search", "rank", "assignee", "claimed_by", "title_lexemes"},
		PKCols:        []string{"key"},
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or exists (
			select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.key and gn.visibility = 'author'
		))`,
	},
	"issue_links": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key", "target_key"},
		MetaTextCols: []string{"kind"},
		PKCols:       []string{"issue_key", "kind", "target_key"},
	},
	"issue_external_links": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		TextCols:     []string{"url"},
		MetaTextCols: []string{"kind"},
		PKCols:       []string{"issue_key", "url"},
	},
	"issue_components": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"mode"},
		PKCols:       []string{"issue_key"},
	},
	"issue_component_members": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key"},
		IDCols:        []string{"component_id"},
		PKCols:        []string{"issue_key", "component_id"},
	},
	"issue_role_holders": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		IDCols:       []string{"session"},
		MetaTextCols: []string{"role"},
		PKCols:       []string{"issue_key", "role"},
	},
	"design_gates": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue",
		KeyCols:      []string{"issue"},
		IDCols:       []string{"artifact_id"},
		MetaTextCols: []string{"step"},
		PKCols:       []string{"issue", "step"},
	},
	"artifacts": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key", "ref_key"},
		UUIDCols:      []string{"id"},
		IDCols:        []string{"slug", "session_id"},
		TextCols:      []string{"name"},
		MetaTextCols:  []string{"kind", "created_by", "role"},
		PKCols:        []string{"id"},
		PrivateScrubWhere: `(
			t.project_key = any($1::text[])
			or exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = t.ref_key and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"artifact_versions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id", "artifact_id", "renamed_by_delete", "accepted_from"},
		TextCols:     []string{"markdown", "content", "summary"},
		MetaTextCols: []string{"mime", "sha256", "authors", "search", "doc_update_row", "document_token"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
	},
	"artifact_reviews": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id", "artifact_id", "ask_id"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"state", "actor", "kind", "content_sha256", "content_sha256_source"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
	},
	"doc_updates": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"update"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id", "version"},
		Why:          "Yjs state deleted and rebuilt via docs.CopySeedUpdate for scrubbed/remapped documents",
	},
	"doc_snapshots": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"name", "state"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id", "name"},
		Why:          "Yjs snapshots deleted for scrubbed/remapped documents",
	},
	"doc_checkpoints": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"state"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id"},
		Why:          "Yjs checkpoints deleted for scrubbed/remapped documents",
	},
	"doc_ask_block_authors": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id"},
		MetaTextCols: []string{"actor"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
	},
	"decision_keeps": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id"},
		MetaTextCols: []string{"text_sha256", "kept_by"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id", "block_id"},
	},
	"document_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id", "node_id", "node_address", "parent_block_id"},
		TextCols:     []string{"excerpt"},
		MetaTextCols: []string{"type", "text_sha256", "node_kind"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id", "block_id"},
		PrivateScrubWhere: `(
			exists (
				select 1 from artifacts a left join issues i on i.key = a.issue_key
				where a.id = t.artifact_id and (
					coalesce(a.project_key, i.project_key) = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
					or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
				)
			)
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
		)`,
	},
	"document_block_texts": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"artifact_id"},
		IDCols:    []string{"block_id"},
		TextCols:  []string{"text"},
		OwnerJoin: `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:    []string{"artifact_id", "block_id", "version"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'block' and gn.id = a.ref_key || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"block_refs": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id", "from_node", "to_id", "node_address"},
		MetaTextCols: []string{"to_kind", "kind", "to_types", "node_kind"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"artifact_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"comments": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "reply_to", "ask_id", "artifact_id", "answers"},
		IDCols:       []string{"replies_to_block", "node_address"},
		TextCols:     []string{"body", "anchor", "suggestion", "replies_to_quote"},
		MetaTextCols: []string{"author", "search", "resolved_by", "turn", "node_kind", "deleted_by"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"comment_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		IDCols:       []string{"block_id", "node_id"},
		TextCols:     []string{"excerpt"},
		MetaTextCols: []string{"type", "text_sha256"},
		OwnerJoin:    `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:       []string{"comment_id", "block_id"},
		PrivateScrubWhere: `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment_block' and gn.id = 'comment/' || c.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"comment_block_texts": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"comment_id"},
		IDCols:    []string{"block_id"},
		TextCols:  []string{"text"},
		OwnerJoin: `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:    []string{"comment_id", "block_id", "revision"},
		PrivateScrubWhere: `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment_block' and gn.id = 'comment/' || c.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"comment_block_refs": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		IDCols:       []string{"block_id", "from_node", "to_id"},
		MetaTextCols: []string{"to_kind", "kind"},
		OwnerJoin:    `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:       []string{"comment_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"comment_deliveries": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id", "reply_id"},
		IDCols:       []string{"target", "session_id", "envelope_id"},
		TextCols:     []string{"error", "resolve_error"},
		MetaTextCols: []string{"delivery", "state"},
		OwnerJoin:    `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:       []string{"comment_id", "target", "attempt"},
		PrivateScrubWhere: `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
			)
		)`,
	},
	"comment_fallback_copies": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		EventIDCols:  []string{"event_id"},
		IDCols:       []string{"destination", "session_id", "target"},
		OwnerJoin:    `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:       []string{"comment_id", "destination"},
	},
	"comment_mentions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		IDCols:       []string{"target", "resolved_session_id"},
		MetaTextCols: []string{"delivery"},
		OwnerJoin:    `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:       []string{"comment_id", "target"},
	},
	"comment_thread_follows": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"comment_id"},
		IDCols:    []string{"session_id"},
		OwnerJoin: `join comments c on c.id = t.comment_id left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		PKCols:    []string{"comment_id", "session_id"},
	},
	"asks": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "artifact_id", "block_artifact_id", "handed_back_reply_id"},
		IDCols:       []string{"block_id", "node_address"},
		TextCols:     []string{"question", "options", "anchor", "answer", "resolution", "approval"},
		MetaTextCols: []string{"author", "urgency", "state", "kind", "search", "asked_of", "asked_of_by", "node_kind"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"ask_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		IDCols:       []string{"block_id", "node_id"},
		TextCols:     []string{"excerpt"},
		MetaTextCols: []string{"type", "text_sha256", "made_by"},
		OwnerJoin:    `join asks k on k.id = t.ask_id left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`,
		PKCols:       []string{"ask_id", "block_id"},
		PrivateScrubWhere: `exists (
			select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = t.ask_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask_block' and gn.id = 'ask/' || k.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"ask_block_texts": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"ask_id"},
		IDCols:    []string{"block_id"},
		TextCols:  []string{"text"},
		OwnerJoin: `join asks k on k.id = t.ask_id left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`,
		PKCols:    []string{"ask_id", "block_id", "revision"},
		PrivateScrubWhere: `exists (
			select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = t.ask_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask_block' and gn.id = 'ask/' || k.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"ask_block_refs": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		IDCols:       []string{"block_id", "from_node", "to_id"},
		MetaTextCols: []string{"to_kind", "kind"},
		OwnerJoin:    `join asks k on k.id = t.ask_id left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`,
		PKCols:       []string{"ask_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"ask_followers": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		IDCols:       []string{"session_id", "node_address"},
		MetaTextCols: []string{"node_kind"},
		OwnerJoin:    `join asks k on k.id = t.ask_id left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`,
		PKCols:       []string{"ask_id", "session_id"},
	},
	"messages": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "in_reply_to", "broadcast_id"},
		IDCols:       []string{"target", "replies_to_block"},
		TextCols:     []string{"body", "replies_to_quote"},
		MetaTextCols: []string{"author", "search", "deleted_by"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"message_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		IDCols:       []string{"block_id", "node_id"},
		TextCols:     []string{"excerpt"},
		MetaTextCols: []string{"type", "text_sha256"},
		OwnerJoin:    `join messages m on m.id = t.message_id left join issues i on i.key = m.issue_key`,
		PKCols:       []string{"message_id", "block_id"},
		PrivateScrubWhere: `exists (
			select 1 from messages m left join issues i on i.key = m.issue_key
			where m.id = t.message_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'message_block' and gn.id = 'message/' || m.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	},
	"message_block_refs": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		IDCols:       []string{"block_id", "from_node", "to_id"},
		MetaTextCols: []string{"to_kind", "kind"},
		OwnerJoin:    `join messages m on m.id = t.message_id left join issues i on i.key = m.issue_key`,
		PKCols:       []string{"message_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"message_deliveries": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id", "reply_id"},
		IDCols:       []string{"session_id", "envelope_id"},
		TextCols:     []string{"error"},
		MetaTextCols: []string{"delivery", "state", "requested_by", "accepted_as", "urgency", "connected_only"},
		OwnerJoin:    `join messages m on m.id = t.message_id left join issues i on i.key = m.issue_key`,
		PKCols:       []string{"message_id", "attempt"},
		PrivateScrubWhere: `exists (
			select 1 from messages m left join issues i on i.key = m.issue_key
			where m.id = t.message_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
			)
		)`,
	},
	"post_body_history": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"comment_id", "message_id"},
		TextCols:  []string{"body"},
		MetaTextCols: []string{"edited_by"},
		OwnerJoin: `left join comments c on c.id = t.comment_id left join messages m on m.id = t.message_id left join issues i on i.key = coalesce(c.issue_key, m.issue_key) left join artifacts a on a.id = c.artifact_id`,
		PKCols:    []string{"id"},
		PrivateScrubWhere: `(
			exists (
				select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
				where c.id = t.comment_id and (
					coalesce(i.project_key, a.project_key) = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				)
			)
			or exists (
				select 1 from messages m left join issues i on i.key = m.issue_key
				where m.id = t.message_id and (
					i.project_key = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				)
			)
		)`,
	},
	"handoffs": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id"},
		TextCols:     []string{"body"},
		MetaTextCols: []string{"phase", "author"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"events": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key", "owed_keys"},
		UUIDCols:      []string{"artifact_id"},
		EventIDCols:   []string{"id"},
		TextCols:      []string{"payload", "publish_error"},
		MetaTextCols:  []string{"type", "actor", "published_destinations", "refused_destinations"},
		PKCols:        []string{"id"},
		PrivateScrubWhere: `(
			t.project_key = any($1::text[])
			or exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.source_event = t.id and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"project_access_changes": {
		Table:        copyRuleReplicate,
		EventIDCols:  []string{"event_id"},
		MetaTextCols: []string{"principal", "owner", "visibility"},
		OwnerJoin:    `join events e on e.id = t.event_id`,
		PKCols:       []string{"event_id"},
	},
	"check_results": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key", "check_issue_key"},
		UUIDCols:     []string{"id", "check_artifact_id"},
		IDCols:       []string{"check_block_id", "session"},
		TextCols:     []string{"run", "observed", "negative_control", "screenshots", "commit_repo", "check_subject", "check_program"},
		MetaTextCols: []string{"check_sha256", "role", "surface", "commit_sha", "verdict", "actor"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key in (t.issue_key, t.check_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.issue_key, t.check_issue_key) and gn.visibility = 'author')
		)`,
	},
	"check_result_retractions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"result_id"},
		IDCols:       []string{"session"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"actor"},
		OwnerJoin:    `join check_results cr on cr.id = t.result_id join issues i on i.key = cr.issue_key`,
		PKCols:       []string{"result_id"},
		PrivateScrubWhere: `exists (
			select 1 from check_results cr join issues i on i.key = cr.issue_key
			where cr.id = t.result_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')
			)
		)`,
	},
	"spec_check_results": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		UUIDCols:      []string{"id"},
		IDCols:        []string{"check_id", "session"},
		TextCols:      []string{"repository", "job", "leg", "attestation"},
		MetaTextCols:  []string{"commit_sha", "procedure_digest", "verdict"},
		PKCols:        []string{"id"},
	},
	"refs": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"from_id", "to_id", "excerpt_block_id"},
		TextCols:     []string{"excerpt_text"},
		MetaTextCols: []string{"from_kind", "to_kind", "kind"},
		OwnerJoin:    `left join issues i on (t.from_kind = 'issue' and i.key = t.from_id) left join artifacts a on (t.from_kind = 'artifact' and (a.ref_key = t.from_id or a.id::text = t.from_id))`,
		PKCols:       []string{"from_kind", "from_id", "to_kind", "to_id"},
		PrivateScrubWhere: `(
			(t.from_kind = 'issue' and exists (select 1 from issues i where i.key = t.from_id and i.project_key = any($1::text[])))
			or (t.to_kind = 'issue' and exists (select 1 from issues i where i.key = t.to_id and i.project_key = any($1::text[])))
			or (t.from_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.from_id or a.id::text = t.from_id) and coalesce(a.project_key, i.project_key) = any($1::text[])))
			or (t.to_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.to_id or a.id::text = t.to_id) and coalesce(a.project_key, i.project_key) = any($1::text[])))
			or (t.from_kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = t.from_id and coalesce(i.project_key, a.project_key) = any($1::text[])))
			or (t.from_kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = t.from_id and coalesce(i.project_key, a.project_key) = any($1::text[])))
			or (t.from_kind = 'message' and exists (select 1 from messages m left join issues i on i.key = m.issue_key where m.id::text = t.from_id and i.project_key = any($1::text[])))
			or exists (select 1 from graph_nodes gn where gn.kind = t.from_kind and gn.id = t.from_id and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.to_kind and gn.id = t.to_id and gn.visibility = 'author')
		)`,
	},
	"graph_nodes": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id"},
		EventIDCols:   []string{"source_event"},
		TextCols:      []string{"attributes"},
		MetaTextCols:  []string{"kind", "supertag", "visibility", "state", "made_by", "parties"},
		PKCols:        []string{"kind", "id"},
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or t.visibility = 'author')`,
	},
	"graph_tuples": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"from_id", "to_id"},
		EventIDCols:  []string{"source_event"},
		MetaTextCols: []string{"from_kind", "kind", "to_kind", "who"},
		OwnerJoin:    `left join graph_nodes gn on gn.kind = t.from_kind and gn.id = t.from_id`,
		PKCols:       []string{"seq"},
	},
	"priority_tuples": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"from_id", "to_id"},
		EventIDCols:  []string{"source_event"},
		MetaTextCols: []string{"from_kind", "kind", "to_kind", "who"},
		OwnerJoin:    `left join issues i on t.from_kind = 'issue' and i.key = t.from_id`,
		PKCols:       []string{"seq"},
	},
	"embeddings": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id"},
		TextCols:      []string{"text_snapshot"},
		MetaTextCols:  []string{"kind", "content_hash", "embedded_hash", "model", "dead_model", "covers"},
		PKCols:        []string{"kind", "id"},
		PrivateScrubWhere: `(
			t.project_key = any($1::text[])
			or (t.kind = 'issue' and exists (select 1 from issues i where i.key = t.id and i.project_key = any($1::text[])))
			or (t.kind = 'issue' and exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.id and gn.visibility = 'author'))
			or exists (
				select 1 from graph_nodes gn
				where gn.visibility = 'author' and (
					(t.kind = 'document_block' and gn.kind = 'artifact' and gn.id = split_part(t.id, '#', 1))
					or (t.kind = 'document_block' and gn.kind = 'block' and gn.id = t.id)
					or (t.kind = 'comment_block' and gn.kind = 'comment' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'comment_block' and gn.kind = 'comment_block' and gn.id = t.id)
					or (t.kind = 'ask_part' and gn.kind = 'ask' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'message_block' and gn.kind = 'message' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
				)
			)
		)`,
	},
	"architecture_snapshots": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"commit", "files"},
		PKCols:        []string{"id"},
	},
	"components": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id", "parent"},
		TextCols:      []string{"title", "prose", "paths"},
		PKCols:        []string{"project_key", "id"},
	},
	"component_depends": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"from_id", "to_id"},
		PKCols:        []string{"project_key", "from_id", "to_id"},
	},
	"component_facts": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id"},
		MetaTextCols:  []string{"digest"},
		PKCols:        []string{"project_key", "id"},
	},
	"session_titles": {
		Table:    copyRuleReplicate,
		IDCols:   []string{"session_id"},
		TextCols: []string{"title"},
		OwnerJoin: `left join session_projects sp on sp.session_id = t.session_id`,
		PKCols:   []string{"session_id"},
		PrivateScrubWhere: `(
			exists (select 1 from session_projects sp where sp.session_id = t.session_id and sp.project_key = any($1::text[]))
			or exists (select 1 from session_reached_projects srp where srp.session_id = t.session_id and srp.project_key = any($1::text[]))
			or exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where a.session_id = t.session_id and coalesce(a.project_key, i.project_key) = any($1::text[]))
			or exists (select 1 from events e left join issues i on i.key = e.issue_key left join artifacts a on a.id = e.artifact_id where e.actor->>'id' = t.session_id and coalesce(e.project_key, i.project_key, a.project_key) = any($1::text[]))
		)`,
	},
	"session_owners": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `left join session_projects sp on sp.session_id = t.session_id`,
	},
	"user_agent_pin": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `left join session_projects sp on sp.session_id = t.session_id`,
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_read": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `left join session_projects sp on sp.session_id = t.session_id`,
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_reply_read": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"reply_id"},
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `left join session_projects sp on sp.session_id = t.session_id`,
		PKCols:       []string{"login", "reply_id"},
	},
	"user_agent_state": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `left join session_projects sp on sp.session_id = t.session_id`,
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_thread_dismissed": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `join messages m on m.id = t.message_id join issues i on i.key = m.issue_key`,
		PKCols:       []string{"login", "message_id"},
	},
	"user_ask_snooze": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `join asks k on k.id = t.ask_id left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`,
		PKCols:       []string{"login", "ask_id"},
	},
	"user_document_reads": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"login"},
		OwnerJoin:    `join artifacts a on a.id = t.artifact_id left join issues i on i.key = a.issue_key`,
		PKCols:       []string{"login", "artifact_id"},
	},
	"user_issue_state": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		MetaTextCols: []string{"login", "dismissed"},
		PKCols:       []string{"login", "issue_key"},
	},
	"near_copy_checks": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"project_key", "parent_key", "issue_key"},
		UUIDCols:      []string{"id"},
		IDCols:        []string{"actor_id"},
		TextCols:      []string{"title", "spec", "candidates"},
		MetaTextCols:  []string{"actor_kind", "outcome", "reason", "spec_sha256", "build_commit", "read_stage"},
		PKCols:        []string{"id"},
	},
	"related_checks": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "source_issue_key",
		KeyCols:       []string{"project_key", "source_issue_key"},
		UUIDCols:      []string{"id", "source_artifact_id", "source_ask_id"},
		IDCols:        []string{"source_block_id", "actor_id"},
		TextCols:      []string{"terms"},
		MetaTextCols:  []string{"source_kind", "actor_kind", "outcome", "search", "reason"},
		PKCols:        []string{"id"},
	},
	"write_suggestions": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "source_issue_key",
		KeyCols:      []string{"source_issue_key", "suggested_issue_key"},
		UUIDCols:     []string{"id", "source_artifact_id", "source_ask_id"},
		IDCols:       []string{"actor_id", "suggested_id"},
		TextCols:     []string{"outcome_detail"},
		MetaTextCols: []string{"source_kind", "actor_kind", "role", "suggested_kind", "outcome"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key in (t.source_issue_key, t.suggested_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.source_artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.source_issue_key, t.suggested_issue_key) and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.source_ask_id::text and gn.visibility = 'author')
		)`,
	},
	"legion_current": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		TextCols:      []string{"value"},
		MetaTextCols:  []string{"field"},
		PKCols:        []string{"project", "issue_key", "field"},
	},
	"legion_observations": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		TextCols:      []string{"value"},
		MetaTextCols:  []string{"field"},
		PKCols:        []string{"id"},
	},
	"delivery_pull_requests": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key", "attribution_title_keys", "attribution_branch_keys", "attribution_commit_keys", "attribution_body_trailer_keys", "attribution_commit_trailer_keys"},
		IDCols:       []string{"sessions", "attribution_cited_issues"},
		TextCols:     []string{"title", "url", "unfetchable_reason"},
		MetaTextCols: []string{"repo", "author", "merge_commit_sha"},
		PKCols:       []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
	},
	"pull_request_heads": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		TextCols:     []string{"head_ref", "base_ref", "title", "url"},
		MetaTextCols: []string{"repo", "head_sha", "state", "attribution_source", "merge_commit_sha", "ci_read_sha"},
		PKCols:       []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
	},
}
