package main

// loadgen background counts the owed work of each background loop of Dispatch that R20 of
// dispatch://INFRA-7159 covers, from the copy's database and its NATS, at each point of the
// pre-window phase that cluster.sh replay-mix --background-multiple runs: before it (-phase
// before, its step 0), after its step 1 drained each loop it feeds (-phase drain), with the worker
// stopped before its writes (-phase held, its step 2), and at the window's start and end (-phase
// start, end), which judge-input carries into the report's Background work section. At the start,
// given the step 0 and step 2 counts, it first raises each re-mark loop.
//
// backgroundLoops and backgroundOutLoops are the inventory of the loops the server starts, each in
// one class (backgroundClass); background_inventory_test.go derives the loops from the server's
// code and fails on one the inventory does not class. A covered loop's owed work is work stored
// for it (rows, the events past a cursor, a consumer's messages, a bucket's keys) that writes,
// requests or published messages add, so it grows with the copy's data or the load. A re-mark
// loop's raise marks done work owed again, by M × max(B, R) − R units to M × max(B, R), where
// doing the work again repeats no side effect. The phase's step 1 drains each phase loop and its
// step 3 feeds it with writes at the multiple, with the worker stopped; loadgen background only
// counts it. A loop whose ratio is not gated is drained and fed the same way, and its class says
// why no run shows it at the multiple. A loop out of R20 says why, with the code it rests on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/natsconn"
)

// The phases of a run loadgen background counts at.
const (
	backgroundPhaseBefore = "before"
	backgroundPhaseHeld   = "held"
	backgroundPhaseStart  = "start"
	backgroundPhaseEnd    = "end"
)

// The files loadgen background writes at each phase.
const (
	backgroundBeforeFile = "background-before.json"
	backgroundStartFile  = "background-start.json"
	backgroundEndFile    = "background-end.json"
)

// backgroundNATSWait bounds each read of the copy's NATS.
const backgroundNATSWait = 30 * time.Second

// backgroundFile is one phase's file: the phase it was counted at, the multiple the run asked for,
// when it was counted, each counted loop's owed work then, each loop out of R20 that is not
// counted, with its reason, and the embedding queue's pending and embedded rows then; at the
// start, also those rows before the raise (the pre-window phase's step 5), in step 0's file its
// setup wait on the work the copy or the setup left owed, and in step 1's file each phase loop's
// drain.
type backgroundFile struct {
	Phase            string               `json:"phase"`
	Multiple         float64              `json:"multiple"`
	At               time.Time            `json:"at"`
	Loops            []backgroundLoop     `json:"loops"`
	Out              []backgroundOut      `json:"out,omitempty"`
	Embedding        *backgroundEmbedding `json:"embedding,omitempty"`
	EmbeddingAtRaise *backgroundEmbedding `json:"embedding_at_raise,omitempty"`
	Setup            *backgroundSetup     `json:"setup,omitempty"`
	Drained          []backgroundDrained  `json:"drained,omitempty"`
}

// backgroundLoop is one loop's owed work in units of unit, and how what the count reads was made:
// what a raise did, what raises it apart from loadgen background, or why it is out of R20.
// Unmeasured says why a loop was not counted, in which case Owed is no count.
type backgroundLoop struct {
	Loop       string `json:"loop"`
	Owed       int64  `json:"owed"`
	Unit       string `json:"unit"`
	Class      string `json:"class,omitempty"`
	How        string `json:"how"`
	Unmeasured string `json:"unmeasured,omitempty"`
}

// backgroundOut is a loop out of R20 that loadgen background does not count, and why.
type backgroundOut struct {
	Loop   string `json:"loop"`
	Reason string `json:"reason"`
}

// backgroundClass is a loop's class in R20's inventory.
type backgroundClass int

const (
	// classReMark is covered, raised by loadgen background marking done work owed again (raise).
	classReMark backgroundClass = iota + 1
	// classPhase is covered, drained by the pre-window phase's step 1 and fed by its step 3.
	classPhase
	// classUngated is covered and drained and fed as a phase loop is, with its ratio not gated:
	// what it owes at a start does not grow with the multiple, for the reason its why gives, so no
	// run shows R20's "at a chosen multiple of today's" for it.
	classUngated
	// classOut is out of R20, for the reason its why gives, with the code it rests on.
	classOut
)

// String is the class as the files and the report name it.
func (c backgroundClass) String() string {
	switch c {
	case classReMark:
		return "covered, re-marked"
	case classPhase:
		return "covered, by the pre-window phase"
	case classUngated:
		return "covered, ratio not gated"
	case classOut:
		return "out of R20"
	}
	return ""
}

// covered is whether R20 covers a loop of the class.
func (c backgroundClass) covered() bool {
	return c == classReMark || c == classPhase || c == classUngated
}

// drained is whether the pre-window phase drains and feeds a loop of the class.
func (c backgroundClass) drained() bool { return c == classPhase || c == classUngated }

// backgroundLoopDef is one counted loop: its name, the unit of its owed work, where its count
// reads (tables of the database and count, durable consumers of bus.Stream, or keys of a bucket),
// its class and why: for a phase loop what drains and feeds it, for one whose ratio is not gated
// and one out of R20 the reason. A re-mark loop's raise marks its done work owed again.
// uncounted names each part of its owed work the count leaves out, with why: a part the phase
// neither drains nor feeds would break the multiple. unmeasuredWhen answers true in a state whose
// owed work count does not measure, and unmeasuredWhy says why.
type backgroundLoopDef struct {
	name, unit     string
	tables         []string
	count          string
	consumers      []string
	keys           *backgroundKeys
	class          backgroundClass
	why            string
	raise          func(ctx context.Context, tx pgx.Tx, extra int64) (raised int64, how string, err error)
	uncounted      string
	unmeasuredWhen string
	unmeasuredWhy  string
}

// backgroundKeys are the keys of bucket that match any of filters, each a key's last value that is
// no delete; with owes, only those whose value owes the loop work at the count's time, which what
// names. A loop whose count reads the values (owes) is unmeasured where the bucket cannot be read.
type backgroundKeys struct {
	bucket  string
	filters []string
	owes    func(key string, value []byte, now time.Time) bool
	what    string
}

// backgroundLoops are the loops loadgen background counts, in the order the files list them.
var backgroundLoops = []backgroundLoopDef{
	{
		name: "embedding queue", unit: "embeddings", tables: []string{"embeddings"},
		// embedqueue's pending rows, as its scan and nextPendingDue read them.
		count: `select count(*) from embeddings where embedded_hash is distinct from content_hash and not dead`,
		class: classReMark, raise: raiseEmbeddings,
	},
	{
		name: "keyword fill", unit: "events", tables: []string{"events", "search_text_versions", "search_text_versions_fill", "search_text_versions_spec"},
		// textversions' fill reads every event above its cursor.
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
		// refs' drift: a document's mention whose excerpt_version is null, a retired document's
		// apart, which the reconciliation never lists.
		count: `select count(*) from refs r where r.from_kind = 'artifact' and r.excerpt_version is null
			and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)`,
		class: classReMark, raise: raiseReferenceExcerpts,
	},
	{
		name: "check states settler", unit: "issues", tables: []string{"check_states_owed", "check_state_sets"},
		count: `select count(distinct issue_key) from check_states_owed`,
		class: classReMark, raise: raiseCheckStates,
	},
	{
		name: "suggestion outcome sweep", unit: "events", tables: []string{"events", "suggestion_outcome_cursor"},
		count: `select count(*) from events where id > coalesce((select event_id from suggestion_outcome_cursor), 0)`,
		class: classReMark, raise: raiseSuggestionSweep,
		// The copy keeps the cursor row with a null cursor, which only a serving process's first pass
		// sets; the pre-window phase reads B once Dispatch serves the copy.
		unmeasuredWhen: `select coalesce((select event_id is null from suggestion_outcome_cursor), true)`,
		unmeasuredWhy: "its cursor is null, so its next pass judges every pending suggestion once against all its events and then " +
			"sets the cursor to the newest event (internal/dispatch/api/suggestion_outcomes.go:316-361): no count of events past a cursor measures that",
	},
	{
		name: "outbox publisher", unit: "events", tables: []string{"events"},
		// outbox's owed events, as readOldestUnsentSQL reads them.
		count: `select count(*) from events where published_at is null and (payload ->> 'pending') is distinct from 'true'`,
		class: classPhase, why: "step 1 waits for the outbox to publish every event; step 3's logged writes append events " +
			"(events.Broker.QueueAppendWithLogins), and marking a published event unpublished would send it again",
	},
	{
		name: "compaction sweep", unit: "documents", tables: []string{"doc_compaction_owed"},
		count: `select count(*) from doc_compaction_owed`,
		class: classPhase, why: "step 1 reads each live owed document once, which queues its room on the reading process " +
			"(docs/persistence.go:107-110), and counts apart one deleted or with no document row, and one whose read answers 410 " +
			"or 404 in a project the reader does not see, which only the hourly sweep compacts; step 3's edits owe each edited " +
			"document a compaction (docs/append_writes.go:315-318), and step 4's stop of every api and rooms pod leaves each pod's " +
			"queued rooms owed",
	},
	{
		name: "edit notices", unit: "notices", tables: []string{"document_edit_notices"},
		count: `select count(*) from document_edit_notices`,
		class: classPhase, why: "step 1 waits for every due notice to go; step 3's versions that credit a person owe their " +
			"document a notice (docs/edit_notices.go:79-110), and a notice made again would message its followers of no edit",
	},
	{
		name: "settlement resumption", unit: "documents", tables: []string{"doc_settlements_pending"},
		count: `select count(*) from doc_settlements_pending`,
		class: classUngated, why: "a pod's graceful stop settles each document it holds within its drain (docs.ShutdownDrainBudget, " +
			"internal/dispatch/docs/service.go:1518-1529), so what the resumption owes at a start is what that drain could not finish, " +
			"near 0 and not M times anything: the report gives its count in both runs with this reason, and no run of c-copy-background " +
			"shows R20's \"at a chosen multiple of today's\" for it. Step 1 drains it as a phase loop, and step 3's edits owe their " +
			"documents settlements (internal/dispatch/docs/pending_authors.go:589-613)",
	},
	{
		name: "term statistics refresh", unit: "queued changes", tables: []string{"search_term_queue"},
		count: `select count(*) from search_term_queue`,
		class: classPhase, why: "step 1 waits for a refresh to take every queued change; step 3's writes to searched text queue " +
			"changes through the server's triggers, and a change queued again would take its old text out twice",
	},
	{
		name: "Legion facts", unit: "events", tables: []string{"events", "issue_facts_cursor"},
		// legionfacts' events feed reads every event above its cursor.
		count: `select count(*) from events where id > coalesce((select position from issue_facts_cursor where name = 'events'), 0)`,
		class: classPhase, why: "step 1 waits for the consumer to read to the newest event; step 3's writes append the events " +
			"it reads; no test shows that a second read of its events repeats nothing, so it is not re-marked",
	},
	{
		name: "deploy fan-out", unit: "deploys", tables: []string{"deploys"},
		count: `select count(*) from deploys where fanned_out_at is null`,
		class: classPhase, why: "step 1 waits for every recorded deploy to fan out; step 3's deploy runs record deploys, and " +
			"a deploy marked owed again would append its deploy.recorded events to each issue again (delivery/deploy_fan_out.go)",
	},
	{
		name: "merge-group cancel", unit: "events", tables: []string{"merge_group_cancel_events"},
		count: `select count(*) from merge_group_cancel_events where decided_at is null`,
		class: classPhase, why: "step 1 waits for every open event to be decided; step 3's merge_group deliveries from the webhook " +
			"sender (loadgen webhooks) open them in each repository the copy's DISPATCH_MERGE_GROUP_CANCELS names " +
			"(mergewindow/cancel's RecordEvent), and an event opened again would call GitHub's cancel again",
	},
	{
		name: "merge window reconcile", unit: "owed reads", tables: []string{"pull_request_link_reads", "pull_request_window_facts"},
		count: `select (select count(*) from pull_request_link_reads where due_at < 'infinity')
			+ (select count(*) from pull_request_window_facts where queue_request is not null)
			+ (select count(*) from pull_request_window_facts where approval_check_asked_at is not null)`,
		class: classPhase, why: "step 1 waits for the reconcile to read them; step 3's issue writes that change a pull request's " +
			"link owe a read (pull_request_link_reads), and its queue moves and check settlements owe queue " +
			"and approval check reads (delivery/window_reconcile.go's Refresh)",
	},
	{
		name: "merge window", unit: "changes and events", tables: []string{"merge_window_dispatch_changes", "merge_window_events"},
		count: `select (select count(*) from merge_window_dispatch_changes)
			+ (select count(*) from merge_window_events where decided_at is null)`,
		class: classPhase, why: "step 1 waits for the evaluator to journal and decide them; step 3's issue writes add Dispatch " +
			"changes through their trigger, and GitHub's events add journal rows (mergewindow/decisions.go); " +
			"a row undecided again would post its verdict again",
	},
	{
		name: "search coverage counts", unit: "delta rows", tables: []string{"search_coverage_deltas"},
		count: `select count(*) from search_coverage_deltas`,
		class: classPhase, why: "step 1 waits for a fold to take every delta row; step 3's writes to counted tables add delta " +
			"rows through their triggers (embedqueue/counts.go), which no fold can give back",
	},
	{
		name: "kept backlink counts", unit: "marked asks and pending changes", tables: []string{"backlink_marks", "backlink_pending"},
		// refs.KeptCounts' marks, by ask as its recount reads them, and its pending changes.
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
	},
	{
		name: "delivery intakes", unit: "messages", consumers: []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable},
		class: classPhase, why: "step 1 waits for both consumers to hold no message; step 3's webhook sender (loadgen webhooks), " +
			"through the listener, and the merges driver publish GitHub's notifications at the multiple while the worker is " +
			"stopped, and a message acknowledged cannot be owed again",
	},
	{
		name: "Legion state intake", unit: "messages", consumers: []string{bus.DispatchLegionStateDurable},
		class: classPhase, why: "step 1 waits for its consumer to hold no message; Legion's daemons publish its events " +
			"(notifications.legion.*.state), and the copy runs none, so step 3 feeds it nothing",
	},
	{
		name: "CI verify", unit: "requests", keys: &backgroundKeys{bucket: bus.CIStateBucket, filters: []string{"verify.*.*.*.*", "read.*.*.*.*"}},
		class: classPhase, why: "step 1 waits for every verify and read request to be answered; step 3's CI deliveries from the " +
			"webhook sender (loadgen webhooks) make the listener write requests (internal/cistore's verify and read requests), " +
			"and an answered request is deleted",
	},
	{
		name: "merge-state reader", unit: "records",
		keys: &backgroundKeys{bucket: bus.MergeStateBucket, filters: []string{mergestate.AllKeys}, owes: mergeStateReadDue,
			what: "records whose read is due (mergestate.Record.Due)"},
		class: classPhase, why: "step 1 waits for the reader to read every record whose read is due; step 3's push and " +
			"pull_request deliveries from the webhook sender (loadgen webhooks) reach the pull requests loadgen pr-subscribers " +
			"subscribes at the multiple, and the listener owes each a read (mergestate.Listener.Observe); a read answered " +
			"owes nothing until another delivery owes one",
	},
	{
		name: "refs forms reconciliation", unit: "texts",
		tables: []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_store_forms_owed", "refs_result_forms_owed"},
		count: `select (select count(*) from refs_forms_owed) + (select count(*) from refs_decisions_forms_owed)
			+ (select count(*) from refs_decisions_forms_seed_owed) + (select count(*) from refs_store_forms_owed)
			+ (select count(*) from refs_result_forms_owed)`,
		class: classOut, why: "only an older build's index writes these queues, of texts it indexed without the forms this build " +
			"reads (cmd/dispatch/startup_store_loops.go:231-241); the copy's load adds none, and the copy runs no older build",
	},
}

// backgroundOutLoops are the loops out of R20 that hold no owed work loadgen background counts.
var backgroundOutLoops = []backgroundOut{
	{"pprof", "this process's profiling listener (cmd/dispatch/pprof.go:76-86); it owes no stored work"},
	{"HTTP server", "this process's listener (cmd/dispatch/shutdown.go:158-166): its work is the window's own requests, which the replay sends at its rate multiple"},
	{"shutdown", "runs once while the process stops: the NATS close, the HTTP drain and the pool's close (cmd/dispatch/shutdown.go:41-45,246-252,333-337)"},
	{"/healthz file store probe", "runs inside one /healthz request, which waits for it (cmd/dispatch/startup_healthz.go:307-317)"},
	{"listener hub", "this process's one LISTEN connection, which wakes its loops (cmd/dispatch/startup_store_loops.go:166-167); it owes no stored work"},
	{"room sync", "catches this process's open rooms up from stored updates at another process's announce, in memory (cmd/dispatch/startup_store_loops.go:156-165); no owed work stands"},
	{"schema installer", "reads the stored block schema again at each supertag write's announce (cmd/dispatch/startup_store_loops.go:32-52), one read however many announces; no owed work stands"},
	{"schema admission", "checks this process's open document sockets against the live processes' schema numbers (cmd/dispatch/startup_store_loops.go:168-174); per-process state"},
	{"startup announcer", "announces this process's build once the registry admits it (cmd/dispatch/registry.go:69-72); per-process"},
	{"registry prune", "deletes the registry rows of processes that died without deregistering (internal/dispatch/processes/processes.go:826-833): a process's death owes it work, not the data or the load"},
	{"NATS stream presence", "follows this process's NATS connection and the stream it reads (cmd/dispatch/startup_message_bus.go:43-51); per-process state"},
	{"GitHub call receipts", "streams this process's GitHub call receipts (cmd/dispatch/startup_services.go:153-159); per-process state"},
	{"commit stamps", "carries each commit's stamp to this process's live deliveries, in memory (cmd/dispatch/startup_services.go:230-247); per-process state"},
	{"GitHub reads copy", "this process's copy of the GitHub read attempts, loaded again at each record (cmd/dispatch/startup_github_loops.go:41-58); per-process state"},
	{"GitHub snippet evictions", "drops this process's hot copies of a repository's snippets when its invalidation generation moves (internal/dispatch/api/server.go:955-959); per-process memory"},
	{"sign-in discovery", "a boot pass with retries that reads the sign-in issuer's discovery (cmd/dispatch/startup_services.go:37-40)"},
	{"service token discovery", "a boot pass with retries that reads the service token issuers (cmd/dispatch/startup_service_tokens.go:5-9)"},
	{"ClickHouse migrations", "applies the event store's ClickHouse migrations once, where ClickHouse is configured, retrying until they apply (cmd/dispatch/startup_late_background.go:69-78)"},
	{"search index build", "builds the search indexes the boot did not build and stops once every one is built (cmd/dispatch/startup_store_loops.go:108-112)"},
	{"index retirement", "drops the indexes the release retires once the process serves, trying again each minute until none stands, and then stops (cmd/dispatch/startup_store_loops.go:113-119, internal/dispatch/api/index_retirement.go:20-33): only a release that retires an index owes it work"},
	{"meaning vector index build", "builds each project's meaning vector partition and indexes once (internal/dispatch/api/meaning_vectors_indexes.go:13-34): only a new project owes it a build"},
	{"embedding project-key fill", "a boot fill that stops once its progress row says done; both embedding writes set the key from then on (cmd/dispatch/startup_store_loops.go:53-78)"},
	{"meaning vectors fill", "a boot fill that stops once its progress row says done (cmd/dispatch/startup_store_loops.go:79-82)"},
	{"search items fill", "a boot fill of the items stored before the triggers, which stops once its record says done (cmd/dispatch/startup_store_loops.go:100-107); the worker drains what writes queue"},
	{"priority members fill", "a boot fill of the rows written before the triggers, which stops once priority_members_fill.done reads true (cmd/dispatch/startup_store_loops.go:120-127)"},
	{"issue_resolved fill", "a boot fill of the issues stored before the triggers (cmd/dispatch/startup_store_loops.go:128-134)"},
	{"priority members fields fill", "a boot fill with a progress row of its own (cmd/dispatch/startup_store_loops.go:135-141)"},
	{"priority members order fill", "a boot fill with a progress row of its own (cmd/dispatch/startup_store_loops.go:142-147)"},
	{"display tree fill", "fills the texts stored before display trees, or before a deploy raised pmdoc.DisplayTreeVersion (cmd/dispatch/startup_store_loops.go:201-212); a write of this build stores its tree"},
	{"task progress reconciliation", "a boot pass over the counts an earlier build wrote, which then rests until the process ends (cmd/dispatch/startup_store_loops.go:179-190)"},
	{"block index reconciliation", "indexes what no block-aware write indexed: migration 0121's documents, an older build's versions and rebuild-refs' marks (cmd/dispatch/startup_store_loops.go:225-230); this build's version write indexes in its own transaction (migration 0122)"},
	{"decision step", "the backfill of rows the release before wrote and the catch-up of another build's writes (cmd/dispatch/startup_store_loops.go:242-250); this build's writes owe it nothing"},
	{"issue ask repair", "withdraws or restores the asks a process older than the withdrawal leaves (cmd/dispatch/startup_store_loops.go:251-254)"},
	{"HNSW freeze", "freezes a vector table's heap when its transaction age passes the threshold at the hourly check (internal/dispatch/hnswfreeze/freeze.go:25-63); no write owes it an item"},
	{"merge window journal prune", "deletes journal rows 30 days old and Dispatch changes a day old (internal/dispatch/mergewindow/decisions.go:21-25,185-191): a row is owed only that long after its write, past any window"},
	{"merge bot", "steps on the evaluations the evaluator hands this process, held in memory per repository and capped (internal/dispatch/mergebot/bot.go:270-292); no owed work is stored"},
	{"CI reconcile", "a leased pass each interval over GitHub's CI of the open heads (cmd/dispatch/startup_github_loops.go:93-98); no owed work stands between passes, and the copy's heads set each pass's work"},
	{"webhook redelivery sweep", "asks GitHub to redeliver the App webhook's failed deliveries each interval (cmd/dispatch/startup_github_loops.go:60-73); GitHub's list of failures owes it work, not the data or the load"},
	{"architecture import", "a leased pass over the enabled architecture sources, and an import at a push (cmd/dispatch/startup_github_loops.go:208-213); no owed work stands between passes"},
	{"delivery reconcile", "a leased pass every 5 minutes over GitHub's pull requests (cmd/dispatch/startup_delivery.go:35-49); no owed work stands between passes"},
	{"GitHub rate reading", "reads each App installation's rate counters every 10 minutes (cmd/dispatch/startup_github_loops.go:215-224), a fixed count of reads"},
}

func runBackground(args []string) error {
	fs := newCommandFlagSet("background", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	natsURL := fs.String("nats", "", "the copy's NATS URL, whose consumers and CI bucket hold the NATS loops' owed work; without it those loops are written unmeasured, with no count")
	phase := fs.String("phase", "", "before (the pre-window phase's step 0), drain (its step 1), held (its step 2), start (the window's start, which raises each re-mark loop first) or end (the window's end) (required)")
	multiple := fs.Float64("multiple", 1, "the run's multiple M, at least 1; -phase start raises each re-mark loop by M × max(B, R) − R, and every phase records it")
	beforePath := fs.String("before", "", "with -phase start: the -phase before file, which holds each loop's count B")
	heldPath := fs.String("held", "", "with -phase start: the -phase held file, which holds each loop's count R")
	embedPending := fs.Int64("embed-pending", 0, "with -phase before: first wait until the embedding queue holds at most this many pending rows, above -embed-floor, the stated backlog B is read at")
	embedFloor := fs.Int64("embed-floor", 1000, "with -embed-pending: the fewest pending rows the queue may hold when B is read; fewer stops the count, naming the embedding queue")
	embedWait := fs.Duration("embed-wait", 30*time.Minute, "with -embed-pending: the most it waits for the queue to come down to its target")
	dispatchURL := fs.String("url", "", "with -phase drain, and with -phase before for its setup wait: the copy's Dispatch, through which each live document the compaction sweep owes is read")
	var token, tokenFile string
	fs.StringVar(&tokenFile, "token-file", "", "with -url: file holding the copy's Dispatch agent token, with which each owed document is read and each of their projects asked whether it sees it")
	apiPods := fs.Int("api-pods", 0, "with -phase before -url: how many api pods take the setup wait's reads, which the file records beside each loop's rate")
	out := fs.String("out", "", "where the file is written, <step>/background-<phase>.json (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen background -phase before|drain|held|start|end [-multiple <m>] [-embed-pending <n>] [-url <dispatch> -token-file <path> [-api-pods <n>]] [-before <file> -held <file>] (-pg <postgres url> | -pg-file <path>) [-nats <url>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Counts the owed work of each background loop R20 covers, from the copy's database and NATS, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"phase","multiple","at","loops":[{"loop","owed","unit","how","unmeasured"}],"out":[{"loop","reason"}],"embedding":{"pending","embedded"},"embedding_at_raise"}. With -phase start,`)
		_, _ = fmt.Fprintln(fs.Output(), "-before and -held it first raises each re-mark loop by M × max(B, R) − R, by marking done work owed")
		_, _ = fmt.Fprintln(fs.Output(), "again, and stops naming a loop whose done work is too little. It raises no other loop: how says what")
		_, _ = fmt.Fprintln(fs.Output(), "raises it, or why it is out of R20. -phase before -url first drains the work the copy or the setup left owed in")
		_, _ = fmt.Fprintln(fs.Output(), "each loop -phase drain drains, reading each live document the compaction sweep owes through Dispatch, each loop")
		_, _ = fmt.Fprintln(fs.Output(), "beginning to drain within its -phase drain bound, then within twice the time the rate of its first minute")
		_, _ = fmt.Fprintln(fs.Output(), "of draining gives its work, or that bound where it is longer, and records it as \"setup\":{\"api_pods\",")
		_, _ = fmt.Fprintln(fs.Output(), `"drained":[{"loop","unit","owed_at_start","read","read_failed","refused","owed_deleted","owed_no_row","set_apart_count",`)
		_, _ = fmt.Fprintln(fs.Output(), `"set_apart":[{"id","answer","project"}],"mark","drain_start_seconds","after_minute","rate_per_second","bound_seconds",`)
		_, _ = fmt.Fprintln(fs.Output(), `"waited_seconds","left"}]}; -phase before -embed-pending then waits for the embedding queue to come down to its`)
		_, _ = fmt.Fprintln(fs.Output(), "target. -phase drain drains each loop the pre-window phase feeds, each by the server's own path within its bound,")
		_, _ = fmt.Fprintln(fs.Output(), `and writes {"phase","multiple","at","drained":[{"loop","how","bound_seconds","waited_seconds","owed_at_start","left",`)
		_, _ = fmt.Fprintln(fs.Output(), `"read","read_failed","refused","owed_deleted","owed_no_row","set_apart_count","set_apart","mark","written_during"}]};`)
		_, _ = fmt.Fprintln(fs.Output(), "a loop that work outside the phase keeps writing to drains the rows at or below the mark it read at the start.")
		_, _ = fmt.Fprintln(fs.Output(), "Both drains of the compaction sweep count and read only its live documents: an owed document deleted, or with")
		_, _ = fmt.Fprintln(fs.Output(), "no document row, queues nothing when read, so each drain counts those apart at its start (owed_deleted,")
		_, _ = fmt.Fprintln(fs.Output(), "owed_no_row) and leaves them to the server's hourly sweep. Each drain first asks the copy's Dispatch, with the")
		_, _ = fmt.Fprintln(fs.Output(), "-token-file token, whether it sees each project of those documents ("+phaseProjectProbe+"), and stops when")
		_, _ = fmt.Fprintln(fs.Output(), "it cannot tell; a read Dispatch answers 410, or 404 for a document of a project the token does not see, sets its")
		_, _ = fmt.Fprintf(fs.Output(), "document apart too (set_apart_count, and the first %d in set_apart), counted no more by the drain; refused names\n", refusedKept)
		_, _ = fmt.Fprintf(fs.Output(), "the first %d reads Dispatch refused otherwise, a 404 in a project the token sees among them. It exits non-zero\n", refusedKept)
		_, _ = fmt.Fprintln(fs.Output(), "naming each loop that still owed work at its bound, with the reads Dispatch refused.")
		_, _ = fmt.Fprintln(fs.Output(), "Loops: "+backgroundLoopNames()+". Drained by -phase drain: "+strings.Join(phaseLoops(), ", ")+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}, credentialFile{"-token", "-token-file", tokenFile, &token}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case !backgroundPhase(*phase):
		return fmt.Errorf("-phase must be %s, %s, %s, %s or %s, not %q", backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd, *phase)
	case math.IsNaN(*multiple) || math.IsInf(*multiple, 0) || *multiple < 1:
		return fmt.Errorf("-multiple must be a number of at least 1, not %g", *multiple)
	case (*beforePath != "" || *heldPath != "") && *phase != backgroundPhaseStart:
		return fmt.Errorf("-before and -held belong to -phase %s, which raises each re-mark loop from them", backgroundPhaseStart)
	case (*beforePath == "") != (*heldPath == ""):
		return errors.New("-before and -held come together: the raise M × max(B, R) − R needs both counts")
	case *phase == backgroundPhaseStart && *multiple != 1 && *beforePath == "":
		return errors.New("-multiple above 1 at -phase start needs -before and -held: each re-mark loop is raised by M × max(B, R) − R, from its count B before the pre-window phase and R after its step 2")
	case *embedPending != 0 && *phase != backgroundPhaseBefore:
		return fmt.Errorf("-embed-pending belongs to -phase %s, the pre-window phase's step 0", backgroundPhaseBefore)
	case *embedPending < 0 || (*embedPending > 0 && *embedPending <= *embedFloor):
		return fmt.Errorf("-embed-pending %d is not above -embed-floor %d: step 0 reads B with the queue between its floor and its target, and a draining queue passes a target at its floor between two reads", *embedPending, *embedFloor)
	case (*dispatchURL != "" || token != "") && *phase != backgroundPhaseDrain && *phase != backgroundPhaseBefore:
		return fmt.Errorf("-url and -token-file belong to -phase %s and -phase %s, which read each owed document through Dispatch", backgroundPhaseDrain, backgroundPhaseBefore)
	case (*dispatchURL == "") != (token == ""):
		return errors.New("-url and -token-file come together: each owed document is read through the copy's Dispatch with its agent token")
	case *phase == backgroundPhaseDrain && *dispatchURL == "":
		return errors.New("-phase drain needs -url and -token-file: the compaction sweep's documents are each read through the copy's Dispatch")
	case *apiPods != 0 && (*phase != backgroundPhaseBefore || *dispatchURL == ""):
		return fmt.Errorf("-api-pods belongs to -phase %s -url, whose setup wait records it beside each loop's rate", backgroundPhaseBefore)
	case *apiPods < 0:
		return fmt.Errorf("-api-pods must be at least 0, not %d", *apiPods)
	case *out == "":
		return errors.New("-out is required: where the file is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	var before, held *backgroundFile
	if *beforePath != "" {
		var err error
		if before, err = readBackgroundCounts(*beforePath, "-before", backgroundPhaseBefore); err != nil {
			return err
		}
		if held, err = readBackgroundCounts(*heldPath, "-held", backgroundPhaseHeld); err != nil {
			return err
		}
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", redactPG(pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var js nats.JetStreamContext
	if *natsURL != "" {
		nc, err := nats.Connect(*natsURL, nats.Name("loadgen-background"), nats.Timeout(5*time.Second))
		if err != nil {
			return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
		}
		defer nc.Close()
		if js, err = nc.JetStream(); err != nil {
			return fmt.Errorf("jetstream: %w", err)
		}
	}
	var file backgroundFile
	var drainErr error
	switch *phase {
	case backgroundPhaseDrain:
		client := &http.Client{Timeout: time.Minute}
		file = backgroundFile{Phase: *phase, Multiple: *multiple, At: time.Now().UTC()}
		file.Drained, drainErr = drainPhaseLoops(ctx, conn, js, phaseDrains, phaseDrainPoll, httpDocumentReader(client, *dispatchURL, token), httpProjectsSeen(client, *dispatchURL, token), sleepFor)
		if file.Drained == nil {
			return drainErr
		}
	default:
		var setup *backgroundSetup
		if *dispatchURL != "" {
			client := &http.Client{Timeout: time.Minute}
			setup = &backgroundSetup{APIPods: *apiPods}
			if setup.Drained, err = drainSetupDebts(ctx, conn, js, phaseDrains, httpDocumentReader(client, *dispatchURL, token), httpProjectsSeen(client, *dispatchURL, token), phaseDrainPoll, time.Now, sleepFor); err != nil {
				return err
			}
			for _, d := range setup.Drained {
				newLogger("background").Print(d.logLine(setup.APIPods))
			}
		}
		if *embedPending > 0 {
			if _, err := waitEmbeddingPending(ctx, conn, *embedPending, *embedFloor, *embedWait, sleepFor); err != nil {
				return err
			}
		}
		if file, err = countBackground(ctx, conn, js, *phase, *multiple, before, held, time.Now); err != nil {
			return err
		}
		file.Setup = setup
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, file); err != nil {
		return err
	}
	lg := newLogger("background")
	for _, d := range file.Drained {
		lg.Print(d.logLine())
	}
	if drainErr != nil {
		return drainErr
	}
	for _, l := range file.Loops {
		if l.Unmeasured != "" {
			lg.Printf("%s: unmeasured: %s", l.Loop, l.Unmeasured)
			continue
		}
		lg.Printf("%s: %d %s owed (%s)", l.Loop, l.Owed, l.Unit, l.How)
	}
	lg.Printf("wrote %s: %d loops counted, %d drained and %d out of R20, at phase %s, multiple %g", *out, len(file.Loops), len(file.Drained), len(file.Out), *phase, *multiple)
	return nil
}

func backgroundPhase(phase string) bool {
	switch phase {
	case backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd:
		return true
	}
	return false
}

// readBackgroundCounts reads the file flag names, which -phase phase wrote.
func readBackgroundCounts(path, flag, phase string) (*backgroundFile, error) {
	f, _, err := readStepFile[backgroundFile](path, flag+" counts", "a background file", false)
	if err != nil {
		return nil, err
	}
	if f.Phase != phase {
		return nil, fmt.Errorf("%s %s holds the counts of phase %q, not %s", flag, path, f.Phase, phase)
	}
	return &f, nil
}

// backgroundLoopNames is every counted loop's name, comma separated, for the command's help.
func backgroundLoopNames() string {
	names := make([]string, len(backgroundLoops))
	for i, l := range backgroundLoops {
		names[i] = l.name
	}
	return strings.Join(names, ", ")
}

// countBackground counts every loop of backgroundLoops on conn and js at phase and, at the start
// with the counts before and held, first raises each re-mark loop by multiple × max(B, R) − R,
// each loop in a transaction of its own. A loop whose tables, consumer or bucket the copy does not
// hold is counted 0, named so. With no js, each NATS loop is unmeasured. now stamps the file at
// the counts. The file holds the embedding queue's pending and embedded rows at the counts and,
// where the start raises, before the raise.
func countBackground(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, phase string, multiple float64, before, held *backgroundFile, now func() time.Time) (backgroundFile, error) {
	missing := make([]string, len(backgroundLoops))
	for i, def := range backgroundLoops {
		for _, table := range def.tables {
			var found bool
			if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&found); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: look for table %s: %w", def.name, table, err)
			}
			if !found {
				missing[i] = "the database holds no table " + table + ", so the build it runs has no such loop"
				break
			}
		}
	}
	var atRaise *backgroundEmbedding
	queue := embeddingQueueIndex()
	if missing[queue] == "" && phase == backgroundPhaseStart && before != nil {
		var err error
		if atRaise, err = countEmbedding(ctx, conn); err != nil {
			return backgroundFile{}, err
		}
	}
	hows, err := backgroundHows(ctx, conn, phase, multiple, before, held, missing)
	if err != nil {
		return backgroundFile{}, err
	}
	file := backgroundFile{Phase: phase, Multiple: multiple, At: now().UTC(), Out: backgroundOutLoops, EmbeddingAtRaise: atRaise}
	if missing[queue] == "" {
		var err error
		if file.Embedding, err = countEmbedding(ctx, conn); err != nil {
			return backgroundFile{}, err
		}
	}
	for i, def := range backgroundLoops {
		loop := backgroundLoop{Loop: def.name, Unit: def.unit, Class: def.class.String(), How: hows[i]}
		switch {
		case missing[i] != "":
			loop.How = missing[i]
		case def.count != "":
			var unmeasured bool
			if def.unmeasuredWhen != "" {
				if err := conn.QueryRow(ctx, def.unmeasuredWhen).Scan(&unmeasured); err != nil {
					return backgroundFile{}, fmt.Errorf("%s: read whether its count measures it: %w", def.name, err)
				}
			}
			if unmeasured {
				loop.Unmeasured = def.unmeasuredWhy
				loop.How = "unmeasured: " + def.unmeasuredWhy
				break
			}
			if err := conn.QueryRow(ctx, def.count).Scan(&loop.Owed); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			}
		case js == nil:
			loop.Unmeasured = "no -nats was given, so the copy's NATS, which holds its owed work, was not read"
			loop.How = "unmeasured: " + loop.Unmeasured
		default:
			n, where, err := countNATSLoop(ctx, js, def)
			switch {
			case err != nil && def.keys != nil && def.keys.owes != nil:
				loop.Unmeasured = "the copy's NATS gave no read of bucket " + def.keys.bucket + ", whose records hold its owed work: " + err.Error()
				loop.How = "unmeasured: " + loop.Unmeasured
			case err != nil:
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			default:
				loop.Owed, loop.How = n, loop.How+"; "+where
			}
		}
		if def.uncounted != "" {
			loop.How += "; the count leaves out " + def.uncounted
		}
		file.Loops = append(file.Loops, loop)
	}
	return file, nil
}

// backgroundHows says how each loop's count at phase was made, the loops missing names skipped.
// At the start with the counts before and held, it first raises every re-mark loop by
// multiple × max(B, R) − R, all in one transaction: a raise the copy holds too little done work
// for is an error naming its loop, and no loop is raised.
func backgroundHows(ctx context.Context, conn *pgx.Conn, phase string, multiple float64, before, held *backgroundFile, missing []string) ([]string, error) {
	hows := make([]string, len(backgroundLoops))
	var tx pgx.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.Background())
		}
	}()
	for i, def := range backgroundLoops {
		switch {
		case missing[i] != "":
		case phase == backgroundPhaseBefore:
			hows[i] = "counted before the pre-window phase moved anything (its step 0)"
		case phase == backgroundPhaseHeld:
			hows[i] = "counted with the worker stopped, before the phase's writes (its step 2)"
		case phase == backgroundPhaseEnd:
			hows[i] = "counted at the window's end"
		case def.class == classOut:
			hows[i] = "out of R20, left at its count: " + def.why
		case def.class == classUngated && before == nil:
			hows[i] = "covered, ratio not gated, counted at the window's start with no pre-window phase run (-before, -held): " + def.why
		case def.class == classUngated:
			hows[i] = "covered, ratio not gated, drained and fed by the pre-window phase: " + def.why
		case def.class == classPhase && before == nil:
			hows[i] = "counted at the window's start with no pre-window phase run (-before, -held), so nothing raised it; the phase would: " + def.why
		case def.class == classPhase:
			hows[i] = "loadgen background raised none of it: the pre-window phase raised it: " + def.why
		case before == nil:
			hows[i] = "counted at the window's start with no pre-window phase run (-before, -held), so nothing raised it"
		default:
			if tx == nil {
				var err error
				if tx, err = conn.Begin(ctx); err != nil {
					return nil, fmt.Errorf("begin the raises: %w", err)
				}
			}
			how, err := raiseBackgroundLoop(ctx, tx, def, multiple, before, held)
			if err != nil {
				return nil, fmt.Errorf("%w; no loop was raised", err)
			}
			hows[i] = how
		}
	}
	if tx != nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit the raises: %w", err)
		}
		tx = nil
	}
	return hows, nil
}

// raiseBackgroundLoop raises def by multiple × max(B, R) − R, B and R its counts in before and
// held, in tx, and says what it did. A copy that holds too little done work for the raise is an
// error naming the loop.
func raiseBackgroundLoop(ctx context.Context, tx pgx.Tx, def backgroundLoopDef, multiple float64, before, held *backgroundFile) (string, error) {
	b, err := before.owed(def.name)
	if err != nil {
		return "", fmt.Errorf("-before: %w", err)
	}
	r, err := held.owed(def.name)
	if err != nil {
		return "", fmt.Errorf("-held: %w", err)
	}
	extra := int64(math.Round(multiple*float64(max(b, r)))) - r
	formula := fmt.Sprintf("M × max(B, R) − R = %g × max(%d, %d) − %d = %d", multiple, b, r, r, extra)
	if extra <= 0 {
		return "counted at the window's start: " + formula + ", so nothing was raised", nil
	}
	var owed int64
	if err := tx.QueryRow(ctx, def.count).Scan(&owed); err != nil {
		return "", fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
	}
	raised, how, err := def.raise(ctx, tx, extra)
	if err != nil {
		return "", fmt.Errorf("%s: raise its owed %s by %s: %w", def.name, def.unit, formula, err)
	}
	if raised < extra {
		return "", fmt.Errorf("%s: the raise %s needs %d done %s to mark owed again, and the copy holds %d", def.name, formula, extra, def.unit, raised)
	}
	return fmt.Sprintf("%s: from %d %s owed to %d, %s", how, owed, def.unit, owed+raised, formula), nil
}

// owed is loop's count in f.
func (f *backgroundFile) owed(loop string) (int64, error) {
	for _, l := range f.Loops {
		if l.Loop == loop && l.Unmeasured != "" {
			return 0, fmt.Errorf("the %s file holds %s unmeasured, so the raise has no count of it: %s", f.Phase, loop, l.Unmeasured)
		}
		if l.Loop == loop {
			return l.Owed, nil
		}
	}
	return 0, fmt.Errorf("the %s file holds no count of %s", f.Phase, loop)
}

// countNATSLoop counts def's owed work on js: the messages each durable consumer of bus.Stream
// holds that its intake has not acknowledged, delivered or not, or the keys of def's bucket that
// its filters match, and that owe work now where def counts by value. where says where the count
// was read and the stream's limits, which would cut the count were it to reach one. A bucket
// counted by value that is missing is an error: its loop's owed work cannot be read.
func countNATSLoop(ctx context.Context, js nats.JetStreamContext, def backgroundLoopDef) (owed int64, where string, err error) {
	read, cancel := context.WithTimeout(ctx, backgroundNATSWait)
	defer cancel()
	if def.keys != nil {
		kv, err := js.KeyValue(def.keys.bucket)
		if errors.Is(err, nats.ErrBucketNotFound) && def.keys.owes == nil {
			return 0, "the copy's NATS holds no bucket " + def.keys.bucket, nil
		}
		if err != nil {
			return 0, "", fmt.Errorf("bucket %s: %w", def.keys.bucket, err)
		}
		now := time.Now()
		for _, filter := range def.keys.filters {
			n, err := countKeys(read, kv, filter, def.keys.owes, now)
			if err != nil {
				return 0, "", fmt.Errorf("keys %s of bucket %s: %w", filter, def.keys.bucket, err)
			}
			owed += n
		}
		limits, err := streamLimits(read, js, "KV_"+def.keys.bucket)
		if err != nil {
			return 0, "", err
		}
		what := "the keys " + strings.Join(def.keys.filters, " and ")
		if def.keys.what != "" {
			what = "the " + def.keys.what
		}
		return owed, fmt.Sprintf("%s of bucket %s; %s", what, def.keys.bucket, limits), nil
	}
	limits, err := streamLimits(read, js, bus.Stream)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return 0, "the copy's NATS holds no stream " + bus.Stream + ", so no intake has bound a consumer", nil
	}
	if err != nil {
		return 0, "", err
	}
	var parts []string
	for _, durable := range def.consumers {
		info, err := js.ConsumerInfo(bus.Stream, durable, nats.Context(read))
		if errors.Is(err, nats.ErrConsumerNotFound) {
			parts = append(parts, fmt.Sprintf("the copy's NATS holds no consumer %s of %s, so no intake has bound it", durable, bus.Stream))
			continue
		}
		if err != nil {
			return 0, "", fmt.Errorf("consumer %s of %s: %w", durable, bus.Stream, err)
		}
		owed += int64(info.NumPending) + int64(info.NumAckPending)
		parts = append(parts, fmt.Sprintf("consumer %s: %d undelivered and %d unacknowledged", durable, info.NumPending, info.NumAckPending))
	}
	return owed, strings.Join(parts, "; ") + "; " + limits, nil
}

// countKeys counts the keys of kv that match filter and whose last value is no delete and, given
// owes, owes work at now.
func countKeys(ctx context.Context, kv nats.KeyValue, filter string, owes func(key string, value []byte, now time.Time) bool, now time.Time) (int64, error) {
	opts := []nats.WatchOpt{nats.IgnoreDeletes(), nats.Context(ctx)}
	if owes == nil {
		opts = append(opts, nats.MetaOnly())
	}
	w, err := kv.Watch(filter, opts...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = w.Stop() }()
	var n int64
	for {
		select {
		case entry, ok := <-w.Updates():
			if !ok {
				return 0, errors.New("the watch ended before it listed every key")
			}
			if entry == nil {
				return n, nil
			}
			if owes == nil || owes(entry.Key(), entry.Value(), now) {
				n++
			}
		case <-ctx.Done():
			return 0, fmt.Errorf("the watch did not list every key in time: %w", ctx.Err())
		}
	}
}

// mergeStateReadDue is whether the merge-state record stored at key owes Dispatch's reader work at
// now, as its pass decides (mergestate.Reader.Pass): a record it can read, as mergestate decodes
// one, of a number a query can name, whose read is due (mergestate.Record.Due). A due pull request
// owes a read of GitHub's mergeable, and a due topic the discovery of its repositories, which owes
// each one's pull request a read.
func mergeStateReadDue(key string, value []byte, now time.Time) bool {
	if !mergestate.IsKey(key) {
		return false
	}
	var r mergestate.Record
	if json.Unmarshal(value, &r) != nil || mergestate.Key(r.PullRequest) != key {
		return false
	}
	return mergestate.CheckNumbers([]string{r.Number}) == nil && r.Due(now)
}

// streamLimits is stream's messages, bytes and oldest message's age, each beside the limit the
// stream holds it to (MaxMsgs, MaxBytes, MaxAge), or none.
func streamLimits(ctx context.Context, js nats.JetStreamContext, stream string) (string, error) {
	info, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		return "", fmt.Errorf("stream info %s: %w", stream, err)
	}
	limit := func(n int64) string {
		if n <= 0 {
			return "none"
		}
		return fmt.Sprint(n)
	}
	age, maxAge := "none", "none"
	if info.State.Msgs > 0 {
		age = time.Since(info.State.FirstTime).Round(time.Second).String()
	}
	if info.Config.MaxAge > 0 {
		maxAge = info.Config.MaxAge.String()
	}
	return fmt.Sprintf("stream %s holds %d messages (limit %s), %d bytes (limit %s), the oldest %s old (limit %s)",
		stream, info.State.Msgs, limit(info.Config.MaxMsgs), info.State.Bytes, limit(info.Config.MaxBytes), age, maxAge), nil
}

// raiseEmbeddings makes up to extra embedded rows, each holding its vector, pending again: their
// embedded hash cleared and their retry state reset as a write's enqueue resets it, so the queue
// claims and embeds each again through the copy's embedder; then wakes the queue.
func raiseEmbeddings(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select kind, id from embeddings
			where embedded_hash = content_hash and not dead and embedding is not null
			order by kind, id
			limit $1
			for update skip locked
		), marked as (
			update embeddings e set embedded_hash = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
			from pick where e.kind = pick.kind and e.id = pick.id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_embeddings', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the embedded hash of %d embedded rows, which the queue embeds again", raised), nil
}

// raiseKeywordFill moves the keyword fill's cursor back over up to extra events below it, as if
// the fill had stopped there: it deletes the keyword rows of the events above the new cursor and
// the spec vector pass's marks of those rows, sets the cursor to the last event left below, and
// lowers the reach to that event's time, so the fill writes those events' rows again and no
// search reads the reach as covering them.
func raiseKeywordFill(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var cursor int64
	if err := tx.QueryRow(ctx, `select event_id from search_text_versions_fill where id = 1 for update`).Scan(&cursor); errors.Is(err, pgx.ErrNoRows) {
		return 0, "the fill has written no event yet, so every event is owed already", nil
	} else if err != nil {
		return 0, "", err
	}
	lowest, newCursor, err := eventsBelow(ctx, tx, cursor, extra)
	if err != nil || lowest == nil {
		return 0, "the fill's cursor stands below every event", err
	}
	var newAt *time.Time
	if err := tx.QueryRow(ctx, `select created_at from events where id = $1`, newCursor).Scan(&newAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}
	var rows int64
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from search_text_versions where event_id > $1 returning id, event_seq
		), marks as (
			delete from search_text_versions_spec s using gone g where s.id = g.id and s.event_seq = g.event_seq
		)
		select count(*) from gone`, newCursor).Scan(&rows); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `
		update search_text_versions_fill
		   set event_id = $1, event_at = $2::timestamptz,
		       reach = case when $2::timestamptz is null then null else least(reach, $2::timestamptz) end,
		       updated_at = now()
		 where id = 1`, newCursor, newAt); err != nil {
		return 0, "", err
	}
	var raised int64
	if err := tx.QueryRow(ctx, `select count(*) from events where id > $1 and id <= $2`, newCursor, cursor).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("moved the fill's cursor back from event %d to %d over %d events, deleting their %d keyword rows", cursor, newCursor, raised, rows), nil
}

// raiseSuggestionSweep moves the suggestion outcome sweep's cursor back over up to extra events at
// or below it, so its passes judge those events again. Each of its rules settles only a suggestion
// still pending (internal/dispatch/api/suggestion_outcomes.go), so a second read of an event
// settles nothing twice (TestASecondReadOfTheSameEventsWritesTheSameOutcomes).
func raiseSuggestionSweep(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var cursor *int64
	if err := tx.QueryRow(ctx, `select event_id from suggestion_outcome_cursor for update`).Scan(&cursor); err != nil {
		return 0, "", fmt.Errorf("read the sweep's cursor: %w", err)
	}
	if cursor == nil {
		return 0, "the sweep has judged no event yet, so its first pass judges every suggestion", nil
	}
	lowest, newCursor, err := eventsBelow(ctx, tx, *cursor, extra)
	if err != nil || lowest == nil {
		return 0, "the sweep's cursor stands below every event", err
	}
	if _, err := tx.Exec(ctx, `update suggestion_outcome_cursor set event_id = $1`, newCursor); err != nil {
		return 0, "", err
	}
	var raised int64
	if err := tx.QueryRow(ctx, `select count(*) from events where id > $1 and id <= $2`, newCursor, *cursor).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("moved the sweep's cursor back from event %d to %d over %d events, which its passes judge again", *cursor, newCursor, raised), nil
}

// eventsBelow finds where a cursor at cursor moves to stand behind up to extra events at or below
// it: lowest, the lowest of those events (nil where no event stands at or below the cursor), and
// newCursor, the event just below lowest, or 0 where none is.
func eventsBelow(ctx context.Context, tx pgx.Tx, cursor, extra int64) (lowest *int64, newCursor int64, err error) {
	if err := tx.QueryRow(ctx, `select coalesce(
			(select id from events where id <= $1 order by id desc offset $2 - 1 limit 1),
			(select min(id) from events where id <= $1))`, cursor, extra).Scan(&lowest); err != nil || lowest == nil {
		return nil, 0, err
	}
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from events where id < $1`, *lowest).Scan(&newCursor); err != nil {
		return nil, 0, err
	}
	return lowest, newCursor, nil
}

// raiseSearchItems queues up to extra stored search items that no queue row names, which the
// worker reads again from their sources and writes again.
func raiseSearchItems(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	tag, err := tx.Exec(ctx, `
		insert into search_items_queue (kind, item_id)
		select s.kind, s.id from search_items s
		where not exists (select 1 from search_items_queue q where q.kind = s.kind and q.item_id = s.id)
		order by s.kind, s.id
		limit $1`, extra)
	if err != nil {
		return 0, "", err
	}
	return tag.RowsAffected(), fmt.Sprintf("queued %d stored search items again, which the worker reads again from their sources", tag.RowsAffected()), nil
}

// raiseReferenceExcerpts clears the excerpt version of up to extra stored excerpts of documents
// that are not retired, the owe the reconciliation cuts each one again from, and wakes it.
func raiseReferenceExcerpts(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select r.from_kind, r.from_id, r.to_kind, r.to_id from refs r
			where r.from_kind = 'artifact' and r.excerpt_version is not null
			  and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)
			order by r.from_id, r.to_kind, r.to_id
			limit $1
			for update skip locked
		), marked as (
			update refs r set excerpt_version = null
			from pick p
			where r.from_kind = p.from_kind and r.from_id = p.from_id and r.to_kind = p.to_kind and r.to_id = p.to_id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_excerpts_owed', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the excerpt version of %d stored mentions, which the reconciliation cuts again", raised), nil
}

// raiseCheckStates marks up to extra issues that hold check states, and are owed no settle, owed
// one, through the server's own check_states_owe, which wakes the settler. The marks are made in a
// materialized CTE, so each call is made once whatever the count reads of it.
func raiseCheckStates(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with owed as materialized (
			select i.issue_key, check_states_owe(i.issue_key) from (
				select distinct s.issue_key from check_state_sets s
				where not exists (select 1 from check_states_owed o where o.issue_key = s.issue_key)
				order by s.issue_key
				limit $1
			) i
		)
		select count(*) from owed`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("marked %d issues that hold check states owed a settle again", raised), nil
}

// readBackgroundFile reads one of the step's background files; found is false for a step without
// it, a run that counted no background work.
func readBackgroundFile(step, name string) (*backgroundFile, error) {
	f, found, err := readStepFile[backgroundFile](filepath.Join(step, name), "background work", "a background work file", true)
	if err != nil || !found {
		return nil, err
	}
	return &f, nil
}
