package main

// copyRuleKind classifies how loadgen copy handles each base table of the Dispatch schema.
type copyRuleKind string

const (
	copyRuleReplicate copyRuleKind = "replicate"
	copyRuleGlobal    copyRuleKind = "global"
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
	// EventIDCols are columns referencing events.id. TestEveryEventIDColumnIsKeyedAgainByTheCopy
	// reads which columns hold event ids from the schema and from what the server stores.
	EventIDCols []string
	// NoEventIDCols are the int8 columns that hold no event's id, each with what it holds, where
	// neither a serial of the column's own nor a foreign key to another table shows it.
	// TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot fails naming each int8 column of a
	// replicate table that none of these classify.
	NoEventIDCols map[string]string
	// TextCols are text-bearing columns holding private/project text that step 3 replaces for
	// private projects and author-visibility rows, and step 4 remaps references in.
	TextCols []string
	// MetaTextCols are text-bearing columns that hold structural/enum/non-prose metadata (status,
	// kind, visibility, actor JSON, digests, trigger-maintained tsvector/lexemes) or binary state
	// rebuilt structurally (such as Yjs doc_updates/doc_snapshots/doc_checkpoints, which step 3/4
	// delete and reseed via docs.CopySeedUpdate). Each text-bearing, uuid and key-named column of a
	// replicate table is in one of these lists, PKCols aside, and each pgvector column the copy
	// writes is in VectorCols (TestEveryTableOfTheSchemaHasACopyRule); each text-bearing column of
	// a kept table a project owns, replicate or global, is in TextCols or a list that holds no
	// prose (censusOfPrivateText). The copy empties an omit or cache table, whose columns need no
	// class.
	MetaTextCols []string
	// RepoCols are columns that hold a repository's name, or a GitHub URL naming one, and no
	// other text. A table whose rule names its rows' project or issue (ProjectKeyCol,
	// IssueKeyCol) makes each repository its private rows' RepoCols name private, unless a public
	// row names it too. The copy gives each private repository one made-up name in every column
	// of every table it keeps (scrubPrivateRepositories), reading each column's content, so a
	// repository column no rule names is replaced too.
	RepoCols []string
	// ValueTuplesOf names the node table of a tuple table: a tuple whose to_kind is 'value' holds
	// an attribute's value itself in to_id, a block's text among them (migration
	// 20261109013400), whose prose the copy replaces where the tuple's node is private, keeping
	// each value a reader parses (scrubPrivateValueTuples).
	ValueTuplesOf string
	// VectorCols are pgvector columns whose replica holds the source vector plus a small noise
	// the replica's number seeds, normalised again (loadtest_copy.vec): each meaning index of the
	// copy holds the multiple of the clone's distinct vectors, where pgvector stores equal vectors
	// in one index element, and a replica's neighbours stay near its source's.
	VectorCols []string
	// ReplicaWhere, when non-empty, is a SQL predicate over the source row `t` and the replica `$1`:
	// each replica writes only the rows it holds, and every other row stays once, as the clone
	// holds it.
	ReplicaWhere string
	// PrivateScrubWhere, when non-empty, is a SQL predicate (with table alias `t` and `$1::text[]`
	// as the private project keys) selecting rows of `t` that belong to a private project or have
	// an author-visibility graph node.
	PrivateScrubWhere string
	// PKCols lists primary key columns used to update rows in place during private scrubbing.
	PKCols []string
	// Why explains global, derived, cache, or omit classification (required for omit).
	Why string
	// KeptBy names the trigger that writes this replicate table's rows for each replica when the
	// copy writes the rows it hangs off (the copy writes with triggers on, plan step 4), so the copy
	// writes none of this table's rows itself and never empties it.
	KeptBy string
}

// copyPayloadEventIDKeys are the JSON keys whose number, or each number of whose array, is an
// event's id wherever it stands in an event's payload: the copy maps each through its event map
// (loadtest_copy.evp), so a replica's event names the replica's events.
// TestEveryPayloadKeyThatHoldsAnEventIDIsMapped reads from the server's code each key that may
// hold one, and fails naming each that is neither here nor in copyPayloadKeysNotEventIDs.
var copyPayloadEventIDKeys = []string{
	"Event", "EventID", "LegacySourceSeq", "PublicationSeq", "SourceEvent",
	"answer_event_id", "event", "event_id", "event_ids", "events", "opened_event_id",
	"request_event_id", "source_seq", "text_changed_event", "version_event_id",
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
		TextCols:      []string{"name"},
		RepoCols:      []string{"default_repo"},
		MetaTextCols:  []string{"visibility", "gated_steps"},
		IDCols:        []string{"owner", "default_assignee", "slack_channels"},
		PKCols:        []string{"key"},
		Why:           "decision 3 keeps each project once and multiplies issues inside it; next_number advances past multiplied issues; private project display fields scrubbed; slack_channels holds Slack channel ids alone, which its check keeps to C or G and 8 to 20 capitals and digits",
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
		MetaTextCols:  []string{"principal_kind", "added_by"},
		IDCols:        []string{"principal"},
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		Why:           "project ACL memberships, shared once per project (probe projects add their own rows in step 6)",
	},
	"core_outage_items": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		KeyCols:       []string{"dispatch_issue"},
		IDCols:        []string{"assignee"},
		Why:           "the Legion-outage route's issue for each project's outage item, at most one open per project (core_outage_one_open_per_project); kept once with its project, since a replica of a row would repeat its (project, item) key and open a second outage; dispatch_issue is an issue key and assignee the login the server assigned",
	},
	"core_outage_effects": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		TextCols:      []string{"kind", "subject", "last_error"},
		MetaTextCols:  []string{"operation"},
		PKCols:        []string{"project", "item", "effect"},
		Why:           "each obligation join and end the Legion-outage route applied to a project's outage item, keyed by that item; kept once with core_outage_items; a join's kind, subject and last start error are the text of the comment it posts on the project's outage issue, so a private project's are replaced as that comment is",
	},
	"delivery_settings": {
		Table: copyRuleGlobal,
		Why:   "singleton deployment delivery settings",
	},
	"new_issue_settings": {
		Table: copyRuleGlobal,
		Why:   "singleton deployment setting: the search bar's new-issue label and session",
	},
	"repo_projects": {
		Table:         copyRuleGlobal,
		MetaTextCols:  []string{"created_by"},
		ProjectKeyCol: "project",
		RepoCols:      []string{"repo", "renamed_to"},
		PKCols:        []string{"repo"},
		Why:           "repository-to-project configuration mapping",
	},
	"spec_sources": {
		Table:         copyRuleGlobal,
		MetaTextCols:  []string{"created_by"},
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"branch"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"project_key", "repo"},
		Why:           "per-project specification source configuration",
	},
	"architecture_sources": {
		Table:         copyRuleGlobal,
		MetaTextCols:  []string{"created_by"},
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"branch", "last_commit", "last_error", "last_tree_sha"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"project_key", "id"},
		Why:           "per-project architecture source configuration",
	},
	"legion_settings": {
		Table:         copyRuleGlobal,
		MetaTextCols:  []string{"created_by"},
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
	// A private node of a store package's own (workflowstore, prioritystore) and its tuples are
	// private rows (privateNodeWhere): the value rule replaces the prose of its attributes and
	// value tuples (scrubPrivateValueTuples) and the id rule each private word left in these
	// columns.
	"priority_nodes": {
		Table:        copyRuleGlobal,
		IDCols:       []string{"id"},
		MetaTextCols: []string{"kind", "supertag", "visibility", "state", "attributes", "made_by"},
		Why:          "priorities are fixed per deployment rather than multiplied (cmd/dispatch-seed/sizes.go)",
	},
	"workflow_nodes": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id"},
		IDCols:       []string{"attributes", "made_by"},
		MetaTextCols: []string{"kind", "supertag", "visibility", "state"},
		EventIDCols:  []string{"source_event"},
		PKCols:       []string{"kind", "id"},
		ReplicaWhere: copyWorkflowReplicaWhere("t.kind", "t.id"),
		Why:          "each issue's plans, step runs and attestations belong to that issue's replica; nodes with no asserted part_of relation to a copied issue stay once",
	},
	"workflow_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id", "who"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind"},
		EventIDCols:   []string{"source_event"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "workflow_nodes",
		ReplicaWhere:  copyWorkflowReplicaWhere("t.from_kind", "t.from_id"),
		Why:           "the complete tuple history of each replicated workflow node, with its issue and identifiers remapped consistently; tuples of global nodes stay once",
	},

	// -------------------------------------------------------------------------
	// Cache tables (emptied by the copy and rebuilt on read by the server).
	// Each one has a subtest of TestCacheTablesRebuildOnRead.
	// -------------------------------------------------------------------------
	"text_trees": {
		Table: copyRuleCache,
		Why:   "content-keyed display tree cache with no project/issue key; emptied by the copy and rebuilt on read from stored text",
	},
	"search_term_stats": {
		Table: copyRuleCache,
		Why:   "per-project term counts of the project's stored text; GET /api/v1/projects/{key}/related rebuilds a project's rows when it finds no search_term_totals row (ensureSearchTermStats, api/related_terms.go)",
	},
	"search_term_totals": {
		Table: copyRuleCache,
		Why:   "per-project item totals beside search_term_stats, rebuilt by the same related check",
	},

	// -------------------------------------------------------------------------
	// The keyword-search tables: search_text_versions is replicated with each
	// replica's keys, ids and search vectors (FillToHorizon stops at the first
	// unreadable event payload); search_text_versions_fill and search_items_fill
	// are the single global fill cursor rows, moved to the copy's newest event.
	// -------------------------------------------------------------------------
	"search_text_versions": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		UUIDCols:      []string{"spec_artifact_id"},
		IDCols:        []string{"id"},
		EventIDCols:   []string{"event_id"},
		TextCols:      []string{"body"},
		MetaTextCols:  []string{"kind", "body_from", "search"},
		PKCols:        []string{"kind", "id", "event_seq"},
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or exists (
			select 1 from graph_nodes gn
			where gn.visibility = 'author' and (
				(t.kind in ('issue', 'comment', 'message', 'ask') and gn.kind = t.kind and gn.id = t.id)
				or (t.issue_key is not null and gn.kind = 'issue' and gn.id = t.issue_key)
			)
		))`,
		Why: "keyword rows of every text version; replicated with the replica's keys, ids and search vectors because FillToHorizon stops at the first unreadable event payload",
	},
	"search_text_versions_fill": {
		Table: copyRuleGlobal,
		Why:   "the keyword fill's single cursor row; kept and moved to the copy's newest event after multiplying search_text_versions so the server's fill resumes past the copied log",
	},
	"search_items_fill": {
		Table: copyRuleGlobal,
		Why: "the search-items fill's single cursor row (migration 20261201082431); kept, not emptied, " +
			"because truncating it removes the one row the fill records its place in and the server then " +
			"reads store.ErrSearchItemsFillGone and never fills. The migration leaves it at the start of a " +
			"pass (done false, no kind or id) whenever the clone holds a searchable item, so the server's " +
			"background fill (store.FillSearchItems) runs again from the first item over the multiplied live " +
			"tables; a copy whose source already recorded the pass done must reset this row to done false so " +
			"the fill runs again (see search_items)",
	},
	"priority_members_fill": {
		Table: copyRuleGlobal,
		Why: "the priority-members fill's single progress row (migration 20261203101734); kept as the " +
			"clone holds it, because truncating it removes the singleton row and leaves the server's " +
			"fill with store.ErrPriorityMembersProgressGone. On a clone whose production already ran " +
			"the fill, done stays true and every replica's rows came from the three triggers during " +
			"replication. On a clone that the copy's own migrations brought to this release, done " +
			"stays false and the server's boot fill (store.FillPriorityMembers) walks every issue, " +
			"replicas included, until done is true",
	},
	"issue_sessions_fill": {
		Table:       copyRuleGlobal,
		IssueKeyCol: "issue_key",
		Why: "the issue-sessions fill's single progress row (migration 20261204124952), there while the " +
			"fill is owed and deleted by its last batch; kept as the clone holds it, because an emptied " +
			"row tells the server's fill (store.FillIssueSessions) at its first read that nothing is owed, " +
			"so the fill would never run over the clone's events stored before the triggers. On a clone " +
			"whose production already ran the fill, the row is gone, the server's fill returns at its " +
			"first read, and every replica's pairs came from events_issue_sessions_inserted as the copy " +
			"wrote each replica's events. On a clone that the copy's own migrations brought to this " +
			"release, the migration seeded the row with a null cursor because the clone's events held " +
			"rows, so the server's boot fill walks every event in (issue_key, seq) order from the first, " +
			"replicas included, upserting each pair's earliest created_at under the insert trigger's " +
			"guard, and deletes the row once done",
	},
	"issue_resolved_fill": {
		Table: copyRuleGlobal,
		Why: "the issue_resolved fill's single progress row (migration 20261205103102); kept as the clone " +
			"holds it, because truncating it removes the singleton row and leaves the server's fill with " +
			"store.ErrIssueResolvedProgressGone, which stops the fill for good and keeps every resolved " +
			"listing on the walk. On a clone whose production already ran the fill, done stays true and " +
			"every replica's row came from issues_issue_resolved_insert and issue_components_issue_resolved " +
			"during replication. On a clone that the copy's own migrations brought to this release, done " +
			"stays false and the server's boot fill (store.FillIssueResolved) recomputes every issue in key " +
			"order, replicas included, until done is true; the listings read the walk until then",
	},
	"priority_members_fields_fill": {
		Table: copyRuleGlobal,
		Why: "the progress row of the fill of the issue values priority_members stores (migration " +
			"20261206010102); kept as the clone holds it, because truncating it removes the singleton row " +
			"and leaves the server's fill with store.ErrPriorityMembersFieldsProgressGone, which stops the " +
			"fill for good and keeps the priorities read on the values of issues. On a clone whose " +
			"production already ran the fill, done stays true and every replica's row came with its " +
			"replica issue's values from priority_members_recompute, which the three triggers of " +
			"priority_members call during replication. On a clone that the copy's own migrations brought " +
			"to this release, done stays false and the server's boot fill " +
			"(store.FillPriorityMembersFields) writes each issue's values onto its rows in place, replicas " +
			"included, and deletes the rows of issues that are gone, until done is true; the priorities " +
			"read takes the values from issues until then",
	},
	"document_search_backfill": {
		Table: copyRuleGlobal,
		Why: "the document_search fill's one progress row (migration 20261101182501), which only that " +
			"migration inserts; kept as the clone holds it, because the server's boot reads it before it " +
			"serves (store.FillDocumentSearch) and exits where it is gone",
	},
	"embeddings_project_key_backfill": {
		Table: copyRuleGlobal,
		Why: "the embeddings project_key fill's one progress row (migration 20261109120100), which only " +
			"that migration inserts; kept as the clone holds it, because the fill reads it " +
			"(store.FillEmbeddingProjectKeys) and stops for good where it is gone, and a project-scoped " +
			"meaning search reads its done",
	},
	"embeddings_rate_limit": {
		Table: copyRuleGlobal,
		Why: "the embedder's one token-bucket row (migration 0078), which only that migration inserts and " +
			"the server only updates (embedqueue.reserveTokens); kept as the clone holds it, since a " +
			"reservation that finds no row logs an error and skips the shared budget",
	},
	"session_titles_backfill": {
		Table: copyRuleGlobal,
		Why: "the session_titles fill's progress row (migration 20261117100016), there while the fill is " +
			"owed and deleted by its last batch; kept as the clone holds it, because an emptied row tells " +
			"the boot's fill (store.FillSessionTitles) that nothing is owed",
	},
	"suggestion_outcome_cursor": {
		Table: copyRuleGlobal,
		Why: "the suggestion outcome sweep's one cursor row (migration 0154), which only that migration " +
			"inserts and each pass reads for update (api.RunSuggestionOutcomeSweep); kept, with its " +
			"event_id set null by the numbers step, so the sweep's first pass on the copy judges every " +
			"pending suggestion once and starts at the safe horizon, where the clone's cursor would read " +
			"every replica's events as new",
	},

	// -------------------------------------------------------------------------
	// Omit tables (emptied by the copy): credentials, request keys, leases and
	// process rows, per-process queues and rate-limit state, one-time backfill
	// markers and the work queues of backfills whose results the copy carries.
	// -------------------------------------------------------------------------
	"access_events_scrubbed": {
		Table: copyRuleOmit,
		Why:   "one-time backfill marker of a historical access-event scrub",
	},
	"agent_read_tokens": {
		Table: copyRuleOmit,
		Why:   "credentials: production read tokens are not carried into a load-test copy",
	},
	"agent_tokens": {
		Table: copyRuleOmit,
		Why:   "credentials: production agent tokens are not carried into a load-test copy",
	},
	"block_grammar_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of block-grammar re-reads; the copy carries every block row, so nothing is owed, and the copy's own writes fill it again",
	},
	"block_index_event_cursors": {
		Table: copyRuleOmit,
		Why:   "process row: one server build's block-index event cursor",
	},
	"broker_revocations": {
		Table: copyRuleOmit,
		Why:   "credentials: the secrets broker's revocation queue",
	},
	"doc_compaction_owed": {
		Table: copyRuleOmit,
		Why:   "the documents owing a compaction, which the server's append names and the copy's writes do not: the copy's rebuild names each document holding more than one doc_updates row, migration 20261028195714's rule",
	},
	"doc_conditional_edit_queue": {
		Table: copyRuleOmit,
		Why:   "per-process queue of live conditional document edits",
	},
	"document_edit_notices": {
		Table: copyRuleOmit,
		Why:   "per-process queue of pending human-edit notices; kept, the copy's first boot would append stale artifact.human_edited events",
	},
	"dpop_proofs": {
		Table: copyRuleOmit,
		Why:   "credentials: DPoP replay nonces",
	},
	"duty_holds": {
		Table: copyRuleOmit,
		Why:   "leases: live process duty holds",
	},
	"duty_passes": {
		Table: copyRuleOmit,
		Why:   "process rows: live process duty passes",
	},
	"embedder_active": {
		Table: copyRuleOmit,
		Why:   "process row: the embedder identity the running server sets",
	},
	"event_horizon": {
		Table: copyRuleOmit,
		Why:   "process row: the safe event horizon the running server recomputes",
	},
	"github_rate_limits": {
		Table: copyRuleOmit,
		Why:   "rate-limit state: GitHub API backoff",
	},
	"graph_backfill_horizon": {
		Table: copyRuleOmit,
		Why:   "one-time backfill marker of the graph backfill",
	},
	"machine_login_revocations": {
		Table: copyRuleOmit,
		Why:   "credentials: machine login revocation queue",
	},
	"outbox_kept_expiry_cursor": {
		Table: copyRuleOmit,
		Why:   "per-process queue state: the outbox's role-copy expiry cursor",
	},
	"outbox_role_copy_expiries": {
		Table: copyRuleOmit,
		Why:   "per-process queue state: the outbox's role-copy deliveries to production destinations",
	},
	"outbox_role_undelivered_notes": {
		Table: copyRuleOmit,
		Why:   "per-process queue state: the outbox's undelivered-role notes to production destinations",
	},
	"owner_lock_legacy_mark": {
		Table: copyRuleOmit,
		Why:   "one-time backfill marker of the fleet owner-lock rollout",
	},
	"parent_status_fix": {
		Table: copyRuleOmit,
		Why:   "one-time backfill marker of a parent-status migration",
	},
	"pull_request_attribution_moves": {
		Table: copyRuleOmit,
		Why:   "per-process queue of pull request attribution moves to GitHub state",
	},
	"pull_request_reads_owed": {
		Table: copyRuleOmit,
		Why:   "per-process queue of GitHub reads the copy's server must not make",
	},
	"pull_request_moves_owed": {
		Table: copyRuleOmit,
		Why:   "per-process queue of pull request moves to read again from GitHub, which the copy's server must not make",
	},
	"release_pass_receipts": {
		Table: copyRuleOmit,
		Why:   "the release passes each build's migrate step completed on production's database; the copy's migrate Job writes its own build's receipts, and its servers' readiness reads those",
	},
	"check_run_post_attempts": {
		Table: copyRuleOmit,
		Why:   "per-process record of this deployment's check-run posts to production's GitHub, which the copy's GitHub does not hold",
	},
	"check_run_verdicts": {
		Table: copyRuleOmit,
		Why:   "the check runs this deployment posted to production's GitHub, by GitHub's ids, which the copy's GitHub does not hold",
	},
	"ci_check_runs": {
		Table: copyRuleOmit,
		Why:   "the CI record of production's check runs, by GitHub's ids, kept from production's NATS stream of GitHub's CI copies at the positions ci_event_positions records; the copy's hub holds no such stream, so the copy keeps none",
	},
	"ci_event_gaps": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: gaps in production's NATS stream of GitHub's CI copies, which the copy's hub does not hold",
	},
	"ci_event_held": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: production's deliveries held for a later effect",
	},
	"ci_event_parked": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: messages of production's NATS stream parked for repair, which the copy's hub does not hold",
	},
	"ci_event_positions": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: its durables' positions in production's NATS stream, which the copy's hub does not hold",
	},
	"ci_event_projections": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: the projection versions it applied to the omitted ci_check_runs",
	},
	"going_runs": {
		Table: copyRuleOmit,
		Why:   "command-bar runs, each leased to a production process and granted by a production credential (going_run_grants), which the copy carries none of",
	},
	"going_run_events": {
		Table: copyRuleOmit,
		Why:   "the event streams of the omitted going_runs",
	},
	"going_run_grants": {
		Table: copyRuleOmit,
		Why:   "credentials: the sign-in or token each omitted going run acts with (agent_tokens is omitted too)",
	},
	"going_run_steps": {
		Table: copyRuleOmit,
		Why:   "the steps of the omitted going_runs",
	},
	"going_plans": {
		Table: copyRuleOmit,
		Why:   "the plans of the omitted going_runs, which their run's delete removes",
	},
	"going_plan_rows": {
		Table: copyRuleOmit,
		Why:   "the rows of the omitted going_plans",
	},
	"task_progress_owed": {
		Table: copyRuleOmit,
		Why:   "the task progress loop's owed issues: the copy empties what the triggers owed while it wrote, and its rebuild owes each issue whose task count is drift (docs.TaskProgressDrift), the rule migration 20261222175309 owed by, so each replica of an owed issue is owed as its source is",
	},
	"reference_excerpt_backoff": {
		Table: copyRuleOmit,
		Why:   "rate-limit state: the reference-excerpt retry backoff",
	},
	"refs_forms_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of reference-form re-reads; the copy carries every refs row, and its own writes fill it again",
	},
	"refs_grammar_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of reference-grammar re-reads; the copy carries every refs row, and its own writes fill it again",
	},
	"request_key_steps": {
		Table: copyRuleOmit,
		Why:   "request keys: the idempotency step log",
	},
	"request_keys": {
		Table: copyRuleOmit,
		Why:   "request keys: idempotency responses holding raw HTTP bodies",
	},
	"search_items": {
		Table: copyRuleOmit,
		Why: "one row per item today's five keyword arms search (migration 20261201082431), which no " +
			"release reads yet; emptied by the copy and rebuilt, item by item, by the server's background " +
			"fill (store.FillSearchItems) and queue worker (store.DrainSearchItemsQueue) when a server next " +
			"boots. Both read each item's current row from the multiplied live tables, which the copy has " +
			"already scrubbed of private and author-visibility text, so no stale or private text is carried " +
			"here; the copy writes no row of it and keeps none. Its fill cursor (search_items_fill) must be " +
			"set to run a pass again so the fill walks every multiplied item, and the copy's own replica " +
			"inserts, made with triggers on, also queue every copied item in search_items_queue",
	},
	"search_items_queue": {
		Table: copyRuleOmit,
		Why: "queue of items owed a search_items write, filled by 20261201082432's six triggers inside " +
			"each write; the copy writes with triggers on, so its own inserts queue every copied item here, " +
			"and the copy empties the queue in its rebuild step as it empties every queue. The server's fill " +
			"(store.FillSearchItems) rebuilds search_items from the first item over the multiplied live " +
			"tables, and the triggers on later live writes fill the queue again for the worker",
	},
	"search_term_queue": {
		Table: copyRuleOmit,
		Why:   "queue of term-count updates to search_term_stats, which the copy empties; the related check's rebuild counts every item and deletes the project's queue rows",
	},
	"server_build_announcements": {
		Table: copyRuleOmit,
		Why:   "process rows: live build announcements",
	},
	"server_processes": {
		Table: copyRuleOmit,
		Why:   "process rows: live server process heartbeats",
	},
	"text_tree_rebuild": {
		Table: copyRuleOmit,
		Why:   "one-time backfill marker of text_trees, which the copy empties; reset so the server's fill (texttreefill) rebuilds it",
	},
	"user_sessions": {
		Table: copyRuleOmit,
		Why:   "credentials: live browser login sessions",
	},

	// -------------------------------------------------------------------------
	// Global tables the server reads to answer workload routes, with no issue or
	// document of their own (GitHub, delivery, dashboard, Legion intake, roster).
	// -------------------------------------------------------------------------
	"branch_commits": {
		Table: copyRuleGlobal,
		Why:   "GitHub branch membership by repo and sha, read by the issue results and comparison routes (api/results_comparison.go)",
	},
	"commit_holds": {
		Table: copyRuleGlobal,
		Why:   "GitHub commit holds by repo and sha, read by the results comparison route",
	},
	"commit_pull_reads": {
		Table: copyRuleGlobal,
		Why:   "GitHub commit-to-pull answers by repo and sha, read by the results comparison route",
	},
	"delivery_runs": {
		Table: copyRuleGlobal,
		Why:   "GitHub workflow runs by repo, read by the delivery routes (api/delivery.go)",
	},
	"delivery_run_jobs": {
		Table: copyRuleGlobal,
		Why:   "GitHub workflow jobs by repo and run, read by the delivery routes",
	},
	"delivery_run_warnings": {
		Table: copyRuleGlobal,
		Why:   "delivery warnings by repo and run, read by the /api/v2/delivery routes",
	},
	"delivery_changes": {
		Table: copyRuleGlobal,
		Why:   "the delivery change feed the delivery live hub reads (api/delivery_live_hub.go)",
	},
	"dashboard_builds": {
		Table: copyRuleGlobal,
		Why:   "dashboard build registry read by api/dashboard_builds.go",
	},
	"dashboard_assets": {
		Table: copyRuleGlobal,
		Why:   "dashboard asset bytes the web app's routes serve (dashboard/dashboard.go)",
	},
	"dashboard_build_assets": {
		Table: copyRuleGlobal,
		Why:   "dashboard build-to-asset map the web app's routes serve",
	},
	"pull_request_reviews": {
		Table: copyRuleGlobal,
		Why:   "GitHub reviews by repo and number, read by the merge window (delivery/window_facts.go)",
	},
	"pull_request_texts": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"reading"},
		IDCols:       []string{"head_sha"},
		RepoCols:     []string{"repo", "head_repo"},
		KeyCols:      []string{"title_keys", "cited_issues", "branch_keys", "commit_keys", "body_trailer_keys", "commit_trailer_keys"},
		TextCols:     []string{"title", "body", "commit_messages", "head_ref", "base_ref"},
		PKCols:       []string{"repo", "number"},
		PrivateScrubWhere: `(
			exists (select 1 from delivery_pull_requests d join issues i on i.key = d.issue_key where d.repo = t.repo and d.number = t.number and i.project_key = any($1::text[]))
			or exists (select 1 from pull_request_heads h join issues i on i.key = h.issue_key where h.repo = t.repo and h.number = t.number and i.project_key = any($1::text[]))
		)`,
		Why: "GitHub pull request texts by repo and number, read by the attribution of pull requests to issues; a private project's are replaced",
	},
	"pull_request_window_checks": {
		Table: copyRuleGlobal,
		Why:   "merge-window check state by repo, number and head, read by the merge window",
	},
	"pull_request_window_facts": {
		Table: copyRuleGlobal,
		Why:   "merge-window facts by repo and number, read by the merge window",
	},
	"merge_window_merge_groups": {
		Table: copyRuleGlobal,
		Why:   "merge-queue groups by repo and head, read by the merge window",
	},
	"merge_window_repositories": {
		Table: copyRuleGlobal,
		Why:   "merge-window repository state, read by the merge window",
	},
	"merge_window_verdicts": {
		Table: copyRuleGlobal,
		Why:   "the merge window's posted verdict by repo and head (its merge-window check run), read by its evaluator (mergewindow/evaluator.go); a replica holds no pull request of its own",
	},
	"merge_window_passes": {
		Table: copyRuleGlobal,
		Why:   "the merge window evaluator's pass progress by repo (mergewindow/evaluator_state.go)",
	},
	"merge_window_reconcile_attempts": {
		Table: copyRuleGlobal,
		Why:   "the merge window reconcile's last attempt and first turn of each configured repo (delivery/window_reconcile.go), which orders the repos its lease turns to; kept once beside merge_window_passes, since a replica holds no repo of its own",
	},
	"merge_window_mergeable_attempts": {
		Table: copyRuleGlobal,
		Why:   "the last refused mergeability read of each pull request by repo and number at its head (delivery/window_mergeable.go), which ranks the stale heads it reads next; a replica holds no pull request of its own",
	},
	"merge_window_post_attempts": {
		Table: copyRuleGlobal,
		Why:   "the merge window evaluator's check-run posts by installation, repo and head (mergewindow/evaluator_state.go)",
	},
	"merge_window_events": {
		Table: copyRuleGlobal,
		Why:   "the merge window's journal of each repo's pull request events and its verdicts of them (mergewindow/decisions.go); a replica holds no pull request of its own",
	},
	"merge_window_decisions": {
		Table: copyRuleGlobal,
		Why:   "the merge window's standing decision by repo and number (mergewindow/decisions.go); a replica holds no pull request of its own",
	},
	"merge_window_decision_inputs": {
		Table: copyRuleGlobal,
		Why:   "the input of the merge window's last decision of each repo, read by its evaluator (mergewindow/evaluator_state.go)",
	},
	"merge_window_dispatch_changes": {
		Table: copyRuleOmit,
		Why:   "a queue of Dispatch changes that merge_window_journal_dispatch_changes empties into merge_window_events; the copy's writes, with the triggers on, queue the copy's own",
	},
	"merge_window_code_owners": {
		Table: copyRuleGlobal,
		Why:   "the merge window's read of each repo's code owners file at its base, a file of the repository and no project's text",
	},
	"pull_request_window_files": {
		Table: copyRuleGlobal,
		Why:   "the merge window's read of each pull request's changed files by repo and number, which goes with pull_request_window_facts; a replica holds no pull request of its own",
	},
	"merge_window_file_failures": {
		Table: copyRuleGlobal,
		Why:   "the merge window's failed reads of each pull request's changed files by repo and number at a head and base, which order its next pass's reads (delivery/window_code_owners.go) and go with pull_request_window_files; a replica holds no pull request of its own",
	},
	"merge_window_base_force_pushes": {
		Table: copyRuleGlobal,
		Why:   "the last invalidation of each repo's base branch, which fences the merge window's reads of pull_request_window_files (view merge_window_current_file_lists) and goes with them; a replica holds no pull request of its own",
	},
	"merge_window_file_bootstrap_budget": {
		Table: copyRuleOmit,
		Why:   "rate-limit state: production's hourly allowance of the merge window's file-list catch-up requests to GitHub; emptied, the copy's reconcile starts with the whole allowance, as a new deployment's does",
	},
	"merge_window_stack_lending": {
		Table: copyRuleGlobal,
		Why:   "the merge window's stack lending by repo and pull request pair, kept once with the clone's issues; a replica holds no pull request of its own",
	},
	"pull_request_link_reads": {
		Table: copyRuleGlobal,
		Why:   "the pull request link reads due by repo and number, read by delivery's window facts and reconcile and the merge window's snapshot (delivery/window_facts.go, mergewindow/snapshot.go)",
	},
	"delivery_pull_requests": {
		Table:             copyRuleGlobal,
		IDCols:            []string{"author", "merge_commit_sha", "sessions"},
		RepoCols:          []string{"repo", "attribution_head_repo", "url"},
		KeyCols:           []string{"attribution_title_keys", "attribution_cited_issues", "attribution_branch_keys", "attribution_commit_keys", "attribution_body_trailer_keys", "attribution_commit_trailer_keys"},
		IssueKeyCol:       "issue_key",
		TextCols:          []string{"title", "unfetchable_reason"},
		PKCols:            []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
		Why:               "pull requests keyed by repo and number, which a replica cannot hold twice; kept once, attributed to the clone's issue",
	},
	"pull_request_heads": {
		Table:             copyRuleGlobal,
		MetaTextCols:      []string{"state", "attribution_source"},
		IDCols:            []string{"head_sha", "merge_commit_sha", "ci_read_sha", "ci_gave_up_sha", "head_before_sha"},
		RepoCols:          []string{"repo", "url", "read_via"},
		IssueKeyCol:       "issue_key",
		TextCols:          []string{"head_ref", "base_ref", "title"},
		PKCols:            []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
		Why:               "pull request heads keyed by repo and number, which a replica cannot hold twice; kept once, attributed to the clone's issue; repo is half of the key that pull_request_texts and pull_request_former_heads name by foreign key",
	},
	"merge_bot_pull_request_claims": {
		Table:             copyRuleGlobal,
		IDCols:            []string{"head_sha"},
		RepoCols:          []string{"repo"},
		KeyCols:           []string{"body_issue_key"},
		PKCols:            []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.body_issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.body_issue_key and gn.visibility = 'author'))`,
		Why: "the issue an open pull request body's standalone Dispatch line claims, at the head and event time it was read at (delivery/pull_request_heads.go), keyed by " +
			"repo and number as the pull_request_heads row it names by foreign key is; a replica holds no pull request of its own, so the copy keeps each row once, naming " +
			"the clone's issue. body_issue_key is a key the body names, as pull_request_texts' keys are, not the row's owner (IssueKeyCol): its '' is a read that found no " +
			"line, which as an owner would make the row a public owner of its repository (privateRepositoriesSQL). A claim of a private project's or an author-only issue " +
			"is a private row, as one whose head is",
	},
	"pull_request_closes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IssueKeyCol:  "issue_key",
		MetaTextCols: []string{"rule", "status"},
		PKCols:       []string{"id"},
		Why:          "the pull request closer's record of each close it made or held back (internal/dispatch/prclose), keyed by repo, number and issue; a replica holds no pull request of its own, so the copy keeps each row once, attributed to the clone's issue; it holds no free text",
	},
	"going_requests": {
		Table:             copyRuleGlobal,
		ProjectKeyCol:     "project",
		MetaTextCols:      []string{"author"},
		TextCols:          []string{"words"},
		PKCols:            []string{"id"},
		PrivateScrubWhere: `(t.project = any($1::text[]))`,
		Why:               "'going' prompt requests of a project, read by the going routes (api/going.go); a private project's words are replaced",
	},
	"going_events": {
		Table:             copyRuleGlobal,
		MetaTextCols:      []string{"name"},
		TextCols:          []string{"data"},
		PKCols:            []string{"request_id", "sequence"},
		PrivateScrubWhere: `exists (select 1 from going_requests g where g.id = t.request_id and g.project = any($1::text[]))`,
		Why:               "the going request streams, read by GET /api/v1/going/requests/{id}/stream; a private project's are replaced",
	},
	"going_request_posts": {
		Table: copyRuleGlobal,
		Why:   "the posts a going request made, read by the going routes",
	},
	"legion_event_parts": {
		Table:             copyRuleGlobal,
		ProjectKeyCol:     "project",
		IDCols:            []string{"run", "state_id"},
		TextCols:          []string{"events"},
		PKCols:            []string{"project", "first_seq"},
		PrivateScrubWhere: `(t.project = any($1::text[]))`,
		Why:               "Legion state event chunks per project, read by the Legion intake and its board (legion/whole_read.go); a private project's are replaced",
	},
	"legion_event_cursors": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		TextCols:      []string{"state_url", "previous_state_url"},
		MetaTextCols:  []string{"read_reasons"},
		IDCols:        []string{"run", "state_id", "previous_state_id", "foreign_state_ids", "skipped_state_ids"},
		PKCols:        []string{"project"},
		Why:           "Legion intake cursors per project, read by the Legion board route (api/legion_board.go); a private project's state URLs are replaced, as legion_settings' is",
	},
	"legion_reads": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		TextCols:      []string{"error"},
		MetaTextCols:  []string{"kind", "reason"},
		PKCols:        []string{"id"},
		Why:           "Legion intake reads per project, read by the Legion board and issue routes; a private project's read errors are replaced",
	},
	"route_roster": {
		Table: copyRuleGlobal,
		Why:   "the listener's session roster the agents and route-status routes read (api/agents.go, api/issue_route_status.go)",
	},
	"route_roster_session_projects": {
		Table: copyRuleGlobal,
		Why:   "the roster's sessions by project, kept beside route_roster by its trigger and read by access checks",
	},
	"ci_reconcile_passes": {
		Table: copyRuleGlobal,
		Why:   "CI reconciler passes, read by api/ci_reconcile_passes.go",
	},
	"delivery_reconcile_progress": {
		Table: copyRuleGlobal,
		Why:   "the delivery reconciler's progress per step, read by the delivery store",
	},
	"issue_facts_computed": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		IDCols:        []string{"computed_build"},
		Why:           "the Legion facts consumer's record of its last whole read of each project (legionfacts.ComputeProject), kept so the copy's server does not read every project whole again",
	},
	"issue_facts_cursor": {
		Table: copyRuleGlobal,
		Why:   "the Legion facts consumer's position in the event log, kept as the clone holds it; the replicas' events stand past it, so the consumer reads them as it reads new events",
	},
	"project_controllers": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		IDCols:        []string{"session", "published_session", "status_session", "published_status_session"},
		Why:           "one controller record per project, read by the Legion status routes",
	},
	"search_records": {
		Table:    copyRuleGlobal,
		TextCols: []string{"words"},
		PKCols:   []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from jsonb_array_elements_text(coalesce(t.filters->'projects', '[]'::jsonb)) p(key) where p.key = any($1::text[]))
			or t.filters->>'number_project' = any($1::text[])
			or exists (
				select 1 from unnest(t.result_kinds, t.result_ids) as r(kind, id)
				where (r.kind = 'issue' and exists (select 1 from issues i where i.key = r.id and i.project_key = any($1::text[])))
				   or (r.kind in ('document', 'artifact') and exists (select 1 from artifacts a where a.id::text = r.id and a.project_key = any($1::text[])))
				   or (r.kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1::text[])))
				   or (r.kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1::text[])))
				   or (r.kind = 'message' and exists (select 1 from messages m join issues i on i.key = m.issue_key where m.id::text = r.id and i.project_key = any($1::text[])))
			)
		)`,
		Why: "the record of each search the server answered, with no issue of its own; kept as the clone holds it, and a search naming or hitting a private project has its words replaced",
	},
	"search_opened_hits": {
		Table: copyRuleGlobal,
		Why:   "the hits a person opened from a search record, kept with search_records",
	},
	"delivery_changes_pending": {
		Table: copyRuleOmit,
		Why:   "per-process queue: the outbox of delivery change notices the eval and Legion tables' triggers write, which the copy's own writes fill again",
	},
	"delivery_intents": {
		Table: copyRuleOmit,
		Why:   "the relay's queue of each comment mention, direct message and broadcast copy to its addressee, which the copy's own writes fill again for the copy's listener",
	},
	"github_read_attempts": {
		Table: copyRuleGlobal,
		Why:   "GitHub read outcomes by read, read by githubreads",
	},
	"project_role_holder_marks": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		Why:           "per-project role-holder marks, read by the role-holder and Legion status routes",
	},
	"search_coverage_counts": {
		Table: copyRuleGlobal,
		Why:   "search coverage base counts; the statement triggers on the tables the copy writes add each replica's rows to search_coverage_deltas",
	},
	"search_coverage_filled": {
		Table: copyRuleGlobal,
		Why:   "marker that the coverage base counts are filled, kept with them",
	},
	"session_projects_filled": {
		Table: copyRuleGlobal,
		Why:   "marker that session_projects is filled, kept with it",
	},
	"doc_pending_authors": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"actor_kind", "actor"},
		IDCols:       []string{"actor_id"},
		Why:          "unsettled authors of a clone document's room, kept for that room; a replica's room starts from its own seed and owes none",
	},
	"doc_retired_clients": {
		Table: copyRuleGlobal,
		Why:   "retired Yjs clients of a clone document's room, kept for that room; a replica's room starts from its own seed",
	},
	"doc_settlements_pending": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"last_actor", "last_person"},
		Why:          "pending settlements of a clone document's room, kept for that room; a replica's room starts from its own seed",
	},

	// -------------------------------------------------------------------------
	// Replicate tables the server derives from other rows. With no rebuild the
	// copy calls, each keeps its rows: the copy writes each replica's rows, or a
	// trigger does (KeptBy) when the copy writes the rows it hangs off.
	// -------------------------------------------------------------------------
	"document_search": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"search"},
		PKCols:       []string{"artifact_id"},
		KeptBy:       "artifact_versions_document_search",
	},
	"search_coverage_deltas": {
		Table: copyRuleGlobal,
		Why:   "coverage count deltas by kind and model with no owner; kept as the clone holds them, and the statement triggers search_coverage_count_rows and search_coverage_count_embeddings add each replica's deltas as the copy writes its rows",
	},
	"search_coverage_issues": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "key",
		KeyCols:      []string{"key"},
		MetaTextCols: []string{"model", "inputs"},
		PKCols:       []string{"key"},
		KeptBy:       "search_coverage_issues_rows",
	},
	"comment_watermarks": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id"},
		KeptBy:        "comments_watermark",
		NoEventIDCols: map[string]string{"seq": "the comment list's own write counter, which only rises and which no event names"},
	},
	// priority_members holds the stored advances projection, kept by the three deferred constraint
	// triggers on issues and priority_tuples (migrations 20261203101732 and 20261203101733). The
	// copy writes each replica with triggers on, one transaction per table and replica, so the
	// triggers populate each replica's membership from the replica's own issues and priority_tuples
	// while leaving the clone's own rows intact. Order check: an issue with no parent that asserts
	// its own advances tuple gets its row only from priority_tuples_priority_members, which finds
	// the issue only if the replica's issues committed before its priority_tuples. Because
	// priority_tuples has no foreign key to issues, copyReplicatedTables placed issues before
	// priority_tuples only alphabetically; copyWrittenAfter lists priority_tuples after issues so
	// that order holds structurally too. Also, issues.parent_key is a self-referential foreign key
	// (issues -> issues) that loadCopyTableMeta excludes (cl.oid <> rf.oid), and issues has no
	// foreign key to any other replicate table (project_key references global projects), so
	// parent_key is never deferred to writeDeferred: every replica's parent_key is written in the
	// issues insert transaction itself, before priority_tuples commits and fires
	// priority_tuples_priority_members over the full replica subtree.
	//
	// Each row also holds seven values of its member issue (migration 20261206010100): project_key,
	// status, closed_at, claimed, last_seq, last_event_at and last_event_at_seq.
	// priority_members_recompute, the function of the three triggers above, writes them with each row
	// from the issue as it reads it at the commit, so a replica's rows take the replica issue's values
	// as the copy wrote them: project_key is the replica issue's project, its source's (a replica issue
	// is in its source's project), and status is a state, so both stay as the issue holds them.
	// issues_priority_members_fields and issues_priority_members_pair (20261206010101) write the values
	// onto an issue's rows when an update of the issue changes one, and no write of the copy does: the
	// scrub updates an issue's title, labels and repo, and artifact_versions_issues_search its search.
	// The time shift moves closed_at and last_event_at once, by priority_members' own update: issues'
	// update runs with every trigger of issues off, those two included (shiftTableTimes takes them, as
	// constraint triggers are pg_trigger user triggers enabled 'O'), so neither writes the shifted
	// issue's times onto its rows before priority_members' update moves them again.
	"priority_members": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key"},
		IDCols:        []string{"priority_id"},
		MetaTextCols:  []string{"status", "rank"},
		PKCols:        []string{"priority_id", "issue_key"},
		KeptBy:        "issues_priority_members_insert, issues_priority_members_parent, priority_tuples_priority_members",
		NoEventIDCols: map[string]string{"last_event_at_seq": "issues.last_event_at_seq of the member issue, an issue's event seq, which the triggers copy from the issue"},
	},
	// issue_sessions holds each (issue, session) pair a session event names, with the pair's
	// earliest created_at, kept by the deferred constraint triggers on events (migration
	// 20261204124951). The copy writes each replica's events with triggers on, one transaction per
	// table and replica, so events_issue_sessions_inserted writes each replica's pairs at the commit
	// of the replica's events, from the replica's own rows: issue_key is the replica's key (the
	// events rule maps issue_key by loadtest_copy.key), session_id the actor's id, which the events
	// rule keeps as the clone holds it (actor is one of its MetaTextCols), and first_at the replica
	// event's created_at, its source's after the shift. A replica's keys are its own, so the
	// trigger's upsert leaves the clone's own rows intact, whose first_at the shift moves once, by
	// issue_sessions' own update, with the triggers on events off (shiftTimes). session_id is a
	// MetaTextCols column rather than an IDCols one because a replica's pairs name the clone's
	// sessions: written by the copy as an IDCols column, a pair would name its session <id>-r<r>
	// (loadtest_copy.ses), which no replica event names.
	"issue_sessions": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		MetaTextCols: []string{"session_id"},
		PKCols:       []string{"issue_key", "session_id"},
		KeptBy:       "events_issue_sessions_inserted",
	},
	// issue_resolved holds what each issue resolves by its parent chain (its repository, its priority
	// and that priority's source, the owner of its component attachment), kept by the deferred
	// constraint triggers on issues and issue_components (migrations 20261205103100 and
	// 20261205103101) through issue_resolved_recompute, the table's one writer. The copy writes each
	// replica with triggers on, one transaction per table and replica: at the commit of a replica's
	// issues, issues_issue_resolved_insert writes each replica issue's row from the replica's own
	// chain, whose parent_key that insert writes (see priority_members); at the commit of the
	// replica's issue_components, which their foreign key to issues orders after them,
	// issue_components_issue_resolved recomputes the subtree of each issue that holds one, which
	// writes the component owners. priority_source and component_owner are read from the replica's
	// chain, so they are the replica's issue keys. repo, like issues.repo, takes a private
	// repository's made-up name from the repository rule, and the rule's update of issues.repo
	// fires issues_issue_resolved_update, which writes the same name into the row of the issue and
	// of each issue below it that resolves it. The table has no time column for the shift to move.
	"issue_resolved": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key", "priority_source", "component_owner"},
		RepoCols:    []string{"repo"},
		PKCols:      []string{"issue_key"},
		KeptBy:      "issues_issue_resolved_insert, issue_components_issue_resolved",
	},
	// The question-map revisions (migration 20261203165018): for each key a question map is made of,
	// a number that rises with every write of it, the sum of the weights of the key's rows (0 where it
	// has none), which GET /api/v1/references/questions seals into its ETag and compares to answer 304
	// (api/question_map_etag.go, refs/question_map.go), and for each stored version the stamp the
	// parsed-blocks cache keys on (refs/question_blocks_cache.go). Only that migration's plain row
	// triggers write them, after the writes of artifact_versions, artifacts, asks, comments,
	// document_blocks, graph_nodes, graph_tuples, messages, project_access and projects. The copy
	// writes each replica with triggers on, so the insert triggers each rule's KeptBy names bump a
	// replica document's, version's and primary spec's issue's keys as the copy writes the replica's
	// rows, read from the replica row the trigger fires on; the copy writes none of these rows itself
	// and keeps the clone's. A replica's revision need not equal its source's, which production's
	// updates and deletes also moved: each is a counter compared only with itself on one database, so
	// a replica's tag opens and answers 304 as its source's does. None of the tables has a time column.
	"question_document_revisions": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		KeptBy: "artifact_versions_question_revisions_written, asks_question_revisions_written, " +
			"document_blocks_question_revisions_inserted, graph_nodes_question_revisions_inserted, " +
			"graph_tuples_question_revisions_inserted",
		NoEventIDCols: map[string]string{"weight": "one write's share of the key's revision, which sums its rows' weights"},
	},
	"question_owner_revisions": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id"},
		KeptBy:        "artifacts_question_revisions_inserted, graph_nodes_question_revisions_inserted",
		NoEventIDCols: map[string]string{"weight": "one write's share of the key's revision, which sums its rows' weights"},
	},
	"question_version_revisions": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		KeptBy:        "artifact_versions_question_revisions_written",
		NoEventIDCols: map[string]string{"weight": "one write's share of the key's revision, which sums its rows' weights"},
	},
	"question_project_revisions": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		Why: "each project's question-map revision (migration 20261203165018), kept by the triggers on " +
			"project_access and projects, neither of which the copy multiplies; kept once with the " +
			"projects it is keyed by (decision 3), as project_access is",
	},
	"user_threads": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key"},
		UUIDCols:      []string{"thread_id", "artifact_id", "last_reply_id"},
		MetaTextCols:  []string{"login", "kind"},
		PKCols:        []string{"login", "thread_id"},
		Why:           "kept by the user_threads_* triggers; the copy writes each replica's rows over the trigger's so read state matches the source",
		NoEventIDCols: map[string]string{"version": "the row's own write counter, which a dismissal compares"},
	},
	"embedding_issue_sources": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "key",
		KeyCols:     []string{"key"},
		TextCols:    []string{"source"},
		PKCols:      []string{"key"},
	},
	"embedding_window_states": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"owner_key"},
		MetaTextCols: []string{"kind", "block_state"},
		PKCols:       []string{"kind", "owner_key"},
	},
	"session_projects": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"session_id"},
	},
	"session_reached_projects": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"session_id"},
	},
	"document_indexed_versions": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
	},
	"document_block_versions": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		Why:      "the copy writes each replica's row over the owed row the document_block_versions_owe trigger writes, so a replica owes no block index",
	},
	"reference_excerpt_freshness": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		Why:      "each document's excerpt freshness (migration 20261204150510), written with the replica's document id beside the replica's versions and refs rows, whose version numbers and excerpt_version stamps the copy keeps; a replica document with no row would have every mention stamped below its latest version owed again by the reconciliation's first refs.MarkStaleExcerpts",
	},
	"reference_excerpt_owed": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		Why: "each document owed its excerpts whole at a version (migration 20261205112557), which " +
			"refs.OweExcerpts writes from Go and no trigger keeps; written, as reference_excerpt_freshness " +
			"is, with the replica's document id beside the replica's versions, refs rows and freshness, " +
			"whose numbers the copy keeps, so a replica document is owed whole while its source is " +
			"(refs.documentOwedWhole) and the server's excerpt pass records it as it records its source",
	},
	"comment_block_state": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		MetaTextCols: []string{"body_sha256"},
	},
	"ask_block_state": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		MetaTextCols: []string{"body_sha256"},
	},
	"message_block_state": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		MetaTextCols: []string{"body_sha256"},
	},
	"doc_closed_edit_sources": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"last_actor"},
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
		TextCols:      []string{"title", "labels"},
		RepoCols:      []string{"repo"},
		MetaTextCols:  []string{"status", "route", "created_by", "search", "rank", "assignee", "claimed_by", "title_lexemes"},
		PKCols:        []string{"key"},
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or exists (
			select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.key and gn.visibility = 'author'
		))`,
		NoEventIDCols: map[string]string{"last_event_at_seq": "the seq of the issue's newest event (events.seq, beside last_seq), which each replica's events keep as their source's"},
	},
	"issue_links": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key", "target_key"},
		MetaTextCols: []string{"kind"},
		PKCols:       []string{"issue_key", "kind", "target_key"},
	},
	"issue_external_links": {
		Table:        copyRuleGlobal,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		TextCols:     []string{"url"},
		MetaTextCols: []string{"kind"},
		PKCols:       []string{"issue_key", "url"},
		Why:          "each issue's external links, which a replica cannot hold twice: issue_external_links_url makes a link unique across issues; kept once, attributed to the clone's issue, as pull_request_heads is, so each link agrees with pull_request_heads and pull_request_texts, which are kept once: a replica's own URL would name a pull request no head row holds, for which the server could make GitHub reads production never makes",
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
	"design_gate_publications": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue",
		KeyCols:      []string{"issue"},
		MetaTextCols: []string{"published_by"},
		PKCols:       []string{"issue"},
	},
	// Each replica's issues hold their own design-gate changes, which GET
	// /api/v2/design-gate-changes reads by day.
	"design_gate_changes": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue",
		KeyCols:     []string{"issue"},
		PKCols:      []string{"id"},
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
		PKCols:       []string{"id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		NoEventIDCols: map[string]string{
			"doc_update_version": "the version of the document room's own update log (doc_updates.version) the version was written at",
			"head_version":       "the head of the document room's own update log the markdown was rendered at (docs' render stamp)",
		},
	},
	"artifact_version_forms": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"version_id"},
		TextCols:     []string{"delta"},
		MetaTextCols: []string{"text_sha256"},
		PKCols:       []string{"version_id"},
		PrivateScrubWhere: `exists (
			select 1 from artifact_versions v join artifacts a on a.id = v.artifact_id left join issues i on i.key = a.issue_key
			where v.id = t.version_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		Why: "the stored form of each version, keyed by the id of its artifact_versions row, which the copy maps as it maps artifact_versions.id; " +
			"a delta row's inserted strings are its version's text, replaced in a private document's versions as their markdown is, " +
			"and the scrub then records the SHA-256 of the text each replaced delta builds (rehashPrivateVersionForms), which a read of the version checks",
	},
	"artifact_reviews": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id", "artifact_id", "ask_id"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"state", "actor", "kind", "content_sha256", "content_sha256_source"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		NoEventIDCols: map[string]string{"event_seq": "the seq of the review's event on its owner (events.seq), which each replica's events keep as their source's"},
	},
	"doc_updates": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		MetaTextCols:  []string{"update"},
		PKCols:        []string{"artifact_id", "version"},
		Why:           "Yjs state deleted and rebuilt via docs.CopySeedUpdate for scrubbed/remapped documents",
		NoEventIDCols: map[string]string{"version": "the version of one update in the document room's own log (ygo's versioned persistence)"},
	},
	"doc_snapshots": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		MetaTextCols:  []string{"name", "state"},
		PKCols:        []string{"artifact_id", "name"},
		Why:           "Yjs snapshots deleted for scrubbed/remapped documents",
		NoEventIDCols: map[string]string{"version": "the version of the document room's own update log the snapshot was taken at"},
	},
	"doc_checkpoints": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		MetaTextCols:  []string{"state"},
		PKCols:        []string{"artifact_id"},
		Why:           "Yjs checkpoints deleted for scrubbed/remapped documents",
		NoEventIDCols: map[string]string{"ceiling": "the version of the document room's own update log the checkpoint folds the updates through"},
	},
	"doc_ask_block_authors": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id"},
		MetaTextCols: []string{"actor"},
	},
	"decision_keeps": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id"},
		MetaTextCols: []string{"text_sha256", "kept_by"},
		PKCols:       []string{"artifact_id", "block_id"},
	},
	"document_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id", "node_id", "node_address", "parent_block_id"},
		TextCols:     []string{"excerpt"},
		MetaTextCols: []string{"type", "text_sha256", "node_kind"},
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
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		IDCols:   []string{"block_id"},
		TextCols: []string{"text"},
		PKCols:   []string{"artifact_id", "block_id", "version"},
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
		EventIDCols:  []string{"source_seq"},
		MetaTextCols: []string{"to_kind", "kind", "to_types", "node_kind"},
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
		Table:    copyRuleReplicate,
		UUIDCols: []string{"comment_id"},
		IDCols:   []string{"block_id"},
		TextCols: []string{"text"},
		PKCols:   []string{"comment_id", "block_id", "revision"},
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
		EventIDCols:  []string{"source_seq"},
		MetaTextCols: []string{"to_kind", "kind"},
		PKCols:       []string{"comment_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"comment_deliveries": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id", "reply_id"},
		IDCols:       []string{"target", "session_id", "envelope_id"},
		TextCols:     []string{"error", "resolve_error"},
		MetaTextCols: []string{"delivery", "state", "requested_by"},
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
		Table:       copyRuleReplicate,
		UUIDCols:    []string{"comment_id"},
		EventIDCols: []string{"event_id"},
		IDCols:      []string{"destination", "session_id", "target"},
		PKCols:      []string{"comment_id", "destination"},
	},
	"comment_mentions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		IDCols:       []string{"target", "resolved_session_id"},
		MetaTextCols: []string{"delivery"},
		PKCols:       []string{"comment_id", "target"},
	},
	"comment_thread_follows": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"comment_id"},
		IDCols:   []string{"session_id"},
		PKCols:   []string{"comment_id", "session_id"},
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
		Table:    copyRuleReplicate,
		UUIDCols: []string{"ask_id"},
		IDCols:   []string{"block_id"},
		TextCols: []string{"text"},
		PKCols:   []string{"ask_id", "block_id", "revision"},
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
		EventIDCols:  []string{"source_seq"},
		MetaTextCols: []string{"to_kind", "kind"},
		PKCols:       []string{"ask_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"ask_followers": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		IDCols:       []string{"session_id", "node_address"},
		MetaTextCols: []string{"node_kind"},
		PKCols:       []string{"ask_id", "session_id"},
	},
	// A browser's direct Send keeps its Idempotency-Key in message_send_request_keys, beside the
	// message (its rule, below), no longer in a column of messages.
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
		EventIDCols:  []string{"source_seq"},
		MetaTextCols: []string{"to_kind", "kind"},
		PKCols:       []string{"message_id", "block_id", "to_kind", "to_id", "kind"},
	},
	"message_deliveries": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id", "reply_id"},
		IDCols:       []string{"session_id", "envelope_id"},
		TextCols:     []string{"error"},
		MetaTextCols: []string{"delivery", "state", "requested_by", "accepted_as", "urgency", "connected_only", "command_outcome"},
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
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id", "message_id"},
		TextCols:     []string{"body"},
		MetaTextCols: []string{"edited_by"},
		PKCols:       []string{"id"},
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
		IDCols:       []string{"step_session"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
		NoEventIDCols: map[string]string{"check_states_serial": "the issue's check_state_serials.serial when the handoff was written, a count of its check.state_changed events"},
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
		PKCols:       []string{"event_id"},
	},
	"check_results": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key", "check_issue_key"},
		UUIDCols:     []string{"id", "check_artifact_id"},
		IDCols:       []string{"check_block_id", "session"},
		TextCols:     []string{"run", "observed", "negative_control", "screenshots", "check_subject", "check_program"},
		RepoCols:     []string{"commit_repo"},
		MetaTextCols: []string{"check_sha256", "role", "surface", "commit_sha", "verdict", "actor"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key in (t.issue_key, t.check_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.issue_key, t.check_issue_key) and gn.visibility = 'author')
		)`,
		NoEventIDCols: map[string]string{"event_seq": "the seq of the result.recorded event on the check's issue (events.seq), which each replica's events keep as their source's"},
	},
	"check_result_retractions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"result_id"},
		IDCols:       []string{"session"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"actor"},
		PKCols:       []string{"result_id"},
		PrivateScrubWhere: `exists (
			select 1 from check_results cr join issues i on i.key = cr.issue_key
			where cr.id = t.result_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')
			)
		)`,
		NoEventIDCols: map[string]string{"event_seq": "the seq of the retraction's event on the check's issue (events.seq), which each replica's events keep as their source's"},
	},
	"spec_check_results": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		UUIDCols:      []string{"id"},
		IDCols:        []string{"check_id", "session"},
		TextCols:      []string{"job", "leg", "attestation"},
		RepoCols:      []string{"repository"},
		MetaTextCols:  []string{"commit_sha", "procedure_digest", "verdict"},
		PKCols:        []string{"id"},
		NoEventIDCols: map[string]string{
			"check_run_id": "GitHub's id of the check run the result was read from",
			"run_id":       "GitHub's id of the workflow run the result was read from",
		},
	},
	"spec_check_run_reads": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"workflow_path", "reason"},
		RepoCols:      []string{"repository"},
		MetaTextCols:  []string{"event", "head_sha", "outcome", "reason_code"},
		PKCols:        []string{"repository", "run_id", "attempt"},
		Why:           "Dispatch's record of each CI-results run attempt it read (specresults/reads.go), keyed by the run, so the copy keeps it once: a replica runs no CI of its own; a private project's repository, workflow path and refusal text scrubbed",
	},
	"refs": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"from_id", "to_id", "excerpt_block_id"},
		EventIDCols:  []string{"source_seq"},
		TextCols:     []string{"excerpt_text"},
		MetaTextCols: []string{"from_kind", "to_kind", "kind"},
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
		Table:             copyRuleReplicate,
		ProjectKeyCol:     "project_key",
		KeyCols:           []string{"project_key"},
		IDCols:            []string{"id"},
		EventIDCols:       []string{"source_event"},
		TextCols:          []string{"attributes"},
		MetaTextCols:      []string{"kind", "supertag", "visibility", "state", "made_by", "parties"},
		PKCols:            []string{"kind", "id"},
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or t.visibility = 'author')`,
	},
	"graph_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id"},
		EventIDCols:   []string{"source_event", "legacy_source_seq"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind", "who"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "graph_nodes",
	},
	"priority_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id"},
		EventIDCols:   []string{"source_event"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind", "who"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "priority_nodes",
	},
	"embeddings": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id"},
		VectorCols:    []string{"embedding"},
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
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"commit", "files"},
		PKCols:        []string{"id"},
		Why:           "a project's architecture snapshots, unique by project and commit, which a replica inside the same project cannot hold twice; kept once and read by the architecture routes; a private project's text is replaced",
	},
	"components": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id", "parent"},
		TextCols:      []string{"title", "prose", "paths"},
		PKCols:        []string{"project_key", "id"},
		Why:           "a project's architecture components, keyed by project and component id, which a replica inside the same project cannot hold twice; kept once; a private project's text is replaced",
	},
	"component_depends": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"from_id", "to_id"},
		PKCols:        []string{"project_key", "from_id", "to_id"},
		Why:           "dependencies between a project's components, kept once with them",
	},
	"component_facts": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id"},
		MetaTextCols:  []string{"digest"},
		PKCols:        []string{"project_key", "id"},
		Why:           "facts of a project's components, kept once with them",
	},
	"session_titles": {
		Table:    copyRuleReplicate,
		IDCols:   []string{"session_id"},
		TextCols: []string{"title"},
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
	},
	"user_agent_pin": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_read": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_reply_read": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"reply_id"},
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "reply_id"},
	},
	"user_agent_state": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "session_id"},
	},
	"user_agent_thread_dismissed": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "message_id"},
	},
	"user_ask_snooze": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "ask_id"},
	},
	"user_document_reads": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"login"},
		PKCols:       []string{"login", "artifact_id"},
	},
	"user_issue_state": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		MetaTextCols:  []string{"login", "dismissed"},
		PKCols:        []string{"login", "issue_key"},
		NoEventIDCols: map[string]string{"seq": "the row's own write counter, the precondition of the viewer's next write (api/state.go)"},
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
	"issue_facts": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"project_key", "issue_key", "root_key"},
		MetaTextCols:  []string{"hours_by_phase", "waiting_reason", "bars", "idle_by_role", "growth", "written_build"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"project_key", "issue_key"},
		NoEventIDCols: map[string]string{
			"plan_tuples": "how many workflow tuples the issue's plans held when the row was computed, a count",
			"run_tuples":  "how many workflow tuples the issue's runs held when the row was computed, a count",
		},
	},
	"issue_filings": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"project_key", "issue_key", "filer_issue", "root_key"},
		MetaTextCols:  []string{"filer_role", "filer_phase", "class", "written_build"},
		PKCols:        []string{"issue_key"},
	},
	// The project's admission block is observed under legion.AdmissionKey, which names no issue:
	// the copy keeps the project once, so it keeps that block once too, where a replica of it
	// would repeat each (project, issue_key, field, observed_at) that legion_observations_point
	// holds unique.
	"legion_observations": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		TextCols:      []string{"value"},
		MetaTextCols:  []string{"field"},
		PKCols:        []string{"id"},
		ReplicaWhere:  `loadtest_copy.key(t."issue_key", $1) <> t."issue_key"`,
	},

	// -------------------------------------------------------------------------
	// Tables a later merge of main added
	// -------------------------------------------------------------------------
	// send_request_key is the Idempotency-Key a browser's direct Send carried, a client token of
	// contracts.IdempotencyKeyPattern rather than text a person wrote, which the server returns to
	// the message's author alone and by which it looks no message up. A replica keeps its source's,
	// as the column of messages it replaced kept it; a retry of the key reads request_keys' row,
	// which the copy empties (its omit rule).
	"message_send_request_keys": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		MetaTextCols: []string{"send_request_key"},
		PKCols:       []string{"message_id"},
	},
	"artifact_deletions": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		MetaTextCols:  []string{"deleted_by"},
		PKCols:        []string{"artifact_id"},
		Why:           "a document's deletion, keyed by the document, which each replica of the document holds as its source does",
		NoEventIDCols: map[string]string{"delete_count": "how many times the document was deleted, a count"},
	},
	// The comment lists' deferred watermark triggers write a mark of each comment they raise a list
	// for, at its write's commit, as they write comment_watermarks (above); its guard refuses every
	// other write. The copy writes each replica's comments with triggers on, so the triggers mark the
	// replica's comments, and the copy writes none of these rows itself.
	"comment_list_marks": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id", "comment_id"},
		KeptBy:        "comments_watermark, comment_mentions_watermark, comment_deliveries_watermark",
		NoEventIDCols: map[string]string{"seq": "the comment list's watermark (comment_watermarks.seq) the comment's newest write raised it to"},
	},
	// session names the clone's session, as issue_sessions keeps it (its comment, above): the
	// replica's events name the clone's sessions.
	"issue_role_session_holders": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		MetaTextCols: []string{"role", "session", "claim"},
	},
	"merge_bot_groups": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's groups by repo, read by the merge bot; a replica holds no pull request of its own",
	},
	"merge_bot_judgements": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's judgement counter by repo",
	},
	"merge_bot_outcome_claims": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's outcome claims by repo",
	},
	"merge_bot_outcomes": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's outcomes by repo, number and head",
	},
	"merge_bot_queue_reads": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's reads of each repo's merge queue",
	},
	"merge_bot_run_causes": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's record of why each workflow run of a repo ran",
	},
	"merge_window_queues": {
		Table: copyRuleGlobal,
		Why:   "the merge window's read of each repo's merge queue, read by the merge window",
	},
	"pull_request_deploys": {
		Table: copyRuleGlobal,
		Why:   "the deploys of each pull request by repo and number, which a replica cannot hold twice",
	},
	"project_rank_orders": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		MetaTextCols:  []string{"rank_order"},
		Why:           "each project's rank order setting, kept once per project as projects is",
	},
	"priority_members_order_fill": {
		Table: copyRuleGlobal,
		Why:   "the priority members' order fill's one cursor row, kept so the copy's server finds the fill as the clone left it",
	},
	"word_records_cursor": {
		Table: copyRuleGlobal,
		Why:   "the word records' one event cursor, kept so the copy's server resumes where the clone's stopped",
	},
	"applied_deliveries": {
		Table: copyRuleOmit,
		Why:   "request keys: the webhook deliveries whose effects Dispatch applied; the copy receives no production delivery",
	},
	"event_write_ids": {
		Table: copyRuleOmit,
		Why:   "request keys: the write id of each committed write; the copy's writes make their own",
	},
	"artifact_retirements": {
		Table: copyRuleOmit,
		Why:   "the retirement worker's record of the room updates and versions it retired of each document; the copy reseeds the rooms it remaps (docs.CopySeedUpdate), so a clone row would name updates those rooms do not hold, and the worker records the copy's own",
	},
	"artifact_version_counts": {
		Table: copyRuleOmit,
		Why: "each document's kept count of its versions (migration 20261203071000), which artifact_versions' " +
			"triggers (20261203071001) keep; emptied by the copy after the multiply and rebuilt, one row per " +
			"artifact of the multiplied tables, by the server's boot fill (store.FillVersionCounts) before it " +
			"listens. A reader counts an artifact that has no row with count(*) (model.KeptVersionCount), so " +
			"no answer moves while the table is empty. A replicated row would collide with the row that each " +
			"replica's first version write stores through those triggers",
	},
	"ask_rewrites": {
		Table: copyRuleOmit,
		Why:   "a model's rewrite runs of asks, with the asks' original text; the copy calls no model, and its asks keep the text the runs left",
	},
	"definitions": {
		Table: copyRuleOmit,
		Why:   "the word definitions a model wrote for a person, with the words and the model's calls; the copy calls no model and carries no person's model text",
	},
	"word_questions": {
		Table: copyRuleOmit,
		Why:   "a queue of model calls about the words of written text; the copy calls no model",
	},
	"writing_check_events": {
		Table: copyRuleOmit,
		Why:   "the writing check's audit log of the writes it judged; no read of the replay reads it",
	},
	"kept_delivery_expiries": {
		Table: copyRuleOmit,
		Why:   "process records of the deliveries production's bus kept past their expiry",
	},
	"merge_group_cancel_calls": {
		Table: copyRuleOmit,
		Why:   "the merge-group cancel's queue of GitHub cancels to make, with their leases; the copy makes no cancel of production's runs",
	},
	"merge_group_cancel_events": {
		Table: copyRuleOmit,
		Why:   "the merge-group cancel's queue of merge-group events to act on, with their claims; the copy acts on none of production's",
	},
	"refs_decisions_forms_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of the decisions' reference forms; the copy carries every refs row, and its own writes fill it again",
	},
	"refs_decisions_forms_seed_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of the decisions' reference forms to seed; the copy carries every refs row, and its own writes fill it again",
	},
	"refs_result_forms_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of the results' reference forms; the copy carries every refs row, and its own writes fill it again",
	},
	"refs_store_forms_owed": {
		Table: copyRuleOmit,
		Why:   "backfill queue of the stored texts' reference forms; the copy carries every refs row, and its own writes fill it again",
	},
	"search_text_versions_spec": {
		Table: copyRuleOmit,
		Why:   "the keyword fill's record of the spec vector each indexed spec holds; the copy resets the keyword fill (search_text_versions_fill), which writes it again",
	},
	"server_process_excerpts_owed_by_document": {
		Table: copyRuleOmit,
		Why:   "process rows: which live server processes owe excerpts by document",
	},
	"server_process_keyword_spec_vectors": {
		Table: copyRuleOmit,
		Why:   "process rows: the keyword spec vectors of each live server process",
	},
	"server_process_mergeable_barriers": {
		Table: copyRuleOmit,
		Why:   "process rows: each live server process's mergeable-read barrier",
	},
	"text_tree_builds": {
		Table: copyRuleOmit,
		Why:   "process rows: each server build's text tree rebuild; the copy empties text_trees (its cache rule), which its own builds rebuild",
	},
	"answer_agreements": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		EventIDCols:  []string{"answer_event_id"},
		IDCols:       []string{"session"},
		MetaTextCols: []string{"login", "token_id"},
		PKCols:       []string{"login", "answer_event_id"},
		Why:          "a person's mark on an answer of an ask, named by the answer's ask.answered event; each replica of the ask holds its own answer event, so each holds its own mark",
	},
	"browser_principals": {
		Table: copyRuleOmit,
		Why:   "credentials: the browser sign-in binding of each address, whose run every principal cookie carries; the copy signs in by header identity and carries no production sign-in",
	},
	"check_state_serials": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		PKCols:        []string{"issue_key"},
		Why:           "each issue's count of check.state_changed events; a replica holds its source issue's events, so it holds its count",
		NoEventIDCols: map[string]string{"serial": "how many check.state_changed events the issue holds, the serial the newest carries, a count"},
	},
	"check_state_sets": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"check_artifact_id"},
		IDCols:        []string{"checks"},
		MetaTextCols:  []string{"head_sha"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"issue_key", "repo", "head_sha"},
		Why:           "the checks and pull requests the last check.state_changed event named at each head of an issue; the settler compares its next states with them, so each replica keeps its source issue's",
		NoEventIDCols: map[string]string{"event_seq": "the seq of the check.state_changed event that carried the set on its issue (events.seq), 0 for none, which each replica's events keep as their source's"},
	},
	"check_states": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"check_artifact_id"},
		IDCols:        []string{"check_block_id"},
		MetaTextCols:  []string{"head_sha", "state", "reason", "roles", "ci_case"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"issue_key", "repo", "head_sha", "check_block_id"},
		Why:           "the state the settler last published for each check of an issue at each head; each replica keeps its source issue's, as it keeps the event that published it",
		NoEventIDCols: map[string]string{"event_seq": "the seq of the check.state_changed event that carried the state on its issue (events.seq), 0 for none, which each replica's events keep as their source's"},
	},
	"check_states_owed": {
		Table: copyRuleOmit,
		Why:   "the check-state settler's queue of marks; the copy writes with its triggers on, so check_states_owe marks each replica's issues again",
	},
	"ci_merged_head_runs": {
		Table: copyRuleGlobal,
		Why:   "the CI runs of each merged pull request's final head, by repo and head; a replica holds no pull request of its own",
	},
	"delivery_rank_issue_revisions": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		PKCols:        []string{"issue_key"},
		Why:           "each issue's delivery-rank input revision, which the load's rank reads key on; each replica starts at its source issue's",
		NoEventIDCols: map[string]string{"revision": "the revision of the issue's delivery-rank inputs, a counter of its own"},
	},
	"delivery_rank_project_revisions": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		Why:           "each project's delivery-rank input revision, kept once per project as projects is",
	},
	"doc_guarded_ranges": {
		Table: copyRuleGlobal,
		Why:   "the held-back clock ranges of a clone document's stored room updates, kept for that room; a replica's room starts from its own seed and holds none",
	},
	"doc_refused_clients": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"cause"},
		Why:          "the Yjs clients a clone document's room refused, kept for that room; a replica's room starts from its own seed and refused none",
	},
	"github_connections": {
		Table: copyRuleOmit,
		Why:   "credentials: each person's GitHub connection with its sealed tokens; the copy carries no production credential",
	},
	"github_pending_links": {
		Table: copyRuleOmit,
		Why:   "credentials: the nonces of GitHub links people started; the copy carries none",
	},
	"github_read_claims": {
		Table: copyRuleOmit,
		Why:   "leases of live server processes on GitHub snippet reads",
	},
	"github_reader_proofs": {
		Table: copyRuleOmit,
		Why:   "the proofs that production's GitHub connections may read a repository; the copy omits those connections (github_connections)",
	},
	"github_repository_generations": {
		Table: copyRuleGlobal,
		Why:   "each GitHub repository's generation, by repository; a replica holds no repository of its own",
	},
	"github_repository_visibility": {
		Table: copyRuleGlobal,
		Why:   "each GitHub repository's visibility as last validated, by repository; a replica holds no repository of its own",
	},
	"github_snippet_files": {
		Table: copyRuleOmit,
		Why:   "a cache of repository files read through production's GitHub connections; the copy's server reads its own GitHub again on a miss",
	},
	"github_snippet_refs": {
		Table: copyRuleOmit,
		Why:   "a cache of the blobs repository paths resolved to through production's GitHub connections; the copy's server resolves them through its own GitHub again",
	},
	"issue_task_progress_rules": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		MetaTextCols: []string{"rule"},
		PKCols:       []string{"issue_key"},
		Why:          "the version and rule each issue's stored task count was read by; a replica holds its source issue's count and primary document versions, so it holds the row that marks the count current",
	},
	"meaning_vectors": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id", "owner_id"},
		MetaTextCols:  []string{"kind", "author_kind", "model"},
		PKCols:        []string{"project_key", "kind", "id"},
		KeptBy:        "meaning_vectors_insert",
	},
	"meaning_vectors_default": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"id", "owner_id"},
		MetaTextCols:  []string{"kind", "author_kind", "model"},
		PKCols:        []string{"project_key", "kind", "id"},
		KeptBy:        "meaning_vectors_insert",
		Why:           "the default partition of meaning_vectors, which the trigger's insert into meaning_vectors fills for a project with no partition of its own",
	},
	"meaning_vectors_fill": {
		Table: copyRuleGlobal,
		Why:   "the meaning-vector fill's single progress row; kept as the clone holds it, because truncating it removes the row the fill reads, and every replica's vectors come from the embeddings triggers as the copy writes them",
	},
	"meaning_vectors_owner_repairs": {
		Table: copyRuleOmit,
		Why:   "a queue of meaning-vector owners to repair; the copy's writes, with the triggers on, queue the copy's own",
	},
	"merge_bot_staging_cancels": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's cancels of each staging's runs, by repo; a replica holds no pull request of its own",
	},
	"merge_bot_staging_claims": {
		Table: copyRuleOmit,
		Why:   "the pacing claim of the live server process that stages a repo's pull requests",
	},
	"merge_bot_staging_left": {
		Table:        copyRuleGlobal,
		IssueKeyCol:  "issue_key",
		PKCols:       []string{"repo", "staging", "number"},
		TextCols:     []string{"log"},
		MetaTextCols: []string{"reason"},
		IDCols:       []string{"head", "test"},
		RepoCols:     []string{"repo"},
		Why: "the pull requests the merge bot left out of each staging, by repo; a replica holds no pull request of its own. " +
			"log is the first stderr line of the failed build a departure names, which can quote a private repository's code",
	},
	"merge_bot_staging_prefixes": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's index of each staging's prefixes, by repo, which goes with merge_bot_stagings",
	},
	"merge_bot_staging_pushes": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's pushes of each staging's refs, by repo; a replica holds no pull request of its own",
	},
	"merge_bot_stagings": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's stagings of each repo's pull requests; a replica holds no pull request of its own",
	},
	"merge_bot_merges": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's merges of each staging, by repo, which goes with merge_bot_stagings; a replica holds no pull request of its own",
	},
	"merge_bot_runner_event_failures": {
		Table: copyRuleOmit,
		Why:   "the failed applies of the runner-event message production's durable holds in flight, counted per durable (mergebotstore/runner_events.go); the copy's NATS holds no message of production's",
	},
	"merge_bot_runner_event_positions": {
		Table: copyRuleOmit,
		Why:   "stream positions: each runner-event durable's sequence in a stream of production's NATS, named by that stream's identity (mergebotstore/runner_events.go); the copy's NATS holds none of production's streams",
	},
	"merge_bot_runner_events": {
		Table: copyRuleOmit,
		Why:   "request keys: the run and event of each of production's runner events whose effects Dispatch applied; the copy receives no production runner event",
	},
	"merge_bot_runner_events_parked": {
		Table: copyRuleOmit,
		Why:   "production's runner-event messages whose apply failed, each with its subject, its payload as production's bus carried it and its last error; the copy replays no message of production's, and a payload is production's data",
	},
	"merge_bot_tells": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's record of each pull request it told about a staging, by repo",
	},
	"merge_bot_tree_checks": {
		Table: copyRuleGlobal,
		Why:   "the merge bot's tree checks of each repo's heads; a replica holds no pull request of its own",
	},
	"merge_bot_tree_claims": {
		Table: copyRuleOmit,
		Why:   "the pacing claim of the live server process that checks a repo's trees",
	},
	"merge_group_cancel_runs": {
		Table: copyRuleOmit,
		Why:   "the merge-group cancel's record of production's merge queue runs it chooses cancels from; the copy cancels none of production's runs",
	},
	"pull_request_former_heads": {
		Table:    copyRuleGlobal,
		IDCols:   []string{"head_sha"},
		RepoCols: []string{"repo"},
		Why:      "the former heads of each open pull request, by repo and number, which goes with pull_request_heads; a replica holds no pull request of its own",
	},
	"server_process_rank_lock_order": {
		Table: copyRuleOmit,
		Why:   "process rows: each live server process's rank lock order",
	},
	"server_process_version_forms": {
		Table: copyRuleOmit,
		Why:   "process rows: the highest version form each live server process reads (processes.VersionForms)",
	},
	// The ask's kept inbound count (migration 20261221015400). The tables' guards refuse a TRUNCATE
	// but the worker's, and the copy empties an omit table by a TRUNCATE as that worker
	// (truncateNonKeptTables): the copy's server then counts every ask again, from rows the copy
	// has scrubbed.
	"backlink_count_epochs": {
		Table: copyRuleGlobal,
		Why: "the kept backlink counts' one epoch row, which only its migration inserts and only the worker raises; the " +
			"storage identity (store.StorageIdentity) reads it, and its guard refuses any other write",
	},
	"backlink_counts": {
		Table: copyRuleOmit,
		Why: "each ask's kept inbound count, under a storage identity the copy's is not, so no read would take one as exact; " +
			"each names the authors of the nodes reserved for them that count, a private project's among them",
	},
	"backlink_marks": {
		Table: copyRuleOmit,
		Why: "the asks a write marked for the kept counts' worker to count again, which it counts on the copy anyway, as it " +
			"counts every ask under the copy's storage identity",
	},
	"backlink_pending": {
		Table: copyRuleOmit,
		Why: "the changes whose asks the kept counts' worker finds after their commit, named by the ids of their rows: the " +
			"scrub's own writes queue the old ids of the private rows they rewrite, and the worker counts every ask on the " +
			"copy anyway, under the copy's storage identity; only the migrations' 'everything' markers stay " +
			"(truncateNonKeptTables), since no writer makes them again",
	},
}
