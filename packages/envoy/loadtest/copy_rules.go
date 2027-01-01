package main

type copyRuleKind string

const (
	copyRuleReplicate copyRuleKind = "replicate"
	copyRuleGlobal    copyRuleKind = "global"
	copyRuleCache     copyRuleKind = "cache"
	copyRuleOmit      copyRuleKind = "omit"
	copyRuleOwed      copyRuleKind = "owed"
)

const copyOwedWhy = "; an owed queue: the copy saves its rows before its first write (saveOwedQueues) and, once multiplied, holds exactly those " +
	"rows and one for each replica of each source, by the replica's id, and none of the rows its own scrub and replica writes owe through the triggers " +
	"(restoreOwedQueues), so the copy owes production's backlog at the multiple"

const copyCheckActorWhy = "the server's record of one check of a write; actor_kind and actor_id name the write's writer, a session's id where actor_kind is session, " +
	"which a replica keeps through ids as its source holds it: no other column of the row names a session and no read joins actor_id to one"

const (
	copySessionReplicaWhere = `loadtest_copy.ses(t."session_id", $1) <> t."session_id"`
	copySessionReplicaWhy   = "a session's rows, which each replica holds under its own session id; a Legion daemon's legion-daemon:<P> is the " +
		"one id every replica names as its source does (loadtest_copy.ses), and the table has no key to fold a replica's row into its source's, so the daemon's rows stay once"
)

type copyTableRule struct {
	Table             copyRuleKind
	ProjectKeyCol     string
	IssueKeyCol       string
	KeyCols           []string
	UUIDCols          []string
	IDCols            []string
	ActorCols         []string
	TopicCols         []string
	TargetCols        []string
	EventIDCols       []string
	EventBoundaryCols []string
	NoEventIDCols     map[string]string
	TextCols          []string
	KeptJSONFields    map[string]copyKeptField
	MetaTextCols      []string
	KeptCols          map[string]copyKeptField
	RepoCols          []string
	ValueTuplesOf     string
	VectorCols        []string
	ReplicaWhere      string
	PrivateScrubWhere string
	PKCols            []string
	Why               string
	KeptBy            string
	FromSource        bool
	OwnTimes          bool
	// DroppedBy is the migration that drops the table, which an older server the copy supports still holds.
	DroppedBy string
}

// replicated says that the copy writes a table's replicas from its source rows, whether or not a
// trigger keeps the table on a server (FromSource).
func (rule copyTableRule) replicated() bool {
	return rule.Table == copyRuleReplicate && (rule.KeptBy == "" || rule.FromSource)
}

type copyKeptField struct {
	Why       string
	Values    []string
	MediaType bool
}

var (
	copyPhaseKept = copyKeptField{Why: "a handoff's phase, one of the handoff words the Legion daemon writes (legion/metrics' handoffPhase); the handoff route takes any slug (contracts.HandoffPhasePattern), so another phase is its writer's word, read as one made-up word wherever it stands", Values: copyHandoffPhases}
	copyRoleKept  = copyKeptField{Why: "a step's or a claim's role, one of the Legion daemon's roles (legionclaim.Roles), the owner's acceptance or a document's role; a plan or a result names any slug of at most 32 characters, so another role is its writer's word, read as one made-up word wherever it stands", Values: copyRoles}
)

var copyLegionKeptFields = map[string]copyKeptField{
	"kind":  {Why: "a wait's kind (legion.ParseWait)"},
	"role":  copyRoleKept,
	"state": {Why: "a claim's state (legion.Claim)"},
}

var copyPayloadEventIDKeys = []string{
	"Event", "EventID", "LegacySourceSeq", "PublicationSeq", "SourceEvent",
	"acknowledged_event_id", "answer_event_id", "deadline_event_id", "event", "event_id", "event_ids", "events", "last_event_id", "newest_event_id",
	"opened_event_id", "request_event_id", "source_seq", "text_changed_event", "version_event_id",
}

var copyRules = map[string]copyTableRule{
	"schema_migrations": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"name"},
		IDCols:       []string{"checksum", "applied_checksum"},
		Why:          "migration version ledger, kept once",
	},
	"index_build_declarations": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"schema", "table_name", "index_name"},
		PKCols:       []string{"schema", "index_name"},
		Why:          "the indexes that a release declared (store.DeclaredIndexes), kept once; whether one is built stands in pg_index",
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
		Table:        copyRuleGlobal,
		IDCols:       []string{"email", "sub", "refresh_token"},
		MetaTextCols: []string{"member_kind", "name"},
		Why: "registered people accounts, shared once across replicas; the copy forgets each person's sealed sign-in refresh token and its " +
			"confirmation (forgetProductionSignIns), so no production credential reaches the copy, and each person a run names signs in " +
			"again through the run's own issuer, which writes the token that run's confirmations read",
	},
	"access_groups": {
		Table:  copyRuleGlobal,
		IDCols: []string{"name", "owner"},
		Why:    "access control groups, shared once across replicas",
	},
	"access_group_members": {
		Table:  copyRuleGlobal,
		IDCols: []string{"group_name", "person"},
		Why:    "access control group memberships, shared once across replicas",
	},
	"project_access": {
		Table:         copyRuleGlobal,
		MetaTextCols:  []string{"principal_kind", "added_by"},
		IDCols:        []string{"principal"},
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		Why:           "project ACL memberships, shared once per project (probe projects add their own rows in step 6)",
	},
	"project_privacy_preparations": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		MetaTextCols:  []string{"state", "asked_by"},
		PKCols:        []string{"project_key", "revision"},
		Why: "each privacy preparation of a project at its revision (migration 20261223085841), which the " +
			"privacy-state routes read (api/project_privacy_state.go); kept once with the projects it is " +
			"keyed by (decision 3), as project_access is; asked_by is the login that asked",
	},
	"project_privacy_acks": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		MetaTextCols:  []string{"store", "held"},
		PKCols:        []string{"project_key", "revision", "store"},
		Why: "each privacy store's acknowledgement of a project's privacy preparation (migration " +
			"20261223085841), keyed by that preparation; kept once with project_privacy_preparations; " +
			"store names a store of DISPATCH_PRIVACY_STORES (cmd/dispatch/service_subjects.go) and held is held or none",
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
		Table:        copyRuleGlobal,
		RepoCols:     []string{"deploy_repo", "excluded_repos"},
		IDCols:       []string{"population_authors"},
		MetaTextCols: []string{"deploy_workflow_path", "pr_checks_workflow_path", "last_error", "updated_by", "staging_e2e_job_name", "staging_apply_job_name", "pr_checks_rollup_job_name", "production_job_names", "production_apply_step_name"},
		Why: "singleton deployment delivery settings; the two workflow paths are files of the deploy repository, and the merges driver sends the deploy path that it reads from the copy " +
			"(deliverySettingsOf), so the server still finds its workflow by a replaced one" + copyPathsWhy,
	},
	"new_issue_settings": {
		Table:        copyRuleGlobal,
		IDCols:       []string{"session"},
		MetaTextCols: []string{"label", "updated_by"},
		Why:          "singleton deployment setting: the search bar's new-issue label and session",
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
		MetaTextCols:  []string{"created_by", "failed_tree_kind", "failed_tree_build"},
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		TextCols:      []string{"branch", "last_commit", "last_error", "last_tree_sha", "failed_tree_sha"},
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
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"name", "created_by", "updated_by"},
		Why:          "shared delivery session group definitions",
	},
	"delivery_session_group_members": {
		Table:  copyRuleGlobal,
		IDCols: []string{"session_id"},
		Why:    "shared delivery session group memberships",
	},
	"deploys": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo", "url"},
		IDCols:       []string{"commit_sha", "image_digest", "config_fingerprint", "record_key", "archive_digest"},
		KeyCols:      []string{"fan_out_cursor"},
		MetaTextCols: []string{"program", "source", "recorded_by", "order_outcome"},
		Why:          "global deployment log entries",
	},
	"broadcasts": {
		Table:        copyRuleGlobal,
		TextCols:     []string{"body"},
		MetaTextCols: []string{"author", "delivery"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from messages m where m.broadcast_id = t.id and ` + hiddenMessageWhere("m") + `)
			and not exists (select 1 from messages m where m.broadcast_id = t.id and m.deleted_at is null and not ` + hiddenMessageWhere("m") + `)
		)`,
		Why: "global broadcast records referenced by messages.broadcast_id; one is private when a copy of it is hidden and no visible copy stands, a deleted " +
			"copy not being one that stands: beside a visible copy its author and words are public in that copy's row. No column names or counts a recipient, " +
			"and no event records a broadcast but each copy's own message.created. The copy still shows, where production does not, that a visible copy belongs " +
			"to a broadcast with a hidden one",
	},
	"priority_nodes": {
		Table:        copyRuleGlobal,
		IDCols:       []string{"id"},
		MetaTextCols: []string{"kind", "supertag", "visibility", "state", "attributes", "made_by"},
		Why:          "priorities are fixed per deployment rather than multiplied (cmd/dispatch-seed/sizes.go)",
	},
	"workflow_nodes": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id"},
		IDCols:       []string{"attributes", "plan_cancellation_answers"},
		ActorCols:    []string{"made_by"},
		MetaTextCols: []string{"kind", "supertag", "visibility", "state"},
		EventIDCols:  []string{"source_event"},
		PKCols:       []string{"kind", "id"},
		ReplicaWhere: copyWorkflowReplicaWhere("t.kind", "t.id"),
		KeptJSONFields: map[string]copyKeptField{
			"role": copyRoleKept,
		},
		Why: "each issue's plans, step runs and attestations belong to that issue's replica; nodes with no asserted part_of relation to a copied issue stay once",
	},
	"workflow_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id"},
		ActorCols:     []string{"who"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind"},
		EventIDCols:   []string{"source_event"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "workflow_nodes",
		ReplicaWhere:  copyWorkflowReplicaWhere("t.from_kind", "t.from_id"),
		Why:           "the complete tuple history of each replicated workflow node, with its issue and identifiers remapped consistently; tuples of global nodes stay once",
	},
	"workflow_run_launches": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"run_id", "binding_id", "task"},
		IDCols:       []string{"session", "agent_key", "review_base", "placement", "scope_end", "review_comparison"},
		MetaTextCols: []string{"kind", "execution_model", "end_result"},
		PKCols:       []string{"issue_key", "run_id", "launch"},
		NoEventIDCols: map[string]string{
			"launch":             "the run's launch number, counted within the run",
			"place":              "the launched task's place in its plan",
			"start_no":           "the step's start number, counted within its task",
			"readiness_revision": "the readiness revision of its task's slot that a task's launch was confirmed at, a count",
		},
		EventBoundaryCols: []string{
			"team_lifecycle_event_id",
		},
		Why: "each issue's workflow run launches belong to that issue's replica, with the run's and the binding's ids remapped as the workflow nodes' are",
	},
	"workflow_launch_task_texts": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"run_id", "plan_id"},
		TextCols:    []string{"text"},
		PKCols:      []string{"issue_key", "run_id", "launch"},
		NoEventIDCols: map[string]string{
			"plan_version": "the version of the plan's document that the text was written from, 0 for a plan with no document",
		},
		Why: "the task's text that each launch was given, by the launch it belongs to; it holds a plan's words, and the launch's binding id, which each replica's text names " +
			"as its source's",
	},
	"workflow_run_launch_seals": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"run_id"},
		PKCols:        []string{"issue_key", "run_id", "launch"},
		NoEventIDCols: map[string]string{"launch": "the sealed launch's number, counted within the run"},
		Why:           "each issue's sealed run launches belong to that issue's replica, beside its launches",
	},
	"workflow_run_reports": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "run_id", "after_receipt", "handoff_id"},
		IDCols:       []string{"commit_id", "failed_tasks", "result_pull_request", "protected_test_evidence", "tested_commit", "checks_not_passed"},
		TextCols:     []string{"summary", "rating_reason", "reason", "historical_body", "notice"},
		MetaTextCols: []string{"verdict", "state", "task_decision"},
		PKCols:       []string{"id"},
		NoEventIDCols: map[string]string{
			"return_to":               "the plan place a returned report sends its run back to",
			"rating":                  "the report's rating, from 1 to 5",
			"check_serial":            "the issue's serial (its count of check.state_changed events) that the report's decision read, a count",
			"pull_repository_id":      "GitHub's id of the reported pull request's repository",
			"pull_request_id":         "GitHub's id of the reported pull request",
			"review_check_generation": "the generation of the reviewed head's CI evidence (ci_head_evidence), a count",
		},
		Why: "each issue's run reports belong to that issue's replica, each naming its replica's launch, earlier receipt and handoff",
	},

	"text_trees": {
		Table: copyRuleCache,
		Why:   "content-keyed display tree cache with no project/issue key; emptied after the multiply, then written with the server's own fill (writeTrees) for the texts that this fill stores, those of the last 30 days, since the window would otherwise wait for its one worker",
	},
	"search_term_stats": {
		Table: copyRuleCache,
		Why: "per-project term counts of the project's stored text; the copy's search-items step counts them again " +
			"(copy_search_items.go), since the server's own rebuild of a project has a time limit that a tenfold project passes",
	},
	"search_term_totals": {
		Table: copyRuleCache,
		Why:   "per-project item totals beside search_term_stats, written by the same step",
	},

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
	"search_items_bm25_terms_fill": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind"},
		IDCols:       []string{"id"},
		Why: "the BM25 counts fill's single progress row (migration 20261218160046); " +
			"kept as the clone holds it, because truncating it removes the singleton row and leaves the " +
			"server's fill with store.ErrBM25CountsFillGone. The copy empties search_items_bm25_terms with " +
			"search_items, and search_items_bm25_terms_insert writes each long item's counts again as the " +
			"copy's search-items step writes the item's row, so a fill the clone recorded done is still " +
			"done on the copy, and one the clone left part way resumes at its cursor (store.FillBM25CountsWhen)",
	},
	"search_builtin_ranking": {
		Table: copyRuleGlobal,
		Why: "the record that a boot ranked keyword search with the built-in text search (migration 20261225134546); kept " +
			"as the clone holds it, since the copy's server reads it at boot to decide whether a missing BM25 index " +
			"makes a move to BM25 (store.SettleSearchRanking)",
	},
	"embedding_queue": {
		Table: copyRuleOmit,
		Why: "the texts that wait for a vector, private ones among them. While the trigger issues_embeddings_enqueue stands, the server's writers put each such text into " +
			"embeddings too, and the server's first count of the search upkeep writes the queue again from there (upkeep's reconcile), so the copy keeps none. It deletes the rows, " +
			"since the server refuses a truncate (truncateNonKeptTablesTx). Without that trigger the queue is the only place of these texts, and this rule would lose them: the copy " +
			"refuses such a schema (copyWaitingTextTriggers) until the rule replicates the queue",
	},
	"embeddings_rate_limit": {
		OwnTimes: true,
		Table:    copyRuleGlobal,
		Why: "the embedder's one token-bucket row (migration 0078), which only that migration inserts and " +
			"the server only updates (embedqueue.reserveTokens); kept as the clone holds it, since a " +
			"reservation that finds no row logs an error and skips the shared budget",
	},
	"refs_one_source_seed_cursor": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind"},
		Why: "the one source seed's cursor (migration 20261224033130): four rows, one a kind, which only that migration inserts and the forms duty's " +
			"seed moves (refs.SeedOneSourceBatch); kept as the clone holds them, since an emptied cursor leaves the seed no kind to read, and a cursor " +
			"moved back reads again the sources whose rows of refs_one_source_seed_owed a complete index has since cleared " +
			"(refs.settleRelayedFormsStatement), and owes them again. At a multiple above one, a replica's id does not sort beside its source's, so " +
			"no cursor of a kind stands at one place for the sources and their replicas: before the first replica, the copy runs the seed over the clone's " +
			"sources to the end of every kind (copyMultiplier.finishSeed), reading with no dashboard origin, as the run's server reads production's texts, " +
			"since its one origin is the copy's Service and no text of production links to it. The run's seed then has nothing to read, as production's has " +
			"not, and each replica owes what its source owes (refs_one_source_seed_owed)",
	},
	"suggestion_outcome_cursor": {
		Table: copyRuleGlobal,
		Why: "the suggestion outcome sweep's one cursor row (migration 0154), which only that migration " +
			"inserts and each pass reads for update (api.RunSuggestionOutcomeSweep); kept, and moved to the copy's newest " +
			"event (copySettledCursors), since the clone's would have the sweep read every replica's events as new",
	},
	"podview_metric_refreshes": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"metric"},
		Why: "the pod view's two refresh leases of its BigQuery readings, spend and turns, which only migration " +
			"20261223015205 inserts and the pod route's read joins (podview/shared_metrics.go); kept as the " +
			"clone holds them, since truncating them leaves the pod view no metric it reads or refreshes again",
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
		Table: copyRuleOwed,
		Why:   "the texts owed a re-read under the block grammar, which every write of a block id owes through its trigger and the block index reconciliation drains" + copyOwedWhy,
	},
	"block_index_event_cursors": {
		Table: copyRuleOmit,
		Why:   "process row: one server build's block-index event cursor",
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
	"duty_lease_generations": {
		Table: copyRuleOmit,
		Why: "leases: the generation of each lease or hold that fences its holder's writes (migration 20261225072844); a holder advances its " +
			"lease's row, which it makes where there is none, before its first write, and only the generation it took then is compared with the row " +
			"(duty.AdvanceGeneration, duty.BeginFenced), so no process of the copy reads one that production's holders left",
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
		Table:     copyRuleOmit,
		DroppedBy: "20261229070052_owner_lock_gate_contract",
		Why:       "one-time backfill marker of the fleet owner-lock rollout",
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
	"ci_check_suites": {
		Table: copyRuleOmit,
		Why:   "the CI record of production's check suites, by GitHub's ids, kept from production's NATS stream of GitHub's CI copies as ci_check_runs is; the copy's hub holds no such stream, so the copy keeps none",
	},
	"ci_workflow_runs": {
		Table: copyRuleOmit,
		Why:   "the CI record of production's workflow run attempts, by GitHub's ids, kept from production's NATS stream of GitHub's CI copies as ci_check_runs is; the copy's hub holds no such stream, so the copy keeps none",
	},
	"ci_workflow_jobs": {
		Table: copyRuleOmit,
		Why:   "the CI record of production's workflow jobs, by GitHub's ids, kept from production's NATS stream of GitHub's CI copies as ci_check_runs is; the copy's hub holds no such stream, so the copy keeps none",
	},
	"ci_commit_statuses": {
		Table: copyRuleOmit,
		Why:   "the CI record of production's commit statuses, by repo, head and context, kept from production's NATS stream of GitHub's CI copies as ci_check_runs is; the copy's hub holds no such stream, so the copy keeps none",
	},
	"ci_head_evidence": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: the generation of each head's evidence, which the intake advances as a batch changes the omitted CI record of the head (cievents/owed.go)",
	},
	"ci_lane_controls": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"op", "control"},
		IDCols:       []string{"id", "digest", "delivery"},
		Why: "the CI lane's activations and suspensions, whose latest row is the lane's mode; kept once as production holds it, " +
			"like the copy's other settings, so each run starts in production's mode at the dump and a run that serves the lane switches it itself",
	},
	"ci_lane_covers": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: each head a backfill read covered after an activation of ci_lane_controls, vouching for the CI record the copy omits (ci_check_runs); a run that serves the lane writes its own covers with its backfill",
	},
	"ci_lane_head_holds": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: each head held whole after an activation of ci_lane_controls by a fact of the CI record the copy omits (ci_check_runs)",
	},
	"ci_receipt_debts": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: its receipts of GitHub's deliveries, each at its position in production's NATS stream, which the loss repair reads for the copies a lost stretch of that stream held (cievents/repair_loss.go); the copy's hub does not hold that stream",
	},
	"ci_repair_outbox": {
		Table: copyRuleOmit,
		Why:   "per-process queue of the CI repair's answers from GitHub, each owed to production's NATS stream for a claim of the omitted ci_receipt_debts (cievents/repair_outbox.go)",
	},
	"github_send_allowances": {
		Table: copyRuleOmit,
		Why:   "how many requests production's processes sent to GitHub in each minute, which hold its installations to their shares (githubsend/allowances.go); the copy sends none of them",
	},
	"ci_repair_looks": {
		Table: copyRuleOmit,
		Why:   "the CI repair's memory of the commits it looked at; a commit without a row is looked at again (cievents/repair_looks.go)",
	},
	"ci_repair_passes": {
		Table: copyRuleOmit,
		Why:   "per-process state of the CI repair: the passes that sent production's GitHub a request, which hold its requests to their hourly bound (cievents/repair_passes.go)",
	},
	"ci_repair_turns": {
		Table: copyRuleOmit,
		Why:   "per-process state of the CI repair: whose turn each installation of production's GitHub App gives the next read (cievents/repair_turns.go)",
	},
	"ci_loss_recovery": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: the stretches of production's NATS stream proven lost and the loss repair's place in each (cievents/repair_loss.go), which the copy's hub does not hold",
	},
	"ci_loss_interior_scan": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the CI intake: where the loss repair's scan inside each epoch of production's NATS stream ends (cievents/repair_loss.go), which the copy's hub does not hold",
	},
	"pull_request_event_window_checks": {
		Table: copyRuleOmit,
		Why: "the merge window's check state by repo, number and head as the CI lane's record gives it (delivery/window_event_checks.go), each settlement at a position in production's NATS stream; " +
			"the copy keeps none of that record (ci_check_runs): a run whose lane serves writes both from its own backfill, and a run whose lane does not reads pull_request_window_checks, which it keeps, through the view pull_request_serving_window_checks",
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
	"going_plan_landings": {
		Table: copyRuleOmit,
		Why:   "the committed answers, effects and reversals of the omitted going_plan_rows, read by goingplan.Landings and the run's reversal route",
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
		Table: copyRuleOwed,
		Why:   "the texts owed an index under the reference forms, which every write of a text and every delete of its edges owes through the triggers, and the forms duty drains" + copyOwedWhy,
	},
	"search_items_unwritten": {
		Table: copyRuleOmit,
		Why:   "the rows of search_items whose text an index still holds in memory, which triggers note and the server's worker clears; search_items is emptied and written again by the copy, whose writes note their own rows",
	},
	"access_losses": {
		Table: copyRuleOmit,
		Why:   "the losses of access that the server has still to tell production's secrets broker (package lossnotes); the copy has a stand-in for the broker, which holds no grant of production's people",
	},
	"refs_grammar_owed": {
		Table: copyRuleOwed,
		Why:   "the texts and ask scopes owed a re-index under the reference grammar, which every write of a text owes through the triggers and the block index reconciliation drains" + copyOwedWhy,
	},
	"request_invocation_steps": {
		Table: copyRuleOmit,
		Why:   "request keys: which key of request_keys each step of an invocation holds; it references that table and request_invocations, so one truncate empties all three (truncateNonKeptTables)",
	},
	"request_invocations": {
		Table: copyRuleOmit,
		Why:   "request keys: the id, digest and generation of a caller's invocation, which group its keys in request_keys, and the copy keeps none of those",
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
		Why: "one row per item keyword search reads (migration 20261201082431); emptied by the copy, whose " +
			"search-items step writes every item's row again from the multiplied live tables " +
			"(copy_search_items.go). Those tables are already scrubbed of private and author-visibility text, " +
			"so no stale or private text is carried here. Production's build has no fill that walks the items, " +
			"and its queue worker writes one batch at a time under one lock",
	},
	"search_items_queue": {
		Table: copyRuleOmit,
		Why: "queue of items owed a search_items write, filled inside each write by the triggers of migrations " +
			"20261201082432 and 20261229151922; the copy empties the queue in its rebuild step as it empties " +
			"every queue. Its search-items step then writes every item's row, and the triggers on later live " +
			"writes fill the queue again for the server's worker",
	},
	"search_items_bm25_terms": {
		Table: copyRuleOmit,
		Why: "the BM25 word counts of each long search_items row (migration 20261218160046), which names its " +
			"row by foreign key, on delete cascade; emptied with search_items, which the copy empties, and " +
			"written again by search_items_bm25_terms_insert as the copy's search-items step writes each " +
			"item's row; a read of an item with no counts scores it from its text",
	},
	"search_word_counts": {
		Table: copyRuleOmit,
		Why: "how many of a project's rows of search_items hold each word (migration 20261219040000), which statement triggers on search_items " +
			"keep; a private project's words are private text. The copy empties search_items with a truncate, which fires none of them, and its " +
			"search-items step counts the words of the rows it writes (copy_search_items.go)",
	},
	"search_word_projects": {
		Table: copyRuleOmit,
		Why: "per project, its rows of search_items that hold a word and where the server's walk of an uncounted project stands (migration " +
			"20261219040000), the word it was last found wrong at among them; written with search_word_counts, with no project left to walk",
	},
	"search_term_queue": {
		Table: copyRuleOmit,
		Why:   "queue of term-count updates to search_term_stats, which the copy empties; the term statistics refresh's whole count of a project counts every item and deletes the project's queue rows",
	},
	"podview_metric_cache": {
		Table: copyRuleOmit,
		Why:   "the pod view's cache of each session's spend and last turn, read from production's BigQuery tables (podview/shared_metrics.go); the copy reads no BigQuery (DISPATCH_POD_VIEW_* unset, copyOtherRenderedSettings), and a read that names a session with no row asks for it again",
	},
	"server_build_announcements": {
		Table: copyRuleOmit,
		Why:   "process rows: live build announcements",
	},
	"server_processes": {
		Table: copyRuleOmit,
		Why:   "process rows: live server process heartbeats",
	},
	"server_process_session_recording": {
		Table: copyRuleOmit,
		Why:   "whether each process of the omitted server_processes records its sessions",
	},
	"text_tree_rebuild": {
		Table: copyRuleOmit,
		Why:   "the display tree fill's cursor for each parser version; emptied with text_trees, then written done by the copy once each text of the server's fill has its tree (writeTrees)",
	},
	"user_sessions": {
		Table: copyRuleOmit,
		Why:   "credentials: live browser login sessions",
	},

	"branch_commits": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"branch", "sha"},
		Why:      "GitHub branch membership by repo and sha, read by the issue results and comparison routes (api/results_comparison.go)",
	},
	"commit_holds": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"commit_sha", "merge_sha"},
		Why:      "GitHub commit holds by repo and sha, read by the results comparison route",
	},
	"commit_pull_reads": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"sha"},
		Why:      "GitHub commit-to-pull answers by repo and sha, read by the results comparison route",
	},
	"delivery_runs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo", "url"},
		IDCols:       []string{"head_sha", "head_branch"},
		MetaTextCols: []string{"kind", "conclusion", "jobs_unfetchable_reason", "event", "jobs_final_digest"},
		Why:          "GitHub workflow runs by repo, read by the delivery routes (api/delivery.go)",
	},
	"delivery_run_jobs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"name", "conclusion", "apply_step", "apply_step_conclusion"},
		Why:          "GitHub workflow jobs by repo and run, read by the delivery routes",
	},
	"delivery_run_warnings": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"job_names", "apply_step"},
		Why:          "delivery warnings by repo and run, read by the /api/v2/delivery routes",
	},
	"delivery_changes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"ref"},
		MetaTextCols: []string{"kind", "run_kind"},
		Why:          "the delivery change feed the delivery live hub reads (api/delivery_live_hub.go)",
	},
	"dashboard_builds": {
		Table:  copyRuleGlobal,
		IDCols: []string{"build", "entry", "commit"},
		Why:    "dashboard build registry read by api/dashboard_builds.go",
	},
	"dashboard_assets": {
		Table:        copyRuleGlobal,
		IDCols:       []string{"path"},
		MetaTextCols: []string{"content", "sha256"},
		Why: "the files of the server's own web build, which the web app's routes serve; dashboard/dashboard.go alone writes them, each with the SHA-256 of its bytes, " +
			"so the id rule replaces no word in them, and draws no made-up word that they hold",
	},
	"dashboard_build_assets": {
		Table:  copyRuleGlobal,
		IDCols: []string{"build", "path"},
		Why:    "dashboard build-to-asset map the web app's routes serve",
	},
	"pull_request_reviews": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"reviewer", "commit_sha"},
		MetaTextCols: []string{"state"},
		Why:          "GitHub reviews by repo and number, read by the merge window (delivery/window_facts.go)",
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
			exists (select 1 from delivery_pull_requests d join issues i on i.key = d.issue_key where d.repo = t.repo and d.number = t.number and (i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))
			or exists (select 1 from pull_request_heads h join issues i on i.key = h.issue_key where h.repo = t.repo and h.number = t.number and (i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))
		)`,
		Why: "GitHub pull request texts by repo and number, read by the attribution of pull requests to issues; a private project's and an author-only issue's are replaced, but for head_ref and base_ref, which take the branch map of the heads they name (copyBranchColumns)",
	},
	"pull_request_window_checks": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head_sha"},
		MetaTextCols: []string{"settlement", "failed_checks"},
		Why:          "merge-window check state by repo, number and head, read by the merge window",
	},
	"pull_request_window_check_first_reads": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head_sha"},
		MetaTextCols: []string{"records"},
		PKCols:       []string{"repo", "number", "head_sha"},
		Why:          "when the server first read each check of a head, by the check's name (mergewindow.CheckReads), kept once beside pull_request_window_checks, which holds the same names",
	},
	"pull_request_window_facts": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols: []string{"head_sha", "queue_head", "stack_head", "stack_base", "stack_base_ref", "closed_head", "conflicting_head", "conflicting_base_ref",
			"approval_check_head", "mergeable_head", "mergeable_base_ref", "review_decision_head"},
		MetaTextCols: []string{"unread", "approval_history", "approval_check_name", "approval_check_conclusion", "unread_causes", "review_decision",
			"github_readiness", "github_readiness_fence", "labels"},
		Why: "merge-window facts by repo and number, read by the merge window",
	},
	"merge_window_merge_groups": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"head_sha", "head_ref", "base_sha"},
		Why:      "merge-queue groups by repo and head, read by the merge window",
	},
	"merge_window_repositories": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"default_branch", "base_sha", "mergeable_unknown_base"},
		MetaTextCols: []string{"required_checks", "required_check_apps"},
		Why:          "merge-window repository state, read by the merge window",
	},
	"merge_window_readiness_policy_fences": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"witness"},
		Why:          "the newest ruleset policy a webhook delivered for each repo and ruleset (delivery/window_github_readiness_policy.go), which fences the merge window's readiness reads; a replica holds no repository of its own",
	},
	"merge_window_readiness_check_runs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"sha"},
		MetaTextCols: []string{"name", "witness"},
		Why:          "the check runs a webhook witnessed for each repo, head, name and app (delivery/window_github_readiness_events.go), which the merge window's readiness reads take and its sweep deletes once older than its gap; a replica holds no pull request of its own",
	},
	"merge_window_verdicts": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head_sha", "summary_sha256"},
		MetaTextCols: []string{"conclusion", "title"},
		Why: "the merge window's posted verdict by repo and head (its merge-window check run), read by its evaluator (mergewindow/evaluator.go); a replica holds no pull request of its own" + copyPathsWhy +
			". A title that names a file, as it does where an owner is an e-mail address, names the first copied file of the same owners, as the server would write it from the copied rows, " +
			"so it can name another file than production's title did. summary_sha256 is the digest of a summary that names production's files, " +
			"which the copy cannot map, so the copy's first judgement of a head whose summary names a replaced file finds another summary than the posted one",
	},
	"merge_window_passes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"completed", "pending", "missing_facts"},
		Why: "the merge window evaluator's pass progress by repo (mergewindow/evaluator_state.go), and the facts its last judgement lacked, by the name a verdict's title gives " +
			"each, with the time each is missing from" + copyPathsWhy + ". A fact that names a file names the one merge_window_verdicts' title names, and its times move with the table's " +
			"others (copyShifted)",
	},
	"merge_window_reconcile_attempts": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		Why:      "the merge window reconcile's last attempt and first turn of each configured repo (delivery/window_reconcile.go), which orders the repos its lease turns to; kept once beside merge_window_passes, since a replica holds no repo of its own",
	},
	"merge_window_mergeable_attempts": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"head_sha"},
		Why:      "the last refused mergeability read of each pull request by repo and number at its head (delivery/window_mergeable.go), which ranks the stale heads it reads next; a replica holds no pull request of its own",
	},
	"merge_window_post_attempts": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"installation", "head_sha"},
		Why:      "the merge window evaluator's check-run posts by installation, repo and head (mergewindow/evaluator_state.go)",
	},
	"merge_window_events": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head", "source_id"},
		MetaTextCols: []string{"kind", "source", "verdict", "holders", "mergeable"},
		Why:          "the merge window's journal of each repo's pull request events and its verdicts of them (mergewindow/decisions.go); a replica holds no pull request of its own",
	},
	"merge_window_decisions": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head"},
		MetaTextCols: []string{"verdict", "holders", "mergeable"},
		Why:          "the merge window's standing decision by repo and number (mergewindow/decisions.go); a replica holds no pull request of its own",
	},
	"merge_window_decision_inputs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"input"},
		Why:          "the input of the merge window's last decision of each repo, read by its evaluator (mergewindow/evaluator_state.go)",
	},
	"merge_window_dispatch_changes": {
		Table: copyRuleOmit,
		Why: "each change Dispatch made of an issue or of a pull request's issue link, which the triggers of Dispatch's writes record and each " +
			"pass of the merge window's evaluator journals into merge_window_events and deletes (merge_window_journal_dispatch_changes); the copy " +
			"keeps none: its truncate after the multiply (truncateNonKeptTables) drops production's rows and those the replicas' inserts recorded, so " +
			"the evaluator owes the copy no Dispatch change until the run's writes record their own",
	},
	"merge_window_code_owners": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"base_sha", "path"},
		MetaTextCols: []string{"content", "unread"},
		Why: "the merge window's read of each repo's code owners file at its base; a public repository's keeps its patterns, and a private one's is written again from the copied files, with a line for " +
			"each folder whose most common owners are not those of the folder above it, and for each file whose owners are not its folder's, so none of its patterns or comments stays; the id rule " +
			"maps the owners, as it maps a review's; path names the file GitHub reads it from" + copyPathsWhy,
	},
	"pull_request_window_files": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head_sha", "base_ref", "files"},
		MetaTextCols: []string{"unread"},
		Why:          "the merge window's read of each pull request's changed files by repo and number, which goes with pull_request_window_facts; a replica holds no pull request of its own" + copyPathsWhy,
	},
	"merge_window_file_failures": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"head_sha", "base_ref"},
		Why:      "the merge window's failed reads of each pull request's changed files by repo and number at a head and base, which order its next pass's reads (delivery/window_code_owners.go) and go with pull_request_window_files; a replica holds no pull request of its own",
	},
	"merge_window_base_force_pushes": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"base_ref"},
		Why:      "the last invalidation of each repo's base branch, which fences the merge window's reads of pull_request_window_files (view merge_window_current_file_lists) and goes with them; a replica holds no pull request of its own",
	},
	"merge_window_file_bootstrap_budget": {
		Table: copyRuleOmit,
		Why:   "rate-limit state: production's hourly allowance of the merge window's file-list catch-up requests to GitHub; emptied, the copy's reconcile starts with the whole allowance, as a new deployment's does",
	},
	"merge_window_stack_lending": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		KeyCols:  []string{"lower_issue", "lender_issue"},
		IDCols:   []string{"stack_trunk"},
		Why:      "the merge window's stack lending by repo and pull request pair, kept once with the clone's issues; a replica holds no pull request of its own",
	},
	"merge_window_repairs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"reason"},
		Why:          "the merge window's owed repair reads by repo and number, each with its reason (delivery/window_apply.go), which its repair pass reads from the copy's GitHub (delivery/window_repair.go); a replica holds no pull request of its own",
	},
	"merge_window_base_moves_owed": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"base_ref"},
		Why:      "the base branches by repo whose force push a parked event owes the merge window's file reads, which its repair marks in merge_window_base_force_pushes (delivery/window_repair.go) and goes with it; a replica holds no pull request of its own",
	},
	"merge_window_label_writes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head"},
		MetaTextCols: []string{"action", "outcome"},
		Why:          "the merge window's journal of its writes of the held label by repo, number and head, from which its CI gate reads the labels it holds (mergewindow/ci_gate.go) and the label route a day's writes (api/merge_window_labels.go); a replica holds no pull request of its own",
	},
	"merge_window_event_positions": {
		Table: copyRuleOmit,
		Why:   "stream positions: the sequence in production's NATS stream of the last event the merge window applied of each repo (delivery/window_apply.go); the copy's NATS holds none of production's streams",
	},
	"merge_window_event_stream": {
		Table: copyRuleOmit,
		Why:   "stream positions: the identity of production's NATS stream the merge window reads and when it last caught up (delivery/window_repair.go); kept, the copy's stream, another, would read as one created again and owe every repo a cold read",
	},
	"merge_window_event_gaps": {
		Table: copyRuleOmit,
		Why:   "per-stream state of the merge window: the events production's NATS stream may have lost before the window applied them, each owing its repo a cold read (delivery/window_repair.go); the copy's hub does not hold that stream",
	},
	"pull_request_link_reads": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		Why:      "the pull request link reads due by repo and number, read by delivery's window facts and reconcile and the merge window's snapshot (delivery/window_facts.go, mergewindow/snapshot.go)",
	},
	"delivery_pull_requests": {
		Table:             copyRuleGlobal,
		IDCols:            []string{"author", "merge_commit_sha", "sessions"},
		RepoCols:          []string{"repo", "attribution_head_repo", "url"},
		KeyCols:           []string{"attribution_title_keys", "attribution_title_only_keys", "attribution_cited_issues", "attribution_branch_keys", "attribution_commit_keys", "attribution_body_trailer_keys", "attribution_commit_trailer_keys"},
		IssueKeyCol:       "issue_key",
		TextCols:          []string{"title", "unfetchable_reason"},
		PKCols:            []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
		Why:               "pull requests keyed by repo and number, which a replica cannot hold twice; kept once, attributed to the clone's issue",
	},
	"pull_request_heads": {
		Table:             copyRuleGlobal,
		MetaTextCols:      []string{"state", "attribution_source"},
		IDCols:            []string{"head_sha", "merge_commit_sha", "ci_read_sha", "ci_read_whole_sha", "ci_gave_up_sha", "head_before_sha", "base_ref", "commit_keys_head", "commit_keys_base", "base_sha", "base_sha_head", "base_sha_ref", "verified_repository_head_sha", "pull_request_author"},
		RepoCols:          []string{"repo", "url", "read_via", "verified_head_repository"},
		KeyCols:           []string{"commit_keys", "commit_trailer_keys"},
		IssueKeyCol:       "issue_key",
		TextCols:          []string{"head_ref", "title"},
		KeptCols:          map[string]copyKeptField{"read_inputs_digest": {Why: "a server-written proof of the attribution inputs, not prose; a copy writer that changes those inputs replaces a non-NULL proof with the empty no-input sentinel"}},
		PKCols:            []string{"repo", "number"},
		PrivateScrubWhere: `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
		Why:               "pull request heads keyed by repo and number, which a replica cannot hold twice; kept once, attributed to the clone's issue; repo is half of the key that pull_request_texts and pull_request_former_heads name by foreign key; commit keys retain their parser version and nullable arrays, and their head and base use the same identity mapping as the row they prove; head_ref, base_ref and commit_keys_base take the one branch map that check branches and pull_request_texts share (copyBranchColumns)",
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
		Table: copyRuleOmit,
		Why:   "the command bar's requests (api/going.go): the server holds each row equal to its run's interaction node, and each of going_events to a frame of that node (graphcensus), and the copy scrubs and shifts the two apart; the nodes stay once, and the server reads a node without its row as a run that is over",
	},
	"going_events": {
		Table: copyRuleOmit,
		Why:   "the streams of the omitted going_requests; the fields named here are the server's own words in a frame, which the scrub keeps in each frame that graph_tuples holds of a run",
		KeptJSONFields: map[string]copyKeptField{
			"kind":  {Why: "an item frame's item kind or a block frame's kind (packages/contracts' going.ts)"},
			"state": {Why: "an end frame's run state or a plan frame's state (goingrun's endRun, goingplan.Plan)"},
			"code":  {Why: "an error frame's server-defined fault code (going.ErrorData)"},
		},
	},
	"going_request_posts": {
		Table: copyRuleOmit,
		Why:   "which run of the omitted going_requests made a post; the copy keeps the post",
	},
	"going_request_sources": {
		Table: copyRuleOmit,
		Why:   "the search hits that a run of the omitted going_requests answered from",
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
	"legion_fences": {
		Table: copyRuleOmit,
		Why: "each project's Legion fence, the oldest epoch at which the server takes a write of the project's daemon. Once a project has a fence, " +
			"the server refuses a daemon's write that names no epoch (409 STALE_EPOCH), and the load's daemon writes name none, so the copy keeps no " +
			"fence; without one the server reads and locks as it does with one",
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
		Table: copyRuleOmit,
		Why: "the listener's last answer of its live sessions, each with its title, directory, host and tmux place, the actor metadata an " +
			"actor's origin holds, which the origin scrub cannot read; its answer serves reads only until its expires_at, a TTL past production's " +
			"answer, and the copy's server stores its own listener's answer at its first read of the roster (api/issue_route_status.go); " +
			"the scrub empties it at its end alone, since a session of no project is hidden or shown by the projects this answer lists for it (hiddenPartiesWhere)",
	},
	"route_roster_session_projects": {
		Table: copyRuleOmit,
		Why: "the projects of each session of route_roster's answer, which its trigger writes from that answer and which references its row, " +
			"so it is emptied with it (Postgres refuses a truncate of route_roster alone) and written again when the copy's server stores its own listener's answer",
	},
	"ci_reconcile_passes": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"outcome"},
		RepoCols:     []string{"cursor_repository"},
		Why:          "CI reconciler passes, read by api/ci_reconcile_passes.go",
	},
	"delivery_reconcile_progress": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"step", "scope"},
		Why:          "the delivery reconciler's progress per step, read by the delivery store",
	},
	"issue_facts_computed": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		IDCols:        []string{"computed_build"},
		Why:           "the Legion facts consumer's record of its last whole read of each project (legionfacts.ComputeProject), kept, with the run's server as the build that made it (copySettledBuild), since a server reads a project whole again that another build computed",
	},
	"issue_facts_cursor": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"name"},
		Why:          "the Legion facts consumer's position in each feed, kept and moved to the copy's newest row of the feed (copySettledCursors), since the clone's would have the consumer read every replica's rows as new ones",
	},
	"project_controllers": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		IDCols:        []string{"session", "published_session", "status_session", "published_status_session"},
		Why:           "one controller record per project, read by the Legion status routes",
	},
	"search_records": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"source", "caller_kind", "client", "filters", "shape", "result_kinds", "fallback_reason", "embedder", "steps", "status", "pipeline_version", "degraded", "degraded_cause"},
		IDCols:       []string{"caller_id", "acting_session", "result_ids"},
		TextCols:     []string{"words"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from jsonb_array_elements_text(coalesce(t.filters->'projects', '[]'::jsonb)) p(key) where p.key = any($1::text[]))
			or t.filters->>'number_project' = any($1::text[])
			or exists (
				select 1 from unnest(t.result_kinds, t.result_ids) as r(kind, id)
				where (r.kind = 'issue' and exists (select 1 from issues i where i.key = r.id and i.project_key = any($1::text[])))
				   or (r.kind in ('document', 'artifact') and exists (select 1 from artifacts a where a.id::text = r.id and a.project_key = any($1::text[])))
				   or (r.kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = r.id and (coalesce(i.project_key, a.project_key) = any($1::text[]) or ` + hiddenFileWhere("a") + `)))
				   or (r.kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = r.id and (coalesce(i.project_key, a.project_key) = any($1::text[]) or ` + hiddenFileWhere("a") + `)))
				   or (r.kind = 'message' and exists (select 1 from messages m join issues i on i.key = m.issue_key where m.id::text = r.id and i.project_key = any($1::text[])))
			)
		)`,
		Why: "the record of each search the server answered, with no issue of its own; kept as the clone holds it, and a search naming or hitting a private project has its words replaced",
	},
	"search_opened_hits": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind"},
		IDCols:       []string{"item_id"},
		Why:          "the hits a person opened from a search record, kept with search_records",
	},
	"delivery_changes_pending": {
		Table: copyRuleOmit,
		Why: "the outbox of the delivery change notices the Legion and eval tables' triggers write (delivery_change_log_pending), which " +
			"delivery.DrainPending moves into delivery_changes; the copy keeps none: its truncate after the multiply (truncateNonKeptTables) drops " +
			"production's notices and those the replicas' inserts wrote, so the drain owes the copy nothing until the run's writes queue their own",
	},
	"delivery_intents": {
		Table: copyRuleOmit,
		Why: "the relay's queue of each comment mention, direct message and broadcast copy to its addressee, which only the API's writes insert " +
			"(api/delivery_intents.go), so the copy's inserts make none; the copy keeps none of production's: its truncate after the multiply " +
			"(truncateNonKeptTables) empties it. The outbox's intent pass then gives an intent of its own to each pending mention or message attempt " +
			"the copy keeps with none, where a build before the intents would have sent it: its claim lapsed, opened more than a lease and less than " +
			"the duplicate window ago, and no later attempt standing in its place (internal/dispatch/outbox/intents_adoption.go's Outbox.adoptOldBuildAttempts). " +
			"So the relay owes the copy's listener the sends of those adopted attempts, and beyond them only what the run's posts write",
	},
	"github_read_attempts": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"read", "cause"},
		Why:          "GitHub read outcomes by read, read by githubreads",
	},
	"project_role_holder_marks": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		Why:           "per-project role-holder marks, read by the role-holder and Legion status routes",
	},
	"search_coverage_counts": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind", "model"},
		Why:          "search coverage base counts; the statement triggers on the tables the copy writes add each replica's rows to search_coverage_deltas",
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

	"document_search": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		MetaTextCols: []string{"search"},
		PKCols:       []string{"artifact_id"},
		KeptBy:       "artifact_versions_document_search",
	},
	"search_upkeep_counts": {
		Table: copyRuleOmit,
		Why:   "the search upkeep's counts by kind and model, which the server's first count on the copy writes again (search_upkeep_state)",
	},
	"search_upkeep_enqueues": {
		Table: copyRuleOmit,
		Why:   "a log of seven days of the texts production queued for a vector, by issue key and hash, from which the server makes nothing",
	},
	"search_upkeep_issues": {
		Table: copyRuleOmit,
		Why:   "each issue's class in the search upkeep's counts, which the server's first count on the copy writes again (search_upkeep_state)",
	},
	"search_upkeep_mark_texts": {
		Table: copyRuleOmit,
		Why: "the whole old text of a document version that changed while a mark named it (search_upkeep_marks); the scrub's own rewrite of a private document puts its old text " +
			"here, so the scrub empties the table at its end",
	},
	"search_upkeep_marks": {
		Table: copyRuleOmit,
		Why: "the changes that the search upkeep has still to apply, with the title of each changed issue; the server's first count on the copy reads the changed rows themselves " +
			"(search_upkeep_state)",
	},
	"search_upkeep_state": {
		Table:  copyRuleGlobal,
		IDCols: []string{"ages_cursor"},
		Why: "the search upkeep's one row, which only its migration inserts; the copy sets it back after the multiply (settleNewerTables), so that one server counts the copy's own rows, " +
			"also where production's upkeep was active, and no process embeds a text until that count ends",
	},
	"search_upkeep_switched": {
		Table: copyRuleGlobal,
		Why: "one row once the search upkeep has been active on this database, which the trigger of search_upkeep_state writes at each activation (migration 20261230225100); kept, " +
			"since a reset of that state leaves it on a server too",
	},
	"embedding_window_membership_repair": {
		Table:    copyRuleGlobal,
		UUIDCols: []string{"after_id"},
		PKCols:   []string{"id"},
		Why: "how far the server's one repair of the windows' membership has come, one row, which only its migration inserts (20261230225200); a finished repair stays finished, since each replica " +
			"has its source's windows, and one that has not ended starts again (settleNewerTables), since its place is in the order of the owners' ids, which the replicas do not keep",
	},
	"embedding_window_membership_owed": {
		Table: copyRuleOmit,
		Why: "the owners whose windows that repair has still to compare, which it lists itself from its first step; emptied, since a repair that has not ended starts again on the copy " +
			"(embedding_window_membership_repair)",
	},
	"graph_copies_run": {
		Table: copyRuleOmit,
		Why: "the place and the counts of one run of an operator's command, envoy-dispatch's removal of the graph's copies of blocks (graphcensus), which only that command inserts; " +
			"the copy's graph is another, so a run on it begins with its own count",
	},
	"task_run_starts_fill_unreadable": {
		Table: copyRuleOmit,
		Why: "the stored plan versions that the server's fill of the task runs' starts could not parse, with the parser's words, which can quote a private plan; without the row the fill " +
			"reads the version again and writes its row again",
	},
	"pull_request_commit_read_heads": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		PKCols:   []string{"repo", "number"},
		Why:      "the pull requests whose row in pull_request_heads only a result's commit read made, by the same repo and number; kept once as those rows are",
	},
	"search_upkeep_window_ages": {
		Table: copyRuleOmit,
		Why: "the age of each stored search window, which the server's first count on the copy writes again (search_upkeep_state); that count leaves the row of a window that is gone, " +
			"so the copy empties the table",
	},
	"search_upkeep_window_slots": {
		Table: copyRuleGlobal,
		Why: "the rows that writers of one issue or window owner lock to wait for each other; a writer makes the row that it lacks (migration 20261230073259), but the writers " +
			"of an older server do not wait where one is missing, and nothing says so, so the copy keeps each row that the clone holds",
	},
	"search_coverage_deltas": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind", "model"},
		Why:          "coverage count deltas by kind and model with no owner; kept as the clone holds them, and the statement triggers search_coverage_count_rows and search_coverage_count_embeddings add each replica's deltas as the copy writes its rows",
	},
	"embeddings_write_counts": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"class"},
		Why: "production's counts of the committed writes to embeddings by class and hour (migration 20261224022140), with no owner and no text, " +
			"which the statement triggers on embeddings append and the maintenance sweep folds and expires (store.SweepEmbeddingsWriteCounts); " +
			"kept as the clone holds them, as search_coverage_deltas is, so the sweep folds and expires what production's does, " +
			"and the triggers, once a server has installed them (store.InstallEmbeddingsWriteCountsTriggers), count the copy's own writes of embeddings",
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
		FromSource:    true,
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id"},
		KeptBy:        "comments_watermark",
		NoEventIDCols: map[string]string{"seq": "the comment list's own write counter, which only rises and which no event names"},
	},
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
	"issue_sessions": {
		FromSource:  true,
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		IDCols:      []string{"session_id"},
		PKCols:      []string{"issue_key", "session_id"},
		KeptBy:      "events_issue_sessions_inserted",
	},
	"issue_resolved": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key", "priority_source", "component_owner"},
		RepoCols:    []string{"repo"},
		PKCols:      []string{"issue_key"},
		KeptBy:      "issues_issue_resolved_insert, issue_components_issue_resolved",
	},
	"issue_last_event": {
		FromSource:    true,
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "key",
		KeyCols:       []string{"key", "project_key"},
		EventIDCols:   []string{"last_event_id"},
		PKCols:        []string{"key"},
		KeptBy:        "events_issue_last_event_insert",
	},
	"event_delivery_state": {
		Table:             copyRuleReplicate,
		KeyCols:           []string{"owed_keys"},
		EventIDCols:       []string{"id"},
		TopicCols:         []string{"published_destinations", "refused_destinations"},
		TextCols:          []string{"publish_error"},
		PKCols:            []string{"id"},
		KeptBy:            "event_delivery_insert",
		PrivateScrubWhere: `exists (select 1 from events e where e.id = t.id and ` + privateEventWhere("e") + `)`,
		Why:               "where each event's delivery stands, which the insert of a replica's event writes from that event's own columns",
	},
	"event_delivery_queue": {
		Table:       copyRuleReplicate,
		KeyCols:     []string{"owner"},
		EventIDCols: []string{"id"},
		PKCols:      []string{"id"},
		KeptBy:      "event_delivery_insert",
		Why:         "the events that the outbox still owes, which the insert of a replica's event writes",
	},
	"event_delivery_publications": {
		Table:       copyRuleReplicate,
		EventIDCols: []string{"id"},
		PKCols:      []string{"id"},
		KeptBy:      "event_delivery_changed",
		Why:         "when each event that a person wrote was published, which the insert of its event_delivery_state row writes",
	},
	"event_delivery_rollout": {
		Table:             copyRuleGlobal,
		EventBoundaryCols: []string{"cursor_id", "through_id"},
		PKCols:            []string{"one"},
		Why:               "how far the server has given stored events their event_delivery_state rows, and whether it still writes the events' own delivery columns; one row",
	},
	"issue_folds": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "key",
		KeyCols:       []string{"key", "project_key"},
		MetaTextCols:  []string{"key_folded", "title_folded"},
		PKCols:        []string{"key"},
		KeptBy:        "issue_folds_insert",
	},
	"issues_never_appended": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "key",
		KeyCols:     []string{"key"},
		PKCols:      []string{"key"},
		KeptBy:      "issues_never_appended_insert",
	},
	"question_document_revisions": {
		FromSource: true,
		Table:      copyRuleReplicate,
		UUIDCols:   []string{"artifact_id"},
		KeptBy: "artifact_versions_question_revisions_written, asks_question_revisions_written, " +
			"document_blocks_question_revisions_inserted, graph_nodes_question_revisions_inserted, " +
			"graph_tuples_question_revisions_inserted",
		NoEventIDCols: map[string]string{"weight": "one write's share of the key's revision, which sums its rows' weights"},
	},
	"question_owner_revisions": {
		FromSource:    true,
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id"},
		KeptBy:        "artifacts_question_revisions_inserted, graph_nodes_question_revisions_inserted",
		NoEventIDCols: map[string]string{"weight": "one write's share of the key's revision, which sums its rows' weights"},
	},
	"question_version_revisions": {
		FromSource:    true,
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
		OwnTimes:     true,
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
		ReplicaWhere:  copySessionReplicaWhere,
		Why:           copySessionReplicaWhy,
	},
	"session_reached_projects": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		KeyCols:       []string{"project_key"},
		IDCols:        []string{"session_id"},
		ReplicaWhere:  copySessionReplicaWhere,
		Why:           copySessionReplicaWhy,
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
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"artifact_id"},
		ActorCols: []string{"last_actor"},
	},

	"issues": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "key",
		KeyCols:       []string{"key", "project_key", "parent_key"},
		TextCols:      []string{"title", "labels"},
		RepoCols:      []string{"repo"},
		TargetCols:    []string{"route"},
		ActorCols:     []string{"created_by", "claimed_by"},
		MetaTextCols:  []string{"status", "search", "rank", "assignee", "title_lexemes"},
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
	"issue_role_holder_revisions": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		PKCols:      []string{"issue_key"},
		Why: "the revision of each issue's set of role holders, which a read of the set answers and which a write of the set can name; " +
			"where a source issue has one, each replica starts at it",
		NoEventIDCols: map[string]string{"revision": "the revision of the issue's set of role holders, a counter of its own"},
	},
	"issue_role_holders": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		IDCols:      []string{"session"},
		KeptCols:    map[string]copyKeptField{"role": copyRoleKept},
		PKCols:      []string{"issue_key", "role"},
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
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue",
		KeyCols:     []string{"issue"},
		ActorCols:   []string{"published_by"},
		PKCols:      []string{"issue"},
	},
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
		ActorCols:     []string{"created_by"},
		MetaTextCols:  []string{"kind", "role"},
		PKCols:        []string{"id"},
		PrivateScrubWhere: `(
			t.project_key = any($1::text[])
			or ` + hiddenFileWhere("t") + `
			or exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = t.ref_key and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	},
	"artifact_versions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"id", "artifact_id", "renamed_by_delete", "accepted_from"},
		TextCols:     []string{"markdown", "content", "summary"},
		ActorCols:    []string{"authors"},
		MetaTextCols: []string{"sha256", "search", "doc_update_row", "document_token"},
		KeptCols:     map[string]copyKeptField{"mime": {Why: "a version's media type, which the upload parses (mime.ParseMediaType); its parameters are the uploader's words", MediaType: true}},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or ` + hiddenFileWhere("a") + `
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
		IDCols:       []string{"task_run_starts"},
		TextCols:     []string{"delta"},
		MetaTextCols: []string{"text_sha256", "schema_digest"},
		PKCols:       []string{"version_id"},
		PrivateScrubWhere: `exists (
			select 1 from artifact_versions v join artifacts a on a.id = v.artifact_id left join issues i on i.key = a.issue_key
			where v.id = t.version_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		Why: "the stored form of each version, keyed by the id of its artifact_versions row, which the copy maps as it maps artifact_versions.id; " +
			"a private document's versions are read whole and rewritten together (copyVersionMaps.rewrite through versions.WriteChain), each delta re-encoded on its base's new text with its length and SHA-256, " +
			"and an unreadable delta has its inserts replaced and a made-up SHA-256, as has a form beside a whole text (copyVersionMaps.writeUnreadSums); " +
			"task_run_starts maps saved plan-task block ids to their first continuous version number (versions.ReadTaskRunStarts), so ids are renamed consistently and version numbers stay numbers",
	},
	"artifact_reviews": {
		Table:        copyRuleReplicate,
		KeyCols:      []string{"parent_issue_key"},
		UUIDCols:     []string{"id", "artifact_id", "ask_id"},
		TextCols:     []string{"reason"},
		ActorCols:    []string{"actor"},
		MetaTextCols: []string{"state", "kind", "content_sha256", "content_sha256_source"},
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
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"artifact_id"},
		IDCols:    []string{"block_id"},
		ActorCols: []string{"actor"},
	},
	"decision_keeps": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		IDCols:       []string{"block_id"},
		MetaTextCols: []string{"text_sha256", "kept_by"},
		PKCols:       []string{"artifact_id", "block_id"},
		Why: "a person's keep of a decision; kept_by is the keeper's login as model.CanonicalLogin writes it from the actor's id, kept as written: " +
			"no other column of the row names a session and no read joins kept_by to one",
	},
	"document_scope_questions": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		IDCols:   []string{"questions"},
		PKCols:   []string{"artifact_id"},
		Why:      "the questions that each document's scope was last indexed against: block ids, and the ids of their asks",
	},
	"document_blocks": {
		OwnTimes:     true,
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
		UUIDCols:     []string{"id", "reply_to", "ask_id", "artifact_id", "answers", "broadcast_id"},
		IDCols:       []string{"replies_to_block", "node_address", "direct_session_id"},
		TextCols:     []string{"body", "anchor", "suggestion", "replies_to_quote"},
		ActorCols:    []string{"author", "resolved_by", "deleted_by"},
		MetaTextCols: []string{"search", "turn", "node_kind"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and (a.project_key = any($1::text[]) or ` + hiddenFileWhere("a") + `))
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
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = c.issue_key and gn.visibility = 'author')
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
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = c.issue_key and gn.visibility = 'author')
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
		IDCols:       []string{"session_id", "envelope_id"},
		TargetCols:   []string{"target"},
		TextCols:     []string{"error", "resolve_error"},
		ActorCols:    []string{"requested_by"},
		MetaTextCols: []string{"delivery", "state"},
		PKCols:       []string{"comment_id", "target", "attempt"},
		PrivateScrubWhere: `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = c.issue_key and gn.visibility = 'author')
			)
		)`,
		Why: "mention attempts, pending ones included: the relay's adoption pass works those at the copy's start " +
			"as production's would after a restart, and their sends reach only the copy's listener",
	},
	"comment_fallback_copies": {
		Table:       copyRuleReplicate,
		UUIDCols:    []string{"comment_id"},
		EventIDCols: []string{"event_id"},
		IDCols:      []string{"session_id"},
		TopicCols:   []string{"destination"},
		TargetCols:  []string{"target"},
		PKCols:      []string{"comment_id", "destination"},
	},
	"comment_mentions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id"},
		IDCols:       []string{"resolved_session_id"},
		TargetCols:   []string{"target"},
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
		ActorCols:    []string{"author"},
		MetaTextCols: []string{"urgency", "state", "kind", "search", "asked_of", "asked_of_by", "node_kind", "turn"},
		PKCols:       []string{"id"},
		Why: "an answer's act (answer.act.session) and a resolution's actor (resolution.actor) sit in TextCols, which a replica maps through ids, " +
			"and keep the session they name: the answers read takes the answer's user and the decline's actor, each a person, and no read joins either to a session",
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and (a.project_key = any($1::text[]) or ` + hiddenFileWhere("a") + `))
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
		KeptJSONFields: map[string]copyKeptField{
			"kind": {Why: "a resolution's kind (model.AskResolutionDeclined and the others) or an actor's (model.Actor)"},
			"user": {Why: "the login of the person who gave the answer (model.AskAnswer), which the id rule maps as it maps an actor's id (rewriteAnswerers)"},
		},
	},
	"ask_blocks": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"ask_id"},
		IDCols:       []string{"block_id", "node_id"},
		TextCols:     []string{"excerpt"},
		ActorCols:    []string{"made_by"},
		MetaTextCols: []string{"type", "text_sha256"},
		PKCols:       []string{"ask_id", "block_id"},
		PrivateScrubWhere: `exists (
			select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = t.ask_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = k.issue_key and gn.visibility = 'author')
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
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = k.issue_key and gn.visibility = 'author')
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
	"item_person_mentions": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"comment_id", "ask_id", "message_id"},
		MetaTextCols: []string{"login"},
		ActorCols:    []string{"writer"},
		Why: "each person a comment, ask or message named (migration 20261223075556), replicated with its " +
			"item as comment_mentions and ask_followers are; login is the named person's login, kept as the logins " +
			"of user_issue_state are, and writer the item's writer as an actor (inbox/mentions.go), mapped as comments.author is",
	},
	"messages": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "in_reply_to", "broadcast_id"},
		IDCols:       []string{"replies_to_block"},
		TargetCols:   []string{"target"},
		TextCols:     []string{"body", "replies_to_quote"},
		ActorCols:    []string{"author", "deleted_by"},
		MetaTextCols: []string{"search"},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or ` + hiddenMessageWhere("t") + `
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
				or ` + hiddenMessageWhere("m") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = m.issue_key and gn.visibility = 'author')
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
		ActorCols:    []string{"requested_by"},
		MetaTextCols: []string{"delivery", "state", "accepted_as", "urgency", "connected_only", "command_outcome"},
		PKCols:       []string{"message_id", "attempt"},
		PrivateScrubWhere: `exists (
			select 1 from messages m left join issues i on i.key = m.issue_key
			where m.id = t.message_id and (
				i.project_key = any($1::text[])
				or ` + hiddenMessageWhere("m") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = m.issue_key and gn.visibility = 'author')
			)
		)`,
		Why: "message attempts, pending ones included: the relay's adoption pass works those at the copy's start " +
			"as production's would after a restart, and their sends reach only the copy's listener",
	},
	"post_body_history": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"comment_id", "message_id"},
		TextCols:  []string{"body"},
		ActorCols: []string{"edited_by"},
		PKCols:    []string{"id"},
		PrivateScrubWhere: `(
			exists (
				select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
				where c.id = t.comment_id and (
					coalesce(i.project_key, a.project_key) = any($1::text[])
					or ` + hiddenFileWhere("a") + `
					or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
					or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = c.issue_key and gn.visibility = 'author')
				)
			)
			or exists (
				select 1 from messages m left join issues i on i.key = m.issue_key
				where m.id = t.message_id and (
					i.project_key = any($1::text[])
					or ` + hiddenMessageWhere("m") + `
					or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
					or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = m.issue_key and gn.visibility = 'author')
				)
			)
		)`,
	},
	"handoffs": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"id"},
		TextCols:    []string{"body"},
		ActorCols:   []string{"author"},
		KeptCols:    map[string]copyKeptField{"phase": copyPhaseKept},
		IDCols:      []string{"step_session"},
		PKCols:      []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
		NoEventIDCols: map[string]string{"check_states_serial": "the issue's check_state_serials.serial when the handoff was written, a count of its check.state_changed events"},
	},
	"events": {
		Table:         copyRuleReplicate,
		OwnTimes:      true,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key", "project_key", "owed_keys"},
		UUIDCols:      []string{"artifact_id"},
		EventIDCols:   []string{"id"},
		TextCols:      []string{"payload", "publish_error"},
		ActorCols:     []string{"actor"},
		TopicCols:     []string{"published_destinations", "refused_destinations"},
		MetaTextCols:  []string{"type"},
		PKCols:        []string{"id"},
		Why: "a replica's actor and its agent topics name the replica's session; its payload keeps the sessions it names but in " +
			"issue.role_holders_changed and step.recorded (columnExpr): the answers read and issue_sessions take a session from the actor " +
			"and the topics alone, and graphcensus' recordedSessions, which reads ask.opened's author and the session_id of " +
			"ask.follower_added and comment.delivery, is a store census no replay read runs",
		PrivateScrubWhere: privateEventWhere("t"),
		KeptJSONFields: map[string]copyKeptField{
			"kind":       {Why: "an actor's (model.Actor), a document's (model.Artifact) or an item's kind, each one of the server's"},
			"type":       {Why: "a block's type (model.ArtifactBlock), one of the block schema's"},
			"status":     {Why: "an issue's status (model.IssueStatuses)"},
			"state":      {Why: "an ask's state (open, answered or resolved) or another enum of the server's"},
			"phase":      copyPhaseKept,
			"role":       copyRoleKept,
			"roles":      copyRoleKept,
			"visibility": {Why: "a project's visibility, public or private, or a node's, project or author"},
			"urgency":    {Why: "an ask's urgency"},
			"verdict":    {Why: "a check result's verdict, pass or fail (api's result input check), or an attestation's, pass, fail or read"},
			"surface":    {Why: "a check's surface (pmdoc.CheckSurface)"},
			"mime":       {Why: "a version's media type, which the upload parses (mime.ParseMediaType); its parameters are the uploader's words", MediaType: true},

			"answer.user": {Why: "the login of the person who gave the answer (model.AskAnswer), which the id rule maps as it maps an actor's id (rewriteAnswerers)"},
		},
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
		IDCols:       []string{"check_block_id", "session", "request_id", "attempt_id"},
		TextCols:     []string{"run", "observed", "negative_control", "screenshots", "check_subject", "check_program", "run_branch"},
		RepoCols:     []string{"commit_repo"},
		ActorCols:    []string{"actor"},
		MetaTextCols: []string{"check_sha256", "surface", "commit_sha", "carried_from", "verdict"},
		KeptCols:     map[string]copyKeptField{"role": copyRoleKept},
		PKCols:       []string{"id"},
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key in (t.issue_key, t.check_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.issue_key, t.check_issue_key) and gn.visibility = 'author')
		)`,
		NoEventIDCols: map[string]string{
			"event_seq":             "the seq of the result.recorded event on the check's issue (events.seq), which each replica's events keep as their source's",
			"ci_superseding_run_id": "the GitHub run id whose counted CI evidence permanently superseded an absent-job result (api.markCISupersession), not a Dispatch event id",
		},
	},
	"check_result_retractions": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"result_id"},
		IDCols:    []string{"session"},
		TextCols:  []string{"reason"},
		ActorCols: []string{"actor"},
		PKCols:    []string{"result_id"},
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
		KeptJSONFields: map[string]copyKeptField{
			"verdict": {Why: "the job's verdict, pass, fail or could_not_run (api's spec result input check)"},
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
			or (t.from_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.from_id or a.id::text = t.from_id) and (coalesce(a.project_key, i.project_key) = any($1::text[]) or ` + authorIssueWhere("a.issue_key") + `)))
			or (t.to_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.to_id or a.id::text = t.to_id) and (coalesce(a.project_key, i.project_key) = any($1::text[]) or ` + authorIssueWhere("a.issue_key") + `)))
			or (t.from_kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = t.from_id and (coalesce(i.project_key, a.project_key) = any($1::text[]) or ` + hiddenFileWhere("a") + ` or ` + authorIssueWhere("c.issue_key") + `)))
			or (t.from_kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = t.from_id and (coalesce(i.project_key, a.project_key) = any($1::text[]) or ` + hiddenFileWhere("a") + ` or ` + authorIssueWhere("k.issue_key") + `)))
			or (t.from_kind = 'message' and exists (select 1 from messages m left join issues i on i.key = m.issue_key where m.id::text = t.from_id and (i.project_key = any($1::text[]) or ` + hiddenMessageWhere("m") + ` or ` + authorIssueWhere("m.issue_key") + `)))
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
		ActorCols:         []string{"made_by"},
		TargetCols:        []string{"parties"},
		MetaTextCols:      []string{"kind", "supertag", "visibility", "state"},
		PKCols:            []string{"kind", "id"},
		ReplicaWhere:      `t.kind <> 'interaction'`,
		PrivateScrubWhere: `(t.project_key = any($1::text[]) or t.visibility = 'author' or ` + hiddenNodeWhere("t") + `)`,
		KeptJSONFields: map[string]copyKeptField{
			"source": {Why: "an interaction's source, the table that projects the run (graphstore.AttributeSource), by which the hour's sweep removes a run (api's goRunGone)", Values: copyInteractionSources},
		},
	},
	"graph_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id"},
		EventIDCols:   []string{"source_event", "legacy_source_seq"},
		ActorCols:     []string{"who"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "graph_nodes",
		ReplicaWhere:  `t.from_kind <> 'interaction'`,
	},
	"priority_tuples": {
		Table:         copyRuleReplicate,
		IDCols:        []string{"from_id", "to_id"},
		EventIDCols:   []string{"source_event"},
		ActorCols:     []string{"who"},
		MetaTextCols:  []string{"from_kind", "kind", "to_kind"},
		PKCols:        []string{"seq"},
		ValueTuplesOf: "priority_nodes",
	},
	"embeddings": {
		OwnTimes:      true,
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
			or (t.kind = 'comment_block' and exists (select 1 from comments c left join artifacts a on a.id = c.artifact_id where c.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and (` + hiddenFileWhere("a") + ` or ` + authorIssueWhere("c.issue_key") + `)))
			or (t.kind = 'ask_part' and exists (select 1 from asks k left join artifacts a on a.id = k.artifact_id where k.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and (` + hiddenFileWhere("a") + ` or ` + authorIssueWhere("k.issue_key") + `)))
			or (t.kind = 'message_block' and exists (select 1 from messages m where m.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and (` + hiddenMessageWhere("m") + ` or ` + authorIssueWhere("m.issue_key") + `)))
			or (t.kind = 'document_block' and exists (select 1 from artifacts a where a.id::text = split_part(t.id, '#', 1) and (` + authorIssueWhere("a.issue_key") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author'))))
			or (t.kind = 'issue' and exists (select 1 from issues i where i.key = t.id and i.project_key = any($1::text[])))
			or (t.kind = 'issue' and exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.id and gn.visibility = 'author'))
			or exists (
				select 1 from graph_nodes gn
				where gn.visibility = 'author' and (
					(t.kind = 'document_block' and gn.kind = 'block' and gn.id = t.id)
					or (t.kind = 'comment_block' and gn.kind = 'comment' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'comment_block' and gn.kind = 'comment_block' and gn.id = t.id)
					or (t.kind = 'ask_part' and gn.kind = 'ask' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'ask_part' and gn.kind = 'ask_block' and gn.id = t.id)
					or (t.kind = 'message_block' and gn.kind = 'message' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'message_block' and gn.kind = 'message_block' and gn.id = t.id)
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
		Why:           "a project's architecture snapshots, unique by project and commit, which a replica inside the same project cannot hold twice; kept once and read by the architecture routes; a private project's text is replaced, and so are the file names that key it" + copyPathsWhy,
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
		MetaTextCols:  []string{"kind"},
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
			` + hiddenPartiesWhere("array['session:' || t.session_id]") + `
			or exists (select 1 from session_projects sp where sp.session_id = t.session_id and sp.project_key = any($1::text[]))
			or exists (select 1 from session_reached_projects srp where srp.session_id = t.session_id and srp.project_key = any($1::text[]))
			or exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where a.session_id = t.session_id and coalesce(a.project_key, i.project_key) = any($1::text[]))
			or exists (select 1 from events e left join issues i on i.key = e.issue_key left join artifacts a on a.id = e.artifact_id where e.actor->>'id' = t.session_id and coalesce(e.project_key, i.project_key, a.project_key) = any($1::text[]))
		)`,
	},
	"session_owners": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"session_id"},
		MetaTextCols: []string{"login"},
		ReplicaWhere: copySessionReplicaWhere,
		Why:          copySessionReplicaWhy,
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
		Why:           copyCheckActorWhy,
	},
	"related_checks": {
		Table:         copyRuleReplicate,
		ProjectKeyCol: "project_key",
		IssueKeyCol:   "source_issue_key",
		KeyCols:       []string{"project_key", "source_issue_key"},
		UUIDCols:      []string{"id", "source_artifact_id", "source_ask_id"},
		IDCols:        []string{"source_block_id", "actor_id"},
		TextCols:      []string{"terms"},
		MetaTextCols:  []string{"source_kind", "actor_kind", "outcome", "search", "reason", "cross_project_drop_reason"},
		PKCols:        []string{"id"},
		Why:           copyCheckActorWhy,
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
		Why:          copyCheckActorWhy,
		PrivateScrubWhere: `(
			exists (select 1 from issues i where i.key in (t.source_issue_key, t.suggested_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.source_artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.source_issue_key, t.suggested_issue_key) and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.source_ask_id::text and gn.visibility = 'author')
		)`,
	},
	"legion_current": {
		Table:          copyRuleReplicate,
		ProjectKeyCol:  "project",
		IssueKeyCol:    "issue_key",
		KeyCols:        []string{"issue_key"},
		TextCols:       []string{"value"},
		MetaTextCols:   []string{"field"},
		PKCols:         []string{"project", "issue_key", "field"},
		KeptJSONFields: copyLegionKeptFields,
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
		MetaTextCols:  []string{"filer_phase", "class", "written_build"},
		KeptCols:      map[string]copyKeptField{"filer_role": copyRoleKept},
		PKCols:        []string{"issue_key"},
	},
	"legion_observations": {
		Table:          copyRuleReplicate,
		ProjectKeyCol:  "project",
		IssueKeyCol:    "issue_key",
		KeyCols:        []string{"issue_key"},
		TextCols:       []string{"value"},
		MetaTextCols:   []string{"field"},
		PKCols:         []string{"id"},
		ReplicaWhere:   `loadtest_copy.key(t."issue_key", $1) <> t."issue_key"`,
		KeptJSONFields: copyLegionKeptFields,
	},

	"message_send_request_keys": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"message_id"},
		MetaTextCols: []string{"send_request_key"},
		PKCols:       []string{"message_id"},
	},
	"artifact_deletions": {
		Table:         copyRuleReplicate,
		UUIDCols:      []string{"artifact_id"},
		ActorCols:     []string{"deleted_by"},
		PKCols:        []string{"artifact_id"},
		Why:           "a document's deletion, keyed by the document, which each replica of the document holds as its source does",
		NoEventIDCols: map[string]string{"delete_count": "how many times the document was deleted, a count"},
	},
	"comment_list_marks": {
		FromSource:    true,
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"artifact_id", "comment_id"},
		KeptBy:        "comments_watermark, comment_mentions_watermark, comment_deliveries_watermark",
		NoEventIDCols: map[string]string{"seq": "the comment list's watermark (comment_watermarks.seq) the comment's newest write raised it to"},
	},
	"issue_role_session_holders": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		IDCols:      []string{"session", "claim"},
		KeptCols:    map[string]copyKeptField{"role": copyRoleKept},
		PKCols:      []string{"issue_key", "session"},
	},
	"merge_bot_groups": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"base_sha"},
		MetaTextCols: []string{"members", "left_out", "mode", "waits", "verdicts"},
		Why:          "the merge bot's groups by repo, read by the merge bot; a replica holds no pull request of its own",
	},
	"merge_bot_judgements": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		Why:      "the merge bot's judgement counter by repo",
	},
	"merge_bot_marks": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"kind"},
		Why:          "the merge bot's judgement counter and its claims by repo, which triggers hold equal to their three own tables",
	},
	"merge_bot_outcome_claims": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		Why:      "the merge bot's outcome claims by repo",
	},
	"merge_bot_outcomes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head", "group_sha"},
		MetaTextCols: []string{"kind", "test"},
		Why:          "the merge bot's outcomes by repo, number and head",
	},
	"merge_bot_queue_reads": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"groups"},
		Why:          "the merge bot's reads of each repo's merge queue",
	},
	"merge_bot_run_causes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"group_sha"},
		MetaTextCols: []string{"verdict", "tests", "base_runs"},
		Why:          "the merge bot's record of why each workflow run of a repo ran",
	},
	"merge_window_queues": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"entries"},
		Why:          "the merge window's read of each repo's merge queue, read by the merge window",
	},
	"pull_request_deploys": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"merge_sha"},
		Why:      "the deploys of each pull request by repo and number, which a replica cannot hold twice",
	},
	"project_rank_orders": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project_key",
		MetaTextCols:  []string{"rank_order"},
		Why:           "each project's rank order setting, kept once per project as projects is",
	},
	"word_records_cursor": {
		Table: copyRuleGlobal,
		Why:   "the word records' one event cursor, kept so the copy's server resumes where the clone's stopped",
	},
	"applied_deliveries": {
		Table: copyRuleOmit,
		Why:   "request keys: the webhook deliveries whose effects Dispatch applied; the copy receives no production delivery",
	},
	"delivery_owed_envelopes": {
		Table: copyRuleOmit,
		Why:   "production's merge and deploy envelopes whose timeline facts the delivery intake could not store, each with its subject and its payload as production's bus carried it, which the delivery reconcile replays (delivery/owed_deliveries.go); the copy replays no message of production's, and a payload is production's data, a pull request's text among it",
	},
	"event_recipients": {
		Table: copyRuleOmit,
		Why: "the static recipients of an event whose write recorded them (migration 20261223090100); no server code calls their writers " +
			"(store.CatchUpRecipients, store.DeleteUnlistedRecipients) or reads them, so the outbox finds every event's recipients through its lookups, " +
			"as it does for an event with no mark in event_recipients_written",
	},
	"event_recipients_written": {
		Table: copyRuleOmit,
		Why:   "the mark of each event whose recipients event_recipients holds, omitted with them",
	},
	"event_recipients_catch_up": {
		Table: copyRuleOmit,
		Why:   "the cursor of the pass that writes event_recipients for the events published before them, which its first run makes; omitted with them",
	},
	"event_write_ids": {
		Table: copyRuleOmit,
		Why:   "request keys: the write id of each committed write; the copy's writes make their own",
	},
	"artifact_retirements": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		NoEventIDCols: map[string]string{
			"updates_through":  "the highest version of the document room's own update log (doc_updates.version, doc_checkpoints.ceiling) at the retirement, 0 for none",
			"versions_through": "the number of the document's newest version (artifact_versions.number) at the retirement, 0 for none",
		},
		PKCols: []string{"artifact_id"},
		Why: "when each document was retired, and the newest version and room update it held then; the graph's sweep owes a retired document again whose " +
			"versions or updates run past these, and the copy writes a room of its own for a replica, so the copy names both again after the multiply (settleDocuments)",
	},
	"artifact_version_counts": {
		Table: copyRuleOmit,
		Why: "each document's kept count of its versions (migration 20261203071000), which artifact_versions' triggers (20261203071001) keep and the " +
			"multiply pauses; emptied after the multiply and counted again in one statement (settleDocuments), where the server's boot fill " +
			"(store.FillVersionCounts) would read each document by itself before it listens",
	},
	"person_answers": {
		Table: copyRuleOmit,
		Why: "one row for each answer and each reply of a person (migration 20261229063000), which nine triggers on events, comments, asks and artifacts keep and " +
			"the multiply pauses; emptied after the multiply and written again from the copy's own events and comments (settlePersonAnswers), so each replica's rows " +
			"name its own ask, event, reply, issue, document and project, and the server's pass over the table finds none to write; token_name is the name a person " +
			"gave a personal token, no part of the credential, and reads as the copied event or comment holds it, which the time shift masks",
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
		Table: copyRuleOwed,
		Why:   "the texts owed the decisions' reference forms, which the relay on refs_forms_owed's delete and the block edges' inserts owe, and the forms duty drains" + copyOwedWhy,
	},
	"refs_decisions_forms_seed_owed": {
		Table: copyRuleOwed,
		Why:   "the texts stored before the decisions' reference forms that owe them, which only their seed migration writes (20261126040600) and the forms duty drains" + copyOwedWhy,
	},
	"refs_result_forms_owed": {
		Table: copyRuleOwed,
		Why:   "the texts owed the check results' reference forms, which the relay on refs_forms_owed's delete owes and the forms duty drains" + copyOwedWhy,
	},
	"refs_store_forms_owed": {
		Table: copyRuleOwed,
		Why:   "the texts owed the stored texts' reference forms, which the relay on refs_forms_owed's delete owes and the forms duty drains" + copyOwedWhy,
	},
	"refs_one_source_owed": {
		Table: copyRuleOwed,
		Why: "the one source rule's live queue (migration 20261224033128): each text an older build indexed and settled, which the relay on refs_forms_owed's delete " +
			"owes this build's index (migration 20261224033129)" + copyOwedWhy,
	},
	"refs_one_source_seed_owed": {
		Table: copyRuleOwed,
		Why: "the one source seed's queue (migration 20261224033128): each text stored before the one source rule whose edges the rule moves, which only the forms " +
			"duty's seed writes (refs.SeedOneSourceBatch) and its drain takes only once the seed is finished (docs.Service.oneSourcePass); the seed reads no " +
			"source behind its cursor again (refs_one_source_seed_cursor). At a multiple above one, the copy's run of the seed to its end " +
			"saves the rows it owes beside the snapshot's, owed at the clone's recovery point (copyMultiplier.finishSeed)" + copyOwedWhy,
	},
	"file_text": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id"},
		TextCols:     []string{"text"},
		MetaTextCols: []string{"state"},
		PKCols:       []string{"artifact_id"},
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or ` + hiddenFileWhere("a") + `
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		Why: "the text of each uploaded file's latest version, which the copy's search-items step reads; the server writes no row for a file " +
			"that an agent session owns (artifact_versions_file_text)",
	},
	"file_text_search_owed": {
		Table: copyRuleOmit,
		Why: "the text files that search_items lacked when a server started, which its backlog lane queues one at a time (migration 20261229151922); " +
			"the copy's search-items step writes the row of every text file, and a server with DISPATCH_FILE_SEARCH=all lists here what is missing",
	},
	"file_text_backlog_turn": {
		Table:  copyRuleGlobal,
		PKCols: []string{"one"},
		Why:    "the one row that says when the file text extractor's backlog lanes may run their next batch (migration 20261229151922)",
	},
	"push_subscriptions": {
		Table: copyRuleOmit,
		Why:   "credentials: each browser's push endpoint and device keys (migration 20261221025214); the copy pushes to no browser",
	},
	"push_waits": {
		Table: copyRuleOmit,
		Why: "the push sender's record of the asks each subscribed person waits on, which each of its passes reconciles from the asks for the logins " +
			"push_subscriptions holds (push.Sender.reconcile); the sender runs on the copy, which sets the run's own DISPATCH_PUSH_VAPID_KEY, and the copy " +
			"omits push_subscriptions, so it finds no login and holds no wait",
	},
	"push_deliveries": {
		Table: copyRuleOmit,
		Why: "the push notifications owed each subscribed browser, which the sender owes only for a push_subscriptions row (push.Sender.reconcile); the " +
			"copy omits push_subscriptions, so it owes no delivery",
	},
	"search_text_versions_spec": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"id"},
		MetaTextCols: []string{"spec_vector", "fill_token"},
		PKCols:       []string{"id", "event_seq"},
		Why: "which issue versions of search_text_versions hold their spec's words without positions; a replica's row is narrowed as its source's is " +
			"(copyKeywordVectorSQL) and marked so, or textversions would narrow each again during the window; fill_token is the token of the keyword " +
			"fill's one cursor row, which the copy keeps (search_text_versions_fill), and a mark counts only under it",
	},
	"server_process_excerpts_owed_by_document": {
		Table: copyRuleOmit,
		Why:   "process rows: which live server processes owe excerpts by document",
	},
	"server_process_fence_protocols": {
		Table: copyRuleOmit,
		Why:   "process rows: which live server processes check the Legion fence; each process writes its own before its server_processes row",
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
	"session_moves": {
		Table: copyRuleOmit,
		Why:   "credentials: each box session's reservation and move of its id onto one of production's Sandboxes, by the Sandbox's uid (api/session_moves.go), which binds the session's pod tokens to that Sandbox and its person (api/broker_token.go); the copy runs no production Sandbox, and its callers present the run's own credentials",
	},
	"check_state_serials": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		PKCols:      []string{"issue_key"},
		Why:         "each issue's count of check.state_changed events; a replica holds its source issue's events, so it holds its count",
		NoEventIDCols: map[string]string{
			"serial":              "how many check.state_changed events the issue holds, the serial the newest carries, a count",
			"verification_serial": "the serial the issue's verification approval basis was last stamped at, a count of its check.state_changed events like serial",
		},
	},
	"check_state_sets": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"check_artifact_id"},
		IDCols:       []string{"checks", "pull_checks"},
		MetaTextCols: []string{"head_sha"},
		RepoCols:     []string{"repo"},
		PKCols:       []string{"issue_key", "repo", "head_sha"},
		Why:          "the checks and pull requests the last check.state_changed event named at each head of an issue; the settler compares its next states with them, so each replica keeps its source issue's",
		NoEventIDCols: map[string]string{
			"event_seq":           "the seq of the check.state_changed event that carried the set on its issue (events.seq), 0 for none, which each replica's events keep as their source's",
			"verification_serial": "the issue's serial (its count of check.state_changed events) at which the set's verification approval basis was stamped, a count",
		},
	},
	"check_states": {
		Table:         copyRuleReplicate,
		IssueKeyCol:   "issue_key",
		KeyCols:       []string{"issue_key"},
		UUIDCols:      []string{"check_artifact_id"},
		IDCols:        []string{"check_block_id", "ci_result_id", "ci_log_url", "ci_job_name"},
		MetaTextCols:  []string{"head_sha", "state", "reason", "roles", "ci_case"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"issue_key", "repo", "head_sha", "check_block_id"},
		Why:           "the state the settler last published for each check of an issue at each head; each replica keeps its source issue's, as it keeps the event that published it",
		NoEventIDCols: map[string]string{"event_seq": "the seq of the check.state_changed event that carried the state on its issue (events.seq), 0 for none, which each replica's events keep as their source's"},
	},
	"check_states_owed": {
		Table: copyRuleOmit,
		Why: "the check-state settler's queue of marks, which the check_states_owe triggers write and every process's settler drains " +
			"(api.Background.RunCheckStates); the copy keeps none: its truncate after the multiply (truncateNonKeptTables) drops production's marks " +
			"and those the replicas' inserts made, and each replica keeps its source issue's check_states, so the settler owes the copy nothing until " +
			"the run's writes mark an issue",
	},
	"ci_merged_head_runs": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo", "url"},
		IDCols:       []string{"head_sha", "check_key", "app_id"},
		MetaTextCols: []string{"name", "status", "conclusion", "observed_at", "source"},
		Why:          "the CI runs of each merged pull request's final head, by repo and head; a replica holds no pull request of its own",
	},
	"ci_check_maps": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"commit_sha", "blob_sha", "status_creator_login"},
		MetaTextCols: []string{"apps", "entries", "workflows"},
		Why:          "each version of a repository's CI checks map (.dispatch/ci-checks.yaml) the architecture importer read (architecture/ci_checks_map.go), by repo and blob, which the check-state settler reads at a head (cichecks), kept once, as merge_window_code_owners is; apps and entries hold check names, and workflows the path of each check's workflow file, by the name that entries gives the check" + copyPathsWhy,
	},
	"ci_check_map_heads": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"commit_sha"},
		Why:      "the version of each repository's CI checks map in force, by repo, naming its ci_check_maps row by foreign key; kept once with it",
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
		Table:    copyRuleGlobal,
		RepoCols: []string{"repository"},
		Why:      "each GitHub repository's generation, by repository; a replica holds no repository of its own",
	},
	"github_repository_visibility": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repository"},
		MetaTextCols: []string{"visibility"},
		Why:          "each GitHub repository's visibility as last validated, by repository; a replica holds no repository of its own",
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
		VectorCols:    []string{"embedding"},
		Why: "a replica holds its source's meaning vectors and no others, since production holds a vector for only some of its embeddings: the " +
			"multiply writes them from the source's rows, each with its replica's vector, while the embeddings triggers that would write one for " +
			"every replica's embedding are paused (copyQuietTables); the partitions, the default one among them, take this rule, and each row " +
			"routes to its project's partition, or to the default one where the server hides the project (store.HiddenProjectSQL)",
	},
	"meaning_vectors_fill": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"kind", "pause_before"},
		IDCols:       []string{"id", "backup_ref"},
		Why:          "the meaning-vector fill's single progress row; kept as the clone holds it, because truncating it removes the row the fill reads, and the multiply writes every replica's vectors from its source's (meaning_vectors)",
	},
	"meaning_vectors_owner_repairs": {
		Table: copyRuleOmit,
		Why: "a queue of meaning-vector owners to repair, which the owners' writes queue through their triggers (meaning_vectors_sync_owner) and the " +
			"maintenance sweep drains (store.RepairMeaningVectorOwners); the copy keeps none: its truncate after the multiply (truncateNonKeptTables) " +
			"drops production's owners and those the replicas' inserts queued, and the multiply writes each replica's meaning_vectors rows " +
			"from its source's, so the sweep owes the copy no repair until the run's writes queue one",
	},
	"meaning_vectors_repeat_queue": {
		Table: copyRuleOmit,
		Why: "a queue of the document and comment owners whose windows a write may have made or unmade a repeat of (migration " +
			"20261223070001), which the triggers on meaning_vectors and embeddings fill in the writer's transaction and the " +
			"repeat pass drains (store.MarkMeaningVectorRepeats); the copy's own inserts of every replica's windows queue each " +
			"replica's owner here, so kept, the run's repeat pass would start owing every replica owner of the multiple and read " +
			"the whole queue at each batch. The copy keeps none: its truncate after the multiply (truncateNonKeptTables) drops " +
			"production's queued owners and those the replicas' inserts queued, as it drops meaning_vectors_owner_repairs. In the " +
			"queue's place, the copy's repeat step (markRepeats), once every replica is written and before the copy builds an " +
			"index, sets the marks of each project's document and comment windows over 256 ranges of owners with " +
			"meaning_vectors_set_repeats, as the server does before a partition's first graph build " +
			"(store.BuildMeaningVectorIndexes): each replica of a repeated window is marked as its source is, and so is each " +
			"window of an owner production had queued, so a graph built after the copy holds the multiple of production's " +
			"windows. A graph that stands through the multiply took each replica's window at its insert, and the mark leaves " +
			"that entry dead until a vacuum's index pass or a rebuild of the graph, as a mark of the repeat pass does",
	},
	"meaning_vectors_stale_sweep": {
		Table:        copyRuleGlobal,
		IDCols:       []string{"after_owner"},
		MetaTextCols: []string{"after_kind"},
		Why: "the stale-copy sweep's one progress row (migration 20261222230009), which only that migration inserts and the " +
			"sweep reads first (store.SweepStaleMeaningVectorCopies); kept as the clone holds it. Where it is gone, the sweep " +
			"fails and is logged at each maintenance pass, while the owner repair, the repeat pass and the shrink sweep of the " +
			"same pass still run (api's maintenancePass). A sweep production finished stays finished, and one it left part way " +
			"resumes at its cursor, an owner's kind and id, over the multiplied partitions, deleting the stale copies the clone " +
			"holds and none of the replicas', whose copies the embeddings triggers write as the copy writes them. A row the " +
			"copy's own migration inserts, where the dump predates that migration, is not done and has no cursor: the copy's " +
			"sweep reads every copy at the multiple from the first owner, 10 batches a pass, and deletes none",
	},
	"meaning_vectors_residency": {
		Table: copyRuleOmit,
		Why: "unlogged: each graph a prewarm pass read into shared buffers (migrations 20261221080933, 20261223070100), by the " +
			"OIDs and file nodes of production's partitions and graphs and the epoch of production's server start, which a " +
			"search reads to walk a graph (store.ReadMeaningReach); a restored instance's buffers hold none of it, and its " +
			"objects have other OIDs. The copy keeps none, so its server reads each graph cold until its own prewarm records " +
			"it, as after a restart",
	},
	"meaning_vectors_residency_epochs": {
		Table: copyRuleOmit,
		Why: "unlogged: the one epoch of the server's current start, by production's pg_postmaster_start_time (migration " +
			"20261221080933); the copy keeps none, so the copy's first prewarm pass makes its own " +
			"(store.MeaningVectorResidencyEpoch) and no residency row of production's counts",
	},
	"merge_bot_staging_cancels": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		MetaTextCols: []string{"work"},
		Why:          "the merge bot's cancels of each staging's runs, by repo; a replica holds no pull request of its own",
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
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"prefix_key"},
		Why:      "the merge bot's index of each staging's prefixes, by repo, which goes with merge_bot_stagings",
	},
	"merge_bot_staging_pushes": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"ref"},
		MetaTextCols: []string{"reason", "retry", "dispatch_refusal"},
		Why:          "the merge bot's pushes of each staging's refs, by repo; a replica holds no pull request of its own",
	},
	"merge_bot_stagings": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"base_sha", "sha", "tree", "commits"},
		MetaTextCols: []string{"members", "retried", "verdict", "halves", "unknown_reason", "ended_mode", "discard_reason", "landing_failure",
			"started_mode", "consumed_half_reasons"},
		Why: "the merge bot's stagings of each repo's pull requests; a replica holds no pull request of its own",
	},
	"merge_bot_merges": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"main_before", "stack_request", "drain_id"},
		MetaTextCols: []string{"action", "refused_reason", "layers", "refused_kind", "failure_plan"},
		Why:          "the merge bot's merges of each staging, by repo, which goes with merge_bot_stagings; a replica holds no pull request of its own",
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
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"head", "comment_id"},
		Why:      "the merge bot's record of each pull request it told about a staging, by repo",
	},
	"merge_bot_tree_checks": {
		Table:        copyRuleGlobal,
		RepoCols:     []string{"repo"},
		IDCols:       []string{"head_sha", "head_ref", "base_sha"},
		MetaTextCols: []string{"kind", "members", "verdict", "state", "conclusion", "check_runs", "revoked_reason"},
		Why:          "the merge bot's tree checks of each repo's heads; a replica holds no pull request of its own",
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
		Why:      "the former heads of each open or merged pull request, by repo and number, which goes with pull_request_heads and proves a carried result's source (api.prepareResultCarry); a replica holds no pull request of its own",
	},
	"server_process_rank_lock_order": {
		Table: copyRuleOmit,
		Why:   "process rows: each live server process's rank lock order",
	},
	"server_process_search_upkeep": {
		Table: copyRuleOmit,
		Why:   "process rows: which live server processes do the search upkeep",
	},
	"server_process_version_forms": {
		Table: copyRuleOmit,
		Why:   "process rows: the highest version form each live server process reads (processes.VersionForms)",
	},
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
	"check_result_supersessions": {
		Table:     copyRuleReplicate,
		UUIDCols:  []string{"later_result_id", "earlier_result_id"},
		ActorCols: []string{"recorded_by"},
		TextCols:  []string{"reason"},
		IDCols:    []string{"earlier_context", "later_context"},
		PKCols:    []string{"later_result_id"},
		PrivateScrubWhere: `exists (select from check_results r join issues i on i.key in (r.issue_key, r.check_issue_key)
			where r.id = t.later_result_id and (i.project_key = any($1::text[])
				or exists (select from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))`,
		Why: "a later check result's annotation of its earlier measurement, with both results in the same replica",
	},
	"check_state_pull_scope_owed": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		PKCols:      []string{"issue_key", "generation"},
		Why:         "each producer transaction's outstanding pull-scope mark, preserved beside each replica's issue",
	},
	"delivery_rank_order_wakes": {
		Table: copyRuleOmit,
		Why: "a queue of projects whose committed order the server has yet to publish, by the id of the transaction that moved it (migration 20261227025657), " +
			"which the server empties as it publishes (runRankOrders); the ids are of production's database, and a kept row would keep the wake of the " +
			"copy's own transaction of that id out of the queue",
	},
	"doc_room_state": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"artifact_id", "owner"},
		PKCols:       []string{"artifact_id"},
		ReplicaWhere: `exists (select from artifacts a where a.id = t.artifact_id)`,
		PrivateScrubWhere: `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
		NoEventIDCols: map[string]string{
			"generation":  "how many times the document's stored history was pruned, rebuilt or deleted, a count",
			"head":        "the version the document's stored history stands at",
			"owner_fence": "how many times a server process took the document, a count",
		},
		Why: "live room state follows its artifact and is reconciled after reseeding; removal tombstones without artifacts remain once; " +
			"owner names a server process of production, so no row of the copy keeps it or its owner_fence (settleRoomHeads)",
	},
	"issue_close_requests": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"request_id"},
		ActorCols:    []string{"actor"},
		TextCols:     []string{"reason", "request_reason"},
		IDCols:       []string{"children"},
		MetaTextCols: []string{"outcome", "code"},
		PKCols:       []string{"issue_key", "request_id"},
		NoEventIDCols: map[string]string{
			"expected_revision": "the issue's last event sequence that the close request expected (issues.last_seq)",
			"revision":          "the issue's last event sequence that the answer read (issues.last_seq)",
		},
		Why: "each issue's durable close answer, retaining its request identity and child references within its replica",
	},
	"project_repository_ids": {
		Table:         copyRuleGlobal,
		ProjectKeyCol: "project",
		KeyCols:       []string{"project"},
		RepoCols:      []string{"repo"},
		PKCols:        []string{"project", "repo"},
		Why:           "the repository identity observed for each shared project and repository name",
	},
	"qualified_need_activation": {
		Table:    copyRuleGlobal,
		UUIDCols: []string{"fence"},
		Why:      "the deployment's schema-reader activation fence, kept once without changing its state",
	},
	"qualified_need_legacy_instances": {
		Table:    copyRuleGlobal,
		UUIDCols: []string{"instance"},
		Why:      "the deployment's recorded legacy process identities, kept once with its activation fence",
	},
	"repository_default_branch_read_retries": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		PKCols:   []string{"repo"},
		Why: "the next read time of each repository's default branch, and whether the write of an answer failed before that wait (write_failed), shared with its " +
			"pull requests",
	},
	"repository_default_branches": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"default_branch"},
		PKCols:   []string{"repo"},
		Why: "the observed default branch of each repository, shared with its pull requests; corrections_after is the number of the last pull request that the " +
			"server corrected for a changed branch, and it stays, since the copy holds each pull request once (pull_request_heads)",
	},
	"workflow_merge_inclusions": {
		Table:    copyRuleReplicate,
		RepoCols: []string{"repo"},
		IDCols:   []string{"reported_sha", "head_sha", "merge_sha"},
		UUIDCols: []string{"accepted_attempt", "accepted_report"},
		PKCols:   []string{"repo", "reported_sha", "head_sha", "merge_sha", "accepted_attempt", "repository_id", "pull_number", "accepted_report", "pull_request_id"},
		NoEventIDCols: map[string]string{
			"repository_id":   "GitHub's id of the repository, 0 where the read named none",
			"pull_number":     "GitHub's number of the pull request in its repository, 0 where the read named none",
			"pull_request_id": "GitHub's id of the pull request, 0 where the read named none",
		},
		ReplicaWhere: `loadtest_copy.uid(t.accepted_attempt, $1) <> t.accepted_attempt
			or loadtest_copy.uid(t.accepted_report, $1) <> t.accepted_report`,
		PrivateScrubWhere: `exists (select from workflow_run_reports r join issues i on i.key = r.issue_key
			where r.id = t.accepted_report and (i.project_key = any($1::text[])
				or exists (select from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))`,
		Why: "each inclusion observation binds the shared repository commits to its own replica's accepted attempt and report",
	},
	"workflow_people_waits": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"id", "ask_id"},
		EventIDCols: []string{"declaration_event", "acknowledged_event"},
		PKCols:      []string{"issue_key", "id"},
		NoEventIDCols: map[string]string{
			"ask_revision": "the sequence of the ask's event that the wait names (events.seq), which each replica's event keeps as its source's",
		},
		Why: "each issue's declared people wait, naming its own ask revision and events",
	},
	"workflow_plan_cancellation_answers": {
		Table:        copyRuleReplicate,
		UUIDCols:     []string{"plan_id"},
		IDCols:       []string{"request_body", "answer"},
		MetaTextCols: []string{"plan_kind"},
		EventIDCols:  []string{"event_id", "event_ids"},
		PKCols:       []string{"plan_id", "plan_version"},
		ReplicaWhere: copyWorkflowReplicaWhere("t.plan_kind", "t.plan_id"),
		PrivateScrubWhere: `exists (select from workflow_tuples owner join issues i on i.key = owner.to_id
			where owner.from_kind = t.plan_kind and owner.from_id = t.plan_id
			  and owner.kind = 'part_of' and owner.to_kind = 'issue' and owner.asserted
			  and (i.project_key = any($1::text[]) or exists (select from graph_nodes n
			      where n.kind = 'issue' and n.id = i.key and n.visibility = 'author')))`,
		NoEventIDCols: map[string]string{
			"plan_version": "the version of the plan that the answer is for, counted within the plan",
		},
		Why: "each plan's durable cancellation answer and the events committed with it, beside the replica's plan",
	},
	"workflow_run_report_acceptances": {
		Table:        copyRuleReplicate,
		IDCols:       []string{"key_owner", "request_key", "submitter_session"},
		MetaTextCols: []string{"request_digest"},
		UUIDCols:     []string{"receipt_id"},
		TextCols:     []string{"original_reply"},
		PKCols:       []string{"key_owner", "request_key"},
		PrivateScrubWhere: `exists (select from workflow_run_reports r join issues i on i.key = r.issue_key
			where r.id = t.receipt_id and (i.project_key = any($1::text[])
				or exists (select from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))`,
		Why: "each accepted report's durable request key and saved JSON reply, remapped with its receipt",
	},
	"workflow_run_report_refusals": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"run_id"},
		IDCols:       []string{"key_owner", "request_key", "submitter_session"},
		TextCols:     []string{"reason"},
		MetaTextCols: []string{"code", "request_digest"},
		PKCols:       []string{"key_owner", "request_key"},
		Why:          "each refused report's durable request and answer, bound to its replica's run and submitting session",
	},
	"workflow_task_attempt_inputs": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"attempt", "input_attempt"},
		PKCols:      []string{"issue_key", "attempt", "input_attempt"},
		Why:         "each attempt's immutable input edges, entirely within its issue replica",
	},
	"workflow_task_attempts": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key", "team_project"},
		UUIDCols:    []string{"id", "team_run", "previous_attempt", "failure_round", "plan_id"},
		IDCols:      []string{"task_key", "task_id", "fix_check"},
		TextCols:    []string{"task"},
		PKCols:      []string{"issue_key", "id"},
		NoEventIDCols: map[string]string{
			"plan_version": "the version of the plan that the attempt took its task from, counted within the plan",
		},
		Why: "each immutable task attempt belongs to its replica's team, plan and previous attempt; its task's team_issue, which bounds the launches of the attempt " +
			"(record_launch_team_lifecycle), and child_issue stay issue keys in a private attempt, and each replica's name its own issues",
	},
	"workflow_task_attempt_keys": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key", "team_project"},
		UUIDCols:    []string{"id", "plan_id"},
		IDCols:      []string{"task_key", "task_id"},
		PKCols:      []string{"issue_key", "id"},
		KeptBy:      "workflow_task_attempt_keys_insert, workflow_task_attempt_keys_update, workflow_task_attempt_keys_delete",
		Why:         "the columns of each attempt by which the issue lists pick one, which the triggers of workflow_task_attempts write for each replica as the copy writes its attempt",
	},
	"workflow_task_attempt_keys_fill": {
		Table:    copyRuleGlobal,
		KeyCols:  []string{"after_issue_key", "ceiling_issue_key"},
		UUIDCols: []string{"after_id", "ceiling_id"},
		PKCols:   []string{"singleton"},
		Why: "how far the server's fill of workflow_task_attempt_keys has come, one row, which only its migration inserts; a fill that has not ended starts again " +
			"(settleNewerTables), since its place is in the order of the issue keys, and the copy renames some",
	},
	"workflow_task_carried_heads": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"receipt_id"},
		RepoCols:     []string{"repository"},
		MetaTextCols: []string{"base_ref"},
		IDCols:       []string{"base_sha", "head_sha", "joined_scopes", "landed_sha", "joined_approvals"},
		PKCols:       []string{"issue_key", "repository", "pull_request", "base_ref", "head_sha", "receipt_id", "base_sha"},
		Why:          "each issue's carried delivery proof, naming its replica's receipt and shared repository heads; every replica keeps base_ref, the shared repository's branch, as the pull request it carries does",
	},
	"workflow_task_ci_failures": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"source", "fix", "round"},
		RepoCols:    []string{"repo"},
		IDCols:      []string{"head", "check_id", "ci_result_id", "log_url"},
		TextCols:    []string{"job_name"},
		PKCols:      []string{"issue_key", "source", "repo", "head", "check_id"},
		NoEventIDCols: map[string]string{
			"serial": "the issue's serial (its count of check.state_changed events) that carried the failure, a count",
		},
		Why: "each recorded CI failure binds its replica's source and fix attempts to their failure round",
	},
	"workflow_task_defects": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"attempt", "receipt"},
		PKCols:      []string{"issue_key", "attempt", "receipt"},
		Why:         "each task defect names an attempt and report receipt within its issue replica",
	},
	"workflow_task_failure_rounds": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"id", "inputs", "members", "failed", "reports", "released", "merged_into"},
		PKCols:      []string{"issue_key", "id"},
		Why:         "each failure round's attempt sets and merge target are scoped to its own issue replica",
	},
	"workflow_task_github_readiness_owed": {
		Table:       copyRuleGlobal,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		RepoCols:    []string{"repository"},
		IDCols:      []string{"head", "basis"},
		PKCols:      []string{"issue_key", "repository", "number"},
		Why:         "the readiness each task's pull request was last seen with, and whether its issue is still owed an event; kept once, since a replica owns no pull request, and an event owed to it would be its source's again",
	},
	"workflow_task_import_continuations": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"run_id"},
		TextCols:    []string{"contents"},
		PKCols:      []string{"issue_key", "run_id"},
		Why:         "each resumed imported run's immutable continuation, separate from the first import",
	},
	"workflow_task_imports": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"import_id", "plan_id"},
		TextCols:    []string{"contents"},
		PKCols:      []string{"issue_key"},
		Why:         "the immutable first task import and its original answer, with references mapped within each replica",
	},
	"workflow_task_pull_requests": {
		Table:       copyRuleGlobal,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		RepoCols:    []string{"repo"},
		IDCols:      []string{"task_key", "original_author"},
		TextCols:    []string{"original_branch"},
		PKCols:      []string{"repo", "number"},
		Why:         "the single original task associated with each shared pull request, kept beside its source issue; the key allows one task for a pull request, so a replica's task cannot bind it",
	},
	"workflow_task_readiness_base_tips": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		IDCols:   []string{"base_ref", "sha"},
		PKCols:   []string{"repo", "base_ref"},
		Why:      "the latest observed base tip of each shared repository branch",
	},
	"workflow_task_readiness_repositories": {
		Table:    copyRuleGlobal,
		RepoCols: []string{"repo"},
		PKCols:   []string{"repo"},
		Why:      "the repositories whose pull requests the server is configured to watch for tasks' readiness, kept once with the shared repositories",
	},
	"workflow_task_slots": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key"},
		UUIDCols:    []string{"attempt", "result_attempt", "release_id", "fixes_defect"},
		IDCols:      []string{"task_key", "task_id", "archive"},
		TextCols:    []string{"cancel_reason"},
		PKCols:      []string{"issue_key", "task_key"},
		NoEventIDCols: map[string]string{
			"readiness_revision": "how many times the slot's readiness changed, a count",
		},
		Why: "each issue's task custody and retained result, naming attempts within its own replica",
	},
	"workflow_task_take_requests": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "issue_key",
		KeyCols:     []string{"issue_key", "team_project"},
		UUIDCols:    []string{"request_id", "team_run", "attempt"},
		IDCols:      []string{"task_key"},
		PKCols:      []string{"issue_key", "request_id"},
		NoEventIDCols: map[string]string{
			"readiness_revision": "the readiness revision of the slot that the take named, a count",
		},
		Why: "each durable task-take answer, with a separate request identity and attempt in its replica",
	},
	"workflow_task_waits": {
		Table:        copyRuleReplicate,
		IssueKeyCol:  "issue_key",
		KeyCols:      []string{"issue_key"},
		UUIDCols:     []string{"id", "attempt"},
		IDCols:       []string{"session"},
		TextCols:     []string{"waiting_on"},
		MetaTextCols: []string{"end_reason"},
		PKCols:       []string{"issue_key", "id"},
		Why:          "each task launch's declared wait, bound to its replica's attempt and session",
	},
	"issue_continuations": {
		Table: copyRuleOmit,
		Why:   "the kept lists of the continued issue lists, each read for 15 minutes by the caller whose page token names it; no caller of the copy holds a token of production's",
	},
	"issue_continuation_keys": {
		Table: copyRuleOmit,
		Why:   "the issue keys of the lists of issue_continuations, which go with them",
	},
	"issue_list_times": {
		Table:       copyRuleReplicate,
		IssueKeyCol: "key",
		KeyCols:     []string{"key"},
		PKCols:      []string{"key"},
		KeptBy:      "issues_issue_list_times_insert, issues_issue_list_times_update",
		Why:         "the times each issue list is ordered by, beside the issue's key, which the triggers of issues write for each replica as the copy writes its issue",
	},
	"agent_sessions": {
		Table: copyRuleOmit,
		Why:   "each agent session's project and who used it, which the server's key fill writes again from the events; no session of production goes on in the copy, and a server writes the row of each session that the load starts itself",
	},
	"session_history_complete": {
		Table: copyRuleOmit,
		Why: "the time from which agent_sessions holds every use of a session; the copy keeps no row of agent_sessions, so the time does not hold there, " +
			"and without it the server takes nobody for a session's reader",
	},
	"session_tuple_marks": {
		Table: copyRuleOmit,
		Why:   "the sessions whose stored keys have still to pass to their graph tuples; the copy keeps neither those keys nor the sessions, so none has",
	},
	"key_fills": {
		Table: copyRuleOmit,
		Why:   "how far the server's fill of each table's stored keys has come; the scrub empties those keys (copyEmptyColumns), so a fill of the copy begins at its first step",
	},
	"key_fill_control": {
		Table:        copyRuleGlobal,
		MetaTextCols: []string{"stopped_because", "last_repair", "waits_for", "rest_by"},
		PKCols:       []string{"singleton"},
		Why: "the one row that pauses and paces the server's own fill of the stored keys, which only its migration inserts; the scrub pauses it and forgets " +
			"production's run (emptyStoredKeys), so no server on the copy begins a fill by itself",
	},
	"question_document_removals": {
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		PKCols:   []string{"artifact_id"},
		Why: "the documents that are gone, by which the server's stamps tell a revision of a removed document from one whose document they do not find; " +
			"each replica's revisions name the replica of the document, and its removed_xid, which nothing reads, is the copy's own",
	},
	"artifact_version_pass_owed": {
		OwnTimes: true,
		Table:    copyRuleReplicate,
		UUIDCols: []string{"artifact_id"},
		PKCols:   []string{"artifact_id"},
		Why: "the documents whose older versions the server's version pass has still to store as deltas; the multiply pauses the trigger of artifact_versions that marks a document " +
			"(copyQuietTables), so each replica is owed as its source is, and the copy waits for no pass, since a server can run with it off; " +
			"the server that migrates the copy can stamp a mark after the recovery point, which keeps its time",
	},
	"artifact_version_pass_sweep": {
		OwnTimes: true,
		Table:    copyRuleGlobal,
		Why: "the version pass's one sweep row, which only its migration inserts and which the pass reads its progress from; an unfinished sweep's cursor goes back to its " +
			"start (settleNewerTables), since a replica's id can sort before it; a time that the server wrote on the copy after the recovery point stays",
	},
	"workflow_step_order": {
		Table: copyRuleOmit,
		Why: "each task's runs in their order, which triggers of workflow_nodes and workflow_tuples keep; written again after the multiply from the copy's own runs by the server's " +
			"function (settleNewerTables), so that each run counts once",
	},
	"workflow_step_fill": {
		Table:    copyRuleGlobal,
		UUIDCols: []string{"after_id"},
		Why: "the one progress row of the workflow step order's fill, which only its migration inserts and the server reads at boot; kept as the clone holds it, since a fill that goes on " +
			"finds each later run in its order already and changes no row",
	},
	"anchor_artifact_spelling_fill": {
		OwnTimes: true,
		Table:    copyRuleGlobal,
		PKCols:   []string{"singleton"},
		Why: "the one progress row of the pass that rewrites old spellings of a document's id in the anchors of comments and asks, which only its migration inserts, and without " +
			"which the server gives the pass up (docs.ErrAnchorArtifactSpellingFillGone); it holds two counts and no place, so an unfinished pass goes on in the copy; started_at gives the " +
			"pass's length in one log line, so it moves with the shift, and one that a server wrote on the copy after the recovery point stays",
	},
}
