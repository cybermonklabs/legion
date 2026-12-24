package main

import (
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/mergestate"
)

const backgroundFactsEvents = `select count(*) from events where id > coalesce((select position from issue_facts_cursor where name = 'events'), 0)`

var backgroundFactsWorkflow = `select count(*) from issue_facts fact
	where fact.plan_tuples <> ` + workflowstore.PlanTuplesOf("fact.issue_key") + `
	   or fact.run_tuples <> ` + workflowstore.RunTuplesOf("fact.issue_key")

var backgroundLoops = []backgroundLoopDef{
	{
		name: "embedding queue", unit: "embeddings", tables: []string{"embeddings"},
		count: `select count(*) from embeddings where embedded_hash is distinct from content_hash and not dead`,
		class: classReMark, raise: raiseEmbeddings,
	},
	{
		name: "keyword fill", unit: "events", tables: []string{"events", "search_text_versions", "search_text_versions_fill", "search_text_versions_spec"},
		count: `select count(*) from events where id > coalesce((select event_id from search_text_versions_fill where id = 1), 0)`,
		class: classReMark, raise: raiseKeywordFill,
	},
	{
		name: "search items worker", unit: "queued items", tables: []string{"search_items", "search_items_queue"},
		count: `select count(*) from search_items_queue`,
		class: classReMark, raise: raiseSearchItems,
	},
	{
		name: "reference excerpt reconciliation", unit: "mentions", tables: []string{"refs", "artifact_retirements"},
		count: `select count(*) from refs r where r.from_kind = 'artifact' and r.excerpt_version is null
			and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)`,
		class: classReMark, raise: raiseReferenceExcerpts,
	},
	{
		name: "check states settler", unit: "issues",
		tables: []string{"check_states_owed", "check_states", "check_state_sets", "check_results", "artifacts", "document_blocks", "pull_request_heads", "issue_external_links"},
		count:  `select count(distinct issue_key) from check_states_owed`,
		class:  classReMark, raise: raiseCheckStates, summarize: summarizeCheckStatesOwed,
		why: "step 2's stop of the worker cannot hold it: every Dispatch process runs the settler (api.Background.RunCheckStates), " +
			"the api and rooms pods as the worker, and step 1's other drains feed it, as an index write of a Verification document's check block marks its issue",
		drain: &phaseDrain{last: true, bound: 3 * time.Minute,
			how: "every process's settler, woken by each mark (api.CheckStatesOwedChannel), settles the issues with a mark due now, 20 a pass, " +
				"a pass at least a second after the last and a failed pass again 30 s on (api's checkStatesProduction); step 1 drains it after every other drain, " +
				"whose writes mark issues, until no issue holds a mark due now (due_at <= now()) and reads that back a poll later, so step 2 reads R with it drained; " +
				"a mark due later, a CI record's read again after a failed read or at its expiry, is no work a pass takes before it falls due, so the drain counts none",
			drained: `select count(distinct issue_key) from check_states_owed where due_at <= now()`},
	},
	{
		name: "suggestion outcome sweep", unit: "events", tables: []string{"events", "suggestion_outcome_cursor"},
		count: `select count(*) from events where id > coalesce((select event_id from suggestion_outcome_cursor), 0)`,
		class: classReMark, raise: raiseSuggestionSweep,
		unmeasuredWhen: `select coalesce((select event_id is null from suggestion_outcome_cursor), true)`,
		unmeasuredWhy: "its cursor is null, so its next pass judges every pending suggestion once against all its events and then " +
			"sets the cursor to the newest event (internal/dispatch/api/suggestion_outcomes.go's runSuggestionOutcomeSweep): no count of events past a cursor measures that",
	},
	{
		name: "outbox publisher", unit: "events", tables: []string{"events"},
		count: `select count(*) from events where published_at is null and (payload ->> 'pending') is distinct from 'true'`,
		class: classPhase, why: "step 1 waits for the outbox to publish every event; step 3's logged writes append events " +
			"(events.Broker.QueueAppendWithLogins), and marking a published event unpublished would send it again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the publisher, woken at each commit, publishes every event past its cursor (outbox's publisher)"},
	},
	{
		name: "compaction sweep", unit: "documents", tables: []string{"doc_compaction_owed"},
		count: `select count(*) from doc_compaction_owed`,
		class: classPhase, why: "step 1 reads each live owed document once, which queues its room on the reading process " +
			"(PgVersioned.loadStored notes it, noteStoredUpdates queues it), and counts apart one deleted or with no document row, and one whose read answers 410 " +
			"or 404 in a project the reader does not see, which only the hourly sweep compacts; step 3's edits owe each edited " +
			"document a compaction (docs/append_writes.go:315-318), and step 4's stop of every api and rooms pod leaves each pod's " +
			"queued rooms owed",
		drain: &phaseDrain{bound: 5 * time.Minute, readDocuments: true, period: "internal/dispatch/docs.compactTail",
			begin: 18 * time.Minute, beginPeriod: "internal/dispatch/docs.compactMaxTailAge",
			how: "one read of each live owed document's text (" + phaseDocumentRead + ") queues it on the reading process, whose queue first checks it compactTail (2 minutes) on and compacts it once it is due, " +
				"which for a document whose rows after its first are under 16 is compactMaxTailAge (15 minutes) after the oldest of them, so the setup wait's begin bound, " +
				"compactMaxTailAge, compactTail and a minute for the reads, covers the documents the seed or the copy wrote just before it, and a retry backs off to a minute; " +
				"an owed document deleted or with no document row is counted apart and left to the hourly sweep, since Dispatch answers its read 410 or 404, which queues nothing, " +
				"and so is one whose read Dispatch answers 410, or 404 for a document of a project the reader does not see",
			drained: `select count(*) ` + liveOwedDocuments + ` and o.artifact_id <> all(coalesce($1::uuid[], '{}'))`,
			apart: `select count(*) filter (where d.deleted_at is not null), count(*) filter (where a.id is null)
				from doc_compaction_owed o left join artifacts a on a.id = o.artifact_id left join artifact_deletions d on d.artifact_id = o.artifact_id`},
		lowerOnly: "its drainer, each api and rooms pod's compaction queue, runs through the phase, and at ten times the documents " +
			"it can fall behind, so its upper side would fail a correct run",
	},
	{
		name: "edit notices", unit: "notices", tables: []string{"document_edit_notices"},
		count: `select count(*) from document_edit_notices`,
		class: classPhase, why: "step 1 waits for every due notice to go; step 3's versions that credit a person owe their " +
			"document a notice (docs/edit_notices.go:79-110), and a notice made again would message its followers of no edit",
		drain: &phaseDrain{bound: 2 * time.Minute, period: "internal/dispatch/docs.defaultEditNoticeQuiet",
			how: "the sweep sends each notice once its quiet time (30 s) has passed, at most 5 s apart (docs' edit notice sweep)"},
	},
	{
		name: "settlement resumption", unit: "documents", tables: []string{"doc_settlements_pending"},
		count: `select count(*) from doc_settlements_pending`,
		class: classUngated, why: "a pod's graceful stop settles each document it holds within its drain " +
			"(internal/dispatch/docs/service.go's ShutdownDrainBudget), so what the resumption owes at a start is what that drain could not finish, " +
			"near 0 and not M times anything: the report gives its count in both runs with this reason, and no run of c-copy-background " +
			"shows R20's \"at a chosen multiple of today's\" for it. Step 1 drains it as a phase loop, and step 3's edits owe their " +
			"documents settlements (internal/dispatch/docs/pending_authors.go's markSettlementPending)",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/docs.SettlementResumeInterval",
			how: "the resumption arms each settlement owed a minute or more, every minute (docs.SettlementResumeInterval)"},
	},
	{
		name: "task progress reconciliation", unit: "issues", tables: []string{"task_progress_owed"},
		count: `select count(distinct issue_key) from task_progress_owed`,
		class: classUngated, why: "an issue is owed its count where a write left its stored count behind its primary document's " +
			"latest version or with no stamp of this build's rule (internal/dispatch/docs/task_progress.go's TaskProgressDrift), and every version " +
			"writer of this build records the count and its stamp in the transaction that writes the version " +
			"(internal/dispatch/docs/task_progress.go's RecordTaskProgress), so what the loop owes at a start is what a write that records no count " +
			"or another build's stamps left, near 0 and not M times anything: the report gives its count in both runs with this reason, " +
			"and no run of c-copy-background shows R20's \"at a chosen multiple of today's\" for it. The copy's rebuild owes each " +
			"copied issue whose count is drift (copyMultiplier.rebuild), which step 0's setup wait drains; step 1 drains it as a phase " +
			"loop, step 3's versions owe it only where they record no count, and step 4's stop of the pods changes the registry's " +
			"members, after which the loop owes each issue another build's stamp vouches for",
		drain: &phaseDrain{bound: 2 * time.Minute, period: "internal/dispatch/docs.taskProgressRetryCeiling",
			how: "the loop counts the owed issues in batches at each commit that owed one (docs.TaskProgressOwedChannel), and passes " +
				"again over an issue it could not lock a second later, doubling to a minute (docs.taskProgressRetryCeiling)"},
	},
	{
		name: "term statistics refresh", unit: "queued changes", tables: []string{"search_term_queue"},
		count: `select count(*) from search_term_queue`,
		class: classPhase, why: "step 1 waits for a refresh to take every queued change; step 3's writes to searched text queue " +
			"changes through the server's triggers, and a change queued again would take its old text out twice",
		drain: &phaseDrain{bound: 11 * time.Minute, period: "internal/dispatch/api.SearchTermStatsInterval",
			how: "the leased refresh takes every queued change every 10 minutes (api.SearchTermStatsInterval)"},
	},
	{
		name: "Legion facts", unit: "input debts", tables: []string{"events", "issue_facts_cursor", "issue_facts", "workflow_tuples"},
		count: `select (` + backgroundFactsEvents + `), (` + backgroundFactsWorkflow + `)`,
		parts: []backgroundCountDef{
			{name: "events", unit: "events"},
			{name: "workflow", unit: "issues"},
		},
		class: classPhase, why: "step 1 waits for the events cursor and the stored plan_tuples/run_tuples counts to catch up; " +
			"step 3 appends events and writes plans and runs, whose commit signals wake WorkflowSignals (legionfacts/workflow_feed.go); " +
			"the workflow count uses workflowMoved's OR of the server's PlanTuplesOf and RunTuplesOf terms, once per stored issue " +
			"even when both changed. Events and workflow issues are separate input debts, not distinct recomputations; " +
			"no test shows that a second read repeats nothing, so neither part is re-marked",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/legionfacts.Freshness",
			how: "the consumer's event feed and WorkflowSignals compute their touched issues; each committed pass advances its event cursor " +
				"and stores the plan/run tuple counts it read (legionfacts/workflow_feed.go's workflowMoved and store.go's upsert); " +
				"step 1 waits for both input debts to reach zero"},
	},
	{
		name: "deploy fan-out", unit: "deploys", tables: []string{"deploys"},
		count: `select count(*) from deploys where fanned_out_at is null`,
		class: classPhase, why: "step 1 waits for every recorded deploy to fan out; step 3's deploy runs record deploys, and " +
			"a deploy marked owed again would append its deploy.recorded events to each issue again (delivery/deploy_fan_out.go)",
		drain: &phaseDrain{bound: 3 * time.Minute, period: "internal/dispatch/delivery.DeployFanOutScan",
			how: "the fan-out, woken by each deploy and scanning every minute, fans each recorded deploy out (delivery.DeployFanOutScan)"},
	},
	{
		name: "merge-group cancel", unit: "events", tables: []string{"merge_group_cancel_events"},
		count: `select count(*) from merge_group_cancel_events where decided_at is null`,
		class: classPhase, why: "step 1 waits for every open event to be decided; step 3's merge_group deliveries from the webhook " +
			"sender (loadgen webhooks) open them in each repository the copy's DISPATCH_MERGE_GROUP_CANCELS names " +
			"(mergewindow/cancel's RecordEvent), and an event opened again would call GitHub's cancel again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the worker, woken by each event, decides each open event (mergewindow/cancel's worker)"},
	},
	{
		name: "merge window reconcile", unit: "owed reads", tables: []string{"pull_request_link_reads", "pull_request_window_facts"},
		count: `select (select count(*) from pull_request_link_reads where due_at < 'infinity')
			+ (select count(*) from pull_request_window_facts where queue_request is not null)
			+ (select count(*) from pull_request_window_facts where approval_check_asked_at is not null)`,
		class: classPhase, why: "step 1 waits for the reconcile to read them; step 3's issue writes that change a pull request's " +
			"link owe a read (pull_request_link_reads), and its queue moves and check settlements owe queue " +
			"and approval check reads (delivery/window_reconcile.go's Refresh)",
		drain: &phaseDrain{bound: 10 * time.Minute, period: "internal/dispatch/delivery.WindowReconcileInterval",
			how: "the reconcile reads each owed read every 5 minutes (delivery.WindowReconcileInterval)"},
	},
	{
		name: "merge window", unit: "changes and events", tables: []string{"merge_window_dispatch_changes", "merge_window_events"},
		count: `select (select count(*) from merge_window_dispatch_changes)
			+ (select count(*) from merge_window_events where decided_at is null)`,
		class: classPhase, why: "step 1 waits for the evaluator to journal and decide them; step 3's issue writes add Dispatch " +
			"changes through their trigger, and GitHub's events add journal rows (mergewindow/decisions.go); " +
			"a row undecided again would post its verdict again",
		drain: &phaseDrain{bound: 10 * time.Minute, period: "internal/dispatch/mergewindow.PassInterval",
			how: "the evaluator journals and decides each row at least every 5 minutes (mergewindow.PassInterval)"},
	},
	{
		name: "search coverage counts", unit: "delta rows", tables: []string{"search_coverage_deltas"},
		count: `select count(*) from search_coverage_deltas`,
		class: classPhase, why: "step 1 waits for a fold to take every delta row; step 3's writes to counted tables add delta " +
			"rows through their triggers (embedqueue/counts.go), which no fold can give back",
		drain: &phaseDrain{bound: 2 * time.Minute, period: "internal/dispatch/embedqueue.coverageFoldInterval",
			how: "a fold takes every delta row every 10 s (embedqueue's coverage fold); step 1 drains the rows at or below the largest id at its start, " +
				"since the embedder's standing backlog keeps writing rows, which step 2's stop of the worker ends",
			mark:   `select coalesce(max(id), 0) from search_coverage_deltas`,
			marked: `select count(*) from search_coverage_deltas where id <= $1`,
			since:  `select count(*) from search_coverage_deltas where id > $1`},
	},
	{
		name: "kept backlink counts", unit: "marked asks and pending changes", tables: []string{"backlink_marks", "backlink_pending"},
		count: `select (select count(distinct target_id) from backlink_marks where target_kind = 'ask') + (select count(*) from backlink_pending)`,
		class: classPhase, why: "step 1 waits for the worker to turn every pending change into marks and count every marked ask " +
			"again; step 3's writes that link to an ask or a part of one, or change a block, a node or a document the count reads, " +
			"mark asks or queue changes through the marking triggers (migrations 20261221015401 to 20261221015412). It is not " +
			"re-marked: a raise would need asks whose stored count is current, which only the storage identity the server's own " +
			"SQL reads tells (refs' keptCountStorage), and the copy holds no count until the fill makes one",
		uncounted: "the asks its fill owes a first count under this build's definition and the copy's storage identity " +
			"(internal/dispatch/refs/kept_counts_worker.go's fillNext): every ask from the copy's first boot, since the copy " +
			"empties the counts (copyRules' backlink_counts), and every ask again after each everything pending change, on " +
			"which the worker raises the epoch; step 1 drains none of them, and step 3 feeds them only through such a change",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the worker of every process, woken at each commit that marks, takes up to 1,000 pending changes or 10 marked asks a unit, before any fill, and waits as long as each unit took (refs.KeptCounts)"},
	},
	{
		name: "maintenance sweep", unit: "rows", tables: []string{"dpop_proofs", "meaning_vectors_owner_repairs"},
		count: `select (select count(*) from meaning_vectors_owner_repairs) + (select count(*) from dpop_proofs where expires_at <= now())`,
		class: classPhase, why: "step 1 waits for a pass to sweep them; step 3's embedding writes queue meaning vector owner " +
			"repairs, and its DPoP requests spend proofs whose records expire about two minutes later " +
			"(internal/ciphertoken's ProofClockSkew and ProofLifespan, dpopreplay's jtiRetentionMargin); nothing swept can be owed again",
		uncounted: "request keys, owed only 24 hours after their write (contracts.IdempotencyKeyTTL); command bar runs, " +
			"owed only past their hour or after the pod answering them died (api/going.go:640-666); search records, " +
			"owed 90 days after their search (api/search_records_sweep.go:12); and the deliveries a dead process left: " +
			"the phase's time makes none of these",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/api.MaintenanceSweepInterval",
			how: "the sweep runs every minute (api.MaintenanceSweepInterval) and a spent DPoP proof's record is owed about two minutes after it"},
	},
	{
		name: "delivery intakes", unit: "messages", consumers: []backgroundConsumer{{bus.Stream, bus.DispatchDeliveryDurable}, {bus.Stream, bus.DispatchJobDurable}},
		class: classPhase, why: "step 1 waits for both consumers to hold no message; step 3's webhook sender (loadgen webhooks), " +
			"through the listener, and the merges driver publish GitHub's notifications at the multiple while the worker is " +
			"stopped, and a message acknowledged cannot be owed again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the intakes take each message as it comes (delivery.StartIntakes)"},
	},
	{
		name: "Legion state intake", unit: "messages", consumers: []backgroundConsumer{{bus.Stream, bus.DispatchLegionStateDurable}},
		class: classPhase, why: "step 1 waits for its consumer to hold no message; from step 2 stub-legion holds publishing, " +
			"step 3 publishes each fixed-seed multiple-1 arrival M times as separate transactions with separate message ids, " +
			"and publishing holds again until step 7, so only step 3 adds the phase's M-fold pending messages " +
			"and an acknowledged message cannot be owed again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the intake takes each message as it comes"},
	},
	{
		name: "CI intake", unit: "messages",
		consumers: []backgroundConsumer{{cievidence.CopiesStream, bus.DispatchCIDurable}, {cievidence.ReceiptsStream, cievidence.ReceiptsDurable},
			{bus.Stream, bus.DispatchCINotificationsDurable}},
		lane: &backgroundLane{serving: true, why: "the CI lane serves no event evidence (ci_lane_serving false), and the copy's listener runs without " +
			"ENVOY_GITHUB_CI_COPIES, which only the CI lane's step of a run it switches to serving sets (loadtest/cluster/cluster.sh), so no CI " +
			"copy or receipt reaches the intake's streams, and the repairs it applies read only the gaps in those copies (internal/dispatch/cievents/repair_loss.go's RepairStep.recoverLoss)"},
		class: classPhase, why: "step 1 waits for its three consumers to hold no message; step 3's CI deliveries from the webhook sender " +
			"(loadgen webhooks) reach the listener, which the CI lane's step leaves at ENVOY_GITHUB_CI_COPIES=on, so it publishes each " +
			"delivery whole on the copies stream and its receipt on the receipts stream at the multiple while the worker is stopped, " +
			"and a message acknowledged cannot be owed again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the copy, receipt and repair intakes each take each message as it comes, each under a hold of its own " +
				"(delivery.StartDedicatedCIIntake); while the CI lane serves none, steps 0 and 1 skip this drain"},
	},
	{
		name: "CI verify", unit: "requests", keys: &backgroundKeys{bucket: bus.CIStateBucket, filters: []string{"verify.*.*.*.*", "read.*.*.*.*"}},
		lane: &backgroundLane{why: "the CI lane serves event evidence (ci_lane_serving true), so the server runs no CI verify loop (CI serving mode watch) " +
			"and nothing answers its requests"},
		class: classPhase, why: "step 1 waits for every verify and read request to be answered; step 3's CI deliveries from the " +
			"webhook sender (loadgen webhooks) make the listener write requests (internal/cistore's verify and read requests), " +
			"and an answered request is deleted",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/cireconcile.VerifyInterval",
			how: "the verify loop, which runs while the CI lane serves no event evidence (CI serving mode watch), answers each request every 5 s (cireconcile.VerifyInterval); while the lane serves, steps 0 and 1 skip this drain"},
	},
	{
		name: "merge-state reader", unit: "records",
		keys: &backgroundKeys{bucket: bus.MergeStateBucket, filters: []string{mergestate.AllKeys}, owes: mergeStateReadDue,
			what: "records whose read is due (mergestate.Record.Due)"},
		class: classPhase, why: "step 1 waits for the reader to read every record whose read is due; step 3's push and " +
			"pull_request deliveries from the webhook sender (loadgen webhooks) reach the pull requests loadgen pr-subscribers " +
			"subscribes at the multiple, and the listener owes each a read (mergestate.Listener.Observe); a read answered " +
			"owes nothing until another delivery owes one",
		drain: &phaseDrain{bound: 10 * time.Minute, period: "internal/mergestate.PassInterval",
			how: "the reader of every process reads each due record, five to a GraphQL query, every 5 s (mergestate.PassInterval); " +
				"a topic's discovery owes its pull request's read at the next pass"},
	},
	{
		name: "refs forms reconciliation", unit: "texts",
		tables: []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_store_forms_owed", "refs_result_forms_owed",
			"refs_one_source_owed", "refs_one_source_seed_owed"},
		count: `select (select count(*) from refs_forms_owed) + (select count(*) from refs_decisions_forms_owed)
			+ (select count(*) from refs_decisions_forms_seed_owed) + (select count(*) from refs_store_forms_owed)
			+ (select count(*) from refs_result_forms_owed) + (select count(*) from refs_one_source_owed)
			+ (select count(*) from refs_one_source_seed_owed)`,
		class: classOut, why: "only an older build's index writes the forms queues and refs_one_source_owed, of texts it indexed without the forms this " +
			"build reads, and only a seed writes refs_decisions_forms_seed_owed and refs_one_source_seed_owed, of texts stored before this build " +
			"(cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/docs/refs_forms.go's newFormsDuty): the copy's load adds none, and the copy " +
			"runs no older build; what the snapshot owed, the copy owes at the multiple (copyRules' owed queues), and seed-finish waits for it as boot work (bootwork.Works)",
	},
}

var backgroundOutLoops = []backgroundOut{
	{"pprof", "this process's profiling listener (cmd/dispatch/pprof.go's startPprof); it owes no stored work"},
	{"HTTP server", "this process's listener (cmd/dispatch/shutdown.go's startServing): its work is the window's own requests, which the replay sends at its rate multiple"},
	{"readiness gate", "polls the release prerequisites of a step-on process until its gate opens, then stops (cmd/dispatch/startup_database.go's openDatabase); per-process"},
	{"database open", "retries the open of a step-on process's database until it opens, before the process serves (cmd/dispatch/readyz.go's openStepDatabase); per-process"},
	{"deferred index build", "a step-off process's build of the optional indexes once it serves, which then stops; a step-on process runs none, since its migrate step built them (cmd/dispatch/startup_http.go's serve)"},
	{"boot repairs", "a boot pass with retries over the one-shot repairs, each of which counts finished on this process once done (cmd/dispatch/boot_repairs.go's startBootRepairs); this build's writes owe them nothing"},
	{"private projects bucket", "keeps the NATS bucket of private project keys equal to the database's private projects, a pass at each event commit's wake and each interval (internal/dispatch/privateprojects/privateprojects.go's Writer.Run); its work is the project list, not the load"},
	{"shutdown", "runs once while the process stops: the NATS close, the HTTP drain, the pool's close (cmd/dispatch/shutdown.go's closeNATSOnExit, shutdown and closePool) and the CI verify watch's end, a read bounded by the exit deadline (cmd/dispatch/cireconcile.go's endCIVerifyWatch)"},
	{"/healthz file store probe", "runs inside one /healthz request, which waits for it (cmd/dispatch/startup_healthz.go's healthzHandler)"},
	{"listener hub", "this process's one LISTEN connection, which wakes its loops (cmd/dispatch/startup_http.go's prepareServer); it owes no stored work"},
	{"room sync", "catches this process's open rooms up from stored updates at another process's announce, in memory (cmd/dispatch/startup_store_loops.go's startStoreLoops); no owed work stands"},
	{"schema installer", "reads the stored block schema again at each supertag write's announce (cmd/dispatch/startup_store_loops.go's startStoreLoops), one read however many announces; no owed work stands"},
	{"schema admission", "checks this process's open document sockets against the live processes' schema numbers (cmd/dispatch/startup_store_loops.go's startStoreLoops); per-process state"},
	{"startup announcer", "announces this process's build once the registry admits it (cmd/dispatch/startup_http.go's startAnnouncer); per-process"},
	{"registry prune", "deletes the registry rows of processes that died without deregistering (internal/dispatch/processes/processes.go's RunPrune): a process's death owes it work, not the data or the load"},
	{"registry heartbeat", "beats this process's own registry row while it serves (internal/dispatch/processes/processes.go's Registration.heartbeat); per-process state"},
	{"NATS connection upkeep", "follows each NATS connection this process opens: its status listeners (internal/bus/conn_lives.go's followStatusWithin), the credential keeper that reconnects it with a later token (internal/bus/credential.go's keepAlongside) and its first connect in the background (internal/bus/connect.go's connectFirstInBackground); per-process state, which no write owes work"},
	{"test hook listener", "listens for the test hooks' calls on a connection of its own, only where DISPATCH_TEST_HOOKS is 1 (cmd/dispatch/boot_config_core.go's collectBootCore, internal/dispatch/api/test_hooks_fanout.go's startTestHookFanout), which production's settings do not set; per-process"},
	{"NATS stream presence", "follows this process's NATS connection and the stream it reads (cmd/dispatch/startup_message_bus.go's connectMessageBus); per-process state"},
	{"GitHub call receipts", "streams this process's GitHub call receipts (cmd/dispatch/startup_services.go's configureRuntime); per-process state"},
	{"commit stamps", "carries each commit's stamp to this process's live deliveries, in memory (cmd/dispatch/startup_services.go's configureRuntime); per-process state"},
	{"database time shares", "logs each caller's share of this process's database time once a minute has ended, from counters in memory (internal/dispatch/accesslog/shares.go's Shares.Run); per-process state, which no write owes work"},
	{"push sender", "runs wherever DISPATCH_PUSH_VAPID_KEY or its _FILE gives it a key (cmd/dispatch/startup_push.go's startPush, cmd/dispatch/settings_push.go's collectPushSettings), as production's settings and the copy's do, " +
		"and owes a push only to a browser push_subscriptions holds (internal/dispatch/push/deliveries.go's Sender.reconcile); the copy omits push_subscriptions (copyRules) and the replay writes none (mixBodyGens), so the copy owes it no delivery"},
	{"file text extractor", "an upload writes its file text in its own transaction (internal/dispatch/api/artifacts.go's server.storeArtifact), so the load owes it nothing; its owed rows are the files stored before its trigger, a backfill read from the file store, " +
		"whose failed reads back off up to a day (internal/dispatch/store/file_text.go's Store.ExtractFileTexts), and the copy carries none of them (copyRules' file_text)"},
	{"GitHub reads copy", "this process's copy of the GitHub read attempts, loaded again at each record (cmd/dispatch/startup_github_loops.go's startGitHubLoops); per-process state"},
	{"GitHub snippet evictions", "drops this process's hot copies of a repository's snippets when its invalidation generation moves (internal/dispatch/api/github_snippet_eviction.go's server.runGitHubSnippetEvictions); per-process memory"},
	{"sign-in discovery", "a boot pass with retries that reads the sign-in issuer's discovery (cmd/dispatch/startup_service_tokens.go's startIssuers)"},
	{"service token discovery", "a boot pass with retries that reads the service token issuers (cmd/dispatch/startup_service_tokens.go's startIssuers)"},
	{"ClickHouse event store", "applies the event store's ClickHouse migrations, retrying until they apply, and then keeps the store's copy of each project's visibility and repositories current at each project change and every minute " +
		"(cmd/dispatch/startup_late_background.go's startEventStoreMigrations, cmd/dispatch/startup_event_store.go's runEventStore), only where ClickHouse is configured: production's stack has no event store, and the copy has none either"},
	{"search index build", "builds the search indexes the boot did not build and stops once every one is built (cmd/dispatch/startup_search_indexes.go's startSearchIndexBuild)"},
	{"index retirement", "drops the indexes the release retires once the process serves, trying again each minute until none stands, and then stops (cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/api/index_retirement.go's RunIndexRetirement): only a release that retires an index owes it work"},
	{"meaning vector index build", "builds each project's meaning vector partition and indexes once (internal/dispatch/api/meaning_vectors_indexes.go's RunMeaningVectorIndexBuild): only a new project owes it a build"},
	{"embedding project-key fill", "a boot fill that stops once its progress row says done; both embedding writes set the key from then on (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"meaning vectors fill", "a boot fill that stops once its progress row says done (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"search items fill", "a boot fill of the items stored before the triggers, which stops once its record says done, and after it, on its goroutine, the BM25 counts fill of the long items with no counts " +
		"or with counts of another fingerprint, which starts once the process serves and stops once its own record says done " +
		"(cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/api/search_items.go's RunBM25CountsFill); the worker drains what writes queue, and the triggers on search_items write the counts of each item a write stores"},
	{"priority members fill", "a boot fill of the rows written before the triggers, which stops once priority_members_fill.done reads true (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"issue_resolved fill", "a boot fill of the issues stored before the triggers (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"priority members fields fill", "a boot fill with a progress row of its own (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"priority members order fill", "a boot fill with a progress row of its own (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"display tree fill", "fills the texts stored before display trees, or before a deploy raised pmdoc.DisplayTreeVersion (cmd/dispatch/startup_store_loops.go's startTextTreeFill); a write of this build stores its tree"},
	{"block index reconciliation", "indexes what no block-aware write indexed: migration 0121's documents, an older build's versions and rebuild-refs' marks, and drains the grammar queues, " +
		"whose snapshot rows the copy owes at the multiple (copyRules' owed queues) (cmd/dispatch/startup_store_loops.go's startStoreLoops, " +
		"which a test's DISPATCH_TEST_BLOCK_INDEX_WAKE also wakes); this build's version write indexes in its own transaction (migration 0122)"},
	{"decision step", "the backfill of rows the release before wrote and the catch-up of another build's writes (cmd/dispatch/startup_store_loops.go's startStoreLoops); this build's writes owe it nothing"},
	{"issue ask repair", "withdraws or restores the asks a process older than the withdrawal leaves, the one periodic job of the boot repairs (cmd/dispatch/boot_repairs.go's startBootRepairs)"},
	{"HNSW freeze", "freezes a vector table's heap when its transaction age passes the threshold at the hourly check (internal/dispatch/hnswfreeze/freeze.go's Worker.Run); no write owes it an item"},
	{"merge window journal prune", "deletes journal rows 30 days old and Dispatch changes a day old (internal/dispatch/mergewindow/decisions.go's RunJournalPrune): a row is owed only that long after its write, past any window"},
	{"merge bot", "steps on the evaluations the evaluator hands this process, held in memory per repository and capped (internal/dispatch/mergebot/bot.go's Bot.Run); no owed work is stored"},
	{"CI reconcile", "a leased pass each interval over GitHub's CI of the open heads, while the CI lane serves no event evidence (cmd/dispatch/startup_ci_polling.go's runLegacyCIPolling); no owed work stands between passes, and the copy's heads set each pass's work"},
	{"CI serving mode watch", "reads whether the CI lane serves event evidence (cievents.Serving) at its start and at each change of that selection, and runs the CI reconcile and CI verify while it serves none, " +
		"stopping both once it does (cmd/dispatch/startup_ci_polling.go's runLegacyCIPolling); its work is one read of an operator's selection, per process, which no write of the load owes"},
	{"webhook redelivery sweep", "asks GitHub to redeliver the App webhook's failed deliveries each interval (cmd/dispatch/startup_github_loops.go's startGitHubLoops); GitHub's list of failures owes it work, not the data or the load"},
	{"architecture import", "a leased pass over the enabled architecture sources, and an import at a push (cmd/dispatch/startup_github_loops.go's startGitHubLoops); no owed work stands between passes"},
	{"delivery reconcile", "a leased pass every 5 minutes over GitHub's pull requests (cmd/dispatch/startup_delivery.go's startDelivery); no owed work stands between passes"},
	{"GitHub rate reading", "reads each App installation's rate counters every 10 minutes (cmd/dispatch/startup_github_loops.go's startGitHubLoops), a fixed count of reads"},
	{"GitHub rate messages", "publishes one github_rate message for each scope of this process's GitHub API use every minute on the notification stream (cmd/dispatch/startup_github_loops.go's startGitHubLoops); per-process state, which no write owes work"},
}
