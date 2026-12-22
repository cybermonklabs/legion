// Package keyedwrite holds what KEY_COMMITTED rests on (markRequestKeyCommitted,
// internal/dispatch/api/request_keys.go): every write a keyed route makes commits in a
// transaction the shared pool opens, so the commit step marks the request's key committed with
// the write itself. A keyed route is a POST or a PATCH, and a PUT or a DELETE of a route the rules
// of /api/v2 bind, which leaves out the routes /api/v1 alone serves, the INFRA-979 tree's rows and
// the test hooks (keyedMethod). A write made as a bare pool statement commits on its own and marks
// nothing; the process dying after it, before the answer is kept, leaves a key a repeat takes
// over, and the write is made twice.
//
// The rule reads the server program as package program summarises it, in each root pass whose
// closure holds package api, and each keyed route's handler from api's route table (package
// routes). From each handler it follows everything the handler runs while its commit step is
// live: its own calls, a go statement's and a deferred one's, and every function it hands any
// call, written in place or stored in a variable it is handed, a Go method's or time.AfterFunc's
// included, since a handler that waits for them runs them inside its request. Only work handed
// to the Go of the server's background tracker (its field detached, a duty.Work) runs after the
// handler's commit step has stopped; the Go of every other duty.Work is followed. Stops names,
// each with its reason, the functions whose work is no write of the request's.
//
// In every function it reaches, a write statement run on the shared pool itself or on another
// pool or connection of PoolStatementReceivers is reported, and so is a CopyFrom or a SendBatch on
// one, a transaction begun on one of the others, which the commit step never joins, unless it is
// read-only, and a statement whose SQL the rule cannot read at all, since it cannot be told from a
// write. A statement's SQL is read as package sqltext folds it, through the caller that names it
// where its function takes it as a parameter it never assigns, and a statement that calls a SQL
// function of WritingSQLFunctions counts as a write. Allowed names the bare writes a keyed route
// may make, each with its reason.
//
// A statement sent through an interface that may hold a pool (an Exec, a Query or a QueryRow of
// an interface that has no Commit, such as api's queryer) is judged the same way on each keyed
// path where a pool, or a value the rule cannot place, reaches that interface. Where it is sent on
// a parameter of its function that the function never assigns, the rule follows that parameter up
// each reached call of the function: a variable or field there whose type has a Commit, a
// transaction, runs it inside itself and leaves that path nothing to judge; a parameter of the
// caller of an interface that may hold a pool is followed further; any other value (a pool, a
// struct that embeds one, a local, a call's result) may be the pool, and so may a call the rule
// cannot follow: a function it is handed as a value runs where the parameter it is handed through
// is called, and where the rule cannot follow that parameter to every call of it (a parameter
// stored, a callee it cannot read), the function's statements are judged where they are sent. Its
// SQL, where it is a parameter its function never assigns, is read from the argument each caller
// on that path names, and from that caller's callers where it is such a parameter in turn. A
// batch sent through such an interface is outside the rule: what a batch queues is often queued
// by a function its sender is handed as a value, which the rule could judge only blind.
//
// The rule is held to what it must see, so it cannot pass by seeing nothing: the functions of
// Reached are reached, each of ReadsThroughAPool makes a bare pool statement and each of
// ReadsThroughAnInterface sends a statement through an interface, each statement of
// SentOnThePool has a keyed path that hands it a pool and none of SentInATransaction has one,
// each of ReadThroughCallers that is reached has its SQL read through its callers, a function
// literal of each of GoroutineWork is reached, each function of CalledThroughAParameter has a
// reached call in the function its entry names, and each call of HandedInAVariable hands its
// callee the functions its entry names through a variable. An entry of a census whose function
// is gone is reported, at its package's clause, and so is a route declaration whose method,
// pattern, handler, test-hook mark, versions or INFRA-979 mark the route reader cannot read. A
// stop whose reason rests on what the code holds is held to it: in package store's own pass, the
// owner row wait (waitForOwnerRow) sends one batch of statements that write no row
// (reportRowWait).
package keyedwrite

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/copylockorder"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, every bare write a keyed
// route's handler reaches outside the transactions the commit mark hooks, and every census entry
// the rule no longer sees as it says.
var Analyzer = &analysis.Analyzer{
	Name:     "keyedwrite",
	Doc:      "reports a bare pool write, CopyFrom, SendBatch, unreadable statement or non-read-only transaction on another pool, and a write or unreadable statement sent through an interface that may hold a pool on a path that hands it one, that a keyed route's handler reaches in the non-test files of the program outside the shared pool's transactions, which the commit step that marks the request's key committed never joins, and a stale entry of keyedwrite's censuses",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run:      run,
}

// SharedPool is the shared pool's type: its transactions take the commit step a keyed request's
// context carries (store.WithBeforeCommit), and its bare statements do not.
const SharedPool = "github.com/sjawhar/envoy/internal/dispatch/store.Pool"

// PoolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool, so outside the commit step: the shared pool's own bare statements, and every
// pool or connection handed out beside it, whose transactions the step never joins either.
var PoolStatementReceivers = []string{
	SharedPool,
	"github.com/jackc/pgx/v5/pgxpool.Pool",
	"github.com/jackc/pgx/v5/pgxpool.Conn",
	"github.com/jackc/pgx/v5.Conn",
}

// Function is a function of the module: the file, relative to packages/envoy, whose package
// declares it, and its name there, "F" or "Recv.M".
type Function struct {
	File, Name string
}

// Exception is a function the rule treats apart, with the reason it may.
type Exception struct {
	Function
	Reason string
}

// pool is the reason of each statement method of the shared pool in Stops.
const pool = "the pool itself: its statement methods are what the rule looks for at their call sites"

// Stops are the functions the rule does not follow, each with the reason what it runs is no write
// of the request's.
var Stops = []Exception{
	// Resolving the caller writes the credential's and the person's own bookkeeping (a personal
	// token's last use, a sign-in's person and session rows). keyedWrites resolves a keyed
	// request's caller before its key is claimed and hands the handler that resolution
	// (resolvedCallerKey), so none of it runs under the key.
	{Function: Function{"internal/dispatch/api/server.go", "server.optionalActor"}, Reason: "the caller is resolved before the key is claimed"},
	// The pull requests GitHub names for a recorded result's commit, read and stored after that
	// result's own transaction committed and marked the request's key. The rows are keyed
	// (repo, number) and hold what GitHub says, so a repeat after a takeover writes exactly the
	// same rows; a failure is only logged, and the result is never undone for it.
	{Function: Function{"internal/dispatch/api/results.go", "server.readThroughPullRequests"}, Reason: "stores what GitHub says about a commit's pull requests, after the result marked its key"},
	// The mark of the head rows of the pull requests an issue write's links added or removed, made
	// after that write's transaction committed and marked the request's key
	// (leaveRelinkedHeadsUnread), as a try of its own (store.Pool.TryExec). The mark leaves rows
	// unread for the reconcile's next read, so a repeat after a takeover marks the same rows unread
	// again; a failure is only logged.
	{Function: Function{"internal/dispatch/delivery/pull_request_heads.go", "Attributor.LeaveLinkedHeadsUnread"}, Reason: "marks the changed links' head rows unread after the issue's write marked its key, which a repeat marks again"},
	// A landing's move of its bytes out of the rows that guarded them
	// (docs.PgVersioned.moveLandedGuards), which a mover of the docs Service runs once the
	// transaction that stored the landing has committed and its writer holds no lock
	// (moveLandedLater). The landing's own row already holds those bytes, so the move changes no
	// document a read answers; each batch rewrites its rows and drops their markers in one
	// transaction, and a move that does not end is finished at the room's next load
	// (moveHeldGuardsLater), so a repeat of the request has nothing of it to make again.
	{Function: Function{"internal/dispatch/docs/guarded_moves.go", "Service.runGuardMoves"}, Reason: "moves a stored landing's bytes out of their guarded rows after it committed, which the room's next load finishes where this process does not"},
	// A write past the decode cap rebuilding its document ahead of it (docs.Service.rebuildAhead,
	// which readyRebuild runs before the write's next attempt begins): on a connection of its own it
	// waits for the document's room lock at session level, loads the stored document and writes it
	// as one seed row above a floor, in a transaction of its own, so a read answers the same
	// document after it as before. A repeat of the request finds the document rebuilt and rebuilds
	// nothing, and the write itself runs afterwards in a transaction of the shared pool with ctx's
	// commit step.
	{Function: Function{"internal/dispatch/docs/upload_rebuild.go", "Service.rebuildAhead"}, Reason: "rebuilds the stored document as one row before the write's transaction, which changes no document a read answers and which a repeat finds made"},
	// The deleter of the history a rebuild superseded (docs.Service.runSupersededDeletes), which
	// deleteSupersededLater starts once the rebuild's transaction has committed: each batch, a
	// transaction of its own, deletes rows below a document's floor, which no read reads, and the
	// next rebuild's pass or the compaction sweep's finishes a pass that does not end.
	{Function: Function{"internal/dispatch/docs/history_floor.go", "Service.runSupersededDeletes"}, Reason: "deletes rows below a rebuilt document's floor after the rebuild committed, which no read reads and the next pass finishes"},
	// The wait of a write whose try was refused (store.TryWrite, WriteBatch.QueueTry), made once
	// that write's transaction has rolled back: it sends the refused statement again in tries it
	// always rolls back (probeHeldInsert), so it writes nothing that stays, and the write that
	// follows runs in a transaction of the shared pool with ctx's commit step.
	{Function: Function{"internal/dispatch/store/hold.go", "Pool.WaitForRefusedTry"}, Reason: "probes a refused try's statement in transactions it always rolls back, which write nothing that stays"},
	// The first round trip of a try outside its caller's transaction (store.BeginTry): one batch on
	// the try's own connection of BEGIN and a select of set_config calls local to that transaction,
	// the try's bounds and its application_name, so they are in force before the try's statement is
	// parsed. The batch writes no row; the rule refuses every bare SendBatch whatever it sends, so it
	// stops here. The statement each caller then sends on that connection is judged where it is
	// sent.
	{Function: Function{"internal/dispatch/store/hold.go", "BeginTry"}, Reason: "begins a try's own transaction with its local bounds, which writes no row"},
	// A document's newest version at a cut, read in one batch of one or two selects on the bare
	// pool (versionAtTheCut), only where the context carries a cut: by the text read
	// (documentText), which the answers of PATCH /api/v2/artifacts/{id} and of the /api/v2
	// uploads share through artifactRowsV2, by the block route and by the checks' read. At a cut
	// the store sends the batch in a read-only transaction of its own (store.Pool.SendBatch),
	// which refuses every write.
	{Function: Function{"internal/dispatch/api/document_as_of.go", "server.versionAtTheCut"}, Reason: "reads at a cut, which no keyed write's context carries"},
	// A held transaction of the shared pool (store.Pool.BeginHolding, which api's beginHolding and
	// store.Pool.BeginHoldingAndLock call). Before its BEGIN it waits for the hold's session-level
	// advisory locks on the connection it takes from the pool (holdRun.begin,
	// waitForSessionLockUntil), reads owner_lock's hash order for a step of several owners
	// (ownerHoldOrder) and, where it fails, gives every lock back (duty.FreeSessionLock of
	// pg_advisory_unlock_all): lock bookkeeping, which writes no row. It then begins on that
	// connection and hands back the transaction wrapped as store.Pool.begin wraps its own
	// (trackedTx), with the commit step ctx carries, which marks the request's key before COMMIT;
	// with nothing to hold or check it is store.Pool.begin. The check a step runs
	// (store.HoldStep.Then) is its caller's own function, which the walk follows from the call that
	// hands it to Then; and a raw pool or connection outside BeginHolding, api's beginHolding
	// included, is still refused.
	{Function: Function{"internal/dispatch/store/hold.go", "Pool.BeginHolding"}, Reason: "opens a transaction of the shared pool that takes ctx's commit step, after lock waits that write no row"},
	// A held run of the shared pool (store.Pool.RunHolding, which api's writeHoldingCommentOwners
	// calls). It waits for the steps' session-level advisory locks as BeginHolding does, and for
	// each step's rows in tries on the same connection (waitForHeldRows: each try a transaction of
	// its own whose first round trip sets the bounds, then the step's wait statement): lock
	// bookkeeping, and for a comment list with no watermark row the row itself, made at the value a
	// missing row reads as (commentWatermarkMade), which a repeat finds made and writes again as
	// nothing. Each attempt then begins on that connection, takes the keys and the rows without
	// waiting, and runs the attempt its caller passes - a function the walk follows from that call
	// - in the transaction wrapped as store.Pool.begin wraps its own (trackedTx), with the commit
	// step ctx carries. A TryWrite's busy statement is probed in a transaction the run rolls back
	// (probeHeldInsert), which writes nothing that stays.
	{Function: Function{"internal/dispatch/store/hold.go", "Pool.RunHolding"}, Reason: "runs its caller's attempt in a transaction of the shared pool that takes ctx's commit step, after lock and row waits that write no row but a missing comment watermark at the value it reads as"},
	// The owner row wait a held attempt's retry makes once that attempt's transaction has ended
	// (store.RetryHeld, through HoldRowsBusy.Wait and Pool.WaitForOwnerRows): one transaction per
	// try, which it rolls back. Its first round trip (store.BeginTry) begins it and sets
	// lock_timeout and statement_timeout local and the hold's application_name where it names one;
	// the row's lock follows in a batch of its own - the owner's key selected at the no-key-update
	// or the share level, one of a level's row locks (ownerLockLevel.rowLocks), which the try's end
	// gives back. None of it writes a row. reportRowWait holds the function to that, in package
	// store's own pass: its one pool statement is the row's SendBatch, every statement it queues
	// reads as no write or is the row's statement, and package store sets that only from a level's
	// row locks, each of which reads as no write.
	{Function: Function{"internal/dispatch/store/ownerlock.go", "waitForOwnerRow"}, Reason: "waits for an owner row in a rolled-back transaction of set_config and a row lock, which writes no row"},
	// A read of stored display trees (texttrees.Table.ReadKeys): each slice of at most a thousand
	// keys is one batch, its own implicit transaction, of its statement_timeout set local and one
	// select of text_trees, which writes no row.
	{Function: Function{"internal/dispatch/texttrees/texttrees.go", "Table.readSlice"}, Reason: "reads stored display trees in a batch of set_config and a select, which writes no row"},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Exec"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Query"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.QueryRow"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.SendBatch"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.CopyFrom"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.Begin"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.BeginTx"}, Reason: pool},
	{Function: Function{"internal/dispatch/store/pool.go", "Pool.begin"}, Reason: pool},
	// The pool running again a lone statement or batch a failover cut (store's rerunRows, rerunRow,
	// rerunBatch and rerunBatchRow, failover.go): what it sends again is the statement or batch its
	// caller handed Query, QueryRow or SendBatch, which the rule reads at that call, and a write it
	// sends again only where pgconn.SafeToRetry shows nothing of it was sent.
	{Function: Function{"internal/dispatch/store/failover.go", "rerunRows.Next"}, Reason: "runs again the caller's own Query, which the rule reads at its call"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunRow.Scan"}, Reason: "runs again the caller's own QueryRow, which the rule reads at its call"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunBatch.Exec"}, Reason: "sends again the caller's own batch, which the rule reads at its SendBatch"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunBatch.Query"}, Reason: "sends again the caller's own batch, which the rule reads at its SendBatch"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunBatch.QueryRow"}, Reason: "sends again the caller's own batch, which the rule reads at its SendBatch"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunBatch.Close"}, Reason: "sends again the caller's own batch, which the rule reads at its SendBatch"},
	{Function: Function{"internal/dispatch/store/failover.go", "rerunBatchRow.Scan"}, Reason: "sends again the caller's own batch, which the rule reads at its SendBatch"},
}

// Allowed are the bare writes a keyed route may make, each with the reason the request's key
// needs no mark from it.
var Allowed = []Exception{
	// The suggestions a write offered, recorded after that write's own transaction committed and
	// marked the key; a failure is only logged, and the write is never undone for it.
	{Function: Function{"internal/dispatch/api/suggestions.go", "server.persistSuggestions"}, Reason: "records what a committed write offered, after that write marked its key"},
	// The display tree of a text a committed write stored, written after that write's transaction
	// marked the key (api's storeDisplayTrees), and the trees a read made for itself, written after
	// its answer (api's displayTreeReader). Both end in the one
	// statement below. It is the reading of a text, keyed by the text itself and inserted
	// `on conflict do nothing`, so a repeat after a takeover writes nothing and a row never
	// written costs a reader one markdown parse; a failure is only logged, and no write is undone
	// for it.
	{Function: Function{"internal/dispatch/texttrees/texttrees.go", "Table.storeTrees"}, Reason: "stores the reading of a text a committed write stored, idempotent and never undoing that write"},
	// The count of this process's queued conditional edits of one document, written again as the
	// edit leaves the queue (docs.Service.releaseConditionalEdit): bookkeeping of the queue, never
	// the request's own work, written without the queue lock on a detached context after the
	// edit. A failure is only logged, the other processes read the last count written until the
	// next, and an admission deletes the rows of every process that is no member, so a count a
	// crash left behind is cleared rather than replayed.
	{Function: Function{"internal/dispatch/docs/conditional_edit_queue.go", "Service.releaseConditionalEdit"}, Reason: "writes the queue's own count after the edit, which no key marks"},
}

// WritingSQLFunctions is every SQL function the migrations of internal/dispatch/store/migrations
// create whose body, as the latest migration to define it leaves it, writes a row: a write
// statement of its own, or a call of another such function. A statement that selects one writes
// as an insert does. The list is sorted, and api's
// TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList
// (internal/dispatch/api/keyed_write_guard_test.go) holds it to the migrations.
var WritingSQLFunctions = []string{
	"artifact_deletions_question_revisions", "artifact_reviews_event_seq",
	"artifact_versions_document_search", "artifact_versions_issues_search",
	"artifact_versions_question_revisions", "artifact_versions_version_count",
	"artifacts_question_revisions", "asks_question_revisions", "asks_search_term_queue",
	"block_grammar_owe", "check_states_owe", "check_states_owe_check_block",
	"check_states_owe_external_link", "check_states_owe_former_head", "check_states_owe_head",
	"check_states_owe_issue_tree", "check_states_owe_project", "check_states_owe_pull_request",
	"check_states_owe_result", "check_states_owe_retraction", "check_states_rekey_former_heads",
	"comment_list_mark", "comment_side_table_watermark", "comment_watermark_bump",
	"comments_question_revisions", "comments_search_term_queue", "comments_watermark",
	"dashboard_builds_last_live", "delivery_change_log", "delivery_change_log_pending",
	"delivery_changes_drain", "delivery_pull_requests_changed", "delivery_rank_advance_issue",
	"delivery_rank_advance_project", "delivery_rank_issue_revision", "delivery_rank_link_revision",
	"delivery_rank_setting_revision", "delivery_rank_visibility_revision", "delivery_run_jobs_changed",
	"delivery_runs_changed", "delivery_session_groups_changed", "delivery_settings_changed",
	"document_block_versions_owe", "document_blocks_question_revisions", "document_search_chunk_pass",
	"document_search_items_queue", "document_search_state_queue", "document_search_swap",
	"document_search_term_queue", "embeddings_enqueue", "embeddings_enqueue_ask",
	"embeddings_enqueue_comment", "embeddings_enqueue_document", "embeddings_enqueue_issue",
	"embeddings_enqueue_issue_spec", "embeddings_enqueue_message", "embeddings_enqueue_window",
	"events_issue_sessions_deleted", "events_issue_sessions_inserted",
	"events_issue_sessions_truncated", "events_issue_sessions_updated", "events_session_title",
	"graph_nodes_question_revisions", "graph_tuples_question_revisions",
	"issue_components_issue_resolved", "issue_facts_changed", "issue_filings_changed",
	"issue_resolved_recompute", "issue_spec_search_queue", "issues_issue_resolved", "issues_priority_members_delete",
	"issues_priority_members_fields", "issues_priority_members_pair", "issues_priority_members_rank",
	"issues_priority_members_recompute", "issues_search_items_queue", "issues_search_term_queue",
	"item_blocks_owe", "legion_observations_current", "meaning_vectors_embedding_clear_stmt",
	"meaning_vectors_embedding_delete_stmt", "meaning_vectors_embedding_insert",
	"meaning_vectors_embedding_truncate", "meaning_vectors_embedding_update",
	"meaning_vectors_fill_batch", "meaning_vectors_owner_changed",
	"meaning_vectors_queue_owner_awaiting", "meaning_vectors_queue_owner_if_source",
	"meaning_vectors_repair_owner", "meaning_vectors_repair_owner_batch", "meaning_vectors_sync",
	"meaning_vectors_sync_owner", "merge_bot_index_staging_prefixes", "merge_bot_mark_notice_told",
	"merge_window_design_gate_rows", "merge_window_dispatch_rows", "merge_window_event_rows",
	"merge_window_group_rows", "merge_window_journal_claimed_dispatch_changes",
	"merge_window_journal_dispatch_changes", "merge_window_workflow_rows",
	"messages_search_items_queue", "messages_search_term_queue", "owner_lock_legacy_arrival",
	"owner_lock_legacy_registration", "priority_members_recompute",
	"priority_tuples_priority_members_recompute", "project_access_question_revisions",
	"projects_question_revisions", "projects_session_projects_swept",
	"pull_request_former_heads_close", "pull_request_heads_older_read",
	"pull_request_heads_unread_write", "pull_request_window_checks_cause", "question_document_bump",
	"question_owner_bump", "question_project_bump", "question_version_bump", "recompute_issue_session",
	"record_project_made_private", "refs_decisions_forms_owe_inserted_ask_block_refs",
	"refs_decisions_forms_owe_inserted_block_refs",
	"refs_decisions_forms_owe_inserted_comment_block_refs",
	"refs_decisions_forms_owe_inserted_message_block_refs", "refs_decisions_forms_relay",
	"refs_forms_owe", "refs_forms_owe_deleted", "refs_forms_owe_deleted_ask_block_refs",
	"refs_forms_owe_deleted_block_refs", "refs_forms_owe_deleted_comment_block_refs",
	"refs_forms_owe_deleted_message_block_refs", "refs_forms_owe_version", "refs_grammar_owe",
	"refs_grammar_owe_ask_scope", "refs_grammar_owe_version", "refs_result_forms_relay",
	"refs_store_forms_relay", "role_holders_mirror", "search_coverage_artifact_versions_refresh",
	"search_coverage_artifacts_refresh", "search_coverage_count_embeddings",
	"search_coverage_count_rows", "search_coverage_issue_classes", "search_coverage_issue_refresh",
	"search_coverage_issues_refresh", "search_coverage_truncated", "search_items_bm25_counts_write",
	"search_items_queue_by_id", "sync_route_roster_session_projects",
	"user_agent_thread_dismissed_clear", "user_threads_ask", "user_threads_comment",
	"user_threads_message", "user_threads_record",
}

// Reached are functions behind the comment and send routes a keyed handler must reach: the
// writes those routes make, the mention sender's lane worker, which a keyed comment or delivery
// route starts through the sender's own duty.Work, api's held begin, where the rule still refuses
// a raw pool or connection, and stops at store.Pool.BeginHolding (Stops), a hold step's check
// (store.HoldStep.Then) it follows from the call that hands it to Then - a live document write's
// flush of the other rooms and its writer slot - and the held retry's owner row wait outside its
// transaction (store.RetryHeld), whose one batch it stops at (waitForOwnerRow).
var Reached = []Function{
	{"internal/dispatch/api/comment_create.go", "server.writeComment"},
	{"internal/dispatch/api/comment_delivery.go", "server.deliverResolvedCommentMention"},
	{"internal/dispatch/api/comment_delivery.go", "server.recordCommentDeliveryResolution"},
	{"internal/dispatch/api/messages.go", "server.createStoredMessage"},
	{"internal/dispatch/api/message_delivery.go", "server.recordPendingMessageDelivery"},
	{"internal/dispatch/architecture/importer.go", "Importer.touch"},
	{"internal/dispatch/api/comment_mention_sender.go", "mentionSender.serve"},
	{"internal/dispatch/api/server.go", "server.beginHolding"},
	{"internal/dispatch/docs/live_reservation.go", "LiveWriteReservation.flushAndReserve"},
	{"internal/dispatch/store/ownerlock.go", "waitForOwnerRows"},
}

// ReadsThroughAPool are reached functions that read through a bare pool statement, which the
// rule must see.
var ReadsThroughAPool = []Function{
	{"internal/dispatch/api/message_delivery.go", "server.messageDeliveryRoute"},
}

// ReadsThroughAnInterface are reached functions that send a statement through an interface that
// may hold a pool, which the rule must see.
var ReadsThroughAnInterface = []Function{
	{"internal/dispatch/api/messages.go", "server.loadMessage"},
}

// SentOnThePool are functions whose every statement sent through an interface a keyed path hands
// the pool: the keyed delivery writes hand loadMessage the pool (acceptDeliveryAs,
// retryMessageDelivery). SentInATransaction are functions whose every such statement every keyed
// path hands a transaction: createIssueFrom's, and writeNearCopyCheckApart's.
var (
	SentOnThePool = []Function{
		{"internal/dispatch/api/messages.go", "server.loadMessage"},
	}
	SentInATransaction = []Function{
		{"internal/dispatch/api/near_copy_checks.go", "server.writeNearCopyCheck"},
	}
)

// ReadThroughCallers are functions that take their statement's SQL as a parameter: where a keyed
// handler reaches one, the rule must read its SQL through its callers.
var ReadThroughCallers = []Function{
	{"internal/dispatch/docs/persistence.go", "Service.documentRooms"},
}

// GoroutineWork are functions that start a keyed handler's work on a goroutine of their own: the
// broadcast's resolution reads each session in an errgroup's Go callback, and a document room's
// failure is handled in a go statement. A function literal of each must be reached.
var GoroutineWork = []Function{
	{"internal/dispatch/api/broadcasts.go", "server.resolveBroadcastSessions"},
	{"internal/dispatch/docs/service.go", "Service.failRoomLocked"},
}

// ParameterCall is a function the rule must find a reached call of in Through, a reached
// function that is handed it as a value and calls it through its parameter.
type ParameterCall struct {
	Function, Through Function
}

// CalledThroughAParameter are the functions a keyed path hands as values that the rule must
// follow to their calls: writeMarksIn hands store.LockOwnersShared to lockMarkThreads, which hands
// it on to lockInboxReadOwners, which calls it through its parameter on its transaction.
var CalledThroughAParameter = []ParameterCall{
	{
		Function: Function{"internal/dispatch/store/ownerlock.go", "LockOwnersShared"},
		Through:  Function{"internal/dispatch/api/inbox_read.go", "lockInboxReadOwners"},
	},
}

// VariableHand is a call of Callee in Caller that hands Callee each function of Handed through a
// variable or field it stores them in.
type VariableHand struct {
	Caller, Callee Function
	Handed         []Function
}

// HandedInAVariable are the calls the rule must take as handing their callee the functions a
// variable holds: writeMarksIn hands lockMarkThreads the lock it chose in its variable owners.
var HandedInAVariable = []VariableHand{
	{
		Caller: Function{"internal/dispatch/api/v2_me.go", "server.writeMarksIn"},
		Callee: Function{"internal/dispatch/api/v2_me.go", "lockMarkThreads"},
		Handed: []Function{
			{"internal/dispatch/store/ownerlock.go", "LockOwners"},
			{"internal/dispatch/store/ownerlock.go", "LockOwnersShared"},
		},
	},
}

// detachedGo is the background tracker's Go, by its package's path and its name there, and
// detachedField the key of the server's field of that type whose Go runs its function after the
// handler's commit step has ended (program.Call.Field). The field is serverDeliveryState's, which
// server embeds: a field's key names the struct that declares it, not the one it is selected
// through.
var detachedGo = program.Ref{Path: report.ModulePath + "/internal/dispatch/duty", Name: "Work.Go"}

const detachedField = report.ModulePath + "/internal/dispatch/api.serverDeliveryState.detached"

// The patterns write the space between two words as \s+, so this package's own source folds to
// no statement a rule refuses; a statement's text has its whitespace collapsed, so \s+ matches
// the one space it holds.
var (
	// WriteStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a
	// delete, a merge or a truncate, anywhere in the statement, a CTE's included.
	WriteStatement = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|merge\s+into|truncate)\b|\bupdate\s+[a-z_."]+(?:\s+(?:as\s+)?[a-z_]+)?\s+set\b`)
	// writingCall matches a call of a SQL function of WritingSQLFunctions.
	writingCall = regexp.MustCompile(`\b(?:` + strings.Join(WritingSQLFunctions, "|") + `)\s*\(`)
)

// Writes reports whether statement, lower-cased with its whitespace collapsed, writes a row: a
// write statement anywhere in it, or a call of a SQL function that writes one, which a select runs
// as surely as an insert.
func Writes(statement string) bool {
	return WriteStatement.MatchString(statement) || writingCall.MatchString(statement)
}

// apiPackage is the package whose route table names the keyed routes.
const apiPackage = routes.APIPackage

// unreadFields are the fields of a route declaration the rule reads a keyed route's mounts and
// handler from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979, routes.FieldNoRequestKey}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == storePackage {
		reportRowWait(pass)
	}
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return nil, nil
	}
	p := result.Program()
	if p.Package(apiPackage) == nil {
		return nil, nil
	}
	program.ReportUnread(pass, result.Routes, "whether the route is keyed or what serves it", unreadFields...)
	g := &guard{
		program:   p,
		stops:     resolve(p, Stops),
		allowed:   resolve(p, Allowed),
		reached:   map[*program.Func]bool{},
		carriers:  map[*program.Func]int{},
		pool:      map[*program.Func]int{},
		judgments: map[*program.Func][]int{},
	}
	for _, route := range result.Routes.Routes() {
		declaration := route.Declaration
		if !route.Keyed() || declaration.Unknown(routes.FieldHandler) {
			continue
		}
		handler := p.Handler(declaration)
		if handler == nil {
			program.Report(pass, declaration.Site, "the rule finds no handler %s for %s, a keyed route", declaration.Handler, route.Name())
			continue
		}
		g.walk(handler)
	}
	reached := g.reachedInOrder()
	g.sites = g.callSites(reached)
	g.report(pass, reached)
	g.reportCensus(pass, reached)
	return nil, nil
}

// resolve is each function of entries the closure keeps.
func resolve(p *program.Program, entries []Exception) map[*program.Func]bool {
	found := map[*program.Func]bool{}
	for _, entry := range entries {
		if fn, _ := p.Declaration(entry.File, entry.Name); fn != nil {
			found[fn] = true
		}
	}
	return found
}

// guard is what the rule reads off the program: every function the keyed handlers run while
// their commit step may be live.
type guard struct {
	program        *program.Program
	stops, allowed map[*program.Func]bool
	reached        map[*program.Func]bool
	// carriers is each reached function that runs a bare statement whose SQL is one of its own
	// parameters, by that parameter's index: its callers name the SQL, and are read instead.
	carriers map[*program.Func]int
	// pool counts each reached function's bare pool statements, write or not; judgments, for each
	// statement a reached function sends through an interface that may hold a pool, how many
	// keyed paths hand it a pool or a value the rule cannot place.
	pool      map[*program.Func]int
	judgments map[*program.Func][]int
	// sites is each reached call of each function (callSites).
	sites map[*program.Func][]site
}

// walk marks fn and everything it runs while its request's commit step is live reached.
func (g *guard) walk(fn *program.Func) {
	if g.reached[fn] || g.stops[fn] {
		return
	}
	g.reached[fn] = true
	for _, call := range fn.Calls {
		if detached(call) {
			continue
		}
		for callee := range call.Targets() {
			g.walk(callee)
		}
		for _, callee := range call.Handed {
			g.walk(callee)
		}
	}
}

// detached reports whether call hands its work to the server's background tracker, the Go of
// its field detached, a duty.Work, which runs it on a goroutine of its own after the handler's
// commit step has ended: the one way a keyed handler starts work that is not the request's. The
// method is known by its type's package and name, so the Go of an errgroup a handler waits for is
// followed, and so is the Go of every other duty.Work, such as the mention sender's lanes.
func detached(call *program.CallSite) bool {
	return call.Callee == detachedGo && call.Field == detachedField
}

// report reports every reached function's own bare pool statements and the statements it sends
// through an interface that may hold a pool, judged on each keyed path that hands it one, then
// the SQL each caller of a carrier names; functions are the reached functions, in the program's
// order.
func (g *guard) report(pass *analysis.Pass, functions []*program.Func) {
	// A statement two keyed paths hand a pool is one offence.
	type offence struct {
		fn  *program.Func
		at  program.Pos
		why string
	}
	reported := map[offence]bool{}
	refuse := func(fn *program.Func, at program.Pos, why string, args ...any) {
		why = fmt.Sprintf(why, args...)
		if g.allowed[fn] || reported[offence{fn, at, why}] {
			return
		}
		reported[offence{fn, at, why}] = true
		program.Report(pass, fn.Package.Site(at), "a keyed route's handler reaches, in %s, %s. Make the write inside a transaction of the shared pool (s.begin, store.Pool.Begin): "+
			"its commit step marks the request's Idempotency-Key committed with the write, which is what answers a repeat after a crash KEY_COMMITTED rather than making the write a second time",
			fn.Name, why)
	}
	judge := func(fn *program.Func, at program.Pos, text string, known bool, what string) {
		switch {
		case !known:
			refuse(fn, at, "a bare %s whose SQL the rule cannot read, so cannot tell from a write: name it with a constant", what)
		case Writes(text):
			refuse(fn, at, "a bare write: %s", text)
		}
	}
	for _, fn := range functions {
		for _, statement := range fn.Function.Interfaces {
			judged := g.throughInterface(fn, statement)
			g.judgments[fn] = append(g.judgments[fn], len(judged))
			for _, j := range judged {
				judge(j.fn, j.at, j.text, j.known, j.what)
			}
		}
		for _, statement := range fn.Function.Pools {
			if !slices.Contains(PoolStatementReceivers, statement.Receiver) {
				continue
			}
			what := statement.Receiver + "." + statement.Method
			switch statement.Method {
			case "Begin", "BeginTx", "BeginFunc":
				if statement.Receiver != SharedPool && !statement.ReadOnly {
					refuse(fn, statement.At, "a transaction on %s, which the commit step never joins", statement.Receiver)
				}
			case "CopyFrom", "SendBatch":
				refuse(fn, statement.At, "%s, which writes outside a transaction", what)
			case "Exec", "Query", "QueryRow":
				if statement.SQL == nil {
					continue
				}
				g.pool[fn]++
				if statement.SQL.Param >= 0 {
					g.carriers[fn] = statement.SQL.Param
					continue
				}
				judge(fn, statement.At, statement.SQL.Text, statement.SQL.Known, what)
			}
		}
	}
	for _, fn := range functions {
		for _, call := range fn.Calls {
			for callee := range copylockorder.Callees(call) {
				index, carries := g.carriers[callee]
				switch {
				case !carries:
				case call.Call.Flags&program.ReadArgs == 0:
					refuse(fn, call.Call.At, "a call of %s, which runs the statement its argument %d names on a bare pool, and the program summary holds no argument of this call: teach package program to read it", callee.Name, index)
				case index < call.Call.Arity:
					argument := argumentOf(call, index)
					judge(fn, call.Call.At, argument.Text, argument.Known, "statement for "+callee.Name)
				}
			}
		}
	}
}

// argumentOf is the argument of call at index as the summary reads it, unread and no parameter
// where it holds none.
func argumentOf(call *program.CallSite, index int) program.Arg {
	for _, argument := range call.Call.Args {
		if argument.Index == index {
			return argument
		}
	}
	return program.Arg{Index: index, Param: -1}
}

// site is one reached call of a function: fn's call, whose arguments are the function's own, or,
// where passed, a call fn makes that is handed the function as a value and runs it somewhere the
// rule cannot follow, so the function's arguments there cannot be placed.
type site struct {
	fn     *program.Func
	call   *program.CallSite
	passed bool
}

// callSites is each reached call of each function. A call's arguments are the parameters only of
// the functions it runs, so only there do they place what a function is handed. A function a
// call is handed as a value runs where the parameter it is handed through is called
// (parameterCalls); where the rule cannot follow that parameter to every call of it, the function
// has a passed site there.
func (g *guard) callSites(reached []*program.Func) map[*program.Func][]site {
	sites := map[*program.Func][]site{}
	for _, fn := range reached {
		for _, call := range fn.Calls {
			callees := slices.Collect(call.Runs())
			for _, callee := range callees {
				sites[callee] = append(sites[callee], site{fn: fn, call: call})
			}
			for _, argument := range call.Arguments {
				calls, followed := g.parameterCalls(callees, argument.Index, map[parameterOf]bool{})
				for _, value := range argument.Funcs {
					if !followed {
						sites[value] = append(sites[value], site{fn: fn, call: call, passed: true})
					}
					sites[value] = append(sites[value], calls...)
				}
			}
		}
	}
	return sites
}

type parameterOf struct {
	fn    *program.Func
	index int
}

// parameterCalls is every call that runs a function handed to callees as their parameter at
// index: a call of the parameter in a callee's own body, and, where the callee hands the parameter
// on as an argument, the calls of the parameter it is handed through there. It follows the
// parameter only where every use of it is one of those two (program.ParameterUse): a callee the
// rule reads no body of, a function literal, a variadic parameter or one of no function type, or
// a use of any other kind answers false.
func (g *guard) parameterCalls(callees []*program.Func, index int, seen map[parameterOf]bool) ([]site, bool) {
	if len(callees) == 0 {
		return nil, false
	}
	var calls []site
	for _, callee := range callees {
		use := useOf(callee, index)
		if use == nil {
			return nil, false
		}
		if seen[parameterOf{callee, index}] {
			continue
		}
		seen[parameterOf{callee, index}] = true
		if !use.Followed {
			return nil, false
		}
		for _, at := range use.Calls {
			calls = append(calls, site{fn: callee, call: callee.Calls[at]})
		}
		for _, hand := range use.Hands {
			more, through := g.parameterCalls(slices.Collect(callee.Calls[hand.Call].Runs()), hand.Arg, seen)
			if !through {
				return nil, false
			}
			calls = append(calls, more...)
		}
	}
	return calls, true
}

// useOf is how fn's body uses its parameter at index, nil where the summary holds none: fn is a
// literal, or the parameter is variadic or of no function type.
func useOf(fn *program.Func, index int) *program.ParameterUse {
	if fn.Function.Name == "" {
		return nil
	}
	for at := range fn.Function.Uses {
		if fn.Function.Uses[at].Param == index {
			return &fn.Function.Uses[at]
		}
	}
	return nil
}

// judgment is a statement a keyed path hands a pool or a value the rule cannot place: where it is
// judged, its SQL there, and what it is.
type judgment struct {
	fn    *program.Func
	at    program.Pos
	text  string
	known bool
	what  string
}

// throughInterface is each judgment of statement, which fn sends through an interface that may
// hold a pool, on a keyed path. A receiver that is one of fn's parameters is followed up each
// reached call of fn (sites): there a variable or field whose type runs the statement inside a
// transaction leaves that path nothing to judge; a parameter of the caller of an interface that
// may hold a pool is followed further; and any other value may be the pool, so the statement is
// bare there, as it is on a passed site and where fn has no reached call. SQL that is one of fn's
// parameters is read, as a carrier's is, from the argument the caller on that path names, and
// from that caller's callers where it is such a parameter in turn.
func (g *guard) throughInterface(fn *program.Func, statement program.InterfaceStatement) []judgment {
	// sent is the statement as one path names it so far, and carried the parameter of its
	// function that holds its SQL, -1 where the SQL is read where it is written.
	type sent struct {
		judgment
		carried int
	}
	type path struct {
		fn       *program.Func
		receiver int
		sent
	}
	named := func(s site, statement sent) sent {
		argument := argumentOf(s.call, statement.carried)
		return sent{judgment{s.fn, s.call.Call.At, argument.Text, argument.Known, "statement for " + statement.fn.Name}, argument.Param}
	}
	var judged []judgment
	followed := map[sent]bool{}
	var bare func(statement sent)
	bare = func(statement sent) {
		callers := g.sites[statement.fn]
		if statement.carried < 0 || len(callers) == 0 {
			judged = append(judged, statement.judgment)
			return
		}
		if followed[statement] {
			return
		}
		followed[statement] = true
		for _, s := range callers {
			switch {
			case s.passed:
				judged = append(judged, statement.judgment)
			case statement.carried < s.call.Call.Arity:
				bare(named(s, statement))
			}
		}
	}
	what := fn.Package.Strings[statement.Method]
	start := sent{judgment{fn, statement.At, statement.SQL.Text, statement.SQL.Known, what}, statement.SQL.Param}
	if statement.Receiver < 0 {
		bare(start)
		return judged
	}
	queue := []path{{fn, statement.Receiver, start}}
	seen := map[path]bool{}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		callers := g.sites[next.fn]
		if len(callers) == 0 {
			bare(next.sent)
			continue
		}
		for _, s := range callers {
			if s.passed {
				judged = append(judged, next.sent.judgment)
				continue
			}
			if next.receiver >= s.call.Call.Arity {
				continue
			}
			statement := next.sent
			if statement.carried >= 0 && statement.carried < s.call.Call.Arity {
				statement = named(s, statement)
			}
			if slices.Contains(s.call.Call.Inside, next.receiver) {
				continue
			}
			if held := slices.IndexFunc(s.call.Call.Holds, func(held program.Held) bool { return held.Arg == next.receiver }); held >= 0 {
				queue = append(queue, path{s.fn, s.call.Call.Holds[held].Param, statement})
				continue
			}
			bare(statement)
		}
	}
	return judged
}

// reachedInOrder is each reached function, in the program's order.
func (g *guard) reachedInOrder() []*program.Func {
	var functions []*program.Func
	for _, fn := range g.program.Functions {
		if g.reached[fn] {
			functions = append(functions, fn)
		}
	}
	return functions
}

// reportCensus reports each census entry the rule no longer sees as the entry says, in a root
// whose closure holds the entry's package; reached are the reached functions, in the program's
// order.
func (g *guard) reportCensus(pass *analysis.Pass, reached []*program.Func) {
	each := func(entries []Function, judge func(fn *program.Func, pkg *program.Package, entry Function)) {
		for _, entry := range entries {
			fn, pkg := g.program.Declaration(entry.File, entry.Name)
			if pkg == nil {
				continue
			}
			if fn == nil {
				program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which a census of keyedwrite names: point the entry at the function that does what it says now", pkg.Name, entry.Name)
				continue
			}
			judge(fn, pkg, entry)
		}
	}
	exceptions := func(entries []Exception) []Function {
		var functions []Function
		for _, entry := range entries {
			functions = append(functions, entry.Function)
		}
		return functions
	}
	each(slices.Concat(exceptions(Stops), exceptions(Allowed)), func(*program.Func, *program.Package, Function) {})
	each(Reached, func(fn *program.Func, pkg *program.Package, _ Function) {
		if !g.reached[fn] {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not follow a keyed handler to %s (keyedwrite.Reached), so it would pass by seeing nothing there", fn.Name)
		}
	})
	each(ReadsThroughAPool, func(fn *program.Func, pkg *program.Package, _ Function) {
		if g.pool[fn] == 0 {
			program.Report(pass, program.Stale(fn, pkg), "the rule sees no bare pool statement in %s (keyedwrite.ReadsThroughAPool), which reads through one", fn.Name)
		}
	})
	each(ReadsThroughAnInterface, func(fn *program.Func, pkg *program.Package, _ Function) {
		if len(g.judgments[fn]) == 0 {
			program.Report(pass, program.Stale(fn, pkg), "the rule sees no statement %s sends through an interface that may hold a pool (keyedwrite.ReadsThroughAnInterface), which reads through one", fn.Name)
		}
	})
	each(SentOnThePool, func(fn *program.Func, pkg *program.Package, _ Function) {
		if len(g.judgments[fn]) == 0 || slices.Contains(g.judgments[fn], 0) {
			program.Report(pass, program.Stale(fn, pkg), "the rule finds no keyed path that hands the pool to each statement %s sends through an interface (keyedwrite.SentOnThePool)", fn.Name)
		}
	})
	each(SentInATransaction, func(fn *program.Func, pkg *program.Package, _ Function) {
		if !g.reached[fn] || slices.ContainsFunc(g.judgments[fn], func(count int) bool { return count > 0 }) {
			program.Report(pass, program.Stale(fn, pkg), "the rule finds a keyed path that hands a statement %s sends through an interface a pool or a value it cannot place, or reaches it on none (keyedwrite.SentInATransaction)", fn.Name)
		}
	})
	each(ReadThroughCallers, func(fn *program.Func, pkg *program.Package, _ Function) {
		if _, carries := g.carriers[fn]; g.reached[fn] && !carries {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not read the SQL of %s through its callers (keyedwrite.ReadThroughCallers)", fn.Name)
		}
	})
	each(GoroutineWork, func(fn *program.Func, pkg *program.Package, _ Function) {
		if !slices.ContainsFunc(reached, func(literal *program.Func) bool { return literal.Function.Name == "" && literal.Declaring == fn }) {
			program.Report(pass, program.Stale(fn, pkg), "the rule does not follow a keyed handler into the function %s runs on a goroutine of its own (keyedwrite.GoroutineWork)", fn.Name)
		}
	})
	for _, entry := range CalledThroughAParameter {
		fn, pkg := g.program.Declaration(entry.Function.File, entry.Function.Name)
		through, throughPkg := g.program.Declaration(entry.Through.File, entry.Through.Name)
		if pkg == nil || throughPkg == nil {
			continue
		}
		if fn == nil || through == nil || !slices.ContainsFunc(g.sites[fn], func(s site) bool { return !s.passed && s.fn == through }) {
			program.Report(pass, program.Stale(fn, pkg), "the rule finds no reached call of %s.%s in %s.%s, which calls it through its parameter (keyedwrite.CalledThroughAParameter)", pkg.Name, entry.Function.Name, throughPkg.Name, entry.Through.Name)
		}
	}
	for _, entry := range HandedInAVariable {
		caller, pkg := g.program.Declaration(entry.Caller.File, entry.Caller.Name)
		callee, calleePkg := g.program.Declaration(entry.Callee.File, entry.Callee.Name)
		if pkg == nil || calleePkg == nil {
			continue
		}
		var handed []*program.Func
		if caller != nil && callee != nil {
			for _, call := range caller.Calls {
				if slices.Contains(slices.Collect(call.Runs()), callee) {
					handed = append(handed, call.Handed...)
				}
			}
		}
		for _, function := range entry.Handed {
			fn, _ := g.program.Declaration(function.File, function.Name)
			if fn == nil || !slices.Contains(handed, fn) {
				program.Report(pass, program.Stale(caller, pkg), "the rule does not take %s as handing %s the function %s through a variable (keyedwrite.HandedInAVariable)", entry.Caller.Name, entry.Callee.Name, function.Name)
			}
		}
	}
}
