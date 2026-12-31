package bootwork

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/gosource"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	moduleRoot  = "../../.."
	envoyModule = "github.com/sjawhar/envoy"
	apiDir      = "../api"
	storeDir    = "../store"
)

const serverBoot = "runDispatch"

var (
	fillLoops   = []string{envoyModule + "/internal/dispatch/api.runLeasedFill"}
	loopRunners = []string{envoyModule + "/internal/dispatch/duty.RunJittered", envoyModule + "/internal/dispatch/duty.runLeased",
		envoyModule + "/internal/dispatch/duty.RunLeasedAfterEachPassOn", envoyModule + "/internal/dispatch/duty.RunWoken",
		envoyModule + "/internal/dispatch/duty.RunWokenFenced"}
	// jobStarters are the methods of cmd/dispatch's job runner that run the function literal they are
	// given in a goroutine of its own.
	jobStarters = []string{"startJob", "startTrackedJob"}
)

var bootWorks = map[string]string{
	"startStoreLoops: api.RunMeaningVectorsFill":                   "meaning_vectors",
	"startStoreLoops: api.RunSearchCounts":                         "search_items_bm25_terms_fill",
	"startStoreLoops: api.RunAnchorArtifactSpellingFill":           "anchor_artifact_spelling_fill",
	"startStoreLoops: api.RunKeyFill":                              "key_fills",
	"startStoreLoops: api.RunSessionTuples":                        "session_tuple_marks",
	"buildSearchIndexesWhereSmall: database.BuildSearchIndexes":    "search_indexes",
	"startSearchIndexBuild: api.RunSearchIndexBuild":               "search_indexes",
	"startSearchIndexBuildOnceReady: api.RunSearchIndexBuild":      "search_indexes",
	"startStoreLoops: api.RunIndexRetirement":                      "index_retirement",
	"startMeaningVectorIndexBuild: api.RunMeaningVectorIndexBuild": "meaning_vectors",
	"prepareServer: textversions.Run":                              "search_text_versions_fill",
	"agreedOnBuild: store.RequeueSlashNamedSearchItems":            "search_items_queue",
	"serve: upkeep.Run":                                            "search_upkeep",
}

var bootOut = map[string]string{
	"openDatabase: database.Migrate": "applies the migrations before a step-off process serves, and a failure ends the boot; it declares each index it leaves to the owed index build; a step-on " +
		"process applies none, since envoy-dispatch migrate applies every one before it starts, and its readiness gate opens only once readiness reads each recorded " +
		"(cmd/dispatch/migrate.go, cmd/dispatch/startup_database.go, internal/dispatch/readiness/readiness.go)",
	"startStoreLoops: api.RunOwedIndexBuild": "builds the indexes the migrations left owed, once the process serves; seed-finish reads index_build_declarations, where each is declared, " +
		"itself before it ends (loadtest/seedfinish.go), so no Work repeats that wait (internal/dispatch/api/owed_indexes.go)",
	"openDatabase: delivery.DrainPending": "moves the change rows left pending before the process listens; the rows later writes leave are moved by the hub before each read and by each Legion facts pass, " +
		"which the freeze proof reads as Legion facts debt (internal/dispatch/delivery/changes.go)",
	"openDatabase: texttreefill.RecordBuild": "records this build's display tree version before the process serves, and a failure ends the boot; text_tree_rebuild's Work reads the version " +
		"it records (internal/dispatch/texttreefill/texttreefill.go, cmd/dispatch/startup_database.go)",
	"ensureTextTreePartitionAtBoot: store.EnsureTextTreePartition": "makes the display tree partition of this build's version before a step-off process serves; where it fails, " +
		"the first store at that version makes the partition and the display tree fill repairs a pending one (cmd/dispatch/startup_database.go, internal/dispatch/store/text_tree_partitions.go)",
	"releasePasses[versionCountsReleasePass].Run: store.FillVersionCounts":                            releasePass("the release pass that fills artifact_version_counts"),
	"releasePasses[versionCountsReleasePass].Run: readiness.RecordPassReceipt":                        releasePass("the receipt the version counts release pass records once it is done"),
	"releasePasses[issueLastEventReleasePass].Run: env.Database.FillIssueLastEventIDs":                releasePass("the release pass that fills issue_last_event"),
	"releasePasses[issueLastEventReleasePass].Run: readiness.RecordPassReceipt":                       releasePass("the receipt of the issue_last_event fill"),
	"releasePasses[personAnswersReleasePass].Run: store.FillPersonAnswers":                            releasePass("the release pass that fills person_answers"),
	"releasePasses[personAnswersReleasePass].Run: readiness.RecordPassReceipt":                        releasePass("the receipt of the person_answers fill"),
	"releasePasses[workflowStepOrderReleasePass].Run: env.Database.FillWorkflowStepOrder":             releasePass("the release pass that fills workflow_step_order"),
	"releasePasses[workflowTaskAttemptKeysReleasePass].Run: env.Database.FillWorkflowTaskAttemptKeys": releasePass("the release pass that fills workflow_task_attempt_keys"),
	"giveOwnerlessProject: access.GiveOwnerless":                                                      releasePass("the owner the project owners release pass gives a project that has none"),
	"releasePasses[decisionsReleasePass].Run: env.DecisionStep.Boot":                                  releasePass("the decisions step's first phase, which states on its node every ask an earlier release wrote"),
	"releasePasses[decisionsReleasePass].Run: readiness.RecordPassReceipt":                            releasePass("the receipt of the decisions step's first phase"),
	"releasePasses[parentStatusReleasePass].Run: api.RunParentStatusRepairAtBoot":                     releasePass("the parent status repair, which reads and writes nothing while DISPATCH_PARENT_STATUS_RULE_PROJECTS lists no project"),
	"releasePasses[parentStatusReleasePass].Run: readiness.RecordPassReceipt":                         releasePass("the receipt of the parent status repair"),
	"releasePasses[projectOwnersReleasePass].Run: projectowners.EnsureProjectOwners":                  releasePass("the release pass that gives every project an owner and fails while one has none"),
	"runReleaseDashboard: dashboard.Publish":                                                          releasePass("the release pass that stores this build's dashboard assets, which owe no later work"),
	"runReleaseDashboard: dashboard.Prune":                                                            releasePass("the dashboard builds the dashboard release pass prunes once it stored this build's"),
	"bootRepairJobs[fill-review-content-hashes].run: docs.FillReviewContentHashes":                    bootRepair("the content hash of each review stored before its hash"),
	"bootRepairJobs[parent-status-repair-once-ready].run: api.RunParentStatusRepairAtBoot": bootRepair("in a step-on process with a project in DISPATCH_PARENT_STATUS_RULE_PROJECTS, " +
		"a parent a process of the earlier list closed over an open issue"),
	"retirePlainRefreshTokens: people.RetirePlainRefreshTokens": bootRepair("a refresh token stored in plain text"),
	"tryBootRepair: duty.Exclusive":                             bootRepair("the lease each boot repair takes, whose record holds no work"),
	"joinRegistry: processes.Register": "the process's own row of server_processes, which registers it: the state of a live process, not work owed " +
		"(internal/dispatch/processes/processes.go)",
	"refreshRegistrySchema: registration.RefreshSchema": "the process's own row of server_processes, which records the block schema it serves: the state of a live process, not work owed " +
		"(internal/dispatch/processes/processes.go)",
	"deregisterAfterDrain: registration.Deregister": "removes the process's own row of server_processes once it drained at shutdown, which owes no work " +
		"(internal/dispatch/processes/processes.go, cmd/dispatch/registry.go)",
	"prepareServer: agreedOnBuild": "hands the startup announcer the delivery rank cutover and the requeue of the slash-named search items, which one transaction runs once every live " +
		"process runs this build; the rows it queues are search_items_queue's, which that Work reads (cmd/dispatch/startup_http.go, internal/dispatch/store/search_items_slash_requeue.go)",
	"prepareServer: api.DeliveryRankCutover": "makes the delivery rank cutover the startup announcer runs once every live process runs this build: one transaction, which owes nothing after " +
		"(internal/dispatch/api/delivery_rank_cutover.go, cmd/dispatch/startup_http.go)",
	"prepareServer: startup.New": "builds the startup announcer and hands it the delivery rank cutover, which its announcing pass runs in the transaction that reads every live " +
		"process serving this build: one transaction, which owes nothing after (internal/dispatch/startup/started.go, internal/dispatch/api/delivery_rank_cutover.go)",
	"startDelivery: delivery.StartIntakes": "the delivery intakes off NATS; before an intake takes over its durable it marks check_states_owed for the open pull requests, " +
		"the settler's marks, which a mark's due time gates and tablesOut leaves out (internal/dispatch/delivery/intake.go)",
	"startDelivery: delivery.StartDedicatedCIIntake": "the CI lane's copy, receipt and repair consumers off NATS, each with its own hold and position, which write the CI record " +
		"as the lane's messages arrive; tablesOut leaves their tables out (internal/dispatch/delivery/ci_event_intake.go)",
	"startDelivery: delivery.NewReconcile().RecordGitHubReads": gitHubReadRecorder("the delivery reconcile"),
	"startGitHubLoops: startup.runLegacyCIPolling":             gitHubReadRecorder("the legacy CI polling"),
	"startPush: push.NewSender().Run": "the push notification sender, which one process at a time runs under its hold once the process serves: it reconciles push_waits against " +
		"the asks and settles push_deliveries by posting to each browser's push service; tablesOut gives why those tables hold no boot work " +
		"(internal/dispatch/push/sender.go, internal/dispatch/push/deliveries.go, cmd/dispatch/startup_push.go)",
	"pushMembership: membership.ConfirmUntilCanceled": "the push sender's check of a person's membership before it pushes to them, which confirms the person's sign-in again " +
		"or ends it, writing the person's identity record, which owes nothing (internal/dispatch/identity/membership.go, cmd/dispatch/startup_push.go)",
	"startDelivery: legion.StartIntake":                 "the Legion state intake off NATS, which the events of the Legion daemon drive; tablesOut leaves its tables out (internal/dispatch/legion/intake.go)",
	"buildAppContext: routes.BuildAppContext":           gitHubClient("the application context's GitHub App clients"),
	"ciReconciler: githubapp.New":                       gitHubClient("the CI reconcile's GitHub App client"),
	"ciRepairStep: githubapp.New":                       gitHubClient("the CI repair step's GitHub App client"),
	"ciRepairStep: cievents.Readers":                    gitHubClient("the CI repair step's readers of GitHub"),
	"mergeGroupCancelClient: githubapp.NewCancelClient": gitHubClient("the merge group cancel's GitHub App client"),
	"mergeStateLoop: githubapp.New":                     gitHubClient("the merge state reader's GitHub App client"),
	"newMergeWindowLabels: githubapp.New":               gitHubClient("the merge window labels' GitHub App client"),
	"openMergeBotWriter: githubapp.New":                 gitHubClient("the merge bot writer's GitHub App client"),
	"webhookSweeper: githubapp.New":                     gitHubClient("the webhook sweeper's GitHub App client"),
	"startGitHubLoops: evaluator.LeasedPass": "the merge window evaluator's leased pass, whose own writes here are the boundary of each pass in duty_passes, which paces the next pass " +
		"and owes nothing (internal/dispatch/duty/exclusive.go, internal/dispatch/mergewindow/evaluator.go)",
	"startGitHubLoops: sweeper.Run": "the webhook redelivery sweep, whose own writes are the boundary of each leased pass in duty_passes, which paces the next pass and owes nothing " +
		"(internal/dispatch/duty/exclusive.go, internal/dispatch/redeliver/sweep.go)",
	"startGitHubLoops: bot.Run": "the merge bot, which records the merge groups, stagings and claims it reads from GitHub as it acts on them; tablesOut gives why each of those tables " +
		"holds no boot work (internal/dispatch/mergebot/bot.go, internal/dispatch/mergebot/mergebotstore/store.go)",
	"startOutbox: running.Run": "the outbox publisher, which publishes each event as its writer commits and releases the hold of each publish; tablesOut gives why each of its " +
		"tables holds no boot work (internal/dispatch/outbox/lease.go)",
	"startStoreLoops: mergewindow.RunJournalPrune": "the merge window journal prune, which deletes the journal rows older than their life, so nothing is owed by what it leaves " +
		"(internal/dispatch/mergewindow/decisions.go)",
	"startLateBackgroundLoops: refs.KeptCounts.Run": "the kept backlink count worker, which turns backlink_pending rows into backlink_marks and stores the counts they mark as " +
		"writes commit; tablesOut gives why those tables hold no boot work (internal/dispatch/refs/kept_counts_worker.go)",
	"startLateBackgroundLoops: background.WarmCommentLists": "warms the comment lists' display trees once the process serves: it stores the trees it renders in text_trees, " +
		"a content-keyed cache whose cold entry costs a render and not owed work, and drops the display tree partition no build reads " +
		"(internal/dispatch/api/server.go, internal/dispatch/texttrees/texttrees.go, internal/dispatch/store/text_tree_partitions.go)",
	"startDelivery: delivery.RunDeployFanOut": "fans each recorded deploy out to the issues it ships as the deploy arrives; tablesOut gives why deploys holds no boot work " +
		"(internal/dispatch/delivery/deploy_fan_out.go)",
	"serve: decisionStep.Run":           decisionStep,
	"startStoreLoops: decisionStep.Run": decisionStep,
	"newDocumentService: docs.New": "the document service, whose rooms write each document as people edit it, through handlers that run on each edit, and leave each settlement " +
		"owed in doc_settlements_pending, which the doc_settlements_pending Work reads (internal/dispatch/docs/service.go, internal/dispatch/docs/persistence.go)",
	"shutdown: documentService.Shutdown": "settles the rooms the process holds as it shuts down; a settlement it does not finish stays in doc_settlements_pending, which the " +
		"doc_settlements_pending Work reads (internal/dispatch/docs/service.go, internal/dispatch/docs/persistence.go)",
	"prepareServer: state.listenerHub.Run": "the Postgres listener hub's loop, which hands each notification to the handlers registered on it and signals its wakes: " +
		"the room sync's handlers put their work on its lanes, which runRoomSync runs and roomSync gives the writes of, and the going-run and workflow handlers " +
		"only wake waiters in memory (internal/pglisten/hub.go, internal/dispatch/docs/room_sync.go, internal/dispatch/api/going_run_stream.go, " +
		"internal/dispatch/legionfacts/workflow_feed.go)",
	"configureRuntime: commitStampListener().Run": "the commit stamp listener, which hands each commit stamp it hears to live delivery and reads the newest event once it " +
		"listens, writing nothing; the room sync writes this reading reaches through it are the listener hub's, whose OnNotify field this reading does not tell " +
		"apart from this listener's (cmd/dispatch/load_test_series.go, internal/dispatch/events/live_delivery.go, internal/pglisten/listener.go)",
	"startStoreLoops: documentService.RegisterRoomSync": roomSync,
	"startStoreLoops: runRoomSync":                      roomSync,
	"openDatabase: database.DecideSearchRanking": "decides, once per database and before the process serves, whether keyword search ranks with the extension or with PostgreSQL's own text search, " +
		"and a failure ends the boot (internal/dispatch/store/search_ranking.go, cmd/dispatch/startup_database.go)",
	"openDatabase: delivery.ConfigureTaskReadinessRepositories": "records the repositories whose readiness the merge window reads, in one statement before the process serves, and a failure ends the boot " +
		"(internal/dispatch/delivery/window_task_readiness.go, cmd/dispatch/startup_database.go)",
	"mergeStateHolder: duty.TryHold": mergeStateHold,
	"Run: m.reader.Run":              mergeStateHold,
	"prepareServer: embedqueue.RunCounts": "the recount and the folds of the search coverage counts, which every process repeats on its timer for as long as rows are written; the changes it folds are " +
		"search_coverage_deltas's, which that Work reads (internal/dispatch/embedqueue/counts.go)",
	"prepareServer: embedqueue.RunUpkeepRecount": "the daily recount of the search upkeep's counts, which every process repeats on its timer for as long as rows are written; the changes its " +
		"repairs leave are search_upkeep_marks's, which that Work reads (internal/dispatch/embedqueue/upkeep_recount.go)",
	"startLateBackgroundLoops: background.StartHorizonObserver": "observes the safe horizon of the event log on a timer and keeps the last one in event_horizon, which a process without it reads the log for " +
		"(internal/dispatch/api/metrics_horizon.go, internal/dispatch/events/horizon.go)",
	"startStoreLoops: core.RunMeaningVectorPrewarm": "reads the meaning graphs into memory on its timer and records which it read; each start of the database server empties that memory, so nothing it " +
		"leaves is owed (internal/dispatch/api/core/meaning_vectors_residency.go, internal/dispatch/store/meaning_vectors_residency.go)",
	"runVersionPass: dispatchversions.Pass":      versionPass,
	"runVersionPass: dispatchversions.CountLeft": versionPass,
	"mountedMethods: api.DeclaredRoutes": "reads the route table for the methods it mounts and serves no request, so none of the handlers this reading follows runs " +
		"(cmd/dispatch/request_series.go, internal/dispatch/api/declared_routes.go)",
	"prepareServer: background.PrepareOpenAPI": "renders the OpenAPI document from the route table and serves no request, so none of the handlers this reading follows runs " +
		"(cmd/dispatch/startup_http.go)",
	"poll: readiness.Check":          readinessRead,
	"readyzHandler: readiness.Check": readinessRead,
	"fillPause: textversions.NewPause": "reads the database's load before each batch of a fill and writes nothing; this reading follows the Read of its load signal into " +
		"the API's request bodies, which are no load signal (internal/dispatch/textversions/pause.go, internal/dispatch/api/body_drain.go)",
	"startLateBackgroundLoops: background.RunChangePlanner": "works each command-bar run a person asked for, where the process has a decider and a change writer, and gives back the " +
		"runs it holds as it stops; tablesOut gives why going_runs holds no boot work (internal/dispatch/api/core/going_change_planner.go, internal/dispatch/goingrun/lease.go)",
	"prepareServer: routes.New": "mounts the HTTP routes, whose handlers write only as requests arrive (internal/dispatch/routes/router.go)",
}

func bootRepair(what string) string {
	return what + ": a one-shot repair of what only an earlier release writes, which this build's writes owe none of, retried once the process serves until it succeeds " +
		"(cmd/dispatch/boot_repairs.go)"
}

func gitHubClient(what string) string {
	return what + ": the only write is each rate limit GitHub answers, recorded in github_rate_limits, a backoff deadline that clears with time and owes no boot work " +
		"(internal/dispatch/githubapp/ratelimit/ratelimit.go)"
}

func gitHubReadRecorder(reader string) string {
	return "the recorder of GitHub reads this call hands " + reader + ", whose only write is the newest attempt of each read in github_read_attempts, an outcome kept " +
		"for status that owes no boot work (internal/dispatch/githubreads/attempts.go)"
}

const roomSync = "the document rooms' sync between processes, which writes a document as the edits of its peers arrive and leaves each settlement owed in " +
	"doc_settlements_pending, which the doc_settlements_pending Work reads (internal/dispatch/docs/room_sync.go)"

const decisionStep = "the decisions step's ticks, kept for one release, which catch up what a process of the earlier build writes during a roll; " +
	"the decisions release pass settles the step's work before any process of the release serves (cmd/dispatch/release_passes.go, internal/dispatch/docs/decision_step.go)"

const mergeStateHold = "the hold the merge state reader takes while it reads GitHub, one row that names its live holder and owes no work " +
	"(cmd/dispatch/merge_state.go, internal/dispatch/duty/hold.go)"

const readinessRead = "reads the recorded migrations and release passes in one read-only transaction and writes nothing " +
	"(internal/dispatch/readiness/readiness.go, cmd/dispatch/readyz.go)"

const versionPass = "the version pass, which stores older document versions as deltas at a steady pace for as long as documents are written, so no wait ends it; " +
	"tablesOut gives why its tables hold no boot work (cmd/dispatch/startup_version_pass.go, internal/dispatch/versions/pass.go)"

func releasePass(what string) string {
	return what + ": a step-off process runs it before it serves and ends its boot on a failure, and envoy-dispatch migrate runs it before a step-on process starts, " +
		"whose readiness gate opens only once readiness reads it done, so it is settled before any wait on Works " +
		"(cmd/dispatch/release_passes.go, cmd/dispatch/migrate.go, internal/dispatch/readiness/readiness.go)"
}

var tablesOut = map[string]string{
	"artifact_version_counts":       "a projection its triggers keep inside each write, which store.FillVersionCounts completes as a release pass before any process of the release serves (cmd/dispatch/release_passes.go)",
	"document_search":               "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261101182454_artifact_versions_document_search_trigger.up.sql)",
	"issue_sessions":                "a projection its triggers keep inside each write (internal/dispatch/store/migrations/20261204124951_events_issue_sessions.up.sql)",
	"session_titles":                "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql)",
	"search_items_bm25_terms":       "a projection its triggers keep inside each write; its boot fill is search_items_bm25_terms_fill's (internal/dispatch/store/search_items.go)",
	"issue_role_holder_revisions":   "the revision of each issue's role holders, which the write that changes them raises, by its statement or by its trigger (internal/dispatch/api/issue_role_holders.go, internal/dispatch/store/migrations/20261202231036_issue_role_holder_revisions.up.sql)",
	"issue_role_session_holders":    "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261203183106_issue_role_holders_by_session.up.sql)",
	"legion_current":                "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261117022936_legion_current.up.sql)",
	"route_roster_session_projects": "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261120020130_route_roster_session_projects.up.sql)",
	"session_reached_projects":      "a projection its triggers keep inside each write (internal/dispatch/store/migrations/20261121150500_route_roster_reached_projects.up.sql)",
	"merge_bot_staging_prefixes":    "the merge bot's staging journal its trigger keeps inside each write (internal/dispatch/store/migrations/20261212234337_merge_bot_staging_prefixes.up.sql)",
	"merge_window_dispatch_changes": "the merge window's journal of Dispatch's changes, which its trigger writes and the journal prune deletes after a day (internal/dispatch/mergewindow/decisions.go)",
	"merge_window_events": "the merge window's journal of each pull request's GitHub events, which the delivery code records, and of Dispatch's, which triggers record inside each write; " +
		"the journal prune deletes it after its life (internal/dispatch/mergewindow/decisions.go)",
	"merge_window_passes":  "the merge window evaluator's pending pass of a repository, which reads GitHub through the App (internal/dispatch/mergewindow/evaluator.go)",
	"merge_window_repairs": "the pull requests owed a merge-window repair read, which only the window repair settles, asking GitHub (internal/dispatch/delivery/window_repair.go)",
	"merge_window_base_moves_owed": "the base branches whose move a repository's merge window owes a repair read, which only the window repair settles, asking GitHub " +
		"(internal/dispatch/delivery/window_repair.go)",
	"merge_window_event_gaps": "the stretches of the delivery stream the merge window may have missed, which the window repair reads as owing a whole read of GitHub and deletes once old " +
		"(internal/dispatch/delivery/window_repair.go)",
	"pull_request_reads_owed": "the pull requests owed a read of GitHub, which no loop of this build reads (internal/dispatch/store/migrations/20261130131123_pull_request_reads_owed.up.sql)",
	"ci_receipt_debts":        "the CI lane deliveries owed a receipt, which only the CI intake's receipt repair settles, asking GitHub (internal/dispatch/cievents/repair_receipts.go)",
	"ci_loss_recovery": "the CI intake's cursors over the proven stretches of the CI lane's stream, kept open for late receipts, which only its loss repair moves, asking GitHub " +
		"for a receipt it misses (internal/dispatch/cievents/repair_loss.go)",
	"ci_loss_interior_scan": "the end each interior scan of the CI lane's stream is pinned to, which the CI intake's loss repair moves (internal/dispatch/cievents/repair_loss.go)",
	"ci_lane_head_holds": "the heads the CI lane holds whole after an activation, which only a cover of that activation ends: a backfill's read of GitHub, answered on the CI lane " +
		"(internal/dispatch/cievents/lanestart.go)",
	"ci_head_evidence": "the generation of each head's CI evidence, which the CI intake raises inside each apply: a counter, not a queue (internal/dispatch/cievents/owed.go)",
	"check_states_owed": "the check states settler's marks: a settle reads each check's run from the CI record the listener keeps, and a mark is owed only from its due time " +
		"(internal/dispatch/api/check_states.go)",
	"definitions":                 "Define's side question, which only a call to the model answers (internal/dispatch/api/definitions.go)",
	"delivery_changes_pending":    "the change log's outbox, which the boot moves before the process listens and the hub and each Legion facts pass move after (internal/dispatch/delivery/changes.go)",
	"delivery_reconcile_progress": "the delivery reconcile's place in its reads of GitHub (internal/dispatch/delivery/reconcile.go)",
	"delivery_owed_envelopes": "the merge and deploy envelopes whose timeline facts the intake could not store, each replayed at its next attempt by the delivery reconcile, " +
		"which asks GitHub, and expired once too old (internal/dispatch/delivery/owed_deliveries.go)",
	"doc_compaction_owed":        "the documents owed a compaction, each due an hour after its room let it go, which the sweep folds on its schedule (internal/dispatch/docs/compaction_sweep.go)",
	"doc_conditional_edit_queue": "each process's admitted conditional edits of a document, which owe no work (internal/dispatch/docs/conditional_edit_queue.go)",
	"embedding_queue": "the embedding queue, which only an embedder clears; seed-finish waits for it through the coverage report, and a server with no embedder embeds nothing " +
		"(internal/dispatch/embedqueue/coverage.go)",
	"events":                    "the outbox's record of what each event owes, which only a server with NATS publishes (cmd/dispatch/startup_outbox.go)",
	"legion_fences":             "each project's Legion fence, which only a daemon's request raises and each daemon write reads (internal/dispatch/api/legion_fence.go, internal/dispatch/legion/fence.go)",
	"legion_event_cursors":      "the Legion state intake's cursor and the whole read it owes a project, which the intake's events off NATS drive (internal/dispatch/legion/whole_read.go)",
	"block_index_event_cursors": "one cursor row for each build, whose object pass only that build's ticks clear, so a build that stopped keeps its mark (internal/dispatch/docs/block_index_roll.go)",
	"search_term_queue": "the term statistics refresh drains it every ten minutes, writes after the boot included: a timer's steady work, which seed-finish waits for through every project's totals, " +
		"written by the tick that drains it (internal/dispatch/api/related_terms.go)",
	"server_process_excerpts_owed_by_document": "process rows: whether each live process reads the excerpts a document owes, which owe no work (internal/dispatch/processes/processes.go)",
	"podview_metric_cache":                     "the pod view's BigQuery metrics of each session, which a pod view read refreshes on its cadence (internal/dispatch/podview/shared_metrics.go)",
	"podview_metric_refreshes":                 "the pod view's refresh attempts of each metric, which pace its BigQuery scans (internal/dispatch/podview/shared_metrics.go)",
	"session_projects_filled":                  "the marker that session_projects is filled, which no loop of this build writes and the visibility rule reads (internal/dispatch/access/access.go)",
	"access_group_members":                     schemaState("access-group membership changed by access-management writes", "20261116015736_project_access.up.sql"),
	"access_groups":                            schemaState("access-group definitions changed by access-management writes", "20261116015736_project_access.up.sql"),
	"agent_read_tokens":                        schemaState("read-token credentials and revocation state, not a fill cursor", "20261120023712_agent_read_tokens.up.sql"),
	"agent_tokens":                             schemaState("agent credentials and revocation state, not a fill cursor", "0017_agent_tokens.up.sql"),
	"answer_agreements":                        schemaState("people's recorded agreements with answers, not acknowledgements a worker owes", "20261206012053_answer_agreements.up.sql"),
	"applied_deliveries":                       schemaState("receipts of already-applied webhook effects, which prevent repeats", "20261203075924_applied_deliveries.up.sql"),
	"architecture_snapshots":                   schemaState("completed repository imports retained as snapshots", "0037_architecture_projection.up.sql"),
	"architecture_sources":                     schemaState("configured repository sources whose refresh needs GitHub, not a finite boot fill", "0036_architecture_sources.up.sql"),
	"artifact_deletions":                       "each document an earlier build's delete marked, and how often, which no route of this build writes; a read of a document takes its mark from it (internal/dispatch/api/artifacts.go)",
	"artifact_retirements":                     "each retired document's retirement and the history it was retired at, which RetireDocument writes and by which every later write of the document is refused (internal/dispatch/docs/retire.go)",
	"artifact_reviews":                         schemaState("reviews and their approval state changed by people, not by a boot worker", "0014_artifact_reviews.up.sql"),
	"artifact_version_forms":                   schemaState("the stored form of each document version, which the version's insert writes in its own statement, not a queue", "20261222010748_artifact_versions_text_form.up.sql"),
	"artifact_versions":                        schemaState("saved document versions and attachment bytes, not a drainable queue", "0001_init.up.sql"),
	"artifacts":                                schemaState("document and attachment identities; their boot projections have separate progress tables", "0001_init.up.sql"),
	"ask_block_refs":                           schemaState("stored ask-part references; ask_block_state and form queues carry index debt", "20261101143211_ask_blocks.up.sql"),
	"ask_block_texts":                          schemaState("retained text revisions of ask parts; ask_block_state carries index debt", "20261101143211_ask_blocks.up.sql"),
	"ask_blocks":                               schemaState("indexed ask parts; ask_block_state carries index debt", "20261101143211_ask_blocks.up.sql"),
	"ask_followers":                            schemaState("sessions subscribed to asks, not deliveries owed to them", "0029_ask_followers.up.sql"),
	"ask_rewrites":                             schemaState("model rewrite runs that need a model's answer, not a boot fill", "20261119050006_rewrites_and_definitions.up.sql"),
	"asks": "authored asks and their answers; what document settlement owes them is doc_settlements_pending's, and what the decisions step owes them is its own tally on /healthz " +
		"(internal/dispatch/docs/decision_step.go)",
	"backlink_count_epochs":    schemaState("the kept-count storage epoch, not a cursor whose value can be drained", "20261221015400_backlink_counts.up.sql"),
	"backlink_counts":          schemaState("cached inbound counts whose worker validates storage and marks while serving", "20261221015400_backlink_counts.up.sql"),
	"backlink_marks":           schemaState("live inbound-count invalidations drained by the kept-count worker, not a boot fill", "20261221015400_backlink_counts.up.sql"),
	"backlink_pending":         schemaState("live writes awaiting inbound-count invalidation after commit, not a boot fill", "20261221015400_backlink_counts.up.sql"),
	"block_refs":               schemaState("stored block-reference edges; document_block_versions and form queues carry index debt", "0121_block_graph.up.sql"),
	"branch_commits":           schemaState("cached GitHub branch membership that only a GitHub read refreshes", "20261107234701_branch_commits.up.sql"),
	"broadcasts":               schemaState("authored broadcasts retained beside the messages they produced", "0050_broadcasts.up.sql"),
	"browser_principals":       schemaState("browser sign-in bindings, not work a boot worker can clear", "20261208222018_browser_principals.up.sql"),
	"check_result_retractions": schemaState("recorded retractions of check results, retained as evidence", "20261111015507_check_result_retractions.up.sql"),
	"check_results":            schemaState("recorded check evidence; check_states_owed carries live CI-settlement debt", "20261102122200_check_results.up.sql"),
	"check_run_post_attempts":  "the named check publisher's GitHub check-run posts, which pace it; no loop of this build runs that publisher (internal/dispatch/mergewindow/publisher.go)",
	"check_run_verdicts":       "the verdicts the named check publisher posted to GitHub; no loop of this build runs that publisher (internal/dispatch/mergewindow/publisher.go)",
	"check_state_serials":      schemaState("check-state revision counters advanced with writes, not pending counts", "20261206090012_check_states.up.sql"),
	"check_state_sets":         schemaState("stored check-set inputs; check_states_owed carries live settlement debt", "20261206090012_check_states.up.sql"),
	"check_states":             schemaState("settled check results; check_states_owed carries live settlement debt", "20261206090012_check_states.up.sql"),
	"ci_check_map_heads": schemaState("the version of its CI checks map each repository's newest read found, which only the architecture importer writes from its reads of GitHub",
		"20261223064545_ci_check_maps.up.sql"),
	"ci_check_maps":      schemaState("the versions of each repository's CI checks map, which only the architecture importer writes from its reads of GitHub", "20261223064545_ci_check_maps.up.sql"),
	"ci_check_runs":      schemaState("the CI record of check runs, which only the CI intake writes, from the CI lane's messages NATS delivers", "20261222141718_ci_check_runs.up.sql"),
	"ci_check_suites":    schemaState("the CI record of check suites, which only the CI intake writes, from the CI lane's messages NATS delivers", "20261223055133_ci_suites.up.sql"),
	"ci_commit_statuses": schemaState("the CI record of commit statuses, which only the CI intake writes, from the CI lane's messages NATS delivers", "20261220005643_ci_commit_statuses.up.sql"),
	"ci_event_gaps":      schemaState("the stretches of the CI lane's stream that may have lost copies, which the CI intake records as it reads the stream", "20261222141718_ci_check_runs.up.sql"),
	"ci_event_held":      schemaState("the CI intake's held claims until their work acknowledges them, which a delivery off NATS runs again", "20261222141718_ci_check_runs.up.sql"),
	"ci_event_parked": "the CI lane's messages the CI intake could not apply, which it replays only at a bind and after a fetch that brought a message, so no wait of a running server " +
		"ends them (internal/dispatch/delivery/ci_event_intake.go)",
	"ci_event_positions":   schemaState("the CI intake's place on each durable, which it moves as NATS delivers", "20261222141718_ci_check_runs.up.sql"),
	"ci_event_projections": schemaState("the version of each CI lane kind's handlers whose rederive the CI intake has run at a bind, not a queue", "20261222141718_ci_check_runs.up.sql"),
	"ci_lane_controls":     schemaState("the CI lane's activations and suspensions, which only the CI intake writes, from the operator's lane controls", "20261223055238_ci_lane_controls.up.sql"),
	"ci_lane_covers":       schemaState("the heads a backfill read covered after an activation, which only the CI intake writes, from the backfill's answers", "20261223055238_ci_lane_controls.up.sql"),
	"ci_merged_head_runs":  schemaState("CI evidence of merged heads whose refresh needs CI records", "20261217024204_ci_merged_head_runs.up.sql"),
	"ci_reconcile_passes":  schemaState("CI reconciliation audit rows retained after a pass ends", "20261110030133_ci_reconcile_passes.up.sql"),
	"ci_workflow_jobs":     schemaState("the CI record of workflow jobs, which only the CI intake writes, from the CI lane's messages NATS delivers", "20261223055133_ci_suites.up.sql"),
	"ci_workflow_runs":     schemaState("the CI record of workflow runs, which only the CI intake writes, from the CI lane's messages NATS delivers", "20261223055133_ci_suites.up.sql"),
	"comment_block_refs":   schemaState("stored comment-block edges; comment_block_state and form queues carry index debt", "0142_item_blocks.up.sql"),
	"comment_block_texts":  schemaState("retained comment-block text revisions; comment_block_state carries index debt", "0142_item_blocks.up.sql"),
	"comment_blocks":       schemaState("indexed comment blocks; comment_block_state carries index debt", "0142_item_blocks.up.sql"),
	"comment_deliveries": "each comment mention's delivery attempts; one a dead process left pending the maintenance loop's delivery sweep sends through the listener within the mention " +
		"sweep's window, or settles where nothing can send it (internal/dispatch/api/delivery_sweep.go)",
	"comment_fallback_copies": "the copies of a mentioned comment an earlier build's outbox held after its mention's send lapsed, which this build reads and no loop of it settles " +
		"(internal/dispatch/outbox/role_expiry_notices.go)",
	"comment_list_marks":     schemaState("write-history marks that validate process-local comment caches, not queued jobs", "20261213074229_comment_list_marks.up.sql"),
	"comment_mentions":       schemaState("comment mention targets; comment_deliveries records their delivery attempts", "0039_comment_mentions.up.sql"),
	"comment_thread_follows": schemaState("a session's chosen thread subscriptions, not work a worker owes", "20261128175523_comment_thread_follows.up.sql"),
	"comment_watermarks":     schemaState("comment history watermarks used to validate reads", "20261106020619_comment_watermarks.up.sql"),
	"comments":               schemaState("authored comments; comment_block_state carries their index debt", "0001_init.up.sql"),
	"commit_holds":           schemaState("cached GitHub ancestry facts that require GitHub to refresh", "20261125125702_after_merge_states.up.sql"),
	"commit_pull_reads":      schemaState("GitHub commit-to-pull read results and their retry times", "20261130131132_commit_pull_reads.up.sql"),
	"component_depends":      schemaState("imported component dependencies retained with an architecture snapshot", "0037_architecture_projection.up.sql"),
	"component_facts":        schemaState("stored component change digests, not a queue of imports", "0132_component_facts.up.sql"),
	"components":             schemaState("imported component definitions retained with an architecture snapshot", "0037_architecture_projection.up.sql"),
	"core_outage_effects":    "each outage effect a project's Legion daemon posted, kept to judge a repeat of the post; only the daemon's outage route writes it (internal/dispatch/api/legion_outage.go)",
	"core_outage_items":      "each outage item a project's Legion daemon posted and the Dispatch issue it opened; only the daemon's outage route writes it (internal/dispatch/api/legion_outage.go)",
	"dashboard_assets":       schemaState("immutable web asset bytes served by the dashboard", "0136_dashboard_assets.up.sql"),
	"dashboard_build_assets": schemaState("web build-to-asset associations published with each build", "0136_dashboard_assets.up.sql"),
	"dashboard_builds":       schemaState("web build registrations retained across rolling releases", "0136_dashboard_assets.up.sql"),
	"decision_keeps":         schemaState("people's kept decision text, not pending settlement work", "20261101162254_decision_records.up.sql"),
	"delivery_changes":       schemaState("delivery change history consumed by live readers, not deleted as boot work", "0100_delivery_changes.up.sql"),
	"delivery_intents": schemaState("post-delivery intents committed with their attempts; the outbox relays pending ones through the listener, with or without NATS, and retries them "+
		"at next_attempt_at, so they are live external deliveries, not a database boot fill (internal/dispatch/api/delivery_intents.go, internal/dispatch/outbox/intents.go, cmd/dispatch/startup_outbox.go)", "20261222210717_delivery_intents.up.sql"),
	"delivery_pull_requests":          schemaState("GitHub pull-request facts whose refresh needs GitHub", "0080_delivery_pull_requests.up.sql"),
	"delivery_rank_issue_revisions":   schemaState("issue delivery-rank revisions advanced inside each relevant write", "20261212070412_delivery_rank_revisions.up.sql"),
	"delivery_rank_project_revisions": schemaState("project delivery-rank revisions advanced inside each relevant write", "20261212070437_delivery_rank_project_revisions.up.sql"),
	"delivery_run_jobs":               schemaState("GitHub workflow-job facts whose refresh needs GitHub", "0081_delivery_runs.up.sql"),
	"delivery_run_warnings":           schemaState("stored warnings of observed deployment jobs", "0161_delivery_run_warnings.up.sql"),
	"delivery_runs":                   schemaState("GitHub workflow-run facts whose refresh needs GitHub", "0081_delivery_runs.up.sql"),
	"delivery_session_group_members":  schemaState("delivery population membership, not pending deliveries", "0093_delivery_session_groups.up.sql"),
	"delivery_session_groups":         schemaState("named delivery populations, not pending deliveries", "0093_delivery_session_groups.up.sql"),
	"delivery_settings":               schemaState("delivery repository and workflow configuration", "0079_delivery_settings.up.sql"),
	"deploys":                         schemaState("recorded deployments whose fan-out is live event-driven work", "20261125125702_after_merge_states.up.sql"),
	"design_gate_changes":             schemaState("design-gate change history retained for live readers", "20261217165231_design_gate_changes.up.sql"),
	"design_gate_publications":        schemaState("published design-gate state retained for reads", "20261213172823_design_gate_publications.up.sql"),
	"design_gates":                    schemaState("authored design-gate requirements, not queued evaluations", "20261110214252_issue_design_gates.up.sql"),
	"doc_ask_block_authors":           schemaState("authorship of settled ask blocks, not work awaiting authorship", "20261101181501_doc_ask_block_authors.up.sql"),
	"doc_checkpoints":                 schemaState("document room checkpoints retained for persistence", "0001_init.up.sql"),
	"doc_closed_edit_sources":         schemaState("the last editor credited on a closed document, not a pending edit", "20261115091510_doc_closed_edit_sources.up.sql"),
	"doc_guarded_ranges":              schemaState("held-back document clock ranges that wait for later client data", "20261209061329_page_parked_markers.up.sql"),
	"doc_pending_authors":             schemaState("authors credited through document-update clocks; settlement debt is in doc_settlements_pending", "0084_doc_pending_authors.up.sql"),
	"doc_refused_clients":             schemaState("refused Yjs client clocks retained to reject their later writes", "20261209061329_page_parked_markers.up.sql"),
	"doc_retired_clients":             schemaState("retired Yjs client identities retained to reject later clocks", "20261128234500_doc_retired_clients.up.sql"),
	"doc_snapshots":                   schemaState("named document room snapshots retained for reads", "0001_init.up.sql"),
	"doc_updates":                     schemaState("document room update history; doc_compaction_owed carries scheduled compaction debt", "0001_init.up.sql"),
	"document_block_texts":            schemaState("indexed document text revisions; document_block_versions carries index debt", "0121_block_graph.up.sql"),
	"document_blocks":                 schemaState("indexed document blocks; document_block_versions carries index debt", "0121_block_graph.up.sql"),
	"document_edit_notices":           "live edit notices are sent only after their quiet window; held notices have null due_at and cannot drain at boot (internal/dispatch/docs/edit_notices.go)",
	"document_indexed_versions":       schemaState("document versions already indexed, not versions awaiting an index", "0121_block_graph.up.sql"),
	"dpop_proofs":                     schemaState("used authentication nonces retained until expiry", "0150_dpop_proofs.up.sql"),
	"duty_holds":                      schemaState("live process leases that expire instead of draining", "20261101143201_duty_holds.up.sql"),
	"duty_passes":                     schemaState("last-run boundaries that pace scheduled duties", "0115_duty_passes.up.sql"),
	"embedder_active":                 schemaState("the active embedder identity, not embedding work", "20261101030538_embedder_active.up.sql"),
	"embedding_issue_sources":         schemaState("chosen source text for issue embeddings; embedding_queue carries pending model calls", "20261118011345_embedding_issue_sources.up.sql"),
	"embedding_window_states": "the block state each owner's search windows were last written at, which the windows' own write stamps; the windows still owed are the document_windows " +
		"and item windows Works' debt (internal/dispatch/refs/blocks.go)",
	"embeddings":            "the stored vectors; embedding_queue carries pending model calls (internal/dispatch/embedqueue/coverage.go)",
	"embeddings_rate_limit": schemaState("the embedder token bucket that refills with time, not a fill cursor", "0078_embeddings_rate_limit.up.sql"),
	"embeddings_write_counts": schemaState("counts of the committed writes to embeddings by class and hour, which triggers append inside each write and the maintenance sweep folds "+
		"and prunes, not a queue", "20261224022140_embeddings_write_counts.up.sql"),
	"event_horizon":   schemaState("the safe event horizon recomputed from live process state", "0149_event_horizon.up.sql"),
	"event_write_ids": schemaState("receipts of committed writes used for idempotency", "20261207134734_event_write_ids.up.sql"),
	"file_text": "the file text of each uploaded file's latest version, which the extractor every process runs writes once it has read the version's bytes from its row or the " +
		"file store; a failed read backs off up to a day, so a row whose bytes the file store cannot serve stays owed and bounds no wait (internal/dispatch/store/file_text.go)",
	"github_connections":            schemaState("people's GitHub credentials and connection generations", "20261208235619_github_snippet_authority.up.sql"),
	"github_pending_links":          schemaState("sign-in link nonces awaiting a person's callback", "20261208235619_github_snippet_authority.up.sql"),
	"github_rate_limits":            schemaState("GitHub backoff deadlines that clear with time, not a boot pass", "0160_github_rate_limits.up.sql"),
	"github_read_attempts":          schemaState("outcomes of external GitHub reads, retained for status", "20261118020802_github_read_attempts.up.sql"),
	"github_read_claims":            schemaState("leases on live GitHub reads, not rows a boot worker clears", "20261208235619_github_snippet_authority.up.sql"),
	"github_reader_proofs":          schemaState("cached repository-access proofs whose validation needs GitHub", "20261208235619_github_snippet_authority.up.sql"),
	"github_repository_generations": schemaState("repository identity generations used to invalidate cached authority", "20261208235619_github_snippet_authority.up.sql"),
	"github_repository_visibility":  schemaState("cached repository visibility whose validation needs GitHub", "20261208235619_github_snippet_authority.up.sql"),
	"github_snippet_files":          schemaState("repository-file cache filled by requested GitHub reads", "20261208235619_github_snippet_authority.up.sql"),
	"github_snippet_refs":           schemaState("repository-reference cache filled by requested GitHub reads", "20261208235619_github_snippet_authority.up.sql"),
	"going_events":                  schemaState("saved answer-stream events, retained with their going request", "20261105152945_going_requests.up.sql"),
	"going_plan_rows": schemaState("saved proposal rows committed with their command-bar plan, not changes a worker applies; they are retained until the run's retention sweep deletes "+
		"them by cascade (internal/dispatch/goingplan/store.go, internal/dispatch/goingrun/interaction.go)", "20261222194500_going_plans.up.sql"),
	"going_plans": schemaState("saved command-bar proposals, which KeepPlan writes in a request and reads back on a repeat, not a boot queue; their run's retention sweep deletes them "+
		"by cascade (internal/dispatch/goingplan/store.go, internal/dispatch/goingrun/interaction.go)", "20261222194500_going_plans.up.sql"),
	"going_request_posts": schemaState("posts already produced by a going request", "20261110224508_post_corrections.up.sql"),
	"going_requests":      schemaState("user model requests with expiry times, not boot work", "20261105152945_going_requests.up.sql"),
	"going_run_events":    schemaState("a command-bar run's saved events, kept with their run", "20261222141900_going_run_tables.up.sql"),
	"going_run_grants":    schemaState("the credential that authorized each command-bar run, kept with its run", "20261222141900_going_run_tables.up.sql"),
	"going_run_steps":     schemaState("a command-bar run's saved steps, kept with their run", "20261222141900_going_run_tables.up.sql"),
	"going_runs": "the command-bar runs people asked for, which the change planner claims and works in minutes, and which then end or wait for their person, so no wait drains them; the maintenance sweep " +
		"stops an abandoned one and deletes those past retention (internal/dispatch/api/core/going_change_planner.go, internal/dispatch/api/maintenance.go)",
	"graph_backfill_horizon": "the event-log horizon an operator's backfill-graph-store command began at, from which the block index's cursor starts; no server loop writes it " +
		"(internal/dispatch/graphcensus/backfill.go)",
	"graph_nodes": "the graph store's nodes, which graphstore writes inside each write; the graph writes still owed are the block index cursor's and the decisions step's, not this " +
		"table's (internal/dispatch/graphstore/graphstore.go)",
	"graph_tuples": "the graph store's facts, which graphstore appends inside each write and never updates or deletes; the graph writes still owed are the block index cursor's and " +
		"the decisions step's (internal/dispatch/graphstore/graphstore.go)",
	"file_text_backlog_turn": schemaState("the one turn that the file text backlog lanes of every process share, a pace and not work", "20261229151922_file_text_search_items_queue.up.sql"),
	"file_text_search_owed": "the files whose search item an earlier build wrote none of, which the file text extractor's backlog lane queues only while no process of another build serves, " +
		"with a pause of 30 s for each MiB of text (internal/dispatch/store/file_text.go)",
	"index_build_declarations": "the indexes the migrations leave to the owed index build, which seed-finish reads itself before it ends (loadtest/seedfinish.go); a row stays once its index " +
		"is built (internal/dispatch/store/owed_indexes.go)",
	"handoffs":                schemaState("authored phase handoffs and their versions", "20261101144901_handoffs.up.sql"),
	"issue_component_members": schemaState("an issue's chosen architecture components", "0038_issue_components.up.sql"),
	"issue_components":        schemaState("an issue's explicit component-selection mode", "0038_issue_components.up.sql"),
	"issue_external_links":    schemaState("an issue's external links; pull_request_link_reads carries GitHub reconciliation debt", "0001_init.up.sql"),
	"issue_facts": "each issue's stored Legion facts, which the facts consumer recomputes when the issue's inputs move; what it owes turns on the serving process's identity and first " +
		"pass, which legionfacts.Owed reads for the freeze proof (internal/dispatch/legionfacts/settled.go)",
	"issue_facts_computed": "each project's record of its last whole Legion facts read and the build that made it, which legionfacts.Owed reads with the serving process's identity " +
		"(internal/dispatch/legionfacts/settled.go)",
	"issue_facts_cursor": "the Legion facts consumer's feed cursors; what the consumer owes past them turns on the serving process's identity and first pass, which legionfacts.Owed " +
		"reads for the freeze proof (internal/dispatch/legionfacts/settled.go)",
	"issue_filings": "the issues Legion's sessions filed, which the facts consumer writes beside each issue's facts; what it owes is legionfacts.Owed's to read " +
		"(internal/dispatch/legionfacts/settled.go)",
	"issue_links":        schemaState("authored issue dependency links", "0094_issue_links.up.sql"),
	"issue_resolved":     schemaState("resolved issue fields, which their triggers keep inside each write", "20261205103100_issue_resolved.up.sql"),
	"issue_role_holders": schemaState("recorded role claims, not work a worker clears", "20261116163813_issue_role_holders.up.sql"),
	"issue_task_progress_rules": schemaState("the rule and version already counted for each issue; the woken reconciliation owes another rule's stamps to task_progress_owed at boot and "+
		"on membership changes (internal/dispatch/docs/task_progress.go)", "20261209152803_issue_task_progress_rules.up.sql"),
	"issues":                 schemaState("authored issue records; separate fill and debt tables carry their boot projections", "0001_init.up.sql"),
	"item_person_mentions":   schemaState("the people each comment, ask or message named, which the item's own write records in its transaction (internal/dispatch/inbox/threads/threads.go); nothing drains it", "20261223075556_item_person_mentions.up.sql"),
	"kept_delivery_expiries": schemaState("delivery-expiry receipts produced by the external message transport", "20261127073000_kept_delivery_expiries.up.sql"),
	"legion_event_parts":     schemaState("saved parts of external Legion state events consumed by the live intake", "20261118212431_legion_events.up.sql"),
	"legion_observations":    schemaState("recorded external Legion state observations", "20261103170923_legion_state.up.sql"),
	"legion_reads":           schemaState("audit outcomes of external Legion state reads", "20261103170923_legion_state.up.sql"),
	"legion_settings":        schemaState("configured external Legion state endpoints", "20261103170923_legion_state.up.sql"),
	"machine_login_revocations": "revocations of restricted members' machine logins owed the secrets broker, which the revocation loop settles only once the broker confirms each " +
		"revoke (internal/dispatch/store/machine_login_revocations.go)",
	"meaning_vectors":      schemaState("stored vectors whose boot fill and owner-repair debt have their own tables", "20261212052520_meaning_vectors.up.sql"),
	"merge_bot_groups":     "the merge bot's record of each group it decided for a repository, a row only where the decision changed (internal/dispatch/mergebot/mergebotstore/store.go)",
	"merge_bot_judgements": schemaState("merge-bot judgement sequence counters, not pending judgements", "20261207200400_merge_bot_groups.up.sql"),
	"merge_bot_merges": "the merge bot's journal of each merge it intends, which stands open until the bot reads GitHub's answer to its merge or finds the unit merged " +
		"(internal/dispatch/mergebot/mergebotstore/landing.go)",
	"merge_bot_outcome_claims":         schemaState("pacing claims on external merge-bot outcome reads", "20261207200400_merge_bot_groups.up.sql"),
	"merge_bot_outcomes":               schemaState("observed outcomes of GitHub merge-bot groups", "20261207200415_merge_bot_outcomes.up.sql"),
	"merge_bot_pull_request_claims":    schemaState("the issue each open pull request's body claims, whose refresh needs GitHub", "20261221220000_merge_bot_pull_request_claims.up.sql"),
	"merge_bot_queue_reads":            schemaState("snapshots of GitHub's merge queue, not the bot's work queue", "20261207200433_merge_bot_queue_reads.up.sql"),
	"merge_bot_run_causes":             schemaState("the bot's recorded causes of external workflow runs", "20261208014858_merge_bot_run_causes.up.sql"),
	"merge_bot_runner_event_failures":  schemaState("the failed applies of the runner-event message in flight, which its apply or park ends, not a boot fill", "20261222054128_merge_bot_runner_events.up.sql"),
	"merge_bot_runner_event_positions": schemaState("each runner-event durable's place in its stream, which the live consumer moves as NATS delivers", "20261222054128_merge_bot_runner_events.up.sql"),
	"merge_bot_runner_events":          schemaState("receipts of applied runner events, which prevent repeats", "20261222054128_merge_bot_runner_events.up.sql"),
	"merge_bot_runner_events_parked":   schemaState("runner events parked after their applies failed, which wait for a replay, not a boot worker", "20261222054128_merge_bot_runner_events.up.sql"),
	"merge_bot_staging_cancels":        schemaState("external workflow cancels tracked by the live merge bot", "20261212234332_merge_bot_staging_cancels.up.sql"),
	"merge_bot_staging_claims":         schemaState("pacing claims on live merge-bot staging", "20261212234335_merge_bot_staging_claims.up.sql"),
	"merge_bot_staging_left":           schemaState("pull requests the merge bot already left out of staging", "20261212234333_merge_bot_staging_left.up.sql"),
	"merge_bot_staging_pushes":         schemaState("intended and sent GitHub pushes that need GitHub to complete", "20261212234331_merge_bot_staging_pushes.up.sql"),
	"merge_bot_stagings":               schemaState("live GitHub staging state, not an autonomous finite boot fill", "20261212234330_merge_bot_stagings.up.sql"),
	"merge_bot_tells":                  schemaState("comments the merge bot already posted on GitHub", "20261212234334_merge_bot_tells.up.sql"),
	"merge_bot_tree_checks":            schemaState("live GitHub tree checks whose answers require CI", "20261212234336_merge_bot_tree_checks.up.sql"),
	"merge_bot_tree_claims":            schemaState("pacing claims on live GitHub tree checks", "20261212234342_merge_bot_tree_claims.up.sql"),
	"merge_group_cancel_calls":         "the force-cancels the cancel worker asked GitHub for and GitHub's answers, which the purge deletes once they age (internal/dispatch/mergewindow/cancel/calls.go)",
	"merge_group_cancel_events": "the merge-group events the delivery intake records for the repositories DISPATCH_MERGE_GROUP_CANCELS lists, each open until a pass of the cancel " +
		"worker, which makes GitHub requests, decides it (internal/dispatch/mergewindow/cancel/cancel.go)",
	"merge_group_cancel_runs": "the runs of those repositories' workflows on merge queue branches, which the delivery intake records from each workflow_run envelope and the purge " +
		"deletes once they age (internal/dispatch/mergewindow/cancel/runs.go)",
	"merge_window_base_force_pushes": schemaState("base-branch invalidations recorded from GitHub pushes and seeded by the migration; only GitHub file-list reads satisfy them, and the "+
		"reconcile prunes them after their replay horizon once no stale list remains (internal/dispatch/delivery/window_facts.go, internal/dispatch/delivery/window_code_owners.go)", "20261222175400_merge_window_base_force_pushes.up.sql"),
	"merge_window_code_owners":     schemaState("cached repository ownership files that only GitHub reads refresh", "20261219115016_merge_window_code_owners.up.sql"),
	"merge_window_decision_inputs": schemaState("inputs already used by the live merge-window evaluator", "20261217165232_merge_window_events.up.sql"),
	"merge_window_decisions":       schemaState("the live merge window's standing decisions, not pending passes", "20261217165232_merge_window_events.up.sql"),
	"merge_window_event_positions": schemaState("each repository's place in the delivery stream the merge window applied, which the intake moves as NATS delivers",
		"20261223120055_merge_window_events.up.sql"),
	"merge_window_event_stream": schemaState("the delivery stream the merge window read and when it caught up, not a queue", "20261223120055_merge_window_events.up.sql"),
	"merge_window_file_bootstrap_budget": schemaState("the shared request allowance for GitHub file-list recovery, advanced by each admitted request and reset after an idle hour, not "+
		"work that drains at boot (internal/dispatch/delivery/window_code_owners.go)", "20261222175400_merge_window_base_force_pushes.up.sql"),
	"merge_window_file_failures":      schemaState("GitHub file-read backoff state, not a finite boot fill", "20261220122548_window_file_failures.up.sql"),
	"merge_window_label_writes":       schemaState("the label writes the merge window made on GitHub and their outcomes", "20261223225043_merge_window_labels.up.sql"),
	"merge_window_merge_groups":       schemaState("observed GitHub merge groups used by the live evaluator", "20261129073229_merge_window_merge_groups.up.sql"),
	"merge_window_mergeable_attempts": schemaState("pacing timestamps of GitHub mergeability reads", "20261219225547_window_reconcile_attempts.up.sql"),
	"merge_window_post_attempts":      schemaState("pacing timestamps of GitHub check-run posts", "20261129191113_merge_window_passes.up.sql"),
	"merge_window_queues":             schemaState("cached GitHub merge-queue snapshots, not boot work queues", "20261205141619_merge_window_queues.up.sql"),
	"merge_window_readiness_check_runs": schemaState("check runs GitHub webhooks witnessed, which the readiness reads take and the sweep deletes once old, not boot work",
		"20261223121654_window_github_readiness.up.sql"),
	"merge_window_readiness_policy_fences": schemaState("the newest ruleset policy GitHub webhooks delivered, which fences the readiness reads, not boot work",
		"20261223121654_window_github_readiness.up.sql"),
	"merge_window_reconcile_attempts": schemaState("pacing and first-pass state of external GitHub reconciliation", "20261219225547_window_reconcile_attempts.up.sql"),
	"merge_window_repositories":       schemaState("cached GitHub repository settings used by the live evaluator", "20261129073547_merge_window_repositories.up.sql"),
	"merge_window_stack_lending":      schemaState("the live merge window's cross-pull-request lending decisions", "20261208135834_merge_window_stack_lending.up.sql"),
	"merge_window_verdicts":           schemaState("GitHub check-run verdicts already posted by the merge window", "20261129143843_merge_window_verdicts.up.sql"),
	"message_block_refs":              schemaState("stored message-block edges; message_block_state and form queues carry index debt", "0142_item_blocks.up.sql"),
	"message_blocks":                  schemaState("indexed message blocks; message_block_state carries index debt", "0142_item_blocks.up.sql"),
	"message_deliveries": "each message's delivery attempts; one a dead process left pending the maintenance loop's delivery sweep sends through the listener within the listener's " +
		"duplicate window, and one past that window is never sent again (internal/dispatch/api/delivery_sweep.go)",
	"message_send_request_keys": schemaState("the request key that already produced each message, retained for idempotency", "20261206082611_message_send_request_keys_carry.up.sql"),
	"messages":                  schemaState("authored messages; message_block_state carries their index debt", "0001_init.up.sql"),
	"near_copy_checks":          schemaState("saved model similarity-check outcomes, not model calls a boot worker can make", "20261115182525_near_copy_checks.up.sql"),
	"new_issue_settings": schemaState("the search bar's stored new-issue label and session, changed only by settings requests and retained for later reads, not work a boot worker "+
		"clears (internal/dispatch/api/new_issue_settings.go)", "20261222194901_new_issue_settings.up.sql"),
	"outbox_kept_expiry_cursor": schemaState("the live transport expiry-reader position, not a finite boot fill", "20261124134448_outbox_role_copy_expiries.up.sql"),
	"outbox_role_copy_expiries": schemaState("expiry observations of copies held by the external transport", "20261124134448_outbox_role_copy_expiries.up.sql"),
	"outbox_role_undelivered_notes": "the events recorded undelivered to a role, which the outbox posts one message about for each issue and role when each hour's window ends; the " +
		"outbox runs only with NATS (internal/dispatch/outbox/role_undelivered_notes.go)",
	"people":                         schemaState("registered identities whose confirmation needs the identity provider", "0068_people.up.sql"),
	"post_body_history":              schemaState("retained correction history of authored posts", "20261110224508_post_corrections.up.sql"),
	"priority_members":               schemaState("resolved priority membership; its fill tables carry boot progress", "20261203101732_priority_members.up.sql"),
	"priority_nodes":                 schemaState("stored priority graph nodes, not a queue of priority changes", "20261112024320_priority_nodes.up.sql"),
	"priority_tuples":                schemaState("stored priority graph facts, not a queue of priority changes", "20261112024320_priority_nodes.up.sql"),
	"project_access":                 schemaState("project access policy changed by access-management writes", "20261116015736_project_access.up.sql"),
	"project_access_changes":         schemaState("access-change event history retained for readers", "20261116085957_project_access_changes.up.sql"),
	"project_controllers":            "the session that controls each project and the revision it published, which only a write of the project's controller changes (internal/dispatch/api/project_controller.go)",
	"project_privacy_acks":           schemaState("each privacy store's acknowledgement of a project's preparation, which only the store's own PUT writes and no loop of the server reads (internal/dispatch/api/project_privacy_state.go)", "20261223085841_project_privacy_preparations.up.sql"),
	"project_privacy_preparations":   schemaState("each project's privacy preparation at a revision, which no code of the server writes and the privacy-state routes read (internal/dispatch/api/project_privacy_state.go)", "20261223085841_project_privacy_preparations.up.sql"),
	"project_rank_orders":            schemaState("a project's chosen rank-order setting", "20261206233626_project_rank_orders_carry.up.sql"),
	"project_role_holder_marks":      "the projects whose role holders an earlier release took a publication of, which no code of the server writes or reads (internal/dispatch/api/issue_role_holders.go)",
	"projects":                       schemaState("project identities and configuration, not a finite boot work queue", "0001_init.up.sql"),
	"pull_request_attribution_moves": schemaState("the moves of a pull request's issue that wait for their events, which no code of the server writes or reads", "20261130131129_pull_request_attribution_moves.up.sql"),
	"pull_request_closes":            "each automatic close of a pull request and the state of its attempt, each step of which a GitHub call ends (internal/dispatch/prclose/records.go)",
	"pull_request_deploys":           schemaState("deployment attribution already recorded for pull requests", "20261203080541_pull_request_deploys.up.sql"),
	"pull_request_event_window_checks": schemaState("the merge window's CI settlement of each head, projected from the CI lane's record, whose refresh needs that record",
		"20261223055238_ci_lane_controls.up.sql"),
	"pull_request_former_heads": schemaState("pull-request head history used to resolve CI evidence", "20261206090015_pull_request_former_heads.up.sql"),
	"pull_request_heads":        schemaState("cached pull-request heads whose refresh needs GitHub", "20261102122300_pull_request_heads.up.sql"),
	"pull_request_link_reads":   "live GitHub-dependent link reconciliation retries at due_at, and parks unreadable heads at infinity; waiting for all rows would not finish boot (internal/dispatch/delivery/window_reconcile.go)",
	"pull_request_moves_owed": "the rows of pull_request_heads owed the parent pull request move's check, which only the delivery reconcile's pass settles, asking GitHub, and only while " +
		"every live process serves this build (internal/dispatch/delivery/parent_pull_requests.go)",
	"pull_request_reviews":                  schemaState("cached GitHub reviews whose refresh needs GitHub", "20261129073059_pull_request_reviews.up.sql"),
	"pull_request_texts":                    schemaState("pull requests' texts as a read of GitHub answers them, which no code of the server writes", "20261130131125_pull_request_texts.up.sql"),
	"pull_request_window_check_first_reads": schemaState("the first reading of each head's required checks, kept for the running holder's limit", "20261224062257_pull_request_window_check_first_reads.up.sql"),
	"pull_request_window_checks":            schemaState("cached CI settlement facts whose refresh needs the external CI record", "20261129192543_pull_request_window_checks.up.sql"),
	"pull_request_window_facts":             schemaState("cached GitHub merge-window facts whose refresh needs GitHub", "20261129073743_pull_request_window_facts.up.sql"),
	"pull_request_window_files":             schemaState("cached GitHub changed-file lists whose refresh needs GitHub", "20261219115016_merge_window_code_owners.up.sql"),
	"push_deliveries":                       "the push notifications owed each subscribed browser, which only the push sender's post to the browser's push service settles (internal/dispatch/push/deliveries.go)",
	"push_subscriptions":                    schemaState("browsers' push subscriptions, which a person's sign-in writes, not work a worker owes", "20261221025214_push_notifications.up.sql"),
	"push_waits":                            "the asks each person waits on that the push sender found, which it reconciles against the asks on its own schedule, not a boot fill (internal/dispatch/push/deliveries.go)",
	"question_document_removals":            schemaState("the proof of each removed document, which a trigger writes in the transaction that removes it", "20261229080223_retained_document_revisions.up.sql"),
	"question_document_revisions":           schemaState("transactional revision weights used to validate question-map reads", "20261203165018_question_map_revisions.up.sql"),
	"question_owner_revisions":              schemaState("transactional owner revision weights used to validate question-map reads", "20261203165018_question_map_revisions.up.sql"),
	"question_project_revisions":            schemaState("transactional project revision weights used to validate question-map reads", "20261203165018_question_map_revisions.up.sql"),
	"question_version_revisions":            schemaState("transactional version revision weights used to validate question-map reads", "20261203165018_question_map_revisions.up.sql"),
	"reference_excerpt_backoff":             schemaState("retry deadlines that pace reference_excerpt_owed, not additional excerpt debt", "0152_reference_excerpt_backoff.up.sql"),
	"reference_excerpt_freshness":           schemaState("the excerpt version already made current; reference_excerpt_owed carries debt", "20261204150510_reference_excerpt_freshness.up.sql"),
	"refs":                                  schemaState("stored reference edges; explicit form queues carry re-index debt", "0001_init.up.sql"),
	"related_checks":                        schemaState("saved similarity-check outcomes, not model calls a boot worker owes", "0139_related_checks.up.sql"),
	"release_pass_receipts":                 schemaState("one receipt for each build and release pass that the pass completed, which readiness reads and nothing prunes", "20261222175000_release_pass_receipts.up.sql"),
	"repo_projects":                         schemaState("repository-to-project configuration, not pending repository imports", "0005_repo_projects.up.sql"),
	"request_invocation_steps": "the request key that each step of a caller's invocation claimed, which a repeat of the step reads, kept until the maintenance sweep of each minute deletes those of an invocation past a day " +
		"(internal/dispatch/api/request_invocations.go, internal/dispatch/api/maintenance.go)",
	"request_invocations": "each caller's invocation id with the digest of its request, which its steps read, kept until the maintenance sweep of each minute deletes it past a day, after its steps " +
		"(internal/dispatch/api/request_invocations.go, internal/dispatch/api/maintenance.go)",
	"request_key_steps": schemaState("each step of a keyed status change, which a repeat of the key reads back and which goes with its key when the maintenance sweep deletes the key "+
		"past its window", "20261121043859_request_key_steps.up.sql"),
	"request_keys": "each Idempotency-Key's lease and stored answer, which a repeat of the key reads, kept for the key's window until the maintenance sweep deletes it " +
		"(internal/dispatch/api/maintenance.go)",
	"route_roster": "the stored copy of the listener's session list, one row a read stores again from the listener once it is stale (internal/dispatch/api/issue_route_status.go)",
	"schema_migrations": "the migration ledger, which a step-off process completes but for the optional indexes before it serves and envoy-dispatch migrate before a step-on process starts " +
		"(cmd/dispatch/startup_database.go, cmd/dispatch/migrate.go)",
	"search_coverage_counts": schemaState("coverage totals; search_coverage_deltas carries their update debt", "20261124011834_search_coverage_counts.up.sql"),
	"search_coverage_issues": "each issue's coverage class, which its triggers keep inside each write and the counts' recount repairs where a write went around them " +
		"(internal/dispatch/embedqueue/counts.go)",
	"search_items":                        schemaState("the search projection; search_items_queue carries its update debt", "20261201082431_search_items.up.sql"),
	"search_opened_hits":                  schemaState("recorded search-hit opens, retained as observations", "20261130120654_search_records.up.sql"),
	"search_records":                      schemaState("recorded search requests, retained as observations", "20261130120654_search_records.up.sql"),
	"search_term_stats":                   schemaState("stored term counts; the timed search_term_queue refresh updates them", "0139_related_checks.up.sql"),
	"search_term_totals":                  schemaState("stored term totals; the timed search_term_queue refresh updates them", "0139_related_checks.up.sql"),
	"search_text_versions":                schemaState("stored keyword text history; search_text_versions_fill carries the event cursor", "20261120021308_search_text_versions.up.sql"),
	"search_text_versions_spec":           schemaState("recorded spec vectors of indexed keyword versions, not a separate fill cursor", "20261202072449_search_text_versions_spec.up.sql"),
	"search_upkeep_counts":                schemaState("the search upkeep's coverage totals; search_upkeep_marks carries their update debt", "20261224030000_search_upkeep_tables.up.sql"),
	"search_upkeep_enqueues":              "what each owed write queued to embed, kept as a record for seven days (internal/dispatch/upkeep/batch.go)",
	"search_upkeep_issues":                schemaState("each issue's last applied coverage class; search_upkeep_marks carries its update debt", "20261224030000_search_upkeep_tables.up.sql"),
	"search_upkeep_mark_texts":            "the replaced markdown an unapplied mark still names, which goes with its mark (internal/dispatch/upkeep/batch.go)",
	"search_upkeep_window_ages":           "the age of each stored window's text, which the triggers keep inside each write; its boot fill is part of the activation, which search_upkeep's Work reads (internal/dispatch/upkeep/activate.go)",
	"search_upkeep_window_slots":          schemaState("a fixed set of lock rows that writers of one window take in order, not a queue", "20261224030000_search_upkeep_tables.up.sql"),
	"server_build_announcements":          schemaState("live build announcements published only with the message transport", "0135_server_processes.up.sql"),
	"server_process_fence_protocols":      "the Legion fence protocol each live process checks, written and removed with its registration (internal/dispatch/processes/processes.go)",
	"server_process_keyword_spec_vectors": schemaState("capabilities of live server processes, removed by registry expiry", "20261206134926_server_process_registrations.up.sql"),
	"server_process_mergeable_barriers":   schemaState("mergeability-read barriers of live processes, removed by registry expiry", "20261210080924_server_process_mergeable_barriers.up.sql"),
	"server_process_rank_lock_order":      schemaState("rank-lock ordering capabilities of live processes, removed by registry expiry", "20261217112819_server_process_rank_lock_order.up.sql"),
	"server_process_search_upkeep":        "which live processes keep the search upkeep's marks, removed with their registrations (internal/dispatch/processes/processes.go)",
	"server_process_session_recording":    schemaState("which live processes record each use of a session, removed with their registrations", "20261229080304_server_process_session_recording.up.sql"),
	"server_process_version_forms":        schemaState("the version forms live processes read, removed with their registrations", "20261222010750_server_processes_version_forms.up.sql"),
	"server_processes":                    schemaState("live process registrations and heartbeats, not work that drains", "0135_server_processes.up.sql"),
	"session_history_complete":            schemaState("the time from which the record of each session's people is whole, which its migration leaves empty and no code of this build writes", "20261229080204_session_history_complete.up.sql"),
	"session_moves":                       schemaState("each box session's move onto a Sandbox, which a request reserves and another consumes, not a queue", "20261221201232_session_moves.up.sql"),
	"session_owners":                      schemaState("recorded session-to-person ownership used by access checks", "20261121130000_session_owners.up.sql"),
	"session_projects":                    "the projects each session acted in, which no code of the server writes; the session rule reads it only once session_projects_filled holds a row (internal/dispatch/access/access.go)",
	"spec_check_results":                  schemaState("stored CI evidence whose refresh needs the external CI record", "20261116094741_spec_check_results.up.sql"),
	"spec_check_run_reads":                schemaState("external CI run reads and their outcomes, not autonomous boot work", "20261201131239_spec_check_run_reads.up.sql"),
	"spec_sources":                        "each project's spec repositories, a setting only the spec-source routes write and no loop of the server reads (internal/dispatch/api/spec_source.go)",
	"suggestion_outcome_cursor":           "the suggestion outcome sweep's place in the event log, which the sweep, woken at each event's commit, moves up to the event horizon: live work of each new event, not rows a migration left owed (internal/dispatch/api/suggestion_outcomes.go)",
	"task_progress_owed": schemaState("live task-count debt written by deferred version and issue triggers, the migration's seed and the reconciliation's other-rule pass; startStoreLoops "+
		"starts its unleased woken loop, whose start the load test inventories and whose distinct owed issues its setup and phase waits drain separately from Works "+
		"(internal/dispatch/docs/task_progress.go, cmd/dispatch/startup_store_loops.go, loadtest/background_inventory_test.go, loadtest/background_loops.go, loadtest/background_phase.go)", "20261222175304_task_progress_owed.up.sql"),
	"text_tree_builds":            schemaState("the display-tree version each build announced; text_tree_rebuild carries fill progress", "20261211013535_text_tree_builds.up.sql"),
	"text_trees":                  schemaState("content-keyed display-tree cache; text_tree_rebuild carries boot progress", "20261221081302_text_trees_partitioned.up.sql"),
	"user_agent_pin":              schemaState("a person's chosen pinned sessions", "20261106215223_user_agent_pin.up.sql"),
	"user_agent_read":             schemaState("a person's session read-through marks", "0051_user_agent_read.up.sql"),
	"user_agent_reply_read":       schemaState("a person's read marks of individual agent replies", "0067_user_agent_reply_read.up.sql"),
	"user_agent_state":            schemaState("a person's cleared-before mark for sessions", "0033_user_agent_state.up.sql"),
	"user_agent_thread_dismissed": schemaState("a person's dismissed agent threads", "20261105093505_user_agent_thread_dismissed.up.sql"),
	"user_ask_snooze":             schemaState("a person's chosen ask snooze deadline, not a job to finish at boot", "0048_user_ask_snooze.up.sql"),
	"user_document_reads":         schemaState("a person's read-through document versions", "20261101162254_decision_records.up.sql"),
	"user_issue_state":            schemaState("a person's issue pins, dismissals and read marks", "0001_init.up.sql"),
	"user_sessions":               schemaState("browser-session generations used to revoke credentials", "0020_outbox_retry.up.sql"),
	"user_threads":                schemaState("transactionally maintained reply-inbox state, changed by writes and read marks", "0095_user_threads.up.sql"),
	"word_questions":              "records of the words people asked about, which Define's transaction writes done; no loop of the server classifies or drains a row (internal/dispatch/store/word_questions.go)",
	"word_records_cursor":         schemaState("a cursor kept for an event-classification pass, which no code of the server moves", "20261119050003_word_questions.up.sql"),
	"workflow_nodes": "the record of each run and plan of an issue's workflow, which only workflowstore's writes of the Legion daemon's runs and plans and of an assignee's acceptance " +
		"change; nothing drains it (internal/dispatch/workflowstore/workflowstore.go)",
	"workflow_tuples":      "the facts of each run and plan of an issue's workflow, which only workflowstore appends and never updates or deletes (internal/dispatch/workflowstore/workflowstore.go)",
	"write_suggestions":    schemaState("recorded suggestions whose outcome depends on a person's later action", "0070_write_suggestions.up.sql"),
	"writing_check_events": schemaState("audit outcomes of writing checks, retained as observations", "20261119050001_writing_check_events.up.sql"),

	"agent_sessions":                         schemaState("the project each agent session belongs to and who has used it, which the session's own requests write", "20261229080001_agent_sessions.up.sql"),
	"artifact_version_pass_owed":             "the documents the version pass owes a look: every document version written marks one, and a worker's pass takes at most 16 documents and 64 rows a call, two seconds apart, for as long as documents are written, so it is steady paced work and no wait ends it (internal/dispatch/versions/pass.go, cmd/dispatch/startup_version_pass.go)",
	"artifact_version_pass_sweep":            "the version pass's cursor over the documents stored before it, which it marks owed 500 a call and then works at its steady pace (internal/dispatch/versions/pass.go)",
	"check_result_supersessions":             schemaState("which later check measurement explains an earlier one, written with the later one", "20261225212227_check_result_supersessions.up.sql"),
	"check_state_pull_scope_owed":            "the check states settler's marks of an issue whose pull requests' scope changed, which it settles with check_states_owed's (internal/dispatch/api/check_states.go)",
	"delivery_rank_order_wakes":              "the project orders a write moved, each deleted by the publisher that the write wakes; its triggers write none while planned blockers are off (internal/dispatch/api/rank_order.go, internal/dispatch/store/migrations/20261227025657_delivery_rank_delivery_inputs.up.sql)",
	"doc_room_state":                         schemaState("each document's history generation and stored head, which each change of its history writes in its own transaction", "20261202233927_doc_room_state.up.sql"),
	"duty_lease_generations":                 "the generation of each fenced lease or hold, which its holder advances before it writes: a counter, not a queue (internal/dispatch/duty/fence.go)",
	"event_recipients":                       schemaState("the recipients of each event, which the event's own write records", "20261223090100_event_recipients.up.sql"),
	"event_recipients_catch_up":              "the cursor of store.CatchUpRecipients, which no loop of the server runs (internal/dispatch/store/event_recipients_catch_up.go)",
	"event_recipients_written":               schemaState("the mark of each event whose write recorded its recipients", "20261223090100_event_recipients.up.sql"),
	"going_plan_landings":                    schemaState("the outcome of each landed row of a plan, which commits with the change it lands", "20261222210429_going_plan_execution.up.sql"),
	"going_request_sources":                  schemaState("the items a short answer's run gave its model, written before the model's first call", "20261224032541_going_request_sources.up.sql"),
	"issue_close_requests":                   schemaState("the first answer of each verified close request, kept so a repeat gets the same one", "20261225052826_issue_close_requests.up.sql"),
	"issue_continuation_keys":                "the keys of each kept list of a continued issue list, which the maintenance sweep deletes once it expires (internal/dispatch/api/maintenance.go, internal/dispatch/store/migrations/20261204160000_issue_continuations.up.sql)",
	"issue_continuations":                    "the kept lists of the continued issue lists, which the maintenance sweep deletes once they expire (internal/dispatch/api/maintenance.go, internal/dispatch/store/migrations/20261204160000_issue_continuations.up.sql)",
	"issue_folds":                            "a projection its triggers keep inside each write, which its migration fills (internal/dispatch/store/migrations/20261224090108_issue_folds.up.sql)",
	"issue_last_event":                       "a projection its triggers keep inside each write, which store.FillIssueLastEventIDs completes as a release pass before any process of the release serves (cmd/dispatch/release_passes.go)",
	"issue_list_times":                       "a projection its triggers keep inside each write (internal/dispatch/store/migrations/20261220171500_issue_list_times.up.sql)",
	"issues_never_appended":                  "a projection its triggers keep inside each write, which its migration fills (internal/dispatch/store/migrations/20261224163837_issues_never_appended.up.sql)",
	"meaning_vectors_repeat_queue":           "the owners whose repeated windows a write of a meaning vector may have changed, which each maintenance pass marks for a bounded time; an owner of a partition with no graph stays queued, so its rows do not tell what the server still owes (internal/dispatch/store/meaning_vectors_repeat_pass.go, internal/dispatch/api/maintenance.go)",
	"meaning_vectors_residency":              schemaState("the partitions a prewarm pass has read into memory since the server's start, a cache's record", "20261221080933_meaning_vectors_residency.up.sql"),
	"meaning_vectors_residency_epochs":       schemaState("the epoch of the database server's current start, which the first prewarm pass after it replaces", "20261221080933_meaning_vectors_residency.up.sql"),
	"meaning_vectors_stale_sweep":            "the cursor of the maintenance pass's sweep of copies only an earlier release left, which this build's writes owe none of (internal/dispatch/store/meaning_vectors_stale_sweep.go)",
	"person_answers":                         "a projection each answer's and reply's write keeps, which store.FillPersonAnswers completes as a release pass before any process of the release serves (cmd/dispatch/release_passes.go)",
	"project_repository_ids":                 schemaState("each project's GitHub repository ids, which only a read of GitHub records", "20261228052543_project_repository_ids.up.sql"),
	"qualified_need_activation":              schemaState("the qualified-need rollout's fence and activation, which only the deployment's owner writes", "20261228190652_qualified_need_activation.up.sql"),
	"qualified_need_legacy_instances":        schemaState("the processes of a build below the qualified-need floor, which the deployment's owner certifies gone", "20261228190652_qualified_need_activation.up.sql"),
	"repository_default_branch_read_retries": schemaState("when a refused read of a repository's default branch may be tried again, a backoff deadline that clears with time", "20261225181936_repository_default_branch_read_retries.up.sql"),
	"repository_default_branches":            schemaState("the default branch GitHub last reported for each repository, which only a read of GitHub records", "20261225163730_repository_default_branches.up.sql"),
	"search_builtin_ranking":                 "the record that keyword search ranks with PostgreSQL's own text search, which a boot decides before it serves (internal/dispatch/store/search_ranking.go)",
	"search_word_counts":                     "a projection its triggers keep inside each write; its boot fill is search_word_projects's (internal/dispatch/store/search_word_counts.go)",
	"workflow_launch_task_texts":             schemaState("the text of a task for one launch, saved in the transaction that confirms the launch", "20261229054329_workflow_launch_task_texts.up.sql"),
	"workflow_merge_inclusions":              schemaState("GitHub's answer whether a protected merge holds a reported commit, which only a read of GitHub records", "20261226042116_workflow_merge_inclusions.up.sql"),
	"workflow_people_waits":                  schemaState("the asks an issue's workflow waits on people for, which end with an answer and not with a worker", "20261225015405_workflow_people_waits.up.sql"),
	"workflow_plan_cancellation_answers":     schemaState("the recorded answers to a plan's cancellation", "20261227072855_plan_cancellation_answers_table.up.sql"),
	"workflow_run_launch_seals":              schemaState("the launches that take no further report", "20261224210442_workflow_run_reports.up.sql"),
	"workflow_run_launches":                  schemaState("the binding of each launch of a run, written as the launch is recorded", "20261224210442_workflow_run_reports.up.sql"),
	"workflow_run_report_acceptances":        schemaState("the receipt of each accepted report of a run", "20261228080402_workflow_run_report_acceptances.up.sql"),
	"workflow_run_report_refusals":           schemaState("the answer to each refused report of a run, kept for its repeat", "20261228022900_workflow_run_report_refusals.up.sql"),
	"workflow_run_reports":                   schemaState("the reports of each run, written as they arrive", "20261224210442_workflow_run_reports.up.sql"),
	"workflow_step_fill":                     "the cursor of the fill of workflow_step_order, which store.FillWorkflowStepOrder ends as a release pass before any process of the release serves (cmd/dispatch/release_passes.go)",
	"workflow_step_order":                    schemaState("a projection its triggers keep inside each write; its fill is workflow_step_fill's", "20261228222140_workflow_step_order.up.sql"),
	"workflow_task_attempt_inputs":           schemaState("the inputs each attempt of a task was given, which never change", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_attempt_keys":             "a projection its triggers keep inside each write, which FillWorkflowTaskAttemptKeys completes as a release pass before any process of the release serves (cmd/dispatch/release_passes.go)",
	"workflow_task_attempt_keys_fill":        "the place of the release pass that completes workflow_task_attempt_keys before any process of the release serves (cmd/dispatch/release_passes.go)",
	"workflow_task_attempts":                 schemaState("the attempts of each task, which its daemon and its reports drive", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_carried_heads":            schemaState("the heads a task's later attempt carries over from an earlier one", "20261225081157_workflow_task_carried_heads.up.sql"),
	"workflow_task_ci_failures":              schemaState("the CI failures recorded against each attempt of a task", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_defects":                  schemaState("the defects recorded against each attempt of a task", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_failure_rounds":           schemaState("the rounds that gather a task's failed inputs, which its attempts' reports drive", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_github_readiness_owed":    "the merge window's readings of GitHub that a task's checks wait for, which the check states settler settles with check_states_owed's marks (internal/dispatch/api/check_states.go, internal/dispatch/delivery/window_task_readiness.go)",
	"workflow_task_import_continuations":     schemaState("the resumed older launches of an imported workflow, written with the import", "20261226231808_task_import_continuations.up.sql"),
	"workflow_task_imports":                  schemaState("the identity and input of each imported workflow, kept for its repeat", "20261225025459_task_workflow_import.up.sql"),
	"workflow_task_pull_requests":            schemaState("the pull requests that supplied work to each task", "20261225050738_workflow_task_pull_requests.up.sql"),
	"workflow_task_readiness_base_tips":      schemaState("the last known tip of each base branch a readiness reading compares", "20261226200346_workflow_task_readiness_base_tips.up.sql"),
	"workflow_task_readiness_repositories":   "the repositories whose readiness the merge window reads, which each boot records before it serves (internal/dispatch/delivery/window_task_readiness.go, cmd/dispatch/startup_database.go)",
	"workflow_task_slots":                    schemaState("the state of each task of a workflow, which its daemon, its reports and its checks drive", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_take_requests":            schemaState("the first answer of each request to take a task, kept for its repeat", "20261224235001_workflow_task_attempts.up.sql"),
	"workflow_task_waits":                    schemaState("the waits each task's session declares, which that session ends", "20261225121819_workflow_task_waits.up.sql"),
}

func schemaState(reason, migration string) string {
	return reason + " (internal/dispatch/store/migrations/" + migration + ")"
}

// The schema census must stay closed when a migration adds an ordinary table or a new debt.
func TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, problem := range inventoryProblems(t, testwait.Context(t), database.Pool, moduleRoot) {
		t.Error(problem)
	}
}

func TestTheInventoryNamesABootFillABootPassAndAQueueTableNoWorkReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `create table public.planted_owed (id bigint primary key);
		create table public.planted_records (id bigint primary key, due_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for path, source := range map[string]string{
		"cmd/dispatch/main.go": `package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type startupState struct{ ctx context.Context }

func main() { runDispatch(&startupState{ctx: context.Background()}) }

func runDispatch(startup *startupState) {
	startup.openDatabase()
	startup.startStoreLoops()
}

func (startup *startupState) openDatabase() {
	api.RepairPlantedTitles(startup.ctx)
	repair := api.RepairPlantedNames
	repair(startup.ctx)
}

func (startup *startupState) startStoreLoops() {
	go api.RunPlantedFill(startup.ctx)
	go api.RunPlantedSweep(startup.ctx)
	startJob(func() { api.RunPlantedJob(startup.ctx) })
	startJob(func() { startup.runPlantedJobs() })
	startJob(func() { api.RepairPlantedKeys(startup.ctx) })
}

func (startup *startupState) runPlantedJobs() { api.RunPlantedInnerJob(startup.ctx) }

func startJob(job func()) { go job() }
`,
		"internal/dispatch/api/planted.go": `package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type pool interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

var plantedPool pool

func RepairPlantedTitles(ctx context.Context) {
	plantedPool.Exec(ctx, "update public.issues set title = btrim(title) where title <> btrim(title)")
}

func RepairPlantedNames(ctx context.Context) {
	plantedPool.Exec(ctx, "update public.issues set key = btrim(key) where key <> btrim(key)")
}

func RunPlantedFill(ctx context.Context) { runPlantedFillOn(ctx) }

func runPlantedFillOn(ctx context.Context) { runLeasedFill(ctx, fillLoop{table: "planted_owed"}) }

func RepairPlantedKeys(ctx context.Context) {
	plantedPool.Exec(ctx, "update public.issues set key = upper(key) where key <> upper(key)")
}

func RunPlantedJob(ctx context.Context) { RunPlantedSweep(ctx) }

func RunPlantedInnerJob(ctx context.Context) { RunPlantedSweep(ctx) }

func RunPlantedSweep(ctx context.Context) {
	duty.RunLeased(ctx, func(ctx context.Context) {
		plantedPool.Exec(ctx, "delete from public.planted_records where due_at < now()")
	})
}

type fillLoop struct{ table string }

func runLeasedFill(ctx context.Context, fill fillLoop) {
	plantedPool.Exec(ctx, "insert into public.planted_owed (id) values (1)")
}
`,
		"internal/dispatch/duty/duty.go": `package duty

import "context"

func RunLeased(ctx context.Context, pass func(context.Context)) { runLeased(ctx, pass) }

func runLeased(ctx context.Context, pass func(context.Context)) {
	for ctx.Err() == nil {
		pass(ctx)
	}
}

func RunJittered(ctx context.Context) {}

func RunLeasedAfterEachPassOn(ctx context.Context) {}

func RunWoken(ctx context.Context) {}

func RunWokenFenced(ctx context.Context) {}
`,
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	problems := strings.Join(inventoryProblems(t, ctx, database.Pool, root), "\n")
	for _, want := range []string{"openDatabase: api.RepairPlantedTitles", "openDatabase: repair", "startStoreLoops: api.RunPlantedFill", "startStoreLoops: api.RepairPlantedKeys", "planted_owed", "planted_records"} {
		if !strings.Contains(problems, want) {
			t.Errorf("the inventory does not name %s, which no Work reads and no reason leaves out:\n%s", want, problems)
		}
	}
	for _, loop := range []string{"RunPlantedSweep", "RunPlantedJob", "RunPlantedInnerJob"} {
		if strings.Contains(problems, loop) {
			t.Errorf("the inventory names %s, a loop the server runs on duty's runner, as boot work:\n%s", loop, problems)
		}
	}
}

func inventoryProblems(t *testing.T, ctx context.Context, pool *store.Pool, root string) []string {
	t.Helper()
	var problems []string
	worksByName := map[string]Work{}
	tablesWork := map[string][]string{}
	for _, work := range Works {
		if _, dup := worksByName[work.Name]; dup {
			problems = append(problems, fmt.Sprintf("two Works are named %s", work.Name))
		}
		worksByName[work.Name] = work
		if len(work.Needs) == 0 || strings.Contains(work.Needs[0], ".") {
			problems = append(problems, fmt.Sprintf("%s: its first need must be a table, which the presence check starts with: %q", work.Name, work.Needs))
		}
		for _, table := range work.Tables {
			tablesWork[table] = append(tablesWork[table], work.Name)
		}
	}

	command := filepath.Join(root, "cmd", "dispatch")
	calls := bootCalls(t, root)
	if !slices.ContainsFunc(slices.Collect(maps.Values(calls)), func(call *bootCall) bool { return call.fill != "" }) {
		t.Fatalf("UNKNOWN: %s's boot makes no call this test reads as reaching a fill loop of %q", command, fillLoops)
	}
	for _, key := range slices.Sorted(maps.Keys(calls)) {
		call := calls[key]
		work, read := bootWorks[key]
		reason, out := bootOut[key]
		_, isWork := worksByName[work]
		switch {
		case call.fill != "" && !read:
			problems = append(problems, fmt.Sprintf("%s (%s) runs a boot fill, reaching %s, that no Work reads: name its Work in bootWorks", key, call.where(), call.fill))
		case call.fill != "" && out:
			problems = append(problems, fmt.Sprintf("%s (%s) runs a boot fill, which a Work reads and no reason leaves out (%q)", key, call.where(), reason))
		case read && out:
			problems = append(problems, fmt.Sprintf("%s (%s) is both read by %s and left out (%q)", key, call.where(), work, reason))
		case read && !isWork:
			problems = append(problems, fmt.Sprintf("%s (%s) is read by %s, which is no Work", key, call.where(), work))
		case !read && !out:
			problems = append(problems, fmt.Sprintf("%s (%s) is a call of the server's boot that writes the database, reaching %s, and that no Work reads and no reason leaves out: "+
				"name its Work in bootWorks, or why it leaves nothing owed in bootOut", key, call.where(), call.effect))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(bootWorks)) {
		if calls[key] == nil {
			problems = append(problems, fmt.Sprintf("bootWorks names %s, which %s's boot does not call as boot work", key, command))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(bootOut)) {
		if calls[key] == nil {
			problems = append(problems, fmt.Sprintf("bootOut names %s, which %s's boot does not call as boot work", key, command))
		}
	}

	for _, fill := range leasedFills(t) {
		if _, ok := tablesWork[fill.table]; !ok {
			problems = append(problems, fmt.Sprintf("%s (%s): the API runs this leased fill and no Work reads its progress table", fill.table, fill.at))
		}
	}

	schema := baseTables(t, ctx, pool)
	for _, table := range slices.Sorted(maps.Keys(schema)) {
		work, read := tablesWork[table]
		reason, out := tablesOut[table]
		switch {
		case read && out:
			problems = append(problems, fmt.Sprintf("%s is both read by %v and left out (%q)", table, work, reason))
		case !read && !out:
			problems = append(problems, fmt.Sprintf("%s is a base table that no Work reads and no reason leaves out: add it to a Work's Tables, or why it holds no boot work to tablesOut", table))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(tablesOut)) {
		if !schema[table] {
			problems = append(problems, fmt.Sprintf("tablesOut names %s, which is no base table of the schema", table))
		}
	}
	for _, work := range Works {
		for _, table := range work.Tables {
			if !schema[table] {
				problems = append(problems, fmt.Sprintf("%s reads %s, which is no base table of the schema", work.Name, table))
			}
		}
		present, err := work.Present(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if !present {
			problems = append(problems, fmt.Sprintf("%s needs %q, which the migrated schema does not all hold: it reads nothing owed on this build", work.Name, work.Needs))
		}
	}

	reasons := maps.Clone(tablesOut)
	maps.Copy(reasons, bootOut)
	for _, name := range slices.Sorted(maps.Keys(reasons)) {
		reason := reasons[name]
		if strings.TrimSpace(reason) == "" {
			problems = append(problems, fmt.Sprintf("%s is left out with an empty reason", name))
			continue
		}
		cited := codeCited.FindAllString(reason, -1)
		if len(cited) == 0 {
			problems = append(problems, fmt.Sprintf("%s is left out with a reason that cites no file of the module: %q", name, reason))
		}
		for _, path := range cited {
			if _, err := os.Stat(filepath.Join(moduleRoot, path)); err != nil {
				problems = append(problems, fmt.Sprintf("%s is left out with a reason that cites %s, which the module does not hold", name, path))
			}
		}
	}
	return problems
}

var codeCited = regexp.MustCompile(`(?:cmd|internal)/[a-z0-9_/]+\.(?:go|up\.sql)`)

type bootCall struct {
	at           []string
	effect, fill string
}

func (c *bootCall) where() string {
	return strings.Join(c.at, ", ")
}

func bootCalls(t *testing.T, root string) map[string]*bootCall {
	t.Helper()
	program, err := gosource.LoadProgram(root, envoyModule, filepath.Join(root, "cmd", "dispatch"))
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	found, err := program.Calls(serverBoot, databaseWrites(writingFunctions(t)), slices.Concat(fillLoops, loopRunners))
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	inJob := jobLines(t, filepath.Join(root, "cmd", "dispatch"))
	calls := map[string]*bootCall{}
	for _, c := range found {
		var fill, loop string
		for _, target := range fillLoops {
			fill = cmp.Or(fill, c.Reaches[target])
		}
		for _, target := range loopRunners {
			loop = cmp.Or(loop, c.Reaches[target])
		}
		if fill == "" && (c.Effect == "" || loop != "" && (c.Started || inJob[c.At])) {
			continue
		}
		call := calls[c.Key]
		if call == nil {
			call = &bootCall{}
			calls[c.Key] = call
		}
		call.at = append(call.at, c.At)
		call.effect, call.fill = cmp.Or(call.effect, c.Effect), cmp.Or(call.fill, fill)
	}
	return calls
}

// jobLines answers the lines of the boot's package, as a gosource.Call's At names them, that run in
// a goroutine the job runner starts: those of each function literal a jobStarters method takes, and
// of each function of the package such a line calls.
func jobLines(t *testing.T, command string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, command, gosource.BuildSelected)
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	called := func(call *ast.CallExpr) string {
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			return fun.Name
		case *ast.SelectorExpr:
			return fun.Sel.Name
		}
		return ""
	}
	bodies := map[string][]ast.Node{}
	var started []ast.Node
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				bodies[fn.Name.Name] = append(bodies[fn.Name.Name], fn.Body)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && slices.Contains(jobStarters, called(call)) {
				for _, arg := range call.Args {
					if job, ok := arg.(*ast.FuncLit); ok {
						started = append(started, job.Body)
					}
				}
			}
			return true
		})
	}
	lines, walked := map[string]bool{}, map[ast.Node]bool{}
	for len(started) > 0 {
		body := started[0]
		started = started[1:]
		if walked[body] {
			continue
		}
		walked[body] = true
		ast.Inspect(body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				at := fset.Position(call.Pos())
				lines["cmd/dispatch/"+filepath.Base(at.Filename)+":"+strconv.Itoa(at.Line)] = true
				started = append(started, bodies[called(call)]...)
			}
			return true
		})
	}
	return lines
}

type leasedFill struct{ table, at string }

func leasedFills(t *testing.T) []leasedFill {
	t.Helper()
	fset := token.NewFileSet()
	var fills []leasedFill
	apiFiles, err := gosource.ParseDir(fset, apiDir, gosource.BuildSelected)
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	for _, file := range apiFiles {
		for _, decl := range file.Decls {
			var locals map[string]ast.Expr
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				locals = localValues(fn.Body)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				fun, ok := call.Fun.(*ast.Ident)
				if !ok || fun.Name != "runLeasedFill" || len(call.Args) == 0 {
					return true
				}
				at := fset.Position(call.Pos()).String()
				last := call.Args[len(call.Args)-1]
				if local, ok := last.(*ast.Ident); ok {
					last = locals[local.Name]
				}
				table, ok := compositeString(last, "table")
				if !ok {
					t.Fatalf("UNKNOWN: %s: a runLeasedFill call whose fillLoop table this test cannot read", at)
				}
				fills = append(fills, leasedFill{table, at})
				return true
			})
		}
	}
	if len(fills) == 0 {
		t.Fatalf("UNKNOWN: %s holds no runLeasedFill call, so its fills were not read", apiDir)
	}
	return fills
}

func localValues(body *ast.BlockStmt) map[string]ast.Expr {
	values := map[string]ast.Expr{}
	assigned := map[string]int{}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if name, ok := lhs.(*ast.Ident); ok {
					assigned[name.Name]++
					if len(node.Rhs) == len(node.Lhs) {
						values[name.Name] = node.Rhs[i]
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				assigned[name.Name]++
				if i < len(node.Values) {
					values[name.Name] = node.Values[i]
				}
			}
		}
		return true
	})
	for name, n := range assigned {
		if n > 1 {
			delete(values, name)
		}
	}
	return values
}

func compositeString(expr ast.Expr, key string) (string, bool) {
	literal, ok := expr.(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if name, ok := pair.Key.(*ast.Ident); !ok || name.Name != key {
			continue
		}
		value, ok := pair.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(value.Value)
		return text, err == nil
	}
	return "", false
}

func baseTables(t *testing.T, ctx context.Context, pool *store.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, `select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition`)
	if err != nil {
		t.Fatalf("UNKNOWN: list the tables of public: %v", err)
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

var (
	functionStatement = regexp.MustCompile(`(?i)\b(create(?:\s+or\s+replace)?\s+function|drop\s+function(?:\s+if\s+exists)?)\s+(?:public\.)?([a-z_][a-z0-9_]*)`)
	dollarQuote       = regexp.MustCompile(`\$[a-z_]*\$`)
	readOnlyFunction  = regexp.MustCompile(`(?i)\b(stable|immutable)\b`)
	dynamicStatement  = regexp.MustCompile(`(?i)\bexecute\b`)
	sqlComment        = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
	sqlWrite          = regexp.MustCompile(`(?i)\binsert\s+into\b|\bupdate\s+(?:only\s+)?[a-z_."]+\s+(?:as\s+)?(?:[a-z_]+\s+)?set\b|\bdelete\s+from\b|\bmerge\s+into\b|(?:^|;)\s*(?:create|drop|alter|truncate|refresh|reindex|vacuum|cluster|comment|grant|revoke|copy)\b`)
	sqlCall           = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\s*\(`)
)

type sqlFunction struct {
	readOnly, opaque bool
	body             string
}

func writingFunctions(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(storeDir, "migrations", "*.up.sql"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("UNKNOWN: %s holds no migration to read the SQL functions of (%v)", storeDir, err)
	}
	slices.Sort(paths)
	functions := map[string]sqlFunction{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("UNKNOWN: %v", err)
		}
		text := sqlComment.ReplaceAllString(string(data), " ")
		for _, match := range functionStatement.FindAllStringSubmatchIndex(text, -1) {
			name := strings.ToLower(text[match[4]:match[5]])
			if strings.HasPrefix(strings.ToLower(text[match[2]:match[3]]), "drop") {
				delete(functions, name)
				continue
			}
			rest := text[match[1]:]
			open := dollarQuote.FindStringIndex(rest)
			if open == nil {
				functions[name] = sqlFunction{opaque: true}
				continue
			}
			declaration := rest[:open[0]]
			tag := rest[open[0]:open[1]]
			end := strings.Index(rest[open[1]:], tag)
			if end < 0 {
				functions[name] = sqlFunction{opaque: true}
				continue
			}
			body := rest[open[1] : open[1]+end]
			after := rest[open[1]+end+len(tag):]
			if stop := strings.Index(after, ";"); stop >= 0 {
				declaration += " " + after[:stop]
			}
			functions[name] = sqlFunction{readOnly: readOnlyFunction.MatchString(declaration), body: body}
		}
	}
	writes := map[string]bool{}
	for name, function := range functions {
		if !function.readOnly && (function.opaque || sqlWrite.MatchString(function.body) || dynamicStatement.MatchString(function.body)) {
			writes[name] = true
		}
	}
	for grown := true; grown; {
		grown = false
		for name, function := range functions {
			if writes[name] || function.readOnly {
				continue
			}
			for _, called := range sqlCall.FindAllStringSubmatch(function.body, -1) {
				if writes[strings.ToLower(called[1])] {
					writes[name], grown = true, true
					break
				}
			}
		}
	}
	return writes
}

func databaseWrites(writing map[string]bool) gosource.Statements {
	return gosource.Statements{
		Slots:  map[string]int{"Exec": 1, "Query": 1, "QueryRow": 1, "Queue": 0},
		Always: []string{"CopyFrom"},
		Judge: func(text string) bool {
			text = sqlComment.ReplaceAllString(text, " ")
			if sqlWrite.MatchString(text) {
				return true
			}
			for _, called := range sqlCall.FindAllStringSubmatch(text, -1) {
				if writing[strings.ToLower(called[1])] {
					return true
				}
			}
			return false
		},
	}
}
