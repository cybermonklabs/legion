package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/mergestate"
)

var referenceExcerptsOwing = `select owing.from_id from (
		select r.from_id from refs r where r.from_kind = 'artifact' and r.excerpt_version is null
		union
		select o.artifact_id::text from reference_excerpt_owed o
		where o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0)
		  and exists (select 1 from refs m where m.from_kind = 'artifact' and m.from_id = o.artifact_id::text)
	) owing
	where not ` + refs.DocumentRetired("owing.from_id::uuid")

var blockIndexWindowsOwed = `(select count(*) from document_block_versions v
		where v.windows_owed_at is not null and (v.version is not null
			or exists (select 1 from document_blocks b where b.artifact_id = v.artifact_id)
			or exists (select 1 from artifact_retirements r where r.artifact_id = v.artifact_id)))` +
	itemWindowsOwed("comment_block_state", "comment_blocks", "comment_id") +
	itemWindowsOwed("message_block_state", "message_blocks", "message_id") +
	itemWindowsOwed("ask_block_state", "ask_blocks", "ask_id")

func itemWindowsOwed(state, blocks, item string) string {
	return ` + (select count(*) from ` + state + ` s where s.windows_owed_at is not null
		and (s.body_sha256 is not null or exists (select 1 from ` + blocks + ` b where b.` + item + ` = s.` + item + ` and b.position is not null)))`
}

var blockIndexOwed = `(select count(*) from document_block_versions n where n.version is null and not ` + refs.DocumentRetired("n.artifact_id") + `)
	+ (select count(*) from document_block_versions b where b.version is not null
		and ` + refs.OwedMarkListed("b", strconv.Itoa(refs.BlockIndexMarkingRule)) + ` and not ` + refs.DocumentRetired("b.artifact_id") + `)
	+ (select count(*) from block_grammar_owed) + (select count(*) from refs_grammar_owed)
	+ (select count(*) from comment_block_state where owed_at is not null)
	+ (select count(*) from message_block_state where owed_at is not null)
	+ (select count(*) from ask_block_state where owed_at is not null)`

var blockIndexRule = strconv.Itoa(refs.BlockIndexMarkingRule)

var blockIndexEventsOwed = `(select count(*) from events where id > coalesce(
		(select min(c.event_id) from block_index_event_cursors c where c.build_commit in (
			select p.commit from server_processes p where p.heartbeat_at > now() - make_interval(secs => ` +
	strconv.FormatFloat(processes.LiveWindow.Seconds(), 'f', -1, 64) + `))),
		(select max(c.event_id) from block_index_event_cursors c where c.marking_rule = ` + blockIndexRule + `),
		(select max(h.event_id) from graph_backfill_horizon h where h.marking_rule = ` + blockIndexRule + `),
		(select max(id) from events), 0))`

var deliveryRule = strconv.Itoa(delivery.AttributionRuleVersion)

// The reconcile retries a head without provider ids once its last read is half of an interval old.
var deliveryHeadBelowTheRule = delivery.StaleHeadBelowRule(deliveryRule, deliveryAgo(delivery.ReconcileInterval/2))

var deliveryHeadsBelowTheRule = delivery.HeadsAwaitingRepositoryID + `
	select count(*) from pull_request_heads where ` + deliveryHeadBelowTheRule

var deliveryHeadsRead = `read_via is null and state in ('open', 'merged') and not (` + delivery.StaleHeadUnread + `)
	and not (` + deliveryHeadBelowTheRule + `)`

var deliveryInputsRead = `not partial and unfetchable_at is null and not (` + delivery.AttributionInputsOwed + `)`

var deliveryParentHeadsDue = delivery.ParentHeadDue(deliveryAgo(delivery.ParentPullRequestReadEvery), deliveryRule)

var deliveryParentHeadsRead = `read_via is not null and state in ('open', 'merged') and not (` + deliveryParentHeadsDue + `)`

func deliveryAgo(age time.Duration) string {
	return `now() - make_interval(secs => ` + strconv.FormatFloat(age.Seconds(), 'f', -1, 64) + `)`
}

var backgroundLoops = []backgroundLoopDef{
	{
		name: "embedding queue", unit: "embeddings", tables: []string{"embeddings", "embedding_queue"},
		count: `select count(*) from embedding_queue where not dead`,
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
		name: "search index compaction", unit: "segments", tables: []string{"search_items"},
		segments: countSearchIndexSegments,
		class:    classRecorded, why: "writes that spill leave segments in the bm25 indexes of search_items, and the loop joins them a step at a time " +
			"(internal/dispatch/api/search/search_index_compaction.go's RunSearchIndexCompaction), so the run's own writes make its work, and some segments stand in an index that owes no join: " +
			"no count of them is a debt to raise, to drain or to hold to a limit, and the report gives each index's segments at each level " +
			"(internal/dispatch/store/search_index_compaction.go's SearchIndexLevelsQuery)",
	},
	{
		name: "search index write-out", unit: "saved rows", tables: []string{"search_items_unwritten"},
		count: `select count(*) from search_items_unwritten`,
		class: classRecorded, why: "each saved row of search_items leaves a note, and the loop, which works only where DISPATCH_SEARCH_INDEX_JOINS has the joins in steps, writes the bm25 indexes out of their memory " +
			"and clears the notes once enough of them stand or ten minutes after it first saw one (internal/dispatch/api/search/search_index_write_out.go's searchIndexWriteOut.writeOut), " +
			"so the run's own writes make its work, and notes stand between two write-outs of a server that owes nothing: no count of them is a debt to raise, to drain or to hold to a limit",
	},
	{
		name: "version words", unit: "document versions", tables: []string{"artifact_versions", "document_search"},
		count: `select count(*) from artifact_versions where search is null and mime is null`,
		class: classUngated, why: "a save leaves the search words of its version to the loop only while less than 3 MiB of such text waits and none of it for 5 seconds " +
			"(migration 20270101120000's document_version_words_may_wait), and makes them itself otherwise, so what the loop owes at a start stays under that bound at every multiple, " +
			"and is not M times anything: the report gives its count in both runs with this reason. Step 1 drains it as a phase loop, and step 3's edits leave versions to it up to the bound " +
			"(internal/dispatch/store/version_words.go's Store.FillVersionWords)",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "two builders in each worker process, woken at each commit that appends an event, make the words of the version that waits longest until none waits " +
				"(internal/dispatch/api/search/version_words.go's RunVersionWords)"},
	},
	{
		name: "reference excerpt reconciliation", unit: "documents", tables: []string{"refs", "reference_excerpt_owed", "reference_excerpt_freshness", "artifact_retirements"},
		count: `select count(*) from (` + referenceExcerptsOwing + `) owed`,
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
			"sets the cursor to the newest event (internal/dispatch/api/asks/suggestion_outcomes.go's runSuggestionOutcomeSweep): no count of events past a cursor measures that",
	},
	{
		name: "outbox publisher", unit: "events", tables: []string{"events"},
		count:        `select count(*) from events where published_at is null and (payload ->> 'pending') is distinct from 'true'`,
		countInState: `select count(*) from event_delivery_outstanding`,
		class:        classPhase, why: "step 1 waits for the outbox to publish every event; step 3's logged writes append events " +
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
			"(internal/dispatch/docs/shutdown.go's ShutdownDrainBudget), so what the resumption owes at a start is what that drain could not finish, " +
			"near 0 and not M times anything: the report gives its count in both runs with this reason, and no run of c-copy-background " +
			"shows R20's \"at a chosen multiple of today's\" for it. Step 1 drains it as a phase loop, and step 3's edits owe their " +
			"documents settlements (internal/dispatch/docs/pending_authors.go's markSettlementPending)",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/docs.SettlementResumeInterval",
			how: "the resumption arms each settlement owed a minute or more, every minute (docs.SettlementResumeInterval)"},
	},
	{
		name: "task progress reconciliation", unit: "issues", tables: []string{"task_progress_owed"},
		count: `select count(distinct issue_key) from task_progress_owed`,
		class: classOut, why: "every version writer of this build records its issue's task count and its stamp in the transaction that writes the version " +
			"(internal/dispatch/docs/task_progress.go's RecordTaskProgress), so the loop owes an issue its count only where the stored count drifted " +
			"from its primary document's latest version or no stamp of this build's rule vouches for it (internal/dispatch/docs/task_progress.go's TaskProgressDrift): " +
			"at a start it owes that drift alone, near 0, which does not grow with the data or the load; the report gives its count in both runs",
	},
	{
		name: "term statistics refresh", unit: "queued changes", tables: []string{"search_term_queue"},
		count: `select count(*) from search_term_queue`,
		class: classPhase, why: "step 1 waits for a refresh to take every queued change; step 3's writes to searched text queue " +
			"changes through the server's triggers, and a change queued again would take its old text out twice",
		drain: &phaseDrain{bound: 11 * time.Minute, period: "internal/dispatch/api/search.SearchTermStatsInterval",
			how: "the leased refresh takes every queued change every 10 minutes (search.SearchTermStatsInterval)"},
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
		count: mergeGroupCancelOpen,
		held:  heldMergeGroupEvents,
		class: classPhase, why: "step 1 waits for every open event to be decided; step 3's merge_group deliveries from the webhook " +
			"sender (loadgen webhooks) reach the delivery intake, which opens them in each repository the copy's DISPATCH_MERGE_GROUP_CANCELS names " +
			"(internal/dispatch/mergewindow/cancel/events.go's RecordEvent) once step 7 starts the worker, so the count adds to the open events those " +
			"its consumer holds would open, by the intake's own rule (internal/dispatch/delivery/intake_merge_group_cancel.go's MergeGroupCancelEvents), " +
			"and an event opened again would call GitHub's cancel again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the worker, woken by each event, decides each open event (mergewindow/cancel's worker); the delivery intakes' drain takes what their consumer holds"},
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
		name: "merge window GitHub readiness repair", unit: "pull requests", tables: []string{"pull_request_window_facts", "pull_request_heads"},
		count: `select count(*) from pull_request_window_facts f
			where (f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
				or f.github_readiness_fence->>'retry' = 'true')
			and exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		class: classOut, why: "the webhook sender (loadgen webhooks) reaches it, but what it owes is no multiple of the load: a pull_request, review, check or " +
			"status delivery can mark the readiness of each pull request it is about, a push that of each pull request last read on the pushed branch, and a " +
			"change of a repository's rules that of all its pull requests " +
			"(internal/dispatch/delivery/window_github_readiness_events.go's invalidateWindowReadiness), and the repair owes an open pull request one read however " +
			"many deliveries mark it (internal/dispatch/delivery/window_github_readiness_repair.go's WindowReconcile.refreshGitHubReadiness), so at any multiple it " +
			"owes at most the open pull requests that hold merge window facts. The count also holds a marked pull request of a repository that left the merge " +
			"window: a pass reads the configured repositories alone, and nothing deletes the facts. The phase adds none of it: the worker's delivery intake marks " +
			"them, and step 3's deliveries wait as that intake's messages until step 7 starts the worker. Step 1 does not wait for it to reach 0, since a pull request whose evidence " +
			"stays incomplete owes its read again (internal/dispatch/delivery/window_github_readiness_sweep.go's WindowReconcile.storeReadinessSubject). " +
			"The report gives its count in both runs",
		uncounted: "the members of a merge bot staging about to land, which a pass also reads while their base is behind or their conflict unknown " +
			"(internal/dispatch/delivery/window_github_readiness_repair.go's windowReadinessLandingMembers)",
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
		name: "search upkeep", unit: "marks", tables: []string{"search_upkeep_marks"},
		count: `select count(*) from search_upkeep_marks`,
		class: classPhase, why: "step 1 waits for the worker to apply every mark; step 3's writes to issues, documents, components, handoffs, " +
			"check results, stored vectors and the embedding queue add marks through their triggers, and an applied mark is deleted " +
			"(internal/dispatch/upkeep/batch.go's runner.batch), so none can be owed again",
		drain: &phaseDrain{bound: 2 * time.Minute, period: "internal/dispatch/upkeep.pollInterval",
			how: "the worker applies 500 marks a batch, a full batch at once after the last, and looks again at each commit that marks and each second " +
				"(internal/dispatch/upkeep/run.go's Run); step 1 drains the marks at or below the largest id at its start, " +
				"since the embedder's standing backlog keeps writing marks, which step 2's stop of the worker ends",
			mark:   `select coalesce(max(id), 0) from search_upkeep_marks`,
			marked: `select count(*) from search_upkeep_marks where id <= $1`,
			since:  `select count(*) from search_upkeep_marks where id > $1`},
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
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/api/usecases.MaintenanceSweepInterval",
			how: "the sweep runs every minute (usecases.MaintenanceSweepInterval) and a spent DPoP proof's record is owed about two minutes after it"},
	},
	{
		name: "delivery intakes", unit: "messages", consumers: boundConsumers(delivery.IntakeDuties()),
		class: classPhase, why: "step 1 waits for each consumer the server binds for them to hold no message; step 3's webhook sender (loadgen webhooks), " +
			"through the listener, and the merges driver publish GitHub's notifications at the multiple while the worker is " +
			"stopped, and a message acknowledged cannot be owed again",
		drain: &phaseDrain{bound: 5 * time.Minute,
			how: "the intakes take each message as it comes (delivery.StartIntakes)"},
	},
	{
		name: "Legion state intake", unit: "messages", consumers: boundConsumers(legion.Duties()),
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
			"ENVOY_GITHUB_CI_COPIES, which only the CI lane's step of a run it switches to serving sets (loadtest/cluster/cilane.sh's ci_lane_setup), so no CI " +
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
			how: "the process that has the reader's hold reads the due records, up to 100 to a GraphQL query (mergestate.QueryChunk), " +
				"the queries of one installation at least 4 s apart " +
				"(mergestate.QuerySpacing); a watch of the records in each process wakes it at each write (mergestate.WatchWrites), " +
				"and a topic's discovery owes its pull request's read at the next pass"},
	},
	{
		name: "refs forms reconciliation", unit: "queue rows",
		tables: []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_store_forms_owed", "refs_result_forms_owed",
			"refs_one_source_owed", "refs_one_source_seed_owed"},
		count: `select (select count(*) from refs_forms_owed) + (select count(*) from refs_decisions_forms_owed)
			+ (select count(*) from refs_decisions_forms_seed_owed) + (select count(*) from refs_store_forms_owed)
			+ (select count(*) from refs_result_forms_owed) + (select count(*) from refs_one_source_owed)
			+ (select count(*) from refs_one_source_seed_owed)`,
		class: classPhase, why: "step 1 waits for the reconciliation to take every queue's rows; step 3's versions owe refs_forms_owed the ask of each " +
			"ask block their block index adds or drops (migration 20261224033131's triggers on document_blocks) and the document of each version whose " +
			"blocks the write leaves to the block index, one past the blocks a write indexes in its request or one it cannot render " +
			"(internal/dispatch/docs/reference_excerpts.go's Service.indexDocument), and a row it settles is relayed to the live queues it drains " +
			"too (internal/dispatch/docs/refs_forms.go's newFormsDuty); the seed queues, refs_decisions_forms_seed_owed " +
			"and refs_one_source_seed_owed, hold texts stored before this build, which the copy owes at the multiple (copyRules' owed queues) and seed-finish " +
			"waits for as boot work (bootwork.Works). The count is each queue's rows, a text two queues hold counted in each",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/docs.BlockIndexReconcileInterval",
			how: "the leased tick takes each queue's rows in batches every 30 s (docs.BlockIndexReconcileInterval), and 2 s on while a batch comes back full"},
	},
	{
		name: "block index reconciliation", unit: "owed rows",
		tables: []string{"document_block_versions", "document_blocks", "artifact_retirements", "comment_block_state", "comment_blocks", "message_block_state",
			"message_blocks", "ask_block_state", "ask_blocks", "block_grammar_owed", "refs_grammar_owed", "events", "block_index_event_cursors",
			"server_processes", "graph_backfill_horizon"},
		count: `select (` + blockIndexWindowsOwed + `), (` + blockIndexOwed + `), ` + blockIndexEventsOwed,
		parts: []backgroundCountDef{
			{name: "windows", unit: "documents and items"},
			{name: "index", unit: "documents, texts and items"},
			{name: "events", unit: "events"},
		},
		class: classPhase, why: "step 1 waits for the reconciliation to write every owed window, index every owed document and text and read every event " +
			"after its cursor; step 3's writes owe it windows in their own transactions, each comment, message and ask its item's " +
			"(internal/dispatch/refs/item_blocks.go's ItemIndexing.queueRecordIndexed) and each version its document's " +
			"(internal/dispatch/refs/block_stand.go's RevisionFenceStatement), which the tick's window arm writes apart " +
			"(internal/dispatch/docs/block_index.go's Service.windowDrift); a version whose blocks the write leaves to it owes it its document " +
			"(internal/dispatch/docs/reference_excerpts.go's Service.indexDeferredVersion), and a comment, ask or message whose text holds a block mention " +
			"owes block_grammar_owed its text through its trigger (migrations 0123 to 0125). The windows part is what the arm lists " +
			"(internal/dispatch/refs/blocks.go's DocumentsOwedWindows, internal/dispatch/refs/item_blocks.go's ItemsOwedWindows), the index part what the " +
			"tick counts owed (internal/dispatch/docs/block_index.go's Service.ReconcileBlockIndex), and the events part every event each write appends past " +
			"the cursor of the build the live processes serve, which each tick reads a page of 1,000 at a time and marks the documents they name " +
			"(internal/dispatch/docs/block_index_roll.go's Service.readEventsAfterCursor), counted from where a build with no cursor of its own starts " +
			"where none of theirs stands",
		drain: &phaseDrain{bound: 5 * time.Minute, period: "internal/dispatch/docs.BlockIndexReconcileInterval",
			how: "the leased tick reads a page of the events after its cursor, writes the owed windows and indexes the owed documents and texts in batches " +
				"every 30 s (docs.BlockIndexReconcileInterval), and 2 s on while a page or a batch comes back full"},
	},
	{
		name: "delivery reconcile", unit: "owed rows", tables: []string{"pull_request_heads", "delivery_owed_envelopes", "delivery_pull_requests"},
		count: delivery.HeadsAwaitingRepositoryID + `
			select (select count(*) from pull_request_heads where ` + delivery.StaleHeadUnread + `),
			(select count(*) from pull_request_heads where ` + deliveryHeadBelowTheRule + `),
			(select count(*) from pull_request_heads where ` + deliveryParentHeadsDue + `),
			(select count(*) from delivery_owed_envelopes),
			(select count(*) from delivery_pull_requests where ` + delivery.AttributionInputsOwed + `)`,
		parts: []backgroundCountDef{
			{name: "unread heads", unit: "pull requests", raise: raiseUnreadHeads},
			{name: "heads below the rule", unit: "pull requests", raise: raiseHeadsBelowTheRule},
			{name: "due parent heads", unit: "pull requests", raise: raiseDueParentHeads},
			{name: "owed deliveries", unit: "deliveries", raise: raiseOwedDeliveries},
			{name: "stale attribution inputs", unit: "pull requests", raise: raiseStaleAttributionInputs},
		},
		class: classReMark,
	},
}

var backgroundOutLoops = []backgroundOut{
	{"pprof", "this process's profiling listener (cmd/dispatch/pprof.go's startPprof); it owes no stored work"},
	{"HTTP server", "this process's listener (cmd/dispatch/shutdown.go's startServing): its work is the window's own requests, which the replay sends at its rate multiple"},
	{"event lines", "writes this process's event lines from a queue in memory and marks each interval that it lives (cmd/dispatch/main.go's startLines); per-process state, which no write owes work"},
	{"log lines", "writes this process's diagnostic lines, and the lines of its stop, from two queues in memory (internal/dispatch/accesslog/lines.go's NewLines, cmd/dispatch/shutdown.go's startupState.startLogLines); per-process state, which no write owes work"},
	{"access lines", "writes this process's access lines from a queue in memory (internal/dispatch/accesslog/lines.go's NewLines, cmd/dispatch/startup_http.go's startupState.startAccessLines); per-process state, which no write owes work"},
	{"repack check", "waits for the scratch PostgreSQL server of an operator's command, which no serving process runs (cmd/dispatch/versions_repack_check.go's startRepackCluster)"},
	{"CI backfill reads", "reads the heads of one run of an operator's command, which no serving process runs (cmd/dispatch/ci_backfill_run.go's ciBackfillRun.readAndPublish)"},
	{"agent views", "asks each set of NATS servers at once for the agent of a session whose view a reader opens, and ends once one answers or the request does (internal/dispatch/acpview/relay.go's OnEachSet); it owes no stored work"},
	{"readiness gate", "polls the release prerequisites of a step-on process until its gate opens, then stops (cmd/dispatch/startup_database.go's openDatabase); per-process"},
	{"database open", "retries the open of a step-on process's database until it opens, before the process serves (cmd/dispatch/readyz.go's openStepDatabase); per-process"},
	{"owed index build", "builds each index that a release declared and no migration step built, one at a time, a round each minute once a worker process serves, and defers to a search index build " +
		"(internal/dispatch/api/platform/owed_indexes.go's RunOwedIndexBuild); prepare and the copy wait until each declared index is built (cluster/readiness-owed-indexes.sql), and no write of the load declares one"},
	{"index build overdue check", "reads the declared and owed indexes at boot and each hour, in every process, and logs each one owed for more than six hours (internal/dispatch/api/platform/owed_indexes.go's RunIndexBuildOverdueCheck); no write owes it an item"},
	{"boot repairs", "a boot pass with retries over the one-shot repairs, each of which counts finished on this process once done (cmd/dispatch/boot_repairs.go's startBootRepairs); this build's writes owe them nothing"},
	{"private projects bucket", "keeps the NATS bucket of private project keys equal to the database's private projects, a pass at each event commit's wake and each interval (internal/dispatch/privateprojects/privateprojects.go's Writer.Run); its work is the project list, not the load"},
	{"shutdown", "runs once while the process stops: the NATS close, the HTTP drain, the pool's close (cmd/dispatch/shutdown.go's closeNATSOnExit, shutdown and closePool) and the CI verify watch's end, a read bounded by the exit deadline (cmd/dispatch/cireconcile.go's endCIVerifyWatch)"},
	{"/healthz file store probe", "runs inside one /healthz request, which waits for it (cmd/dispatch/startup_healthz.go's healthzHandler)"},
	{"listener hub", "this process's one LISTEN connection, which wakes its loops (cmd/dispatch/startup_http.go's prepareServer); it owes no stored work"},
	{"room sync", "catches this process's open rooms up from stored updates at another process's announce, which comes over the bus and over PostgreSQL, and every ten seconds reads the stored state of all the rooms it holds in one statement, in memory (cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/docs/room_reread.go's roomReread.pass); no owed work stands"},
	{"event wakes", "reads the newest event's id and whether the search items queue holds a row, several times a second on one connection, and wakes this process's readers of both (internal/dispatch/events/wakes.go's LogWaker.Run); per-process state, which no write owes work"},
	{"schema installer", "reads the stored block schema again at each supertag write's announce (cmd/dispatch/startup_store_loops.go's startStoreLoops), one read however many announces; no owed work stands"},
	{"schema admission", "checks this process's open document sockets against the live processes' schema numbers (cmd/dispatch/startup_store_loops.go's startStoreLoops); per-process state"},
	{"startup announcer", "announces this process's build once the registry admits it (cmd/dispatch/startup_http.go's startAnnouncer); per-process"},
	{"registry prune", "deletes the registry rows of processes that died without deregistering (internal/dispatch/processes/processes.go's RunPrune): a process's death owes it work, not the data or the load"},
	{"registry heartbeat", "beats this process's own registry row while it serves (internal/dispatch/processes/processes.go's Registration.heartbeat); per-process state"},
	{"NATS connection upkeep", "follows each NATS connection this process opens: its status listeners (internal/bus/conn_lives.go's followStatusWithin), the credential keeper that reconnects it with a later token (internal/bus/credential.go's keepAlongside), the first open of the bucket of role claims, bounded in time (internal/roles/buckets.go's WatchControllerClaims) and its first connect in the background (internal/bus/connect.go's connectFirstInBackground); per-process state, which no write owes work"},
	{"NATS stream presence", "follows this process's NATS connection and the stream it reads (cmd/dispatch/startup_message_bus.go's connectMessageBus); per-process state"},
	{"NATS access", "looks at an interval whether the NATS server has refused this process a right that it needs, and logs each one it has (cmd/dispatch/nats_access.go's natsAccesses.follow); per-process state, which no write owes work"},
	{"GitHub call receipts", "streams this process's GitHub call receipts (cmd/dispatch/startup_services.go's configureRuntime); per-process state"},
	{"commit stamps", "carries each commit's stamp to this process's live deliveries, in memory (cmd/dispatch/startup_services.go's configureRuntime); per-process state"},
	{"database time shares", "logs each caller's share of this process's database time once a minute has ended, from counters in memory (internal/dispatch/accesslog/shares.go's Shares.Run); per-process state, which no write owes work"},
	{"embedding keep-warm", "sends one short query after this process's embedding host has been idle for its configured interval, which any call to that host restarts " +
		"(internal/dispatch/embed/keepwarm.go's KeepWarm, cmd/dispatch/startup_http.go's prepareServer); it owes no stored work and its calls do not grow with the data or load. " +
		"The copy leaves its interval unset because stub-embed's answer times do not depend on host idle time"},
	{"recipients' catch-up", "writes the recipients of each published event that a process of an older build published without them: a pass at an interval in each api process " +
		"(cmd/dispatch/startup_database.go's runRecipientsCatchUp) reads each event once as its cursor passes it (internal/dispatch/store/event_recipients_catch_up.go's Store.CatchUpRecipients). " +
		"This build stores an event's recipients at its commit or in the outbox's record of its batch (internal/dispatch/outbox/publisher.go's recordBatch), so the load owes the loop no row"},
	{"access losses", "tells the secrets broker of each person who lost access, a look each second, and deletes each note the broker said yes to (internal/dispatch/access/lossnotes/lossnotes.go's Run). " +
		"Only a write that takes a person's access away owes it a note (internal/dispatch/access/loss_notes.go's noteLostProject, noteLimited and noteTurnedPrivate), and the replay sends none"},
	{"tester wait notices", "tells an issue's architect once of each tester report that has waited more than ten minutes for its decision, a pass each minute in each worker process " +
		"(internal/dispatch/api/task_tester_wait_notices.go's RunTesterWaitNotices). The replay writes no report, so the load owes it none. " +
		"The copy holds production's reports and none of its notices (copyRules' delivery_intents), so the first passes over a copy send one for each report that still waits"},
	{"push sender", "runs wherever DISPATCH_PUSH_VAPID_KEY or its _FILE gives it a key (cmd/dispatch/startup_push.go's startPush, cmd/dispatch/boot_config_push.go's collectPushSettings), as production's settings and the copy's do, " +
		"and owes a push only to a browser push_subscriptions holds (internal/dispatch/push/deliveries.go's Sender.reconcile); the copy omits push_subscriptions (copyRules) and the replay writes none (mixBodyGens), so the copy owes it no delivery"},
	{"file text extractor", "an upload writes its file text in its own transaction (internal/dispatch/api/documents/artifact_uploads.go's Server.storeArtifact), so the load owes it nothing. " +
		"It has two lanes (internal/dispatch/api/documents/file_text.go's RunFileTextExtractor), split at its start: the fresh lane reads the files owed since then, which only a process of an older release leaves, " +
		"and the backlog lane those owed before, one at a time with a pause that all processes share (file_text_backlog_turn), and the search items of the files that have a text and no item (file_text_search_owed). " +
		"The copy carries no file text (copyRules' file_text), so neither lane finds a file"},
	{"GitHub reads copy", "this process's copy of the GitHub read attempts, loaded again at each record (cmd/dispatch/startup_github_loops.go's startGitHubLoops); per-process state"},
	{"GitHub snippet evictions", "drops this process's hot copies of a repository's snippets when its invalidation generation moves (internal/dispatch/api/github/github_snippet_eviction.go's Server.RunGitHubSnippetEvictions); per-process memory"},
	{"sign-in discovery", "a boot pass with retries that reads the sign-in issuer's discovery (cmd/dispatch/startup_service_tokens.go's startIssuers)"},
	{"service token discovery", "a boot pass with retries that reads the service token issuers (cmd/dispatch/startup_service_tokens.go's startIssuers)"},
	{"ClickHouse event store", "applies the event store's ClickHouse migrations, retrying until they apply, and then keeps the store's copy of each project's visibility and repositories current at each project change and every minute " +
		"(cmd/dispatch/startup_late_background.go's startEventStoreMigrations, cmd/dispatch/startup_event_store.go's runEventStore), only where ClickHouse is configured, as production's stack does and the copy does not: the read of every project that each production worker sends PostgreSQL for it is not in the load"},
	{"search index build", "builds the search indexes the boot did not build, where no session holds the owed or the meaning vector build's advisory lock, and stops once every one is built (cmd/dispatch/startup_search_indexes.go's startSearchIndexBuildOnceReady)"},
	{"index retirement", "drops the indexes the release retires once the process serves, trying again each minute until none stands, and then stops (cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/api/indexretirement/index_retirement.go's Run): only a release that retires an index owes it work"},
	{"meaning vector index build", "builds each project's meaning vector partition and indexes once (internal/dispatch/api/search/meaning_vectors_indexes.go's RunMeaningVectorIndexBuild), a pass each minute that defers to an owed or a search index build: only a new project owes it a build"},
	{"meaning vector prewarm", "reads into shared buffers each meaning graph the database does not record warm, with the relations and rows its scope names, a pass each minute once the meaning_vectors fill is done, in each process with an embedder " +
		"(cmd/dispatch/startup_store_loops.go's startStoreLoops, internal/dispatch/api/search/searchkit/meaning_vectors_residency.go's RunMeaningVectorPrewarm); it reads a recorded graph again only once the graph's file node changes, as at a build or a rebuild, and a write that adds to a graph keeps its file node, so the load owes it no read"},
	{"meaning vectors fill", "a boot fill that stops once its progress row says done (cmd/dispatch/startup_store_loops.go's startStoreLoops)"},
	{"search counts", "one loop that fills the BM25 counts of the long items with none or with counts of another fingerprint, until that fill's own record says done, and then looks every minute for a project on the word counts' list, " +
		"where the migration that made the counts puts each project once (internal/dispatch/api/search/search_items.go's RunSearchCounts); the triggers on search_items write both counts of each item a write stores"},
	{"anchor artifact spelling fill", "a boot fill that reads the anchor of each comment and ask once, rewrites the ones that name their document in an older spelling, and stops once its record says done " +
		"(internal/dispatch/api/documents/anchor_artifact_spelling_fill.go's RunAnchorArtifactSpellingFill); a write of this build stores the canonical spelling, so the load owes it none, and seed-finish waits for its end"},
	{"key fill", "gives each row stored before row security its project's keys, in batches at a set share of the database's time, and stops once every step of key_fills has its end " +
		"(internal/dispatch/api/search/key_fill.go's RunKeyFill, internal/dispatch/store/key_fill_background.go's Store.FillKeysInBackground); a write of this build stores its row's keys, so the load owes it none"},
	{"graph copy", "copies the priorities, steps, plans, milestones and attestations from before the graph's triggers into the graph, compares both sides, and stops for good once it stored the proof of that in table_copies " +
		"(cmd/dispatch/startup_graph_copy.go's startupState.startGraphCopy, internal/dispatch/graphstore/store_copy.go's CopyStores); the triggers copy each later write in its own transaction, so the load owes it none, and seed-finish waits for its end"},
	{"object nodes", "gives the rows that a process of another build wrote with no graph node their nodes, and states gone the nodes of the documents it removed: a leased pass over the whole of four tables while another build serves, " +
		"when a tick of the block index asks for one, and ten minutes after this build's last pass (internal/dispatch/docs/object_nodes.go's Service.ReconcileObjectNodes); this build's writes store their nodes, so the load owes it none"},
	{"search pages warm-up", "reads the pages of search_items that a search with quotes reads into memory, once after each start of the database server, by one process of all, only where the one keyword list is on " +
		"(internal/dispatch/api/search/search_pages_warm.go's RunSearchPagesWarm); a start of the database owes it work, not the load"},
	{"search index report", "writes each search index's segments, the saved rows the indexes have not written out and the head of the search items queue to the log every five minutes, in each worker process " +
		"(internal/dispatch/api/search/search_index_report.go's RunSearchIndexReport); no write owes it an item"},
	{"search item lengths", "counts a sample of the search items' lengths at most once a minute, only where DISPATCH_SEARCH_KEYWORD_MEAN is live (internal/dispatch/api/search/search_item_lengths.go's RunSearchItemLengths); " +
		"it reads by the size of the data, and no write owes it an item"},
	{"session tuples", "writes the keys of the graph's tuples of a session that more than 200 of them name, a step at a time, once a change of that session's own keys marks it " +
		"(internal/dispatch/store/session_tuples_background.go's Store.RunSessionTuplesInBackground); a copy has no mark, since the copy omits the marks (copyRules' session_tuple_marks), and no phase raises one: a mark that a write of the window leaves is not counted"},
	{"change planner", "claims each command-bar run that asks for a change as its request writes it, and works up to four at once (internal/dispatch/api/going/going_change_planner.go's Server.RunChangePlanner); " +
		"such a run is its request's own work, which the replay sends at its rate multiple, and none is stored for a later pass"},
	{"socket access refresh", "asks every five seconds, while this process holds a document socket or a live socket, whether any person or project is restricted, " +
		"and if so has each socket read its reader's access again (internal/dispatch/api/access/socket_access_refresh.go's Server.keepSocketAccessFresh); one read for each process, which no write owes work"},
	{"database sampler", "reads the database's state for the process's own series at an interval (internal/dispatch/store/db_sampler.go's DBSampler.Run); no write owes it an item"},
	{"table sizes", "reads each table's and index's size for the process's own series at an interval (internal/dispatch/store/db_sizes.go's DBSizes.RunOn); no write owes it an item"},
	{"search coverage report", "writes the search coverage counts to the log each interval, from one worker (internal/dispatch/embedqueue/report.go's RunReport); no write owes it an item"},
	{"search upkeep recount", "counts the search upkeep's whole input tables again once a day in each worker process, first at a moment drawn over its first 24 hours " +
		"(internal/dispatch/embedqueue/upkeep_recount.go's RunUpkeepRecount), so a run may hold none, one or several; it reads by the size of the data and no write owes it an item. " +
		"The same job folds the queued changes of the older search upkeep's counts (search_coverage_deltas) every ten seconds while that upkeep's triggers stand (internal/dispatch/embedqueue/counts.go's CountsDeps.fold). " +
		"Once the search upkeep is activated, which seed-finish waits for as boot work (bootwork.Works), a worker drops those triggers (internal/dispatch/store/retired_upkeep.go's Store.RetireSearchUpkeep), " +
		"and no write queues a change after that"},
	{"delivery resume", "settles the deliveries that a stopped process left, a leased pass each interval (internal/dispatch/api/conversations/maintenance.go's RunDeliveryResume)"},
	{"display tree fill", "fills the texts stored before display trees, or before a deploy raised pmdoc.DisplayTreeVersion (cmd/dispatch/startup_store_loops.go's startTextTreeFill); a write of this build stores its tree"},
	{"issue ask repair", "withdraws or restores the asks a process older than the withdrawal leaves, the one periodic job of the boot repairs (cmd/dispatch/boot_repairs.go's startBootRepairs)"},
	{"HNSW freeze", "freezes a vector table's heap when its transaction age passes the threshold at the hourly check (internal/dispatch/hnswfreeze/freeze.go's Worker.Run); no write owes it an item"},
	{"merge window journal prune", "deletes journal rows 30 days old and Dispatch changes a day old (internal/dispatch/mergewindow/decisions.go's RunJournalPrune): a row is owed only that long after its write, past any window"},
	{"version pass", "packs the stored versions of the documents that a version's write marks, a pass each interval, only where DISPATCH_VERSION_PASS is not off (cmd/dispatch/startup_version_pass.go's startVersionPass): " +
		"production's processes run with it off, and the copy's take production's value"},
	{"comment list warm-up", "builds the answers of up to 200 issues' comment lists once, in the 30 seconds after this process starts and at half of its time (internal/dispatch/api/conversations/comment_list_warm.go's Server.WarmCommentLists), and then stops; per-process memory"},
	{"event horizon observer", "reads the event log's safe horizon at an interval for the process's own gauge (internal/dispatch/api/platform/metrics_horizon.go's Server.observeHorizon); no write owes it an item"},
	{"CI record revisions", "watches the CI records' bucket and keeps each record's revision in memory for the merge bot (cmd/dispatch/cireconcile.go's startCIRecordRevisions, internal/cistore/revisions.go's RecordRevisions.Run); per-process state"},
	{"merge bot", "steps on the evaluations the evaluator hands this process, held in memory per repository and capped (internal/dispatch/mergebot/bot.go's Bot.Run); no owed work is stored, " +
		"and in print, the copy's mode (cluster/standins.sh's MERGE_BOT_MODES_COPY), it takes no staging step"},
	{"merge window GitHub readiness sweep", "the merge window reconcile starts it for each merge window repository, whatever the repository's merge bot mode " +
		"(cmd/dispatch/startup_github_loops.go's startGitHubLoops, internal/dispatch/delivery/window_reconcile.go's WindowReconcile.WithGitHubReadiness and WindowReconcile.Run); " +
		"it reads each repository's GitHub readiness every 5 minutes, under a lease of its own (internal/dispatch/delivery/window_github_readiness_sweep.go's WindowReconcile.runGitHubReadinessSweep)"},
	{"CI reconcile", "a leased pass each interval over GitHub's CI of the open heads, while the CI lane serves no event evidence (cmd/dispatch/startup_ci_polling.go's startupState.runCIPolling); no owed work stands between passes, and the copy's heads set each pass's work"},
	{"CI serving mode watch", "reads whether the CI lane serves event evidence (cievents.Serving) at its start and at each change of that selection, and runs the CI reconcile and CI verify while it serves none, " +
		"stopping both once it does (cmd/dispatch/startup_ci_polling.go's startupState.runCIPolling); its work is one read of an operator's selection, per process, which no write of the load owes"},
	{"webhook redelivery sweep", "asks GitHub to redeliver the App webhook's failed deliveries each interval (cmd/dispatch/startup_github_loops.go's startGitHubLoops); GitHub's list of failures owes it work, not the data or the load"},
	{"architecture import", "a leased pass over the enabled architecture sources, and an import at a push (cmd/dispatch/startup_github_loops.go's startGitHubLoops); no owed work stands between passes"},
	{"GitHub rate reading", "reads each App installation's rate counters every 10 minutes (cmd/dispatch/startup_github_loops.go's startGitHubLoops), a fixed count of reads"},
	{"GitHub rate messages", "publishes one github_rate message for each scope of this process's GitHub API use every minute on the notification stream (cmd/dispatch/startup_github_loops.go's startGitHubLoops); per-process state, which no write owes work"},
}

func boundConsumers(duties []string) []backgroundConsumer {
	leasePrefix := delivery.DurableDuties("")[0]
	var consumers []backgroundConsumer
	for _, duty := range duties {
		if durable, ok := strings.CutPrefix(duty, leasePrefix); ok {
			consumers = append(consumers, backgroundConsumer{bus.Stream, durable})
		}
	}
	return consumers
}
