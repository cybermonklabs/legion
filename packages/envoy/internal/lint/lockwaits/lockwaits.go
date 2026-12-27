// Package lockwaits holds every statement of the Dispatch server whose only work is to take a lock
// to the rule that such a statement lifts only the session's default statement_timeout for its
// wait and keeps any bound its transaction set of its own (cmd/dispatch/doc.go, the lock-wait
// section): it reaches Postgres through a lock-wait helper (helperNames), or by hand, as a Queue
// after a Queue of store.LiftDefaultStatementTimeout or a store.QueueLiftDefaultStatementTimeout,
// on a connection that holds no transaction (docs' lockRoom and stepConn.lock).
//
// The rule reads every non-test Go file of a package under scopeRoots but test support (inScope),
// with the lock functions of the server's migrations (LockFunctions). Its sites are the statements
// package sqltext folds there (each fmt.Sprintf whose format resolves rendered too, and each chain
// that concatenates a local the rule folds rendered once for each value the local can take) that
// take a lock that waits (takesALockThatWaits): an advisory lock but a try, the owner lock function
// at a level that waits, a call whose only work is a lock function of the migrations, a table lock
// with no nowait (lock table and its names, lock and its names with a mode, its names a gap where
// the source fills them at run time, or lock and its names that a semicolon ends; alone, after
// another statement of the same text, or inside SQL), or a row lock with no skip locked or nowait.
// A site is named by its file and its location - its function, by its own name, its package-level
// value, or value.field for a function literal bound to a field of such a value (builderFields) -
// and stands in HelperSites, or in Exemptions under an entry that names its statement by a
// fragment of its text, with its reason, or is reported. Each lock of an exempt location must be
// named by one entry and each entry must name one lock there (checkExemptions), so a new lock in an
// exempt function is reported as unlisted. An entry that names no site is reported as stale, at its
// declaration or its file's package clause, so a rename or a move within a package the vet still
// reads is reported; an entry whose whole package is gone is read by no pass. A site in both lists
// is reported.
//
// A helper site's claim is checked from the source. In a function, or a field's function literals,
// every call whose arguments carry the text of a lock that waits (argumentTexts) is a helper,
// called by its selector's name or a bare identifier, or a Queue after a lift of the default in the
// same declaration (liftsTheDefault), and each statement of the site is carried by such a call or
// returned. A statement returned makes the function a builder,
// and every call of it in scope gives its answer to a helper: as an argument, or as the call a range
// runs over whose element goes only to helpers. In a package-level value that is text, every call
// in scope that carries the value in an argument is a helper: store.QueueLockOwner queuing ownerLock
// with b.Queue is reported. A call is matched to a builder or a value through go/types: in the
// builder's or the value's own package directly, and in a package that imports it through the fact
// (lockBuilder, lockValue) the declaring package's pass exports on an exported function, method or
// value. A field's builder is called through its field, which only its own package can name, so
// it exports no fact.
//
// Its reach is the fold's and two steps more. It reads a lock spelled in a literal, in a chain of
// literals, constants and package-level string variables, or in a Sprintf, wherever it stands, so a
// function that names a lock's constant holds that lock as a site of its own. It folds a local into
// a chain that concatenates it where the local's function declares it once, from a literal or a
// constant, and assigns it only from literals or constants (foldableLocals), as asks'
// heldAnswerStatement holds its row lock in locking. And it reads a select or a perform whose only
// work is a call of a function, in schema public or none, that the migrations define with a body
// that does nothing but take a lock that waits (LockFunctions), as store's lockPriorityMembersQuery
// calls priority_members_lock. What reads a field is beyond it. A value that is not text, as
// store's ownerLockExclusive is, holds its statements in fields (ownerLockLevel{statement:
// ownersLock}) that lockOwnersAt reads, and no call carries their text: the claim
// of such a site rests on review and on its package's lock-wait test. A reference to a value that is
// no call's argument, as that field is, gives the check no call to hold to a helper, and passes. A
// helper-listed function that passes its lock in a local the rule does not fold, a variable that
// holds the whole statement for one, is reported, since no call there carries the text.
//
// These forms of a lock are beyond the rule, each for its reason (cmd/dispatch/doc.go lists them
// too). A bare `lock` and a name, with no mode, no `table` and no `;` (or after another statement,
// with no mode and no `table`), is missed because `lock issues` reads the same as English such as
// `lock owners`. `"lock table " + name` with no mode renders as `lock table` and a gap, which reads
// the same as internal/pgmigrate's own statement-kind text `lock table`. A lock clause held in a
// variable the rule cannot fold (such as one set from a call, a parameter, a range variable, or
// `+=`, or passed to `fmt.Sprintf`), or split across calls such as `strings.Builder` or
// `strings.Join` rather than `+`, renders as a gap or separate literals because its text is known
// only at run time. An advisory or row lock written without `select` or `perform` (such as `values
// (pg_advisory_xact_lock(…))` or `table t for update`), an `owner_lock` call whose mode is not a
// literal `'exclusive'` or `'shared'`, or a lock in a Go string literal broken by a SQL comment is
// missed because the rule requires `select` or `perform` beside those clauses, matches only literal
// `owner_lock` modes, and does not strip SQL comments from Go strings. The rule runs in nogo beside
// each non-race compile of a package (//bazel/go:nogo, internal/lint/analyzers.bzl), and
// code_rules_vet reads its findings under each linux tag set the module's build constraints derive
// (packages/envoy/BUILD.bazel): a file those tag sets and the default build all leave out is read
// by no pass. The migrations' own forms beyond the scan are LockFunctionsIn's (cmd/dispatch/doc.go
// lists them): the server's migrations hold one of them, priority_members_lock_shared()
// (20261206010100_priority_members_fields.up.sql), a lock-only body with control flow (`if …
// else`), which only trigger functions call, directly or through priority_members_trigger_lock, so
// no statement the server's Go code sends takes its lock past the helpers. The server's code holds
// one of these forms, a lock clause passed as a parameter (api/going_grant.go's goingTokenCaller;
// cmd/dispatch/doc.go says more); review, not this rule, holds it and any new one to it.
//
// An exemption's reason is checked as far as its statement shows it (reason.problem): a row lock
// whose answer its caller reads selects data, neither a constant, a bare advisory lock nor a call
// of a lock function; one whose caller reads whether a row answered is a row lock of a constant; a
// lock inside a larger statement is a with; a lock that keeps a bound of its own sits beside a
// statement that sets lock_timeout; a migration's lock wait is in internal/pgmigrate.
//
// Each package that holds a helper site holds a test, in a test file of the package itself, whose
// name ends in PastTheRolesDefault, which holds that package's lock waits past a short role default
// on a real database. nogo vets a package's library alone and, where it has test files of its own,
// its test archive with them, so the rule judges that test only in a pass that holds the package's
// test files: one that holds a helper site and no such test is reported at the package clause of
// its first test file. A helper-site package with no test file of its own has no such pass and is
// not judged; review holds it to the test. That test, and the other Postgres tests of the lock
// waits, stay tests.
package lockwaits

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each statement of a non-test file of the Dispatch server that takes a lock that
// waits outside the lock-wait helpers and that Exemptions does not name with its reason, each
// helper site of HelperSites whose lock it cannot see reach a helper, each call of a builder of a
// lock or argument of a value of one that reaches no helper, each entry of either list that names
// no lock, and, in a pass that holds a package's test files, each package that holds a helper site
// and no test whose name ends in PastTheRolesDefault.
var Analyzer = newAnalyzer(HelperSites, Exemptions, LockFunctions)

func newAnalyzer(helperSites map[string][]string, exemptions map[string]map[string][]exemption, lockFunctions []string) *analysis.Analyzer {
	listed := rules{helperSites: helperSites, exemptions: exemptions, lockFunctions: map[string]bool{}}
	for _, function := range lockFunctions {
		listed.lockFunctions[function] = true
	}
	return &analysis.Analyzer{
		Name: "lockwaits",
		Doc: "reports a statement of a non-test file of the Dispatch server that takes a lock that waits outside the lock-wait helpers " +
			"(store.ExecLockWait, store.QueueLockWait, WriteBatch.QueueLockWait) that lockwaits.Exemptions does not name with its reason, " +
			"a site of lockwaits.HelperSites whose lock reaches no helper, an entry of either list that names no lock, and a package with " +
			"a helper site whose test files declare no test whose name ends in PastTheRolesDefault",
		Requires:  []*analysis.Analyzer{sqltext.Analyzer},
		FactTypes: []analysis.Fact{new(lockBuilder), new(lockValue)},
		Run:       func(pass *analysis.Pass) (any, error) { return nil, listed.run(pass) },
	}
}

type rules struct {
	helperSites   map[string][]string
	exemptions    map[string]map[string][]exemption
	lockFunctions map[string]bool
}

type lockBuilder struct {
	Site string
}

func (*lockBuilder) AFact() {}

func (f *lockBuilder) String() string { return "builds the lock of " + f.Site }

type lockValue struct {
	Site string
}

func (*lockValue) AFact() {}

func (f *lockValue) String() string { return "holds the lock of " + f.Site }

type reason string

const (
	rowLockReadsItsAnswer           reason = "a row lock whose answer its caller reads"
	rowLockReadsWhetherARowAnswered reason = "a row lock whose caller reads whether a row answered"
	lockInsideALargerStatement      reason = "a lock inside a larger statement, ahead of the write or the read it guards"
	lockUnderABoundOfItsOwn         reason = "a lock that keeps a bound of its own"
	migrationLockWait               reason = "a migration's lock wait under pgmigrate.LockTimeout"
)

// HelperSites are the sites whose lock reaches Postgres through a lock-wait helper, keyed by
// module-relative file and then by location: a function, a package-level value, or value.field
// (site). Each claim is checked from the source (the package doc says how and how far).
var HelperSites = map[string][]string{
	"cmd/dispatch-seed/term_statistics.go":                           {"lockSearchTermTotalsBeforeSnapshots", "searchTermTotalsLockBeforeSnapshots"},
	"internal/dispatch/access/store.go":                              {"LockGroupName", "lockSlackChannels", "roomForAGroup"},
	"internal/dispatch/api/agent_artifacts.go":                       {"lockAgentArtifacts"},
	"internal/dispatch/api/agent_mark_recovery.go":                   {"lockAgentMarkRecoveryKey"},
	"internal/dispatch/api/going.go":                                 {"recordGoingSources"},
	"internal/dispatch/api/going_plan_caller.go":                     {"lockGoingWrites"},
	"internal/dispatch/api/inbox_dismiss.go":                         {"inboxDismissLockAgentRoots", "inboxDismissLockAgentThreads", "lockInboxAgentRoots", "lockInboxAgentThreads"},
	"internal/dispatch/api/inbox_read.go":                            {"inboxReadLockThreads", "lockInboxThreads"},
	"internal/dispatch/api/issue_parent.go":                          {"lockDeploymentIssueDependencies", "lockProjectIssueDependencies"},
	"internal/dispatch/api/issue_patch.go":                           {"lockGitHubIssueLinks"},
	"internal/dispatch/api/message_delivery.go":                      {"lockDeliveredMessage", "lockWithdrawnMessages"},
	"internal/dispatch/api/own_dismiss.go":                           {"ownAgentReplyLockRoot", "queueOwnAgentReplyRootLock"},
	"internal/dispatch/api/relay_comment_intent.go":                  {"lockCommentAttemptTx"},
	"internal/dispatch/api/relay_message_intent.go":                  {"lockMessageAttemptTx"},
	"internal/dispatch/api/reply_blocks.go":                          {"queueReplyParentMessageLock"},
	"internal/dispatch/api/session_moves.go":                         {"lockSessionMoves"},
	"internal/dispatch/api/spec_terms.go":                            {"lockSpecTerms"},
	"internal/dispatch/api/state.go":                                 {"lockPersonMarks"},
	"internal/dispatch/api/system_message.go":                        {"validateUndeliveredMessageSources"},
	"internal/dispatch/boardrank/lock.go":                            {"Lock", "lockKey"},
	"internal/dispatch/cievents/head_locks.go":                       {"lockHeadRows"},
	"internal/dispatch/cievents/jobs.go":                             {"lockWorkflowJobRows"},
	"internal/dispatch/cievents/lanestart.go":                        {"laneControlLock", "lockLaneControls"},
	"internal/dispatch/cievents/repair_receipts.go":                  {"lockReceiptObject"},
	"internal/dispatch/cievents/runs.go":                             {"lockCheckRunRows"},
	"internal/dispatch/cievents/statuses.go":                         {"lockStatusRows"},
	"internal/dispatch/cievents/suites.go":                           {"lockCheckSuiteRows"},
	"internal/dispatch/cievents/workflow_runs.go":                    {"lockWorkflowRunRows"},
	"internal/dispatch/dashboard/dashboard.go":                       {"lockAssets", "lockAssetsShared"},
	"internal/dispatch/delivery/ci_merged_heads.go":                  {"lockMergedHeadCI"},
	"internal/dispatch/delivery/stored_attribution.go":               {"lockStoredPullRequestHeads"},
	"internal/dispatch/delivery/deploys.go":                          {"lockDeployProgram"},
	"internal/dispatch/delivery/pull_request_heads.go":               {"lockHeadLinkReadOf"},
	"internal/dispatch/delivery/window_facts.go":                     {"lockWindowBase"},
	"internal/dispatch/delivery/window_github_readiness_events.go":   {"lockReadinessChecks"},
	"internal/dispatch/delivery/window_github_readiness_policy.go":   {"lockReadinessPolicy", "lockReadinessPolicyShared"},
	"internal/dispatch/delivery/window_reconcile.go":                 {"lockParkableLinkReadsOf", "lockWindowFacts", "windowFactsLock"},
	"internal/dispatch/docs/conditional_edit_queue.go":               {"conditionalEditQueueLock", "lockConditionalEditQueue"},
	"internal/dispatch/docs/copied_asks.go":                          {"lockProjectCopies", "projectCopiesLock"},
	"internal/dispatch/docs/decision_step.go":                        {"lock"},
	"internal/dispatch/docs/new_document.go":                         {"LockProjectArtifacts"},
	"internal/dispatch/docs/persistence.go":                          {"lockDocumentRoom", "lockRoom"},
	"internal/dispatch/docs/room_appends.go":                         {"appendRoomTx"},
	"internal/dispatch/docs/settlement.go":                           {"lockSettlementFence"},
	"internal/dispatch/embedqueue/counts.go":                         {"countsLock", "lockCounts"},
	"internal/dispatch/goingrun/lease.go":                            {"instanceLock", "lockInstanceRuns"},
	"internal/dispatch/mergewindow/decisions.go":                     {"lockDecisionHeads", "lockFillDecisionHeads", "lockDecisionEvents", "lockDecisionRows"},
	"internal/dispatch/goingrun/run.go":                              {"lockPersonRuns", "personLock"},
	"internal/dispatch/graphcensus/backfill_asks.go":                 {"askRowsLock", "lockOwedAsks"},
	"internal/dispatch/graphcensus/backfill_fence.go":                {"lockBlockIndexRow"},
	"internal/dispatch/graphstore/interaction.go":                    {"LockInteraction", "NodeRowLockSQL"},
	"internal/dispatch/graphstore/lens_catalogue.go":                 {"AddLensKind"},
	"internal/dispatch/graphstore/reasoning.go":                      {"planRetarget"},
	"internal/dispatch/graphstore/pointer_check.go":                  {"lockLenses"},
	"internal/dispatch/graphstore/scope.go":                          {"lockScopeNodes"},
	"internal/dispatch/legion/store.go":                              {"QueueLockObservations"},
	"internal/dispatch/legionfacts/feeds.go":                         {"lockCursors"},
	"internal/dispatch/mergebot/mergebotstore/staging.go":            {"lockStagingStarts"},
	"internal/dispatch/mergebot/mergebotstore/staging_half_facts.go": {"lockStagingPullRequests"},
	"internal/dispatch/mergewindow/evaluator_state.go":               {"lockPostBudget"},
	"internal/dispatch/privacyanswer/guard.go":                       {"Restrict"},
	"internal/dispatch/prioritystore/rank.go":                        {"lockRankAllocation"},
	"internal/dispatch/processes/processes.go":                       {"LockRegistry"},
	"internal/dispatch/push/pushstore/subscriptions.go":              {"LockWaits", "lockPerson"},
	"internal/dispatch/refs/excerpts.go":                             {"ClearExcerpts"},
	"internal/dispatch/refs/item_blocks.go":                          {"queueStateLock"},
	"internal/dispatch/refs/pull_request_lock.go":                    {"PullRequestHeadLock", "PullRequestHeadsLock"},
	"internal/dispatch/store/cursor_fill.go":                         {"lockPriorityMembers", "lockPriorityMembersQuery"},
	"internal/dispatch/store/github_link_flow.go":                    {"lockPendingLink"},
	"internal/dispatch/store/github_snippets.go":                     {"lockSnippetCachePublication"},
	"internal/dispatch/store/graph_relationships_locks.go":           {"LockGraphSources", "QueueGraphSourceLocks", "graphSourceLockStatement"},
	"internal/dispatch/store/machine_login_revocations.go":           {"LockMachineLoginApprovals"},
	"internal/dispatch/store/ownerlock.go": {
		"OwnerLockStatement", "OwnersLockShared", "QueueLockOwner", "ownerLock", "ownerLockExclusive",
		"ownerLockShared", "ownersLock", "ownersLockShared"},
	"internal/dispatch/store/pool.go":                      {"TakeGraphQLSlot"},
	"internal/dispatch/store/row_security_copy_refresh.go": {"lockCopiedMessages", "lockCopiedRowSources", "lockCopiedRows"},
	"internal/dispatch/store/search_items.go":              {"bm25CountsFillLockQuery", "lockBM25CountsFillRows", "lockSearchItems", "lockSearchItemsQuery"},
	"internal/dispatch/store/session_use.go":               {"firstUseLock", "lockFirstUse"},
	"internal/dispatch/textversions/restore.go":            {"lockCursorRow"},
}

type exemption struct {
	statement string
	reason    reason
}

// Exemptions are the statements that wait under the role's default statement_timeout on purpose,
// keyed by module-relative file and then by location, each with its reason.
var Exemptions = map[string]map[string][]exemption{
	"internal/dispatch/access/members.go": {
		"SetMemberKind": {{"select member_kind from people where email = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/access/store.go": {
		"OwnerAllowed": {{"select member_kind from people where email = $1 for share", rowLockReadsItsAnswer}}},
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"internal/dispatch/api/artifact_removal.go": {
		"artifactRemovalClears": {{"order by e.kind, e.id for update of e ) delete from embeddings e using locked", lockInsideALargerStatement}}},
=======
	"internal/dispatch/api/artifact_removal.go": {
		"artifactRemovalClears": {{"with locked as materialized ( select e.kind, e.id from embeddings e", lockInsideALargerStatement}}},
>>>>>>> origin/legion/i19-e812
	"internal/dispatch/api/comment_delivery.go": {
		"answerCommentDelivery": {{"from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update", rowLockReadsItsAnswer}},
		"claimCommentDeliveryAttempt": {
			{"where comment_id = $1 and target = $2 and state = 'pending' order by attempt limit 1 for update", rowLockReadsItsAnswer},
			{"select delivery from comment_mentions where comment_id = $1 and target = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/going.go": {
		"appendGoingEvent": {{"where r.id = $1::uuid for key share of r", rowLockReadsItsAnswer}},
		"goingNextFrame":   {{"where r.id = $1::uuid for key share of r", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/going_grant.go": {
		"goingGrantCallerChecked": {{"from going_run_grants where run_id = $1::uuid for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/inbox_read.go": {
		"markInboxReadAgentReplies": {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}}},
	"internal/dispatch/api/message_delivery.go": {
		"acceptDeliveryLocked":  {{"from message_deliveries where message_id = $1 and attempt = $2 for update", rowLockReadsItsAnswer}},
		"answerMessageDelivery": {{"from message_deliveries where message_id = $1 and attempt = $2 for update", rowLockReadsItsAnswer}},
		"recordPendingMessageDelivery": {
			{"where message_id = $1 and state = 'pending' order by attempt limit 1 for update", rowLockReadsItsAnswer},
			{"select target from messages where id = $1 for no key update", rowLockReadsItsAnswer},
			{"select target, body, edited_at, deleted_at is not null from messages where id = $1 for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/project_controller.go": {
		"lockProjectP0ControllerMatch":     {{"select 1 from project_controllers where project_key = $1 and session = $2 for share", rowLockReadsWhetherARowAnswered}},
		"lockProjectStatusControllerMatch": {{"select 1 from project_controllers where project_key = $1 and status_session = $2 for share", rowLockReadsWhetherARowAnswered}}},
	"internal/dispatch/api/related_terms.go": {
		"refreshSearchTermStats": {{"from search_term_totals where project_key = $1 for update", rowLockReadsItsAnswer}},
		"searchTermTotalsMode":   {{"from search_term_totals where project_key = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/relay_comment_intent.go": {
		"inspectAndClaim": {{"from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/relay_message_intent.go": {
		"inspectAndClaim": {{"from message_deliveries d where d.message_id = $1 and d.attempt = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/search_opened_hits.go": {
		"storeSearchOpenedHit": {{"from search_records where id = $1::uuid for key share", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/state.go": {
		"pruneAgentReplies":     {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}},
		"writeUserAgentStateIn": {{"with locked as materialized ( select user_agent_reply_read.reply_id from user_agent_reply_read,", lockInsideALargerStatement}}},
	"internal/dispatch/api/suggestion_outcomes.go": {
		"judgeSuggestionPage": {{"select event_id from suggestion_outcome_cursor for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/architecture/ci_checks_map.go": {
		"lockCIChecksMapHead": {{"select map_id, read_seq from ci_check_map_heads where repo = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/architecture/importer.go": {
		"lockProjectSources": {{"from architecture_sources where project_key = $1 order by id for update", rowLockReadsItsAnswer}},
		"lockSourceRow":      {{"from architecture_sources where project_key = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/asks/settle.go": {
		"heldAnswerStatement": {{"from asks k where k.id = $1::uuid for no key update of k", rowLockReadsItsAnswer}}},
	"internal/dispatch/cievents/jobs.go": {
		"applyWorkflowJob": {{"from ci_workflow_jobs where job_id = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/cievents/runs.go": {
		"lockRun": {{"from ci_check_runs where check_run_id = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/cievents/statuses.go": {
		"lockStatus": {{"from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 and context = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/cievents/suites.go": {
		"lockSuite": {{"from ci_check_suites where check_suite_id = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/cievents/workflow_runs.go": {
		"lockAttempt": {{"from ci_workflow_runs where run_id = $1 and run_attempt = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/ci_event_intake_gaps.go": {
		"ciPositionReadForUpdate": {{"from ci_event_positions where durable = $1 and worker = 0 for update", rowLockReadsItsAnswer}},
		"readCIPosition":          {{"from ci_event_positions where durable = $1 and worker = 0 for update", rowLockReadsItsAnswer}},
		"storeCIGaps":             {{"select id from ci_event_gaps where stream_epoch = $1 and closed_at is null order by id desc limit 1 for update", lockInsideALargerStatement}}},
	"internal/dispatch/delivery/deploys.go": {
		"RecordProductionDeploys": {{"from delivery_settings where singleton for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/pull_request_heads.go": {
		"dropMoveEvents":  {{"select repo, issue_key, attribution_source, url from pull_request_heads", rowLockReadsItsAnswer}},
		"headIssueBefore": {{"select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update", rowLockReadsItsAnswer}},
		"keptHeadRead":    {{"select issue_key, attribution_source, attribution_complete, checked_at from pull_request_heads", rowLockReadsItsAnswer}},
		"readKeptHead":    {{"select issue_key, attribution_source, attribution_complete, checked_at from pull_request_heads", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/stored_attribution.go": {
		"lockStoredPullRequests":  {{"select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h", rowLockReadsItsAnswer}},
		"lockWrittenDeliveryRows": {{"select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/store.go": {
		"UpsertRunJobs": {{"with locked as materialized ( select repo, run_id, run_attempt, $12 and completed_at is not null and run_attempt is not distinct from $11::integer as proves from delivery_runs where repo = $1 and run_id = $2 for no key update )", lockInsideALargerStatement}}},
	"internal/dispatch/delivery/window_checks.go": {
		"recordLegacyWindowObservation": {{"from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_event_checks.go": {
		"recordWindowObservation": {{"from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_github_readiness_events.go": {
		"invalidateWindowReadiness": {{"order by f.number for update of f", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_github_readiness_sweep.go": {
		"storeReadinessSubject": {{"where f.repo = $1 and f.number = $2 for update of f", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_mergeable.go": {
		"writeMergeableTarget": {{"select updated_at < $3, head_sha from pull_request_window_facts where repo = $1 and number = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_reconcile.go": {
		"keepChecksFailure":       {{"select version is not distinct from $4::bigint from pull_request_event_window_checks", rowLockReadsItsAnswer}},
		"markUnread":              {{"select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update", rowLockReadsItsAnswer}},
		"parkLinkReads":           {{"with locked as materialized ( select l.number from pull_request_link_reads l", lockInsideALargerStatement}},
		"windowChecksVersionLock": {{"select version is not distinct from $4::bigint from pull_request_event_window_checks", rowLockReadsItsAnswer}},
		"writePull":               {{"select updated_at < $3, (queued or queue_request is not null)", rowLockReadsItsAnswer}}},
	"internal/dispatch/delivery/window_repair.go": {
		"finishWindowEvents":      {{"select caught_up_at from merge_window_event_stream where stream = $1 for update", rowLockReadsItsAnswer}},
		"markWindowLostBaseMove":  {{"from merge_window_repositories where repo = $1 for update", rowLockReadsItsAnswer}},
		"markWindowOwedBaseMoves": {{"select base_ref from merge_window_base_moves_owed where repo = $1 order by base_ref for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/block_index_roll.go": {
		"markVersionedDocuments": {{"with held as ( select b.artifact_id from document_block_versions b", lockInsideALargerStatement}},
		"readEventsAfterCursor":  {{"with held as ( select b.artifact_id from document_block_versions b", lockInsideALargerStatement}}},
	"internal/dispatch/docs/decision_restore.go": {
		"readState": {{"where a.issue_key = $1 and a.kind = 'question' order by a.id for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/decision_step_catch_up.go": {
		"catchUpAsk": {{"from asks where id = $1::uuid for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/docs/service.go": {
		"lockSettlementCursor": {{"select pg_advisory_xact_lock(hashtext($1))", lockUnderABoundOfItsOwn}}},
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"internal/dispatch/embedqueue/claim.go": {
		"extendClaim": {{"order by e.kind, e.id for no key update of e ) update embeddings e set next_attempt_at = now() + $4", lockInsideALargerStatement}}},
	"internal/dispatch/embedqueue/coverage.go": {
		"coverPass":         {{"order by e.kind, e.id for no key update of e ) update embeddings e set text_snapshot = locked.text", lockInsideALargerStatement}},
		"repairStaleIssues": {{"order by e.kind, e.id for no key update of e ) update embeddings e set text_snapshot = locked.text", lockInsideALargerStatement}}},
	"internal/dispatch/embedqueue/queue.go": {
		"commitEmbeddingChunk": {{"order by e.kind, e.id for no key update of e ) update embeddings e set embedding = locked.embedding::vector", lockInsideALargerStatement}},
		"retryRows":            {{"order by e.kind, e.id for no key update of e ) update embeddings e set attempt_count = locked.attempts", lockInsideALargerStatement}}},
=======
	"internal/dispatch/embedqueue/claim.go": {
		"extendClaim": {{"with locked as materialized ( select e.kind, e.id from unnest(", lockInsideALargerStatement}}},
	"internal/dispatch/embedqueue/coverage.go": {
		"coverPass":         {{"with stale as ( select e.kind, e.id, e.content_hash as seen", lockInsideALargerStatement}},
		"repairStaleIssues": {{"with stale as ( select e.kind, e.id, e.content_hash as seen", lockInsideALargerStatement}}},
	"internal/dispatch/embedqueue/queue.go": {
		"commitEmbeddingChunk": {{"with locked as materialized ( select e.kind, e.id, v.embedding from unnest(", lockInsideALargerStatement}},
		"retryRows":            {{"with locked as materialized ( select e.kind, e.id, v.attempts, v.confirmed_failures", lockInsideALargerStatement}}},
>>>>>>> origin/legion/i19-e812
	"internal/dispatch/events/broker.go": {
		"lockEventOwner": {
			{"from projects where key = $1 for no key update", rowLockReadsItsAnswer},
			{"from artifacts where id = $1 and issue_key is null for no key update", rowLockReadsItsAnswer},
			{"from issues where key = $1 for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/goingrun/lease.go": {
		"ReleaseInstance": {{"select id::text from going_runs where lease_owner = $1 and state = 'working' order by id for no key update", rowLockReadsItsAnswer}},
		"ReserveDecision": {{"with held as materialized ( select id, lease_ends_at,", lockInsideALargerStatement}},
		"lockLease":       {{"with lease as materialized ( select lease_ends_at from going_runs", lockInsideALargerStatement}}},
	"internal/dispatch/goingrun/plan_transition.go": {
		"LockOwned": {{"select r.state, statement_timestamp() + make_interval(secs =>", rowLockReadsItsAnswer}}},
	"internal/dispatch/goingrun/terminal.go": {
		"Stop": {{"select r.state from going_runs r where", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"askFollowerRowsRead":   {{"select f.ask_id::text, f.session_id, f.since from ask_followers f", rowLockReadsItsAnswer}},
		"writeAskFollowerBatch": {{"select f.ask_id::text, f.session_id, f.since from ask_followers f", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_block_refs.go": {
		"HeldBlockRefRowsStatement": {{"select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", rowLockReadsItsAnswer}},
		"heldBlockRefRows":          {{"select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/backfill_blocks.go": {
		"HeldBlockRowsStatement": {{"order by d.artifact_id, d.block_id for update of d", rowLockReadsItsAnswer}},
		"heldBlockRows":          {{"order by d.artifact_id, d.block_id for update of d", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphcensus/orphans.go": {
		"StateOrphanedGone": {{"select state from graph_nodes where kind = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/graphstore/interaction.go": {
		"WriteRun": {{"from going_requests where id = $1::uuid for no key update", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/cursor.go": {
		"lockedCursorQuery": {{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}},
		"readPosition": {
			{"select state_url from legion_settings where project = $1 for share", rowLockReadsItsAnswer},
			{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}},
		"resetCursor": {{"from legion_event_cursors where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/store.go": {
		"writeSetting": {{"select state_url from legion_settings where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/discard.go": {
		"DiscardStaging": {{"select discarded_at is not null,ended_at is not null from merge_bot_stagings where repo=$1 and id=$2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/landing.go": {
		"FailLanding": {{"select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update", rowLockReadsItsAnswer}},
		"IntendMerge": {{"with authority as ( select s.repo,s.id from merge_bot_stagings s", lockInsideALargerStatement}},
		"updateMerge": {{"from merge_bot_merges where id=$1 and staging is not null for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/runner_events.go": {
		"lockRunnerPosition": {{"select stream_sequence, stream_id from merge_bot_runner_event_positions where durable = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging.go": {
		"StartStaging": {
			{"select id from merge_bot_stagings where repo=$1 and ended_at is null for update", rowLockReadsItsAnswer},
			{"where d.repo=$1 for share of d,p,j", rowLockReadsItsAnswer}},
		"transition": {{"select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging_half_facts.go": {
		"RetireStagingHalf": {
			{"select halves,consumed_halves,members from merge_bot_stagings", rowLockReadsItsAnswer},
			{"select xmin::text from pull_request_heads where repo=$1 and number=$2 for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/staging_halves.go": {
		"consumeStartedHalfTx": {{"select halves,consumed_halves,members from merge_bot_stagings", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergebot/mergebotstore/store.go": {
		"RecordGroup": {{"select judgement from merge_bot_marks where repo = $1 and kind = 'judgement' for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/mergewindow/cancel/calls.go": {
		"recordAttempt": {{"with held as ( select repo, source_guid from merge_group_cancel_events", lockInsideALargerStatement}},
		"RecordAttempt": {{"with held as ( select repo, source_guid from merge_group_cancel_events", lockInsideALargerStatement}}},
	"internal/dispatch/outbox/publisher.go": {
		"recordBatch": {{"order by e.id for no key update of e", lockInsideALargerStatement}}},
	"internal/dispatch/outbox/role_expiry.go": {
		"lockPublisherHold": {{"from duty_holds where name = $1 for share", rowLockReadsItsAnswer}}},
	"internal/dispatch/podview/shared_metrics.go": {
		"publishMetricSnapshot": {{"order by cache.session_id for update of cache ) update podview_metric_cache", lockInsideALargerStatement}},
		"refreshMetric":         {{"order by cache.session_id for update of cache ) update podview_metric_cache", lockInsideALargerStatement}}},
	"internal/dispatch/prioritystore/read.go": {
		"ReadForWrite": {{"from priority_nodes where kind = 'priority' and id = $1 and state = 'live' for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/push/deliveries.go": {
		"sendOne": {
			{"and d.sent_at is null for no key update of s", rowLockReadsItsAnswer},
			{"select generation from user_sessions where login = $1 for share", rowLockReadsItsAnswer}}},
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"internal/dispatch/refs/blocks.go": {
		"windowsStatement": {{"order by e.kind, e.id for update of e ), dropped as ( delete from embeddings e using locked", lockInsideALargerStatement}}},
=======
	"internal/dispatch/refs/blocks.go": {
		"windowsStatement": {{"locked as materialized ( select e.kind, e.id from embeddings e where e.kind = $1", lockInsideALargerStatement}}},
>>>>>>> origin/legion/i19-e812
	"internal/dispatch/refs/one_source_seed.go": {
		"oneSourceSeedCursorQuery": {{"select kind, after_id::text from refs_one_source_seed_cursor where done_at is null order by position limit 1 for update", rowLockReadsItsAnswer}},
		"SeedOneSourceBatch":       {{"select kind, after_id::text from refs_one_source_seed_cursor where done_at is null order by position limit 1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/cursor_fill.go": {
		"cursorQuery": {{"select cursor, done from for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/document_search_fill.go": {
		"fillDocumentSearchBatchQuery": {{"with progress as ( select artifact_id from document_search_backfill for update )", lockInsideALargerStatement}}},
	"internal/dispatch/store/embedding_project_key_fill.go": {
<<<<<<< 05a4f6ee
		"fillEmbeddingProjectKeysBatch":       {{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		"fillEmbeddingProjectKeysBatch": {
			{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer},
			{"order by e.kind, e.id for no key update of e ), labelled as ( update embeddings e set project_key = l.owner_project_key", lockInsideALargerStatement}},
		"fillEmbeddingProjectKeysBatchQuery":  {{"order by e.kind, e.id for no key update of e ), labelled as ( update embeddings e set project_key = l.owner_project_key", lockInsideALargerStatement}},
=======
		"fillEmbeddingProjectKeysBatch": {
			{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer},
			{"with batch as materialized ( select e.kind, e.id,", lockInsideALargerStatement}},
		"fillEmbeddingProjectKeysBatchQuery":  {{"with batch as materialized ( select e.kind, e.id,", lockInsideALargerStatement}},
>>>>>>> origin/legion/i19-e812
		"fillEmbeddingProjectKeysCursorQuery": {{"select kind, id from embeddings_project_key_backfill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/embeddings_write_counts_triggers.go": {
		"InstallEmbeddingsWriteCountsTriggers": {{"lock table public.embeddings in share row exclusive mode", lockUnderABoundOfItsOwn}}},
	"internal/dispatch/store/github_connection_refresh.go": {
		"refreshStands": {{"select state = 'connected' and access_token is not distinct from $3 from github_connections", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_connections.go": {
		"Unlink": {{"and state <> 'unlinked' for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_link_flow.go": {
		"CompleteLink": {{"and state = 'connected' and connection_generation = $3 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/github_snippets.go": {
		"publishGitHubSnippet": {
			{"select generation from github_repository_generations where repository = $1 for update", rowLockReadsItsAnswer},
			{"select lease_until > clock_timestamp() from github_read_claims", rowLockReadsItsAnswer},
			{"select true from github_connections where issuer = $1", rowLockReadsWhetherARowAnswered}}},
	"internal/dispatch/store/key_fill.go": {
		"fillTable": {{"select next_block, stale, done_at is not null, filled from key_fills where table_name = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/meaning_vectors_partitions.go": {
		"attachMeaningVectorPartitionInTx": {{"lock table public.meaning_vectors_default in access exclusive mode", lockUnderABoundOfItsOwn}}},
	"internal/dispatch/store/peoplestore/browser_principals.go": {
		"bindPrincipalRun": {{"select issuer, subject, run::text, signin_epoch from browser_principals", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/peoplestore/people.go": {
		"EndSubject": {{"select coalesce(sub, '') from people where email = $1 for update", rowLockReadsItsAnswer}},
		"signIn":     {{"select coalesce(sub, ''), signin_epoch from people", rowLockReadsItsAnswer}}},
<<<<<<< 05a4f6ee
	"internal/dispatch/store/row_security_document_revisions.go": {
		"RowSecurityDocumentRevisionsSQL": {{"function public.artifacts_question_revisions(", triggerFunctionText}},
		"documentRevisionBumpSQL": {
			{"perform 1 from public.artifacts source where source.id = $1 for key share", triggerFunctionText},
			{"perform 1 from public.issues source where source.key = $1 for key share", triggerFunctionText},
			{"perform 1 from public.artifacts source where source.id = $2 for key share", triggerFunctionText}},
		"documentRevisionMaintenanceSQL":       {{"perform 1 from public.issues source where source.key = old.issue_key for key share", triggerFunctionText}},
		"retainedArtifactQuestionRevisionsSQL": {{"function public.artifacts_question_revisions(", triggerFunctionText}}},
	"internal/dispatch/store/row_security_issue_sessions.go": {
		"RowSecurityIssueSessionsSQL": {
			{"function public.recompute_issue_session(", triggerFunctionText},
			{"function public.events_issue_sessions_inserted(", triggerFunctionText}},
		"issueSessionsParentFunctionsSQL": {
			{"function public.recompute_issue_session(", triggerFunctionText},
			{"function public.events_issue_sessions_inserted(", triggerFunctionText}}},
	"internal/dispatch/store/row_security_live.go": {
		"liveRowSecuritySourceGuard": {
			{"perform 1 from public.outbox_role_undelivered_notes p where p.role = new.undelivered_role and p.event_id = any(new.undelivered_event_ids) for key share", triggerFunctionText},
			{"if tg_op = 'insert' or copy_replacing then perform 1 from public.events p where p.id = new.event_id for key share", triggerFunctionText}}},
	"internal/dispatch/store/row_security_lock_inputs.go": {
		"RowSecurityLockBodySQL": {
			{"perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share", lockFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d, hashtext(lock_input_session_id))", lockFunctionText},
			{"perform 1 from %s p join (", lockFunctionText}}},
	"internal/dispatch/store/row_security_propagation.go": {
		"lockAbove": {
			{"perform 1 from public.%s p, (select (%s).*) t", propagationLock},
			{"perform 1 from public. p, (select ( ).*) t", propagationLock}},
		"lockBelow": {
			{"perform 1 from public.%s t, (select (%s).*) p", propagationLock},
			{"perform 1 from public. t, (select ( ).*) p", propagationLock}},
		"lockUpper": {
			{"perform 1 from (select t.* from public.%s t, (select (%s).*) p", propagationLock},
			{"perform 1 from (select t.* from public. t, (select ( ).*) p", propagationLock}},
		"propagateSQL": {
			{"function public.%s_row_security_propagate(", generatedSelfRowUpgrade},
			{"function public. _row_security_propagate(", generatedSelfRowUpgrade}}},
	"internal/dispatch/store/row_security_stamp.go": {
		"stampSQL": {{"function public.agent_sessions_first_use(", firstUseTriggerLock}},
		"stampSessionSteps": {
			{"perform 1 from public.agent_sessions named where named.id = %s for key share", triggerFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d, hashtext(%s))", absentSessionLock}}},
	"internal/dispatch/store/row_security_stamp_sources.go": {
		"stampSourceReadSQL": {
			{"perform 1 from public.%s p where %s order by %s for key share", triggerFunctionText}}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"internal/dispatch/store/row_security_document_revisions.go": {
		"RowSecurityDocumentRevisionsSQL": {{"function public.artifacts_question_revisions(", triggerFunctionText}},
		"documentRevisionBumpSQL": {
			{"perform 1 from public.artifacts source where source.id = $1 for key share", triggerFunctionText},
			{"perform 1 from public.issues source where source.key = $1 for key share", triggerFunctionText},
			{"perform 1 from public.artifacts source where source.id = $2 for key share", triggerFunctionText}},
		"documentRevisionMaintenanceSQL":       {{"perform 1 from public.issues source where source.key = old.issue_key for key share", triggerFunctionText}},
		"retainedArtifactQuestionRevisionsSQL": {{"function public.artifacts_question_revisions(", triggerFunctionText}}},
	"internal/dispatch/store/row_security_issue_sessions.go": {
		"RowSecurityIssueSessionsSQL": {
			{"function public.recompute_issue_session(", triggerFunctionText},
			{"function public.events_issue_sessions_inserted(", triggerFunctionText}},
		"issueSessionsParentFunctionsSQL": {
			{"function public.recompute_issue_session(", triggerFunctionText},
			{"function public.events_issue_sessions_inserted(", triggerFunctionText}}},
	"internal/dispatch/store/row_security_lock_inputs.go": {
		"RowSecurityLockBodySQL": {
			{"perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share", lockFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d, hashtext(lock_input_session_id))", lockFunctionText},
			{"perform 1 from %s p join (", lockFunctionText}}},
	"internal/dispatch/store/row_security_propagation.go": {
		"lockAbove": {
			{"perform 1 from public.%s p, (select (%s).*) t", propagationLock},
			{"perform 1 from public. p, (select ( ).*) t", propagationLock}},
		"lockBelow": {
			{"perform 1 from public.%s t, (select (%s).*) p", propagationLock},
			{"perform 1 from public. t, (select ( ).*) p", propagationLock}},
		"lockUpper": {
			{"perform 1 from (select t.* from public.%s t, (select (%s).*) p", propagationLock},
			{"perform 1 from (select t.* from public. t, (select ( ).*) p", propagationLock}},
		"propagateSQL": {
			{"function public.%s_row_security_propagate(", generatedSelfRowUpgrade},
			{"function public. _row_security_propagate(", generatedSelfRowUpgrade}}},
	"internal/dispatch/store/row_security_stamp.go": {
		"stampSQL": {{"function public.agent_sessions_first_use(", firstUseTriggerLock}},
		"stampSessionSteps": {
			{"perform 1 from public.agent_sessions named where named.id = %s for key share", triggerFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d, hashtext(%s))", absentSessionLock}}},
	"internal/dispatch/store/row_security_stamp_sources.go": {
		"stampSourceReadSQL": {
			{"with source_rows as materialized (", triggerFunctionText},
			{"perform 1 from public.%s p where %s order by %s for key share", triggerFunctionText}}},
=======
>>>>>>> origin/legion/i19-e812
	"internal/dispatch/store/search_items.go": {
		"fillBM25CountsBatch":        {{"select kind, id, done, force from search_items_bm25_terms_fill for update", rowLockReadsItsAnswer}},
		"fillSearchItemsBatch":       {{"select kind, id, done from search_items_fill for update", rowLockReadsItsAnswer}},
		"fillSearchItemsCursorQuery": {{"select kind, id, done from search_items_fill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/session_tuples.go": {
		"StepSessionTuples": {{"from public.session_tuple_marks where session_id = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/session_titles_fill.go": {
		"fillSessionTitlesBatch":       {{"select session_id from session_titles_backfill for update", rowLockReadsItsAnswer}},
		"fillSessionTitlesCursorQuery": {{"select session_id from session_titles_backfill for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/store/text_tree_partitions.go": {
		"guardedDropTextTreePartition": {{"in access exclusive mode", lockUnderABoundOfItsOwn}},
		"withTextTreePartitionKey":     {{"select pg_advisory_xact_lock($1)", lockUnderABoundOfItsOwn}}},
	"internal/dispatch/textversions/fill.go": {
		"lockCursor":      {{"from public.search_text_versions_fill where id = 1 for update", rowLockReadsItsAnswer}},
		"lockCursorQuery": {{"from public.search_text_versions_fill where id = 1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/workflowstore/write.go": {
		"putNode": {{"select attributes, made_by, made_at from workflow_nodes where kind = $1 and id = $2 for update", rowLockReadsItsAnswer}}},
	"internal/pgmigrate/lock.go": {
		"takeFirstLocks": {{"lock table , in share update exclusive mode", migrationLockWait}}},
}

// LockFunctions are the SQL functions the migrations of internal/dispatch/store/migrations define
// whose body, as the latest migration to define it leaves it, takes a lock that waits and does no
// other work (LockFunctionsIn): a select or a perform whose only work is to call one takes a lock
// that waits. The list is sorted, and api's TestTheLockFunctionsAreTheLockWaitsAnalyzersList
// (internal/dispatch/api/lock_wait_functions_test.go) holds it to the migrations, since nogo gives
// an analyzer no file but its package's Go files.
<<<<<<< 05a4f6ee
var LockFunctions = []string{"dispatch_lock_going_inputs", "dispatch_lock_graph_inputs", "priority_members_lock"}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
var LockFunctions = []string{"dispatch_lock_going_inputs", "priority_members_lock"}
=======
var LockFunctions = []string{"priority_members_lock"}
>>>>>>> origin/legion/i19-e812

var scopeRoots = []string{"cmd/dispatch/", "cmd/dispatch-seed/", "internal/dispatch/", "internal/pgmigrate/"}

// generatedTriggers begins the path of each file that writes the text of triggers and of functions
// for a migration to install. The server never sends it: a lock there waits inside the statement that
// calls it.
const generatedTriggers = "internal/dispatch/store/row_security_"

func inScope(rel string) bool {
	if strings.HasPrefix(rel, generatedTriggers) || !slices.ContainsFunc(scopeRoots, func(root string) bool { return strings.HasPrefix(rel, root) }) {
		return false
	}
	for _, directory := range strings.Split(path.Dir(rel), "/") {
		if strings.HasSuffix(directory, "test") || directory == "testdata" || directory == "testlimits" || directory == "benchtime" {
			return false
		}
	}
	return true
}

var pastTheRolesDefaultTest = regexp.MustCompile(`^Test\w*PastTheRolesDefault$`)

type scan struct {
	*reader
	rules      rules
	files      []*file
	toAHelper  map[ast.Expr]bool
	rangesOver map[*ast.CallExpr]rangeLoop
	builders   map[types.Object]string
	values     map[types.Object]string
}

func (listed rules) run(pass *analysis.Pass) error {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	s := &scan{
		reader:     &reader{pass: pass, folded: folded, lockFunctions: listed.lockFunctions},
		rules:      listed,
		toAHelper:  map[ast.Expr]bool{},
		rangesOver: map[*ast.CallExpr]rangeLoop{},
		builders:   map[types.Object]string{},
		values:     map[types.Object]string{},
	}
	byPath := map[string]*ast.File{}
	var tests []*ast.File
	for _, source := range folded.Files {
		if source.Test {
			tests = append(tests, source.Syntax)
			continue
		}
		at, ok := report.SiteOf(pass, source.Syntax.Package)
		if !ok {
			continue
		}
		byPath[at.Path] = source.Syntax
		if inScope(at.Path) {
			s.files = append(s.files, s.readFile(source.Syntax, source.Statements(), at.Path))
		}
	}
	for _, f := range s.files {
		for _, c := range f.calls {
			if c.helper {
				for _, carried := range c.carried {
					s.toAHelper[carried] = true
				}
			}
		}
		for _, loop := range f.ranges {
			s.rangesOver[loop.call] = loop
		}
	}

	found := map[string]map[string]bool{}
	var helperSite *site
	for _, f := range s.files {
		byLocation := map[string][]site{}
		for _, at := range f.sites {
			byLocation[at.location] = append(byLocation[at.location], at)
		}
		for _, location := range slices.Sorted(maps.Keys(byLocation)) {
			sites := byLocation[location]
			if found[f.rel] == nil {
				found[f.rel] = map[string]bool{}
			}
			found[f.rel][location] = true
			helper := slices.Contains(listed.helperSites[f.rel], location)
			entries, exempt := listed.exemptions[f.rel][location]
			switch {
			case helper && exempt:
				report.Reportf(pass, sites[0].at, "%s %s is in lockwaits.HelperSites and in lockwaits.Exemptions: name it in one", f.rel, location)
			case helper:
				if helperSite == nil {
					helperSite = &sites[0]
				}
				s.checkHelperSite(f, location, sites)
			case exempt:
				s.checkExemptions(f, location, sites, entries)
			default:
				for _, at := range sites {
					report.Reportf(pass, at.at, "%s %s takes a lock that waits, outside the lock-wait helpers and on neither list: %s. "+
						"Send it through store.ExecLockWait, store.QueueLockWait or WriteBatch.QueueLockWait, or name it in lockwaits.Exemptions with its reason",
						at.file, at.location, at.statement)
				}
			}
		}
	}
	s.checkCalls()

	for _, rel := range slices.Sorted(maps.Keys(listed.helperSites)) {
		if path.Dir(rel) != within {
			continue
		}
		for _, location := range listed.helperSites[rel] {
			if !found[rel][location] {
				report.Absence(pass, declarationOf(byPath[rel], location), "%s %s is in lockwaits.HelperSites, but the rule finds no lock that waits there: drop the entry, or name the site the lock moved to", rel, location)
			}
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(listed.exemptions)) {
		if path.Dir(rel) != within {
			continue
		}
		for _, location := range slices.Sorted(maps.Keys(listed.exemptions[rel])) {
			if found[rel][location] {
				continue
			}
			for _, entry := range listed.exemptions[rel][location] {
				report.Absence(pass, declarationOf(byPath[rel], location), "%s", staleExemption(rel, location, entry))
			}
		}
	}

	if helperSite != nil && len(tests) > 0 && !slices.ContainsFunc(tests, declaresALockWaitTest) {
		report.Absence(pass, firstTestClause(pass, tests), "%s holds a site of lockwaits.HelperSites (%s %s), and no test file of package %s itself declares a test whose name ends in PastTheRolesDefault: "+
			"add one that holds its lock waits past the role's default (storetest.RequireLockWaitsPastTheRolesDefault)", within, helperSite.file, helperSite.location, pass.Pkg.Name())
	}
	return nil
}

func firstTestClause(pass *analysis.Pass, tests []*ast.File) token.Pos {
	first := tests[0]
	for _, file := range tests[1:] {
		if pass.Fset.File(file.Package).Name() < pass.Fset.File(first.Package).Name() {
			first = file
		}
	}
	return first.Package
}

func declaresALockWaitTest(file *ast.File) bool {
	return slices.ContainsFunc(file.Decls, func(declared ast.Decl) bool {
		function, ok := declared.(*ast.FuncDecl)
		return ok && function.Recv == nil && pastTheRolesDefaultTest.MatchString(function.Name.Name)
	})
}

func declarationOf(file *ast.File, location string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	name, _, _ := strings.Cut(location, ".")
	if functions := functionDeclarations(file, name); len(functions) > 0 {
		return functions[0].Pos()
	}
	if _, ident, ok := packageValue(file, name); ok {
		return ident.Pos()
	}
	return file.Package
}

func (s *scan) checkHelperSite(f *file, location string, sites []site) {
	at := f.rel + " " + location
	switch sites[0].kind {
	case inAFunction:
		functions := functionDeclarations(f.syntax, location)
		bodies := make([]ast.Node, len(functions))
		for index, function := range functions {
			bodies[index] = function
		}
		if !s.checkFunctions(f, location, sites, bodies) {
			return
		}
		for _, function := range functions {
			if object, ok := s.pass.TypesInfo.Defs[function.Name].(*types.Func); ok {
				s.builders[object] = at
				if object.Exported() {
					s.pass.ExportObjectFact(object, &lockBuilder{Site: at})
				}
			}
		}
	case inAField:
		value, field, _ := strings.Cut(location, ".")
		literals, keys := fieldFunctions(f.syntax, value, field)
		bodies := make([]ast.Node, len(literals))
		for index, literal := range literals {
			bodies[index] = literal
		}
		if !s.checkFunctions(f, location, sites, bodies) {
			return
		}
		for _, key := range keys {
			if object, ok := s.pass.TypesInfo.Uses[key].(*types.Var); ok {
				s.builders[object] = at
			}
		}
	case inAValue:
		value, name, ok := packageValue(f.syntax, location)
		if ok {
			_, ok = s.folded.Text(ast.Unparen(value))
		}
		if !ok {
			return
		}
		object := s.pass.TypesInfo.Defs[name]
		if object == nil {
			return
		}
		s.values[object] = at
		if object.Exported() {
			s.pass.ExportObjectFact(object, &lockValue{Site: at})
		}
	}
}

func (s *scan) checkFunctions(f *file, location string, sites []site, bodies []ast.Node) bool {
	carried, returned := map[string]bool{}, map[string]bool{}
	for _, body := range bodies {
		for _, c := range f.calls {
			if c.call.Pos() < body.Pos() || c.call.Pos() >= body.End() {
				continue
			}
			for _, text := range c.texts {
				if !takesALockThatWaits(text, s.lockFunctions) {
					continue
				}
				carried[text] = true
				if !c.helper {
					report.Reportf(s.pass, c.call.Pos(), "%s %s runs %s through %s, which is not a lock-wait helper", f.rel, location, text, types.ExprString(c.call.Fun))
				}
			}
		}
		var block *ast.BlockStmt
		switch node := body.(type) {
		case *ast.FuncDecl:
			block = node.Body
		case *ast.FuncLit:
			block = node.Body
		}
		if block == nil {
			continue
		}
		ast.Inspect(block, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, result := range node.Results {
					for _, statement := range s.statementsWithin(result, f.locals[body]) {
						returned[statement] = true
					}
				}
			}
			return true
		})
	}
	builder := false
	for _, at := range sites {
		switch {
		case carried[at.statement]:
		case returned[at.statement]:
			builder = true
		default:
			report.Reportf(s.pass, at.at, "%s %s is in lockwaits.HelperSites, but no call there carries its lock and it does not return it, so the rule cannot see it reach a lock-wait helper: %s",
				f.rel, location, at.statement)
		}
	}
	return builder
}

func (s *scan) checkCalls() {
	for _, f := range s.files {
		for _, c := range f.calls {
			if target, ok := s.builderOf(c.call); ok && !s.toAHelper[c.call] {
				loop, ranged := s.rangesOver[c.call]
				if !ranged || len(loop.uses) == 0 || slices.ContainsFunc(loop.uses, func(use *ast.Ident) bool { return !s.toAHelper[use] }) {
					report.Reportf(s.pass, c.call.Pos(), "%s calls %s, which builds the lock of %s, and gives its answer to no lock-wait helper",
						f.rel, types.ExprString(c.call.Fun), target)
				}
			}
			if c.helper {
				continue
			}
			for _, carried := range c.carried {
				if target, ok := s.valueOf(carried); ok {
					report.Reportf(s.pass, c.call.Pos(), "%s passes %s, the lock of %s, to %s, which is not a lock-wait helper",
						f.rel, types.ExprString(carried), target, types.ExprString(c.call.Fun))
				}
			}
		}
	}
}

func (s *scan) builderOf(called *ast.CallExpr) (string, bool) {
	object := calleeObject(s.pass.TypesInfo, called)
	if object == nil {
		return "", false
	}
	if at, ok := s.builders[object]; ok {
		return at, true
	}
	var fact lockBuilder
	if _, isFunc := object.(*types.Func); isFunc && s.imported(object) && s.pass.ImportObjectFact(object, &fact) {
		return fact.Site, true
	}
	return "", false
}

func (s *scan) valueOf(expression ast.Expr) (string, bool) {
	var object types.Object
	switch node := expression.(type) {
	case *ast.Ident:
		object = s.pass.TypesInfo.Uses[node]
	case *ast.SelectorExpr:
		if qualifier, ok := node.X.(*ast.Ident); ok {
			if _, isPackage := s.pass.TypesInfo.Uses[qualifier].(*types.PkgName); isPackage {
				object = s.pass.TypesInfo.Uses[node.Sel]
			}
		}
	}
	if object == nil {
		return "", false
	}
	if at, ok := s.values[object]; ok {
		return at, true
	}
	var fact lockValue
	if s.imported(object) && s.pass.ImportObjectFact(object, &fact) {
		return fact.Site, true
	}
	return "", false
}

func (s *scan) imported(object types.Object) bool {
	return object.Pkg() != nil && object.Pkg() != s.pass.Pkg && report.InModule(object.Pkg().Path())
}

func (s *scan) checkExemptions(f *file, location string, sites []site, entries []exemption) {
	named := make([]int, len(entries))
	for _, at := range sites {
		var naming []string
		var why reason
		for index, entry := range entries {
			if strings.Contains(at.statement, entry.statement) {
				naming = append(naming, strconv.Quote(entry.statement))
				named[index]++
				why = entry.reason
			}
		}
		switch len(naming) {
		case 0:
			report.Reportf(s.pass, at.at, "%s %s takes a lock that waits, outside the lock-wait helpers, and no entry of its location in lockwaits.Exemptions names it: %s. "+
				"Send it through store.ExecLockWait, store.QueueLockWait or WriteBatch.QueueLockWait, or add an entry that names it with its reason",
				at.file, at.location, at.statement)
		case 1:
			if problem := why.problem(at, f.statements[location], s.lockFunctions); problem != "" {
				report.Reportf(s.pass, at.at, "%s", problem)
			}
		default:
			report.Reportf(s.pass, at.at, "%s %s takes a lock that waits that %d entries of lockwaits.Exemptions name (%s): make each name one statement: %s",
				at.file, at.location, len(naming), strings.Join(naming, ", "), at.statement)
		}
	}
	for index, entry := range entries {
		switch {
		case named[index] == 0:
			report.Reportf(s.pass, declarationOf(f.syntax, location), "%s", staleExemption(f.rel, location, entry))
		case named[index] > 1:
			report.Reportf(s.pass, declarationOf(f.syntax, location), "%s %s's entry %q in lockwaits.Exemptions names %d locks that wait there: make it name one",
				f.rel, location, entry.statement, named[index])
		}
	}
}

func staleExemption(file, location string, entry exemption) string {
	return fmt.Sprintf("%s %s is in lockwaits.Exemptions, but the rule finds no lock that waits there that its entry %q names: drop the entry, or name the statement the lock moved to",
		file, location, entry.statement)
}

func (why reason) problem(at site, statements []string, lockFunctions map[string]bool) string {
	var fault string
	switch why {
	case rowLockReadsItsAnswer:
		if constantSelect.MatchString(at.statement) || strings.HasPrefix(at.statement, "select pg_advisory_") && !strings.Contains(at.statement, " from ") ||
			lockFunctionCall(at.statement, lockFunctions) {
			fault = "it returns no data"
		}
	case rowLockReadsWhetherARowAnswered:
		if !constantSelect.MatchString(at.statement) || !rowLockWaits(at.statement) {
			fault = "it is not a row lock that selects a constant"
		}
	case lockInsideALargerStatement:
		if !strings.HasPrefix(at.statement, "with ") {
			fault = "it is not a with ahead of a write or a read"
		}
	case lockUnderABoundOfItsOwn:
		if !slices.ContainsFunc(statements, setsLockTimeout.MatchString) {
			fault = "nothing beside it sets a lock_timeout"
		}
	case migrationLockWait:
		if !strings.HasPrefix(at.file, "internal/pgmigrate/") {
			fault = "it is outside internal/pgmigrate"
		}
	default:
		fault = "that is not a reason this rule names"
	}
	if fault == "" {
		return ""
	}
	return fmt.Sprintf("%s %s is in lockwaits.Exemptions as %s, but %s: %s", at.file, at.location, why, fault, at.statement)
}
