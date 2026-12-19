package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// stepData is one step directory's results.
type stepData struct {
	name string
	sum  summary
	meta *metaFile
	// cgroup is the directory's cgroup.json (loadgen cgroup-merge), nil without one.
	cgroup *cgroupFile
	// failed is set when the directory holds step-failed.json, and failedKinds are its reasons'
	// kinds.
	failed      bool
	failedKinds []string
}

type tableColumn struct {
	header  string
	meaning string
}

type tableDefinition struct {
	title   string
	render  func(*markdown, []stepData, tableDefinition)
	about   string
	columns []tableColumn
}

func (t tableDefinition) heading(md *markdown) { md.line("\n## %s\n", t.title) }

func (t tableDefinition) column(name string) tableColumn {
	for _, c := range t.columns {
		if c.header == name {
			return c
		}
	}
	panic(fmt.Sprintf("table %q has no column %q", t.title, name))
}

func (t tableDefinition) header(md *markdown, omit ...string) {
	for _, name := range omit {
		t.column(name)
	}
	headers := make([]string, 0, len(t.columns))
	for _, c := range t.columns {
		if !slices.Contains(omit, c.header) {
			headers = append(headers, c.header)
		}
	}
	md.header(headers...)
}

const (
	eventsRateHeader       = "events/s target / offered / committed"
	writeErrorsHeader      = "write errors non-2xx / transport"
	arrivalDeliveryHeader  = "delivery ms from arrival p50 / p99"
	receiptsHeader         = "issue-topic receipts got / expected"
	requestRateHeader      = "req/s target / sent"
	requestOKHeader        = "req 2xx"
	requestLatencyHeader   = "req ms p50 / p99"
	busyBeforeHeader       = "box busy before / gate"
	streamConsumersHeader  = "ENVOY_NOTIFICATIONS consumers start / end (sessions registered)"
	jsConsumersHeader      = "JetStream consumers max (server-wide)"
	liveTransportHeader    = "transport"
	kindLatencySuffix      = " ms p50 / p99 (committed / offered)"
	routeHeader            = "route"
	maxLockHoldersShown    = 4
	lockHolderTextLimit    = 70
	maxUngrantedLocksShown = 4
)

var (
	requestRateFloor = percent(curveMinRequestRate)
	belowTargetMark  = "(below " + requestRateFloor + ")"
)

func stepColumn(detail string) tableColumn {
	return tableColumn{"step", "Step name from config.step, or the directory name if unset." + detail}
}

var (
	stepName       = stepColumn("")
	commitStepName = stepColumn(" events.commits_error adds " + commitsUnreadMark + ".")
)

func kindLatencyColumns() []tableColumn {
	columns := make([]tableColumn, 1, 1+len(eventKinds))
	columns[0] = commitStepName
	for _, kind := range eventKinds {
		columns = append(columns, tableColumn{
			kind + kindLatencySuffix,
			"Milliseconds from arrival to the end of 2xx write responses, then committed and offered counts (events.by_kind." + kind + ": write_ms, committed, offered). No offers show -. Unread commits show - for the committed count.",
		})
	}
	return columns
}

// tableDefinitions lists the tables in report order. Column meanings use summary.json
// paths unless they name another file.
var tableDefinitions = []tableDefinition{
	{
		title:  "Events, delivery and requests",
		render: eventsTable,
		about: fmt.Sprintf(`Refusals use the response's JSON code. On builds that return these codes:
  429 OVERLOADED: HTTP admission refused the request because its queue was full or the wait bound expired.
  503 DATABASE_BUSY: A database pool did not supply a connection within its acquire bound.
  503 REQUEST_TIMEOUT: A read exceeded its server deadline.
  429 EDIT_QUEUE_FULL: The document's writer gate refused another edit.
  A transport error is a send or response read that did not complete, such as a dial failure, reset, EOF or client timeout.
  A failed spec read before an upload also counts as a write transport error, even without a connection failure (for example, no token).
  A 429 or 503 at that read counts as the write's HTTP refusal, with the read's code and latency, not as a transport error.
  Without a connection, a refused dial counts as refused and a dial or client timeout counts as connect timeout.
  With a connection, a timeout waiting for or reading the response counts as response timeout. Other connection failures count as reset.
  The HTTP client limits dialing to %s and an entire request to %s.
  Refusal columns show - for older summaries that did not count refusals.`, seconds(apiDialTimeout), seconds(apiRequestTimeout)),
		columns: []tableColumn{
			commitStepName,
			{"start (UTC)", "UTC date and time of the window start (meta.json: window_start)."},
			{"sessions", "Count of simulated sessions (config.sessions)."},
			{eventsRateHeader, "Writes per second: config.events_per_s times the time-weighted mean factor of config.schedule, then events.offered_per_s and events.committed_per_s. The factor is 1 without a schedule. A zero target shows 0. Unread commits show -."},
			{writeErrorsHeader, "Counts of writes with non-2xx responses and writes with transport errors (events.write_errors.non_2xx and events.write_errors.transport)."},
			{"write refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL", "Counts of non-2xx write responses by JSON code (events.refusals.codes). Other non-2xx responses are in events.refusals.other_non_2xx."},
			{"write connect timeout / refused / reset / response timeout", "Counts of write transport errors by connection failure (events.refusals.connection_failures)."},
			{"write refusal ms p50 / p99", "Milliseconds from arrival to the end of a write's 429 or 503 response (events.refusals.refusal_ms)."},
			{arrivalDeliveryHeader, "Milliseconds from the write's arrival to each issue-topic receipt of its primary event (events.delivery_ms_from_arrival). Unread commits show -."},
			{"delivery ms from commit p50 / p99", "Milliseconds from commit to each issue-topic receipt of the write's primary event (events.delivery_ms_from_commit). Unread commits show -."},
			{receiptsHeader, "Counts of issue-topic receipts of primary events, observed and expected (events.issue_topic_receipts and events.expected_issue_topic_receipts). Unread commits show -."},
			{requestRateHeader, "Requests per second: config.requests_per_s times the time-weighted mean factor of config.schedule, then requests.sent_per_s. The factor is 1 without a schedule. A zero target shows 0. requests.below_target adds " + belowTargetMark + "."},
			{requestOKHeader, "Percent of sent requests that got a 2xx status (requests.ok_2xx divided by requests.sent)."},
			{requestLatencyHeader, "Milliseconds from arrival to the end of the response body or failure (requests.latency_ms). If the trace did not record arrival, the clock starts when the client began the request."},
			{"req refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL", "Counts of non-2xx request responses by JSON code (requests.refusals.codes). Other non-2xx responses are in requests.refusals.other_non_2xx."},
			{"req connect timeout / refused / reset / response timeout", "Counts of request transport errors by connection failure (requests.refusals.connection_failures)."},
			{"req refusal ms p50 / p99", "Milliseconds from arrival to the end of a request's 429 or 503 response (requests.refusals.refusal_ms)."},
			{"requests dropped at the in-flight cap", fmt.Sprintf("Count of scheduled requests the generator did not send because %s requests were already in flight (requests.dropped_inflight_cap).", num(maxRequestsInFlight, 0))},
		},
	},
	{
		title:  "Generator pacing and accept backlog",
		render: pacingTable,
		about: fmt.Sprintf("An arrival counts in its scheduled second unless the generator sends it more than %s late. Then it counts in the second it was sent.\n"+
			"  A step is set aside if the generator sends more than %s above the judged schedule in any second, or records no scheduled arrivals for a configured kind.\n"+
			"  accept.backlog_error, accept.limit_error and accept.opens_error say why a reading is missing.", lateTolerance, percent(overScheduleLimit)),
		columns: []tableColumn{
			stepName,
			{"requests sent / scheduled", "Counts of requests released by the generator and requests scheduled in the window (pacing.requests.sent and pacing.requests.scheduled)."},
			{"requests most over schedule", fmt.Sprintf("Highest ratio of sent to max(scheduled, %d), then its second from the window start (pacing.requests.max_over and pacing.requests.max_over_second).", minJudgedSchedule)},
			{"requests max lateness ms", "Milliseconds the latest request ran past its scheduled time (pacing.requests.max_lateness_ms)."},
			{"events sent / scheduled", "Counts of event writes released by the generator and event writes scheduled in the window (pacing.events.sent and pacing.events.scheduled)."},
			{"events most over schedule", fmt.Sprintf("Highest ratio of sent to max(scheduled, %d), then its second from the window start (pacing.events.max_over and pacing.events.max_over_second).", minJudgedSchedule)},
			{"events max lateness ms", "Milliseconds the latest event write ran past its scheduled time (pacing.events.max_lateness_ms)."},
			{"set aside", "Yes with the count of seconds that broke the pacing rule and any kinds with no schedule recorded, or no (set_aside.seconds and set_aside.unrecorded)."},
			{"accept backlog max / limit", "Connections: the highest rx_queue for the API listener's LISTEN socket, then its somaxconn limit (accept.backlog_max and accept.backlog_limit)."},
			{"seconds above half the limit", fmt.Sprintf("Count of readings with rx_queue above half the limit, sampled every %s (accept.seconds_above_half).", acceptEvery)},
			{"opens max/s active / passive", "The highest active and passive opens per second from Tcp: ActiveOpens and PassiveOpens in /proc/net/snmp (accept.active_opens_max_per_s and accept.passive_opens_max_per_s)."},
		},
	},
	{
		title:  "Each population of a two-population step",
		render: populationsTable,
		about:  "One row per population of a step that used both -seed and -loop-seed. The Events table counts both populations together.",
		columns: []tableColumn{
			commitStepName,
			{"population", "Workload name: baseline for production's load, or loop for the spec loop (populations[].name)."},
			{"seed", "Path to that population's seed file (populations[].seed)."},
			{"event mix", "Name of the population's mix of write kinds (populations[].event_mix.name)."},
			{eventsRateHeader, "Writes per second: populations[].events_per_s times the schedule's time-weighted mean factor, then populations[].events.offered_per_s and .committed_per_s. A zero target shows 0. Unread commits show -."},
			{writeErrorsHeader, "Counts of non-2xx writes and transport errors (populations[].events.write_errors.non_2xx and .transport)."},
			{arrivalDeliveryHeader, "Milliseconds from write arrival to each issue-topic receipt (populations[].events.delivery_ms_from_arrival). Unread commits show -."},
			{receiptsHeader, "Counts of observed and expected issue-topic receipts (populations[].events.issue_topic_receipts and .expected_issue_topic_receipts). Unread commits show -."},
			{requestRateHeader, "Requests per second: populations[].requests_per_s times the schedule's time-weighted mean factor, then populations[].requests.sent_per_s. A zero target shows 0."},
			{requestOKHeader, "Percent of sent requests that got a 2xx status (populations[].requests.ok_2xx divided by .sent)."},
			{requestLatencyHeader, "Milliseconds from arrival to the end of the response body or failure (populations[].requests.latency_ms)."},
		},
	},
	{
		title:   "Write latency by kind",
		render:  kindsTable,
		about:   "One column per kind, in order: " + strings.Join(eventKinds, ", ") + ". Only the POST counts toward upload latency.",
		columns: kindLatencyColumns(),
	},
	{
		title:  "Resources",
		render: resourcesTable,
		about: fmt.Sprintf("The sampler reads every %s from the window start through %s after the end.\n"+
			"  Cores are CPU-seconds per second. Process CPU comes from /proc ticks (%g per second).\n"+
			"  On a cluster copy, cgroup.json replaces the Dispatch, Postgres, listener, NATS and loadgen cores. NATS sums the nats-* roles.\n"+
			"  Without stack process IDs (-allow-foreign), the sampler measures only loadgen's cores.", seconds(sampleInterval), seconds(sampleInterval), clkTck),
		columns: []tableColumn{
			stepColumn(" events.commits_error adds " + commitsUnreadMark + ". resources.pg_read_errors and resources.pprof_read_errors count failures. A failed or incomplete cluster reading adds a mark from cgroup.json."),
			{fmt.Sprintf("Dispatch cores mean / peak %s", seconds(sampleInterval)), "Mean cores over the window, then peak cores in a sampling interval (resources.cpu_cores_mean.dispatch and resources.cpu_cores_peak_5s.dispatch, or cgroup.json: roles.dispatch.cores_mean and .cores_peak_5s)."},
			{"Postgres cores", "Mean cores for the Postgres postmaster, live children and time reaped from exited children (resources.cpu_cores_mean.postgres, or cgroup.json: roles.postgres.cores_mean)."},
			{"listener cores", "Mean listener cores (resources.cpu_cores_mean.listener, or cgroup.json: roles.listener.cores_mean)."},
			{"NATS cores", "Mean nats-server cores (resources.cpu_cores_mean.nats, or cgroup.json: roles.nats-*.cores_mean summed)."},
			{"loadgen cores", "Mean cores of the generators, sessions and samplers (resources.cpu_cores_mean.loadgen, or cgroup.json: roles.runner.cores_mean for the runner pod)."},
			{"proxy cores", "Mean cores of the latency proxy (resources.cpu_cores_mean.proxy)."},
			{"box busy", "Percent of total CPU time across all CPUs that was not idle or I/O wait, from /proc/stat (resources.sys_busy_frac)."},
			{busyBeforeHeader, fmt.Sprintf("Busy percent over %s just before the step, then the quiet gate's reading at or below LOADTEST_MAX_BUSY_BEFORE (meta.json: box_busy_before and box_busy_gate). run.log warns above %s before the step. A missing reading shows -.", seconds(boxBusyBeforeWindow), percent(boxBusyBeforeWarn))},
			{"Dispatch RSS max MiB", "Highest Dispatch resident memory (VmRSS) in MiB (resources.rss_mib_max.dispatch)."},
			{cgroupWorkingSetH, "Highest Dispatch memory.current minus inactive_file, in MiB (cgroup.json: roles.dispatch.working_set_bytes_max). This column needs cgroup.json in at least one step."},
			{"heap live MiB p50 / max", fmt.Sprintf("MiB of in-use space from /debug/pprof/heap, read every %s with -heap-samples (resources.heap_live_mib). Off by default. Older runs show resources.heap_inuse_mib from MemStats with a mark, not as live heap.", seconds(heapReadEvery))},
			{"goroutines p50 / max", "Dispatch goroutine counts from /debug/pprof/goroutine?debug=1 (resources.goroutines)."},
			{"goroutines waiting for a pool connection p50 / max", "Counts of Dispatch goroutines with a pgx pool acquire frame in the stack (resources.pool_acquire_goroutines)."},
			{"Postgres connections max", "Highest count of pg_stat_activity rows for database dispatch (resources.pg_conns_total.max).\n" +
				"    This includes up to 5 loadgen connections for the resource sampler, commit-order lock probe, ungranted-lock sampler, transaction-ID hold sampler and transaction-ID rate probe.\n" +
				"    With -live-resume, the event log probe opens one shared direct connection on the first resuming dial, for up to 6. Editors add the room sampler and durable probe, for up to 8.\n" +
				"    Each window-edge artifact_versions read briefly opens one more connection."},
			{"connections waiting on a lock p50", "Median count of active Postgres connections with wait event type Lock, over samples that saw any (resources.pg_conns_by_state[\"active|Lock\"]). If all successful reads saw none, this shows 0."},
			{"Dispatch CPU-s per operation", "Dispatch CPU-seconds per committed write or sent request (resources.dispatch_cpu_s_per_op, or cgroup.json: roles.dispatch.cpu_s divided by events.committed plus requests.sent). Unread commits show -."},
			{podThrottledH, "Count of throttled periods and milliseconds throttled, from the runner pod's cpu.stat at the window edges (resources.cpu_throttled_periods and resources.cpu_throttled_ms). The local stack shares that pod. On a cluster copy, Dispatch's own time is cgroup.json: roles.dispatch.throttled_s, in seconds."},
		},
	},
	{
		title:  "Pools and admission",
		render: poolsTable,
		about: fmt.Sprintf("The %s sampler saves Dispatch's /metrics series in samples.json: metrics.\n"+
			"  Maxima use successful scrapes. A delta needs two successful scrapes and subtracts the first from the last. A missing first value counts from 0.\n"+
			"  A failed GET, non-200 answer, invalid text or answer with no dispatch_* series counts as a skipped scrape, not a Resources failed read.\n"+
			"  On the local stack this tree's Dispatch does not read DISPATCH_METRICS_ADDR and serves no /metrics there. Every scrape fails: 0 scraped, and - for all metrics.\n"+
			"  With -allow-foreign and no -metrics, all samples are skipped. Pool cells list requests first, then other pools by name.", seconds(sampleInterval)),
		columns: []tableColumn{
			stepName,
			{"metrics samples scraped / skipped", "Counts of successful and skipped in-window scrapes (metrics.scraped and metrics.skipped)."},
			{"pool waiting max", "Per pool, the highest count of acquires waiting for a connection (dispatch_db_pool_waiting, in metrics.pools.<pool>.waiting_max)."},
			{"pool in use max", "Per pool, the highest count of checked-out connections (dispatch_db_pool_in_use_conns, in metrics.pools.<pool>.in_use_max)."},
			{"pool acquire p99 ms", "Per pool, the upper bound in ms of the p99 acquisition bucket from dispatch_db_pool_acquire_seconds_bucket deltas (metrics.pools.<pool>.acquire_p99_ms). +Inf shows > followed by the last finite bound (.acquire_p99_above_ms). No acquires show -."},
			{"checkouts per request", "Ratio of requests-pool checkouts (dispatch_db_pool_acquire_seconds_count delta, in metrics.pools.requests.checkouts) to answered requests and writes, of any HTTP status (requests.answered and events.answered). The ratio is metrics.checkouts_per_request."},
			{"HTTP queued max read / write", "Highest count of requests waiting for admission in each class (dispatch_http_queued, in metrics.http_queued_max)."},
			{"HTTP in flight max read / write", "Highest count of admission units held by admitted requests in each class (dispatch_http_in_flight, in metrics.http_in_flight_max)."},
			{"HTTP refused queue_full / wait_exceeded", "Counts of 429 OVERLOADED refusals by reason, both classes summed (dispatch_http_refused_total deltas, in metrics.http_refused)."},
			{"doc writer queued max", "Highest count of writers waiting for a document's writer gate (dispatch_doc_writer_queued, in metrics.doc_writer_queued_max)."},
			{"settlements running / waiting max", "Highest counts of running and waiting document settlements (dispatch_settlements_running and dispatch_settlements_waiting, in metrics.settlements_running_max and metrics.settlements_waiting_max)."},
			{"log records dropped", "Count of records dropped because the log writer fell behind, across all levels (dispatch_log_dropped_total deltas, in metrics.log_dropped)."},
		},
	},
	{
		title:  "Session delivery, listener and NATS",
		render: sessionDeliveryTable,
		columns: []tableColumn{
			commitStepName,
			{"sessions on consumer / without one", "Counts of sessions whose last registration named a consumer or did not. The latter includes unanswered registrations (sessions.delivery: consumer_sessions, no_consumer_sessions, unanswered)."},
			{"delivery ms from publish p50 / p99", "Milliseconds from the stream's store time (Envoy-Stored-At) to each issue-topic receipt of a primary event with that time (events.delivery_ms_from_publish). Unread commits show -."},
			{arrivalDeliveryHeader, "Milliseconds from write arrival to each issue-topic receipt of its primary event (events.delivery_ms_from_arrival). Unread commits show -."},
			{"issue-topic receipts lost", "Count of expected issue-topic receipts minus receipts observed (events.missing). Unread commits show -."},
			{"relay frames / duplicates / redelivered", "Counts of relay frames, frames whose sequence was already received, and frames with Envoy-Delivered above 1 (sessions.delivery: frames, duplicates, redelivered)."},
			{"listener cores first / last third", "Mean listener cores in the first and last thirds of the window's samples (resources.trends.listener: cores_first_third, cores_last_third)."},
			{"listener RSS MiB first / last third (max)", "Mean listener RSS in the same thirds, then the window maximum, in MiB (resources.trends.listener: rss_mib_first_third, rss_mib_last_third, and resources.rss_mib_max.listener)."},
			{"NATS cores first / last third", "Mean nats-server cores in the first and last thirds of the window's samples (resources.trends.nats: cores_first_third, cores_last_third)."},
			{"NATS RSS MiB first / last third (max)", "Mean nats-server RSS in the same thirds, then the window maximum, in MiB (resources.trends.nats: rss_mib_first_third, rss_mib_last_third, and resources.rss_mib_max.nats)."},
			{streamConsumersHeader, fmt.Sprintf("Counts of stream consumers before registration and after load, then sessions registered (sessions.stream_consumers.start, .end and sessions.registered). A missing count shows ?. The step fails if the gain exceeds %d consumers per registered session.", consumersPerSession)},
			{jsConsumersHeader, "Highest server-wide count of JetStream consumers from /jsz, including key-value bucket watchers (resources.js_consumers_max)."},
			{"pull requests/s all / session", "Pulls per second on the stream's consumers, then on session consumers (resources.pull_requests_per_s and resources.session_pull_requests_per_s)."},
			{"JetStream API requests/s", "JetStream API requests per second from /jsz api.total (resources.js_api_per_s)."},
		},
	},
	{
		title:  "Commit-order lock",
		render: commitOrderLockTable,
		about: fmt.Sprintf("The probe reads the old database-wide advisory lock %#x in pg_locks every %s, from %s into the window to its end.\n"+
			"  If the window is shorter than the delay, sampling starts at the window start. This tree's Dispatch takes no such lock (internal/dispatch/events/broker.go).\n"+
			"  Successful samples therefore show zero time held, waiters and holds by construction. See Ungranted locks for actual lock waits.",
			uint64(commitOrderLockClassID)<<32|uint64(commitOrderLockObjID), seconds(lockProbeInterval), seconds(lockProbeDelay)),
		columns: []tableColumn{
			stepColumn(" commit_order_lock.errors counts failed queries or a failed connection."),
			{"time held", "Percent of successful samples in which a Postgres backend held the lock (commit_order_lock.held_fraction)."},
			{"waiters p50 / max", "Counts of Postgres backends waiting for that lock in each successful sample (commit_order_lock.waiters)."},
			{"hold ms p50 / p90 / p99", "Milliseconds from the first sample with a given holder PID and transaction start to the sample that ends that hold (commit_order_lock.hold_ms). An open hold at the last sample does not count."},
			{"holds seen", "Count of completed holds used for the hold durations (commit_order_lock.holds_observed)."},
			{"what the holder was doing (share of held samples)", fmt.Sprintf("Up to %d states, most common first, with the percent of held samples for each (commit_order_lock.holder_doing: holder_doing, share_of_held_samples).\n"+
				"    Shows active: <query> or <state> (<wait event type>:<wait event>), or just <state> if no wait was recorded. The displayed state text is cut to %d bytes.\n"+
				"    idle in transaction (Client:ClientRead) means Postgres was waiting for Dispatch's next statement.", maxLockHoldersShown, lockHolderTextLimit)},
		},
	},
	{
		title:  "Delivery from sending, and live socket frames",
		render: liveTable,
		columns: []tableColumn{
			commitStepName,
			{"NATS delivery ms from sent p50 / p99", "Milliseconds from sending the write to each issue-topic receipt of its primary event (events.delivery_ms_from_sent). Unread commits show -."},
			{"live frame ms from created_at p50 / p99", "Milliseconds from an event's created_at to arrival of its dashboard frame (live.live_frame_ms_from_created_at). Replayed frames and events without created_at do not count."},
			{"live frame ms from write response p50 / p99", "Milliseconds from reading the write response to arrival of the primary event's frame (live.live_frame_ms_from_write_response). Counts only non-replayed frames of committed in-window writes with complete 2xx responses. Unread commits show -."},
			{"live frames", "Count of dashboard event frames arriving in the window, including replays (live.live_frames)."},
			{"live order violations", "Count of event IDs at or below the previous ID on the same connection (live.live_order_violations). The check starts again on each connection."},
			{liveTransportHeader, "Dashboard stream name: live (GET /ws/live) or sse (GET /api/v1/events). This column appears when any step used a non-live stream. Reads config.dashboard first, then legacy live.transport: sse stays sse, ws, none and missing values mean live."},
		},
	},
	{
		title:  "Ungranted locks",
		render: ungrantedTable,
		about: fmt.Sprintf("The direct Postgres sampler reads ungranted heavyweight locks in pg_locks every %s, from %s into the window to its end.\n"+
			"  If the window is shorter than the delay, sampling starts at the window start. Targets name the old commit-order lock, the NOTIFY commit lock, a relation, row_wait or raw lock IDs.\n"+
			"  The first blocker is the lowest-PID granted holder of the same lock in the sample. Its mode need not conflict with the wait.",
			seconds(ungrantedLockInterval), seconds(lockProbeDelay)),
		columns: []tableColumn{
			stepColumn(" ungranted_locks.errors counts failed queries or a failed connection."),
			{"samples with an ungranted lock", "Percent of successful samples with at least one waiter (ungranted_locks.share_of_samples_with_any_ungranted)."},
			{"locks waited for: type target mode, samples with a waiter, waiters p50 / max", fmt.Sprintf("Up to %d groups, with the most samples with a waiter first. Each shows lock type, target, mode, percent of samples with a waiter, and p50 / max waiter counts (ungranted_locks.groups: locktype, target, mode, share_of_samples_with_waiter, waiters_p50, waiters_max). Samples without a waiter in the group count as 0.", maxUngrantedLocksShown)},
			{"top waiter query → first blocker query (count), per lock", "Most frequent waiter and first-blocker statement pair in each group, followed by its count (ungranted_locks.groups[].top_pairs[0]: waiter_query, blocker_query, count). (none) means missing statement text or blocker."},
		},
	},
	{
		title:  "Transaction ids",
		render: xidTable,
		columns: []tableColumn{
			stepColumn(" resources.xid_read_error adds a failed-read mark for a failed connection or query."),
			{"transaction ids per s", "Transaction IDs assigned per second across all databases (resources.xids_per_s). The probe reads pg_snapshot_xmax(pg_current_snapshot()) at each window edge and divides the difference by the elapsed seconds. It does not assign an ID."},
		},
	},
	{
		title:  "Transaction-id holds",
		render: xidHoldsTable,
		about: fmt.Sprintf("The sampler reads pg_stat_activity over the window at -xact-interval (default %d ms). It excludes its own connection.\n"+
			"  A transaction is one PID and transaction start. It counts if a sample saw its ID and a later sample no longer saw the transaction.\n"+
			"  The four duration columns give p50 / p99 / max in ms for counted transactions. Short holds can fall between samples.", defaultXactInterval.Milliseconds()),
		columns: []tableColumn{
			stepColumn(" xid_holds.errors counts failed queries or a failed connection."),
			{"interval ms (samples/s)", "Configured milliseconds between reads and the actual sampling rate, (reads minus one) divided by seconds from first to last read (xid_holds.interval_ms and .samples_per_s). -xact-interval 0 shows off."},
			{"xid holders / committed events", "Counts of transactions sampled with an ID and ending in the window, then committed writes (xid_holds.xid_holders and .committed_events)."},
			{"xid hold ms", "From the first sample with a transaction ID to the last, plus one interval (xid_holds.xid_hold_ms)."},
			{"transaction ms", "From xact_start to the transaction's last sample (xid_holds.xact_ms)."},
			{"idle in transaction with xid ms", "Samples idle in transaction with an ID times the interval (xid_holds.idle_in_xact_with_xid_ms). Postgres was waiting for Dispatch while the transaction held its ID."},
			{"idle in transaction without xid ms", "Samples idle in transaction without an ID times the interval (xid_holds.idle_in_xact_without_xid_ms). The transaction had not yet assigned an ID."},
			{"longest xid holders: hold ms, last statement", fmt.Sprintf("Up to %d longest holds in milliseconds, with the last statement seen for each (xid_holds.longest_xid_holders: xid_hold_ms, last_query). (none) means no statement text.", xactLongest)},
		},
	},
	{
		title:  "Live reconnects",
		render: reconnectsTable,
		about:  "One row per step and resume kind for -live-resume dials started in the window. Per-reconnect counts include zero when nothing replayed. Individual reconnects are in reconnects.json.",
		columns: []tableColumn{
			stepName,
			{"kind", fmt.Sprintf("Resume kind: all reconnects, last_id (last received ID), stale (max(id) minus %d at restart) or no_id (no resume). Kind names are keys of live_reconnects.groups.", staleBacklog)},
			{"reconnects (complete)", "Counts of reconnects and those with replay_complete: true in events_start (live_reconnects.groups.<kind>: reconnects, complete)."},
			{"after restart", "Count whose dial started after stack.sh restart-dispatch began (live_reconnects.groups.<kind>.after_restart)."},
			{"failed attempts", "Count of failed dials or refused subscriptions before those reconnects (live_reconnects.groups.<kind>.failed_attempts)."},
			{"gap s p50 / max", "Seconds between the previous socket's end and the new events_start (live_reconnects.groups.<kind>.gap_ms, converted to seconds)."},
			{"events_start ms p50 / max", "Milliseconds from dial start to events_start (live_reconnects.groups.<kind>.start_ms)."},
			{"replayed frames per reconnect p50 / max", "Count of frames per reconnect at or below max(id) read before the dial (live_reconnects.groups.<kind>.replay_frames)."},
			{"replayed KiB per reconnect p50 / max", "KiB of those frame messages per reconnect (live_reconnects.groups.<kind>.replay_bytes)."},
			{"replayed KiB total", "Total KiB of all replayed frame messages (live_reconnects.groups.<kind>.replay_bytes_total)."},
			{"replay ms p50 / max", "Milliseconds from dial start to the last replayed frame. Reconnects that replayed nothing do not count (live_reconnects.groups.<kind>.replay_ms)."},
			{"refetches", "Count of reconnects with an incomplete replay that refetched the dashboard routes (live_reconnects.groups.<kind>.refetches)."},
			{"refetch requests (failures)", "Counts of refetch GETs and those with non-2xx or transport errors (live_reconnects.groups.<kind>: refetch_requests, refetch_failures)."},
			{"refetch KiB", "KiB of refetch response bodies (live_reconnects.groups.<kind>.refetch_bytes)."},
			{"refetch ms p50 / p99", "Milliseconds from each refetch GET's arrival to the end of its response body (live_reconnects.groups.<kind>.refetch_ms)."},
		},
	},
	{
		title:  "Restart",
		render: restartTable,
		columns: []tableColumn{
			stepName,
			{"restart at s", "Scheduled restart time in seconds from window start (-restart-at, restart.at_s)."},
			{"restart s (stop to /healthz)", "Seconds from stack.sh restart-dispatch starting until /healthz reports ok and nats, or the restart fails (restart.duration_s, from restart.at and restart.done)."},
			{"pid old → new", "Dispatch process IDs before and after restart (restart.old_pid and restart.new_pid)."},
			{"Dispatch CPU-s in " + seconds(afterRestart), "CPU-seconds from restart start across the old and new Dispatch processes (restart.dispatch_cpu_s_60s). Samples must cover the full interval."},
			{"Dispatch CPU-s per " + seconds(restartBucket), "CPU-seconds per interval, starting at restart, through the last interval the samples cover (restart.dispatch_cpu_s_per_5s)."},
			{"Postgres CPU-s in " + seconds(afterRestart), "CPU-seconds for the stack's Postgres from restart start (restart.postgres_cpu_s_60s). Samples must cover the full interval."},
			{"Postgres CPU-s per " + seconds(restartBucket), "Postgres CPU-seconds per interval, starting at restart, through the last interval the samples cover (restart.postgres_cpu_s_per_5s)."},
			{"error", "Text explaining why the restart failed, if it did (restart.error)."},
		},
	},
	{
		title:  "Comment mentions",
		render: mentionsTable,
		about: fmt.Sprintf("With -mention-frac, the four groups show p50 / p99 ms from arrival to the end of 2xx comment write responses, then counts of 2xx and offered writes.\n"+
			"  Each group has write_ms, ok_2xx and offered fields. The after-restart span is the first %s from restart start.", seconds(afterRestart)),
		columns: []tableColumn{
			stepName,
			{"mention share / sessions per comment", "Configured percent of comments with mentions, then the number of sessions each mentions (comment_mentions.mention_frac and .mentions_per_comment)."},
			{"window with mentions", "Comment writes scheduled in the window that mention sessions (comment_mentions.window.with_mentions)."},
			{"window without mentions", "Comment writes scheduled in the window without mentions (comment_mentions.window.without_mentions)."},
			{"after restart with mentions", "Comment writes sent in the after-restart span that mention sessions (comment_mentions.after_restart_60s.with_mentions)."},
			{"after restart without mentions", "Comment writes sent in the after-restart span without mentions (comment_mentions.after_restart_60s.without_mentions)."},
		},
	},
	{
		title:  "Editors",
		render: editorsTable,
		about:  "Updates, latencies and markers use updates scheduled in the window. Connections and closes count the whole step, including warm-up and grace.",
		columns: []tableColumn{
			stepName,
			{"editors on documents (with one editor)", "Counts of browser editors, documents they edit and documents with just one editor (editors.editors, editors.docs and length of editors.single_editor_docs). A note lists those documents."},
			{"updates/s target / sent", "Updates per second: editors times -editor-rate, then the sent updates divided by window seconds (editors.target_per_s and .sent_per_s)."},
			{"updates sent / acknowledged / refused", "Counts of sent updates and SyncStatus replies acknowledging (1) or refusing (0) them (editors.sent, editors.acknowledged and editors.refused). The rest had no answer by the end of grace."},
			{"updates not sent", "Count of scheduled updates never sent, by reason: disconnected (not connected and synced), no paragraph (nothing editable), or write failed (socket write failed). Source: editors.not_sent."},
			{"relay ms p50 / p99", "Milliseconds from an editor's send to another editor receiving that update on the same document (editors.relay_ms)."},
			{"durable ms p50 / p99 (found / markers)", fmt.Sprintf("Milliseconds from send to finding the marker row in doc_updates, polled every %d ms, then counts of markers found and sent (editors.durable_ms, editors.markers_found and editors.markers). A probe failure shows - with an editors.durable_note.", durableProbeInterval.Milliseconds())},
			{"connects / connect failures", "Counts of connections opened and failures by reason: http <status> for a refused upgrade or dial for another failure (editors.connects and editors.connect_failures)."},
			{"closes by code", "Count of connections the room ended by WebSocket code (1006 means no close frame), read error or unreadable frame (editors.closes)."},
		},
	},
	{
		title:  "Document rooms",
		render: roomsTable,
		about: "The proxy counts a round trip for each Sync, simple Query, function call or Flush with a pending reply. Room work names a room table or takes, tries or frees a document advisory lock.\n" +
			"  The counts use the difference between /stats reads at the window edges. Direct Postgres or a missing proxy endpoint leaves them unmeasured.",
		columns: []tableColumn{
			stepColumn(" rooms.connections.errors counts failed room sampler queries or a failed connection."),
			{"round trips room / all", "Counts of room-work and all Postgres round trips through the latency proxy (rooms.round_trips.room and .all). Connections the parser could not follow are not counted."},
			{"room round trips per update", "Room-work trips per sent editor update. The numerator includes trips from other room work (rooms.round_trips.room_per_update). Without sent updates this shows -."},
			{"connections held by rooms p50 / p99 / max", fmt.Sprintf("Counts of connections holding or waiting for document advisory locks or working on doc_updates, every %d ms with editors (rooms.connections.held). Excludes loadgen backends and the old commit-order lock.", roomSamplerInterval.Milliseconds())},
			{"shared-pool share", "Percent of counted connections outside dispatch-room-appends, dispatch-rooms and dispatch-compaction, over all samples (rooms.connections.shared_pool_share). A prefix before the last slash in application_name does not affect the pool name."},
			{"append batches / updates / round trips", "Counts of append batches, appended updates and append round trips, from dispatch_rooms on /debug/vars (rooms.batches: append_batches, appended_updates, append_round_trips)."},
			{"batch sizes (updates: batches)", "Count of append batches at each nonempty bucket of updates per batch (rooms.batches.batch_sizes)."},
			{"artifact_versions KiB/s", "Growth of the artifact_versions heap, TOAST and indexes per second in KiB, from pg_total_relation_size (rooms.versions.bytes_per_s)."},
			{"versions written", "Count of rows gained by artifact_versions from window start to end (rooms.versions.written)."},
			{"version insert ms p50 / p99 (count, total ms)", fmt.Sprintf("Milliseconds from the insert's Sync or Query reaching Postgres to ReadyForQuery reaching the proxy, timed over its latest %s samples. Then the count and total ms of all timed inserts (rooms.versions: insert_ms, insert_count, insert_total_ms).", num(maxVersionInsertSamples, 0))},
		},
	},
	{
		title:  "Requests by route",
		render: routesTable,
		about:  "One row per route and one column per step.",
		columns: []tableColumn{
			{routeHeader, "Route name from the keys of requests.routes. Usually <caller> GET <path template>, or <method> <pattern> [<kind>] for replay."},
			{"<step name>", "p50 / p99 request latency in ms, then failures and sent requests for the route in this step. Failure means non-2xx or transport, excluding expected responses. Refusal counts follow if any. An unused route shows -. Source: requests.routes.<route>: latency_ms, failures, count, refusals."},
		},
	},
	{
		title:  "Recovery",
		render: recoveryTable,
		columns: []tableColumn{
			commitStepName,
			{"schedule", "Text of the load schedule with durations in seconds (recovery.schedule or config.schedule). Shows - with no schedule."},
			{"drop s into the window (factor before -> after)", "Seconds from window start to the last segment with a lower factor than the preceding segment, then the two factors (recovery.drop_s, .factor_before and .factor_after)."},
			{"reference p99 ms (source)", fmt.Sprintf("Reference request p99 in ms from %s or the last %d recovery windows (recovery.ref_p99_ms and .ref_source). If those windows had no requests, the value is - before the source.", recoveryRefFlag, recoveryRefWindows)},
			{"recovery s", "Seconds from the drop to the first window from which all windows recovered (recovery.recovery_seconds). Shows not recovered if the last window failed, or - without full windows or readable commits."},
		},
	},
	{
		title:  "Recovery windows",
		render: recoveryWindowsTable,
		about: fmt.Sprintf("One row per whole %s window in the segment that starts with the last drop.\n"+
			"  A window needs at least %s 2xx requests, at least %s of offered writes committed, and latency p99 at most %gx the reference.\n"+
			"  A criterion passes when there is nothing to measure for it.", seconds(recoveryWindow), percent(recoveryMinSuccess), percent(recoveryMinCommitted), recoveryMaxP99Ratio),
		columns: []tableColumn{
			commitStepName,
			{"s after the drop", "Start and end of the recovery window in seconds after the drop (recovery.windows[].start_s and recovery.window_s)."},
			{"req success", "Percent of requests started in that window that got a 2xx status (recovery.windows[].requests_2xx divided by .requests)."},
			{"events committed / offered", "Counts of writes scheduled in the window that committed and of all offered writes (recovery.windows[].committed and .offered). Unread commits show - for committed."},
			{"req p99 ms", "p99 latency in ms of requests started in that window, including failures (recovery.windows[].req_ms.p99)."},
			{"recovered", "Yes or no: whether the window met all recovery criteria (recovery.windows[].recovered). Unread commits show -."},
		},
	},
	{
		title:  "Replay",
		render: replayTable,
		about:  "One row per step that ran with -source replay.",
		columns: []tableColumn{
			stepName,
			{"F", "Rate multiplier for replay (replay.inputs.rate_factor)."},
			{"rho", "Number of read actions per write (replay.inputs.reads_per_write)."},
			{"U", "Fraction of diff versions resent as uploads (replay.inputs.upload_share)."},
			{"window s", "Seconds between CPU reads, or the cgroup measurement window when merged (replay.window_s)."},
			{"Dispatch CPU s", "Dispatch CPU-seconds from /proc or the merged cgroup samples over the window (replay.dispatch_cpu_s)."},
			{"cores at full rate", "CPU-seconds divided by window seconds and F (replay.cores_full_rate)."},
			{"idle-corrected", "Cores at full rate after subtracting Dispatch's pre-window idle cores before scaling (replay.cores_full_rate_idle_corrected)."},
			{"saturated", "Yes with the saturation reasons or no (replay.saturated and .saturated_reasons)."},
			{"writes sent / planned", "Counts of sent and planned actions summed across write kinds (replay.writes.<kind>: sent, planned)."},
			{"failures", "Count of failed write actions across kinds (replay.writes.<kind>.failed)."},
			{"substitutes quote / edit", "Counts of substituted anchor quotes and version contents the client could not take from the original log (replay.substitutes.quote and .edit)."},
		},
	},
}

func runTables(args []string) error {
	fs := newCommandFlagSet("tables", "", "")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprint(w, `usage: loadgen tables [-out TABLES.md] [-bin envoy-dispatch] [-tops=false] <step dir>...

Writes TABLES.md and prints it. Each step directory supplies summary.json and,
when present, meta.json, cgroup.json and step-failed.json. A window is the
measured part of the step. A dash means no value or no successful reading.

Marks:
`)
		for _, item := range [...]struct{ mark, text string }{
			{belowTargetMark, "The step sent less than " + requestRateFloor + " of its target request rate."},
			{"(dispatch exited)", "Dispatch exited during the step (stack_exits). Other process names can appear here."},
			{commitsUnreadMark, "The read of public.loadtest_event_commits failed (events.commits_error). Commit-derived cells show -."},
			{"(1 failed read)", "The sampler or probe missed one reading. Unmeasured cells show -, not zero."},
			{"(<n> failed reads)", "The sampler or probe missed n readings. Unmeasured cells show -, not zero."},
			{setAsideMark, "The generator did not keep or record its schedule (set_aside). No pass or failure."},
			{failedMark(nil), "The step failed. step-failed.json reports no reason kinds."},
			{failedMark([]string{"<kinds>"}), "The step failed. The mark gives reason kinds or says step-failed.json was unreadable."},
		} {
			_, _ = fmt.Fprintf(w, "  %-24s %s\n", item.mark, item.text)
		}
		_, _ = fmt.Fprint(w, `
Unless -tops=false, also writes cpu.top.txt (own time), cpu.cum.txt (cumulative
time), heap.top.txt (in-use bytes), and goroutines.summary.txt beside the
corresponding profiles and dump. -bin defaults to $LOADTEST_ROOT/bin/envoy-dispatch.

`)
		fs.PrintDefaults()
		_, _ = fmt.Fprintln(w, "\nTables and columns (fields are from summary.json unless noted):")
		for _, t := range tableDefinitions {
			_, _ = fmt.Fprintf(w, "\n%s\n", t.title)
			if t.about != "" {
				_, _ = fmt.Fprintf(w, "  %s\n", t.about)
			}
			for _, c := range t.columns {
				_, _ = fmt.Fprintf(w, "  %s: %s\n", c.header, c.meaning)
			}
		}
	}
	out := fs.String("out", "", "TABLES.md path (default: <dir>/TABLES.md for one step directory, ./TABLES.md for several)")
	bin := fs.String("bin", filepath.Join(loadtestRoot(), "bin", "envoy-dispatch"), "Dispatch binary the profiles came from (omitted when absent)")
	tops := fs.Bool("tops", true, "write each step directory's pprof tops and goroutines.summary.txt")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	dirs := fs.Args()
	if len(dirs) == 0 {
		fs.Usage()
		return fmt.Errorf("name at least one step directory")
	}
	var steps []stepData
	for _, dir := range dirs {
		st, err := readStep(dir)
		if err != nil {
			return err
		}
		steps = append(steps, st)
		if !*tops {
			continue
		}
		pprofTops(dir, *bin)
		if b, err := os.ReadFile(filepath.Join(dir, "goroutines.txt")); err == nil {
			text := goroutineSummary(st.name, string(b))
			if err := os.WriteFile(filepath.Join(dir, "goroutines.summary.txt"), []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	if *out == "" {
		*out = "TABLES.md"
		if len(dirs) == 1 {
			*out = filepath.Join(dirs[0], "TABLES.md")
		}
	}
	md := renderTables(steps)
	if err := os.WriteFile(*out, []byte(md), 0o644); err != nil {
		return err
	}
	fmt.Print(md)
	return nil
}

func readStep(dir string) (stepData, error) {
	st := stepData{name: filepath.Base(filepath.Clean(dir))}
	b, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return st, fmt.Errorf("step %s: %w", dir, err)
	}
	if err := json.Unmarshal(b, &st.sum); err != nil {
		return st, fmt.Errorf("step %s: summary.json: %w", dir, err)
	}
	if st.sum.Config.Step != "" {
		st.name = st.sum.Config.Step
	}
	st.meta = readMetaFile(dir)
	if st.cgroup, err = readCgroupFile(dir); err != nil {
		return st, err
	}
	st.failedKinds, st.failed = readFailedKinds(dir)
	return st, nil
}

// readMetaFile is the step directory's meta.json, nil when the directory holds none or it is not
// readable as one.
func readMetaFile(dir string) *metaFile {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil
	}
	var m metaFile
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return &m
}

// num formats x with d decimals and thousands separators.
func num(x float64, d int) string {
	if !finite(x) {
		return "-"
	}
	s := fmt.Sprintf("%.*f", d, math.Abs(x))
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	if x < 0 && strings.Trim(s, "0.") != "" {
		b.WriteByte('-')
	}
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if frac != "" {
		b.WriteString("." + frac)
	}
	return b.String()
}

// numPtr is num of *p, "-" for nil.
func numPtr(p *float64, d int) string {
	if p == nil {
		return "-"
	}
	return num(*p, d)
}

// pair renders "a / b" of a stat, or "-" when it holds no values.
func pair(s stat, a, b func(stat) float64, d int) string {
	if s.N == 0 {
		return "-"
	}
	return num(a(s), d) + " / " + num(b(s), d)
}

func p50(s stat) float64  { return s.P50 }
func p99(s stat) float64  { return s.P99 }
func smax(s stat) float64 { return s.Max }

// label is the step's name in a table row, marked setAsideMark when the step is set aside
// (summary.json set_aside), "(<names> exited)" when a stack process exited during the
// step, and failedMark when its directory holds step-failed.json.
func (s stepData) label() string {
	label := s.name
	if s.sum.SetAside != nil {
		label += " " + setAsideMark
	}
	if len(s.sum.StackExits) > 0 {
		names := make([]string, len(s.sum.StackExits))
		for i, x := range s.sum.StackExits {
			names[i] = x.Name
		}
		label += " (" + strings.Join(names, ", ") + " exited)"
	}
	if s.failed {
		label += " " + failedMark(s.failedKinds)
	}
	return label
}

// withFailedReads is label, marked "(1 failed read)" or "(<n> failed reads)" when n reads failed.
func withFailedReads(label string, failedReads int) string {
	switch failedReads {
	case 0:
		return label
	case 1:
		return label + " (1 failed read)"
	}
	return fmt.Sprintf("%s (%d failed reads)", label, failedReads)
}

// commitsUnreadMark marks the step, in a table with cells that depend on the run's commit rows,
// when public.loadtest_event_commits could not be read (events.commits_error).
const commitsUnreadMark = "(commit rows not read)"

// commitsLabel is the step's label in a table with cells that depend on the run's commit rows,
// marked commitsUnreadMark when they were not read.
func (s stepData) commitsLabel() string {
	if !s.sum.Events.commitsUnread() {
		return s.label()
	}
	return s.label() + " " + commitsUnreadMark
}

// commitCount is text, a cell of counts from the run's commit rows, or "-" when they were not read:
// then each count is 0 because nothing was read, not a measured 0. The latencies and the CPU per
// operation that come from the commit rows need no override: with no commit row they hold no value
// (pair shows "-"), and run.go nulls the CPU per operation.
func (s stepData) commitCount(text string) string {
	if s.sum.Events.commitsUnread() {
		return "-"
	}
	return text
}

// commitsUnreadNote defines commitsUnreadMark under a table, when a row has it: subject names the
// table's cells that depend on the commit rows, and verb is "show" or "shows" to agree with it.
func commitsUnreadNote(md *markdown, marked bool, subject, verb string) {
	if marked {
		md.line("\n%s: loadgen could not read the run's rows of public.loadtest_event_commits (summary.json `events.commits_error` says why: a database without commit-trigger.sql, or Postgres not reachable), so %s %s `-`, not a measured 0, and the step failed.",
			commitsUnreadMark, subject, verb)
	}
}

// markdown is TABLES.md as it is written.
type markdown struct {
	strings.Builder
}

func (m *markdown) line(format string, args ...any) { fmt.Fprintf(m, format+"\n", args...) }

func (m *markdown) row(cells ...string) { m.line("| %s |", strings.Join(cells, " | ")) }

func (m *markdown) header(cells ...string) {
	m.row(cells...)
	m.line("|%s", strings.Repeat("---|", len(cells)))
}

// emptyRow is a row of label, then "-" in each of the other columns.
func (m *markdown) emptyRow(label string, columns int) {
	cells := []string{label}
	for range columns - 1 {
		cells = append(cells, "-")
	}
	m.row(cells...)
}

func renderTables(steps []stepData) string {
	var md markdown
	md.line("# Load test tables\n")
	setAsideNote(&md, steps)
	md.line("One row per step. Latencies are ms over the measured window; cores are CPU-seconds per second.\n")
	for _, t := range tableDefinitions {
		t.render(&md, steps, t)
	}
	return md.String()
}

// refusalCells are the three cells of a refusalSummary: the refusal codes in refusalCodes' order,
// the connection failures (connect timeout / refused / reset / response timeout) and the refusal
// latency p50 / p99. Each is "-" in a summary.json that predates refusals.
func refusalCells(r refusalSummary) (codes, conn, ms string) {
	if r.Codes == nil {
		return "-", "-", "-"
	}
	counts := func(m map[string]int, keys []string) string {
		cells := make([]string, len(keys))
		for i, k := range keys {
			cells[i] = num(float64(m[k]), 0)
		}
		return strings.Join(cells, " / ")
	}
	return counts(r.Codes, refusalCodes), counts(r.ConnectionFailures, connFailureClasses), pair(r.RefusalMs, p50, p99, 0)
}

func eventsTable(md *markdown, steps []stepData, table tableDefinition) {
	md.line("## %s\n", table.title)
	table.header(md)
	below, exited, unread := false, false, false
	for _, s := range steps {
		c, e, q := s.sum.Config, s.sum.Events, s.sum.Requests
		start := "-"
		if s.meta != nil && !s.meta.WindowStart.IsZero() {
			start = s.meta.WindowStart.UTC().Format("2006-01-02 15:04:05")
		}
		unread = unread || e.commitsUnread()
		// The targets are the 1x rates times the schedule's time-weighted mean factor.
		mean := c.Schedule.meanFactor()
		events := "0"
		if c.EventsPerS > 0 {
			events = fmt.Sprintf("%s / %s / %s", num(c.EventsPerS*mean, 2), num(e.OfferedPerS, 2), s.commitCount(num(e.CommittedPerS, 2)))
		}
		receipts := s.commitCount(fmt.Sprintf("%s / %s", num(float64(e.IssueTopicReceipts), 0), num(float64(e.ExpectedIssueTopicReceipts), 0)))
		reqRate := "0"
		share := "-"
		if c.RequestsPerS > 0 {
			reqRate = num(c.RequestsPerS*mean, 1) + " / " + num(q.SentPerS, 1)
			if q.BelowTarget {
				reqRate += " " + belowTargetMark
				below = true
			}
		}
		if q.Sent > 0 {
			share = num(100*float64(q.OK2xx)/float64(q.Sent), 1) + "%"
		}
		if len(s.sum.StackExits) > 0 {
			exited = true
		}
		wCodes, wConn, wMs := refusalCells(e.Refusals)
		rCodes, rConn, rMs := refusalCells(q.Refusals)
		md.row(s.commitsLabel(), start, num(float64(c.Sessions), 0), events,
			fmt.Sprintf("%s / %s", num(float64(e.WriteErrors.Non2xx), 0), num(float64(e.WriteErrors.Transport), 0)),
			wCodes, wConn, wMs,
			pair(e.DeliveryMsFromArrival, p50, p99, 0), pair(e.DeliveryMsFromCommit, p50, p99, 0), receipts,
			reqRate, share, pair(q.LatencyMs, p50, p99, 0), rCodes, rConn, rMs, num(float64(q.DroppedInflightCap), 0))
	}
	if below {
		md.line("\n%s: the step sent fewer than %s of its target requests per second, so its request columns describe a lighter load than its name.", belowTargetMark, requestRateFloor)
	}
	if exited {
		md.line("\n(<process> exited): that stack process exited during the step (summary.json `stack_exits`), so the step failed and its row, in every table here, does not measure the load.")
	}
	failedNote(md, slices.ContainsFunc(steps, func(s stepData) bool { return s.failed }))
	commitsUnreadNote(md, unread, "the committed events/s, the delivery latencies from arrival and from commit, and the issue-topic receipts", "show")
}

// pacingTable is one row per step: what its generators sent against their schedule in the
// window, how late its latest arrival of each kind was, whether that set it aside (pacing.go),
// and the API listener's accept backlog and the box's TCP opens per second (accept.go). A
// summary.json from before these readings has none, and its cells are `-`.
func pacingTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Sent is when the generator let an arrival go, scheduled when its schedule put it: an arrival counts in its scheduled second unless it was sent more than %s late, and then in the second it was sent. A second is judged against at least %d scheduled arrivals, and a step whose generator sent more than %s over a second's schedule in the window, or recorded nothing scheduled of a kind the step was to send, is set aside. Max lateness is the most any arrival the window's schedule held was sent after its time.\n",
		lateTolerance, minJudgedSchedule, percent(overScheduleLimit))
	table.header(md)
	var unmeasured []string
	for _, s := range steps {
		cells := []string{s.label()}
		if p := s.sum.Pacing; p != nil {
			cells = append(cells, p.Requests.sentCell(), overCell(p.Requests.MaxOver, p.Requests.MaxOverSecond), latenessCell(p.Requests.MaxLatenessMs),
				p.Events.sentCell(), overCell(p.Events.MaxOver, p.Events.MaxOverSecond), latenessCell(p.Events.MaxLatenessMs),
				s.sum.SetAside.cell())
		} else {
			cells = append(cells, "-", "-", "-", "-", "-", "-", "-")
		}
		a := s.sum.Accept
		cells = append(cells, a.backlogCell(), a.aboveHalfCell(), a.opensCell())
		md.row(cells...)
		if a == nil {
			continue
		}
		for _, why := range []string{a.BacklogError, a.LimitError, a.OpensError} {
			if why != "" {
				unmeasured = append(unmeasured, fmt.Sprintf("- %s: %s.", s.name, mdEscape(why)))
			}
		}
	}
	if len(unmeasured) > 0 {
		md.line("\nNot measured (summary.json `accept`), so the cells read `-` and not 0:\n")
		md.line("%s", strings.Join(unmeasured, "\n"))
	}
}

// populationsTable is one row per population of each step that drove two (summary.json
// `populations`): production's own load from seed.json beside the spec loop's from the loop
// seed, so the report shows what each carried at every factor. The step's own row in the table
// above counts the two together. It is absent when no step drove two populations.
func populationsTable(md *markdown, steps []stepData, table tableDefinition) {
	if !slices.ContainsFunc(steps, func(s stepData) bool { return len(s.sum.Populations) > 0 }) {
		return
	}
	table.heading(md)
	md.line("One row per population of a step that drove both (`loadgen run -seed` with `-loop-seed`): the baseline is production's own load, drawn from `seed.json` with its event mix and the production routes loadgen holds embedded, and the loop's is drawn from the loop seed with `-loop-event-mix` and `-route-mix`. The step's row in the table above counts the two together.\n")
	table.header(md)
	unread := false
	for _, s := range steps {
		mean := s.sum.Config.Schedule.meanFactor()
		for _, p := range s.sum.Populations {
			unread = unread || p.Events.commitsUnread()
			events := "0"
			if p.EventsPerS > 0 {
				events = fmt.Sprintf("%s / %s / %s", num(p.EventsPerS*mean, 2), num(p.Events.OfferedPerS, 2), s.commitCount(num(p.Events.CommittedPerS, 2)))
			}
			reqRate := "0"
			share := "-"
			if p.RequestsPerS > 0 {
				reqRate = num(p.RequestsPerS*mean, 1) + " / " + num(p.Requests.SentPerS, 1)
			}
			if p.Requests.Sent > 0 {
				share = num(100*float64(p.Requests.OK2xx)/float64(p.Requests.Sent), 1) + "%"
			}
			md.row(s.commitsLabel(), p.Name, mdCell(p.Seed), mdCell(p.EventMix.Name), events,
				fmt.Sprintf("%s / %s", num(float64(p.Events.WriteErrors.Non2xx), 0), num(float64(p.Events.WriteErrors.Transport), 0)),
				pair(p.Events.DeliveryMsFromArrival, p50, p99, 0),
				s.commitCount(fmt.Sprintf("%s / %s", num(float64(p.Events.IssueTopicReceipts), 0), num(float64(p.Events.ExpectedIssueTopicReceipts), 0))),
				reqRate, share, pair(p.Requests.LatencyMs, p50, p99, 0))
		}
	}
	commitsUnreadNote(md, unread, "each population's committed events/s, its delivery latency from arrival and its issue-topic receipts", "show")
}

func kindsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Write ms p50 / p99 over 2xx writes, then committed / offered.\n")
	table.header(md)
	unread := false
	for _, s := range steps {
		unread = unread || s.sum.Events.commitsUnread()
		cells := []string{s.commitsLabel()}
		for _, k := range eventKinds {
			ks, ok := s.sum.Events.ByKind[k]
			if !ok || ks.Offered == 0 {
				cells = append(cells, "-")
				continue
			}
			committed := s.commitCount(num(float64(ks.Committed), 0))
			cells = append(cells, fmt.Sprintf("%s (%s / %s)", pair(ks.WriteMs, p50, p99, 0), committed, num(float64(ks.Offered), 0)))
		}
		md.row(cells...)
	}
	commitsUnreadNote(md, unread, "the committed counts of each kind", "show")
}

func resourcesTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	// The working-set column exists only when a step holds cgroup.json.
	withCgroup := slices.ContainsFunc(steps, func(s stepData) bool { return s.cgroup != nil })
	if withCgroup {
		table.header(md)
	} else {
		table.header(md, cgroupWorkingSetH)
	}
	marked, unread, cgFailed, cgUnmeasured, memStats := false, false, false, false, false
	for _, s := range steps {
		unread = unread || s.sum.Events.commitsUnread()
		busyBefore := boxBusyBeforeCell(s.meta)
		label := s.commitsLabel()
		// With no sampler window every cell is "-" but box busy before / gate, which are meta.json's
		// readings, not the sampler's, and the cells that cgroup.json gives.
		dispatch, pgCores, listener, nats, loadgen, proxy, busy, rss := "-", "-", "-", "-", "-", "-", "-", "-"
		heap, goroutines, pool, pgMax, lockWait, perOp, throttled := "-", "-", "-", "-", "-", "-", "-"
		r := s.sum.Resources
		if r != nil {
			marked = marked || r.failedReads() > 0
			label = withFailedReads(label, r.failedReads())
			cores := func(name string, d int) string {
				v, ok := r.CPUCoresMean[name]
				if !ok {
					return "-"
				}
				return num(v, d)
			}
			if v, ok := r.CPUCoresMean["dispatch"]; ok {
				dispatch = num(v, 2) + " / " + num(r.CPUCoresPeak5s["dispatch"], 2)
			}
			pgCores, listener, nats, loadgen, proxy = cores("postgres", 2), cores("listener", 3), cores("nats", 3), cores("loadgen", 2), cores("proxy", 2)
			busy = num(100*r.SysBusyFrac, 0) + "%"
			if v, ok := r.RSSMiBMax["dispatch"]; ok {
				rss = num(v, 0)
			}
			goroutines, pool = pair(r.Goroutines, p50, smax, 0), pair(r.PoolAcquireGoroutines, p50, smax, 0)
			var old bool
			heap, old = heapCell(r)
			memStats = memStats || old
			if r.DispatchCPUSPerOp != nil {
				perOp = num(*r.DispatchCPUSPerOp, 4)
			}
			if st, ok := r.PGConnsByState["active|Lock"]; ok {
				lockWait = num(st.P50, 0)
			} else if r.PGConnsTotal.N > 0 {
				lockWait = "0"
			}
			if r.PGConnsTotal.N > 0 {
				pgMax = num(r.PGConnsTotal.Max, 0)
			}
			if r.CPUThrottledPeriods != nil && r.CPUThrottledMs != nil {
				throttled = num(float64(*r.CPUThrottledPeriods), 0) + " / " + num(*r.CPUThrottledMs, 0)
			}
		}
		workingSet := "-"
		if s.cgroup != nil {
			c := s.cgroup.resources()
			dispatch, pgCores, listener, nats, loadgen, workingSet = c.dispatch, c.postgres, c.listener, c.nats, c.loadgen, c.workingSet
			// The operations are the ones summary.json's figure counts: committed events and sent
			// requests, unknown when the commit rows were not read.
			ops := s.sum.Events.Committed + s.sum.Requests.Sent
			if (r == nil || r.DispatchCPUSPerOp == nil) && c.dispatchCPUS != nil && !s.sum.Events.commitsUnread() && ops > 0 {
				perOp = num(*c.dispatchCPUS/float64(ops), 4)
			}
			cgFailed = cgFailed || c.failed
			cgUnmeasured = cgUnmeasured || len(c.unmeasured) > 0
			if m := c.mark(); m != "" {
				label += " " + m
			}
		}
		cells := []string{label, dispatch, pgCores, listener, nats, loadgen, proxy, busy, busyBefore, rss}
		if withCgroup {
			cells = append(cells, workingSet)
		}
		md.row(append(cells, heap, goroutines, pool, pgMax, lockWait, perOp, throttled)...)
	}
	failedReadsNote(md, marked, fmt.Sprintf("the %s sampler's reads of pg_stat_activity (a failed connect included) and of Dispatch's goroutine and heap profiles", seconds(sampleInterval)),
		"`resources.pg_read_errors` and `resources.pprof_read_errors`")
	md.line("\nheap live: the in-use bytes of Dispatch's heap profile (`/debug/pprof/heap`), read every %s by a run given -heap-samples, and `-` in a run without it: a sampled estimate of the live heap, not runtime.MemStats HeapInuse.", seconds(heapReadEvery))
	md.line("\n%s: the box's busy share over %s just before the step (`meta.json` `box_busy_before`), then the reading of run-step.sh's quiet-box gate the step started on, at or under `LOADTEST_MAX_BUSY_BEFORE` (`box_busy_gate`); `-` for a reading not taken, as by a step run without the gate.", busyBeforeHeader, seconds(boxBusyBeforeWindow))
	// Dispatch's own throttling on a cluster copy is the cluster sampler's; the note names
	// cgroup.json only in a table that holds one, as a table without it names no cgroup.
	dispatchThrottled := "the cluster sampler's `throttled_s`"
	if withCgroup {
		dispatchThrottled = "`cgroup.json`'s `throttled_s`"
	}
	md.line("\n%s: how often and how long CFS stopped the processes of the pod `loadgen run` ran in over the window, for passing that pod's CPU quota, from its `cpu.stat` at the window's start and end (`resources.cpu_throttled_periods`, `resources.cpu_throttled_ms`); `-` is a step that read no `cpu.stat`. On the local stack that pod is the server's too, and a pinned server is stopped with the rest of it, so a step whose cell is not 0 / 0 ran with its server throttled; on a cluster copy it is the runner pod alone, and Dispatch's throttling is %s.", podThrottledH, dispatchThrottled)
	if memStats {
		md.line("\n%s: the step ran before the sampler read the heap profile, so its heap cell is runtime.MemStats HeapInuse from `/debug/pprof/heap?debug=1` (summary.json `resources.heap_inuse_mib`), a different metric that is not comparable with a heap live cell.", memStatsHeapMark)
	}
	commitsUnreadNote(md, unread, "the Dispatch CPU-s per operation (its operations count the committed writes)", "shows")
	cgroupNotes(md, withCgroup, cgFailed, cgUnmeasured)
}

// podThrottledH is the Resources table's column of the CFS throttling of the pod loadgen run ran
// in, over the window.
const podThrottledH = "pod CPU throttled periods / ms"

// boxBusyBeforeCell is the Resources table's box busy before / gate cell: meta.json's
// box_busy_before, then box_busy_gate, the quiet-box gate's reading the step started on, each "-"
// when not read; "-" alone without meta.json or without either reading.
func boxBusyBeforeCell(m *metaFile) string {
	if m == nil || (m.BoxBusyBefore == nil && m.BoxBusyGate == nil) {
		return "-"
	}
	reading := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return num(100**v, 0) + "%"
	}
	return reading(m.BoxBusyBefore) + " / " + reading(m.BoxBusyGate)
}

// memStatsHeapMark follows the heap cell of an older run's step, whose summary.json holds
// runtime.MemStats HeapInuse in place of the heap profile's in-use bytes.
const memStatsHeapMark = "(MemStats HeapInuse, older run)"

// heapCell is the Resources table's heap cell, p50 / max: the heap profile's in-use MiB, or, for
// an older run's summary (old), its MemStats HeapInuse followed by memStatsHeapMark.
func heapCell(r *resourcesSummary) (cell string, old bool) {
	if r.MemStatsHeapInuseMiB == nil {
		return pair(r.HeapLiveMiB, p50, smax, 0), false
	}
	cell = pair(*r.MemStatsHeapInuseMiB, p50, smax, 0)
	if cell == "-" {
		return cell, false
	}
	return cell + " " + memStatsHeapMark, true
}

// sessionDeliveryTable is how the sessions took their messages (the listener's relay of their
// consumers), the delivery latency from publish, the events lost, and what the listener and
// nats-server spent on it, early and late in the window.
func sessionDeliveryTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	table.header(md)
	unread := false
	for _, s := range steps {
		e, r := s.sum.Events, s.sum.Resources
		unread = unread || e.commitsUnread()
		sessions, frames := "-", "-"
		if d := s.sum.Sessions.Delivery; d != nil {
			sessions = fmt.Sprintf("%d / %d", d.ConsumerSessions, d.NoConsumerSessions+d.Unanswered)
			frames = fmt.Sprintf("%d / %d / %d", d.Frames, d.Duplicates, d.Redelivered)
		}
		lost := s.commitCount(num(float64(e.Missing), 0))
		trendCores, trendRSS := func(string) string { return "-" }, func(string) string { return "-" }
		consumers, pulls, api := "-", "-", "-"
		if r != nil {
			trendCores = func(name string) string {
				t, ok := r.Trends[name]
				if !ok {
					return "-"
				}
				return num(t.CoresFirstThird, 3) + " / " + num(t.CoresLastThird, 3)
			}
			trendRSS = func(name string) string {
				t, ok := r.Trends[name]
				if !ok {
					return "-"
				}
				return fmt.Sprintf("%s / %s (%s)", num(t.RSSMiBFirstThird, 0), num(t.RSSMiBLastThird, 0), num(r.RSSMiBMax[name], 0))
			}
			if r.JSConsumersMax != nil {
				consumers = num(*r.JSConsumersMax, 0)
			}
			if r.PullRequestsPerS != nil && r.SessionPullRequestsPerS != nil {
				pulls = num(*r.PullRequestsPerS, 1) + " / " + num(*r.SessionPullRequestsPerS, 1)
			}
			if r.JSAPIPerS != nil {
				api = num(*r.JSAPIPerS, 1)
			}
		}
		md.row(s.commitsLabel(), sessions, pair(e.DeliveryMsFromPublish, p50, p99, 0), pair(e.DeliveryMsFromArrival, p50, p99, 0), lost, frames,
			trendCores("listener"), trendRSS("listener"), trendCores("nats"), trendRSS("nats"),
			streamConsumersCell(s.sum.Sessions), consumers, pulls, api)
	}
	md.line("\nA relay frame is a session's receipt, and the delivery latency from publish is its receipt time minus the stream's store time of the event (the frame's `Envoy-Stored-At`). Lost is the expected issue-topic receipts minus those got. A step with any session without a consumer measured a path that delivers nothing to it.")
	md.line("\nThe two consumer columns count different things. `%s` is that stream's own `consumer_count`, read before the sessions register and after the load, beside the sessions the step registered; `?` is a count the run did not get, never a measured 0. The step fails when the end count stands more than %d times those sessions above the start count. `%s` is the `/jsz` count of every consumer the server holds, the key-value buckets' watchers among them.", streamConsumersHeader, consumersPerSession, jsConsumersHeader)
	commitsUnreadNote(md, unread, "the delivery latencies and the receipts lost", "show")
}

// streamConsumersCell is ENVOY_NOTIFICATIONS's consumer_count at the step's start and end with
// the sessions the step registered, the denominator the step's health rule uses
// (errStreamConsumers). A count the run did not get shows as "?", so a failed read is never read
// as a stream that held no consumer.
func streamConsumersCell(s sessionsSummary) string {
	count := func(n *int) string {
		if n == nil {
			return "?"
		}
		return num(float64(*n), 0)
	}
	return fmt.Sprintf("%s / %s (%s)", count(s.StreamConsumers.Start), count(s.StreamConsumers.End), num(float64(s.Registered), 0))
}

// failedReadsNote defines the failed-reads mark under a table, when a row has it: what names the
// reads that failed, saying what a failed read covers, and keys the summary.json keys that count
// the failures.
func failedReadsNote(md *markdown, marked bool, what, keys string) {
	if marked {
		md.line("\n(<n> failed reads), or (1 failed read): %s failed n times (summary.json %s); those reads enter no statistic, and a cell with no successful read shows `-`, not 0.", what, keys)
	}
}

func commitOrderLockTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Sampled every %s from %s into the window to its end. If the window is shorter, sampling starts at the window start.\n", seconds(lockProbeInterval), seconds(lockProbeDelay))
	table.header(md)
	marked := false
	for _, s := range steps {
		l := s.sum.CommitOrderLock
		marked = marked || l.Errors > 0
		if l.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), l.Errors), len(table.columns))
			continue
		}
		holds := "-"
		if l.HoldMs.N > 0 {
			holds = fmt.Sprintf("%s / %s / %s", num(l.HoldMs.P50, 0), num(l.HoldMs.P90, 0), num(l.HoldMs.P99, 0))
		}
		var doing []string
		for i, d := range l.HolderDoing {
			if i == maxLockHoldersShown {
				break
			}
			what := d.What
			if len(what) > lockHolderTextLimit {
				what = what[:lockHolderTextLimit]
			}
			doing = append(doing, fmt.Sprintf("%s %s%%", mdEscape(what), num(100*d.Share, 0)))
		}
		md.row(withFailedReads(s.label(), l.Errors), num(100*l.HeldFraction, 0)+"%", pair(l.Waiters, p50, smax, 0), holds, num(float64(l.HoldsObserved), 0), strings.Join(doing, "; "))
	}
	failedReadsNote(md, marked, "the probe's connect or read of pg_locks", "`commit_order_lock.errors`")
}

// liveTransport is the dashboard stream the step's streams ran on, from summary.json's
// config.dashboard (probeDashboard). A step of a run that wrote live.transport instead (ws, sse
// or none) is read from that field; a step of a run from before either has neither, and every
// one of those followed the live socket.
func (s stepData) liveTransport() string {
	if s.sum.Config.Dashboard != "" {
		return s.sum.Config.Dashboard
	}
	// An older run of this branch wrote live.transport instead: sse for the SSE endpoint, under
	// the name dashboardSSE carries; ws for the live socket; and none for a step with -live 0,
	// which opened no stream and reads here as the live socket, as a step with neither field does.
	if s.sum.Live.Transport == dashboardSSE {
		return dashboardSSE
	}
	return dashboardLive
}

func liveTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("NATS: every issue-topic receipt of a primary event. Live: the event frames of the dashboard streams that arrived in the window; from write response counts only the frames that carry the primary event of a committed in-window write with a 2xx status.\n")
	// The transport is a column only where it is worth one: every step on the dashboard live
	// socket is the table as it was.
	named := slices.ContainsFunc(steps, func(s stepData) bool { return s.liveTransport() != dashboardLive })
	if named {
		table.header(md)
	} else {
		table.header(md, liveTransportHeader)
	}
	unread := false
	for _, s := range steps {
		live, e := s.sum.Live, s.sum.Events
		unread = unread || e.commitsUnread()
		cells := []string{s.commitsLabel(), pair(e.DeliveryMsFromSent, p50, p99, 0), pair(live.FrameMsFromCreatedAt, p50, p99, 0),
			pair(live.FrameMsFromWriteResponse, p50, p99, 0), num(float64(live.Frames), 0), num(float64(live.OrderViolations), 0)}
		if named {
			cells = append(cells, s.liveTransport())
		}
		md.row(cells...)
	}
	if named {
		md.line("\n%s: how the step's dashboard streams followed the event feed. `%s`: the dashboard live socket, `GET /ws/live`. `%s`: the SSE endpoint `GET /api/v1/events`, which a Dispatch that serves no such socket is followed on instead. A step whose summary.json has no `config.dashboard` is read from the older `live.transport` (`sse` there is this `%s`, `ws` and `none` are `%s`), and a step with neither field reads `%s`.",
			liveTransportHeader, dashboardLive, dashboardSSE, dashboardSSE, dashboardLive, dashboardLive)
	}
	commitsUnreadNote(md, unread, "the NATS delivery latencies from sent and the live frame latencies from write response (both take only committed writes' primary events)", "show")
}

func ungrantedTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Every ungranted heavyweight lock in pg_locks, sampled every %s from %s into the window to its end. If the window is shorter, sampling starts at the window start. Up to %d locks per step, most samples with a waiter first.\n",
		seconds(ungrantedLockInterval), seconds(lockProbeDelay), maxUngrantedLocksShown)
	table.header(md)
	marked := false
	for _, s := range steps {
		u := s.sum.UngrantedLocks
		marked = marked || u.Errors > 0
		if u.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), u.Errors), len(table.columns))
			continue
		}
		var locks, pairs []string
		for i, g := range u.Groups {
			if i == maxUngrantedLocksShown {
				break
			}
			locks = append(locks, fmt.Sprintf("%s %s %s %s%%, %s / %s", mdCell(g.LockType), mdCell(g.Target), mdCell(g.Mode),
				num(100*g.ShareWithWaiter, 0), num(g.WaitersP50, 0), num(g.WaitersMax, 0)))
			top := "-"
			if len(g.TopPairs) > 0 {
				p := g.TopPairs[0]
				top = fmt.Sprintf("%s → %s (%s)", mdCell(p.WaiterQuery), mdCell(p.BlockerQuery), num(float64(p.Count), 0))
			}
			pairs = append(pairs, top)
		}
		lockText, pairText := "-", "-"
		if len(locks) > 0 {
			lockText, pairText = strings.Join(locks, "; "), strings.Join(pairs, "; ")
		}
		md.row(withFailedReads(s.label(), u.Errors), num(100*u.ShareWithAny, 0)+"%", lockText, pairText)
	}
	failedReadsNote(md, marked, "the sampler's connect or read of pg_locks", "`ungranted_locks.errors`")
}

func xidTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	table.header(md)
	marked := false
	for _, s := range steps {
		r := s.sum.Resources
		switch {
		case r != nil && r.XIDsPerS != nil:
			md.row(s.label(), num(*r.XIDsPerS, 1))
		case r != nil && r.XIDReadError != "":
			// The probe makes one rate from its connect and two reads: a failure of any is one
			// failed read, which leaves no rate.
			marked = true
			md.emptyRow(withFailedReads(s.label(), 1), len(table.columns))
		default:
			md.emptyRow(s.label(), len(table.columns))
		}
	}
	if marked {
		md.line("\n(1 failed read): the probe's connect or one of its two reads failed; summary.json `resources.xid_read_error` holds the error.")
	}
}

func xidHoldsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Dispatch's transactions sampled in pg_stat_activity over the whole window, at the interval of each row (off: `-xact-interval 0`). ms p50 / p99 / max over the transactions seen holding a transaction id.\n")
	table.header(md)
	marked := false
	triple := func(s stat) string {
		if s.N == 0 {
			return "-"
		}
		return fmt.Sprintf("%s / %s / %s", num(s.P50, 0), num(s.P99, 0), num(s.Max, 0))
	}
	for _, s := range steps {
		x := s.sum.XIDHolds
		switch {
		case x == nil: // a summary.json from a loadgen without the sampler
			md.emptyRow(s.label(), len(table.columns))
			continue
		case x.IntervalMs == 0:
			cells := []string{s.label(), "off"}
			for range len(table.columns) - 2 {
				cells = append(cells, "-")
			}
			md.row(cells...)
			continue
		}
		marked = marked || x.Errors > 0
		if x.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), x.Errors), len(table.columns))
			continue
		}
		var longest []string
		for _, h := range x.LongestXIDHolders {
			longest = append(longest, fmt.Sprintf("%s %s", num(h.HoldMs, 0), mdCell(h.Query)))
		}
		longestText := "-"
		if len(longest) > 0 {
			longestText = strings.Join(longest, "; ")
		}
		md.row(withFailedReads(s.label(), x.Errors), fmt.Sprintf("%s (%s)", num(x.IntervalMs, 0), num(x.SamplesPerS, 0)),
			num(float64(x.XIDHolders), 0)+" / "+num(float64(x.CommittedEvents), 0), triple(x.XIDHoldMs), triple(x.XactMs),
			triple(x.IdleInXactWithXIDMs), triple(x.IdleInXactNoXIDMs), longestText)
	}
	failedReadsNote(md, marked, "the sampler's read of pg_stat_activity", "`xid_holds.errors`")
}

func editorsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Browser editors on document websockets. Updates, latencies and markers count the updates scheduled in the window; connects, connect failures and closes count the whole step. Relay: one editor's send to another editor's receipt of that update on the same document. Durable: send to the marker's row in doc_updates, ±%d ms.\n", durableProbeInterval.Milliseconds())
	table.header(md)
	var single, notes []string
	// counted is a count map as "<total> (<key> <n>, ...)", most frequent first, or "0".
	counted := func(m map[string]int) string {
		total := 0
		var parts []string
		for _, kv := range byCount(m) {
			total += kv.v
			parts = append(parts, fmt.Sprintf("%s %s", mdCell(kv.k), num(float64(kv.v), 0)))
		}
		if total == 0 {
			return "0"
		}
		return num(float64(total), 0) + " (" + strings.Join(parts, ", ") + ")"
	}
	for _, s := range steps {
		e := s.sum.Editors
		if e == nil {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		if len(e.SingleEditorDocs) > 0 {
			single = append(single, fmt.Sprintf("%s: %s", s.label(), strings.Join(e.SingleEditorDocs, ", ")))
		}
		durable := "-"
		if e.DurableNote == "" {
			durable = fmt.Sprintf("%s (%s / %s)", pair(e.DurableMs, p50, p99, 0), num(float64(e.MarkersFound), 0), num(float64(e.Markers), 0))
		} else {
			notes = append(notes, fmt.Sprintf("%s: durable latency %s", s.label(), e.DurableNote))
		}
		var closes []string
		for _, kv := range byCount(e.Closes) {
			closes = append(closes, fmt.Sprintf("%s: %s", mdCell(kv.k), num(float64(kv.v), 0)))
		}
		closeText := "0"
		if len(closes) > 0 {
			closeText = strings.Join(closes, "; ")
		}
		md.row(s.label(), fmt.Sprintf("%s on %s (%s)", num(float64(e.Editors), 0), num(float64(e.Docs), 0), num(float64(len(e.SingleEditorDocs)), 0)),
			num(e.TargetPerS, 1)+" / "+num(e.SentPerS, 1),
			fmt.Sprintf("%s / %s / %s", num(float64(e.Sent), 0), num(float64(e.Acknowledged), 0), num(float64(e.Refused), 0)),
			counted(e.NotSent), pair(e.RelayMs, p50, p99, 0), durable,
			num(float64(e.Connects), 0)+" / "+counted(e.ConnectFailures), closeText)
	}
	if len(single) > 0 {
		md.line("\nDocuments with one editor, which have no relay latency: %s.", strings.Join(single, "; "))
	}
	for _, n := range notes {
		md.line("\n%s.", strings.TrimSuffix(n, "."))
	}
}

func roomsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Round trips: the latency proxy's count of Dispatch's round trips (each Sync and simple Query) from the window's start to its end; room work names a room table or the document's advisory lock. Connections held by rooms: backends holding or waiting for a document advisory lock, or running a statement on doc_updates, every %d ms in a step with editors. Batches: dispatch_rooms on /debug/vars. Versions: artifact_versions' growth, and the proxy's timing of its inserts.\n", roomSamplerInterval.Milliseconds())
	table.header(md)
	var notes []string
	marked := false
	for _, s := range steps {
		r := s.sum.Rooms
		if r == nil {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		trips, perUpdate := "-", "-"
		if rt := r.RoundTrips; rt != nil {
			trips = num(float64(rt.Room), 0) + " / " + num(float64(rt.All), 0)
			if rt.RoomPerUpdate != nil {
				perUpdate = num(*rt.RoomPerUpdate, 2)
			}
			if rt.UnparsedConnections > 0 {
				notes = append(notes, fmt.Sprintf("%s: the proxy could not follow %s connections, whose round trips are not counted", s.label(), num(float64(rt.UnparsedConnections), 0)))
			}
		} else {
			notes = append(notes, fmt.Sprintf("%s: round trips not measured: %s", s.label(), r.RoundTripsNote))
		}
		// The room sampler's failed reads mark the row, as the other probes' tables do.
		failedReads := 0
		held, share := "-", "-"
		if c := r.Connections; c != nil {
			failedReads = c.Errors
			if c.Held.N > 0 {
				held = fmt.Sprintf("%s / %s / %s", num(c.Held.P50, 0), num(c.Held.P99, 0), num(c.Held.Max, 0))
				if c.SharedPoolShare != nil {
					share = num(100**c.SharedPoolShare, 0) + "%"
				}
			}
		}
		marked = marked || failedReads > 0
		batches, sizes := r.BatchesNote, r.BatchesNote
		if b := r.Batches; b != nil {
			batches = fmt.Sprintf("%s / %s / %s", num(float64(b.AppendBatches), 0), num(float64(b.AppendedUpdates), 0), num(float64(b.AppendRoundTrips), 0))
			sizes = batchSizesText(b.BatchSizes)
		}
		v := r.Versions
		kibPerS, written := "-", "-"
		if v.BytesPerS != nil {
			kibPerS = num(*v.BytesPerS/1024, 1)
		}
		if v.Written != nil {
			written = num(float64(*v.Written), 0)
		}
		if v.Note != "" {
			notes = append(notes, fmt.Sprintf("%s: artifact_versions not read: %s", s.label(), v.Note))
		}
		inserts := "-"
		if v.InsertCount != nil && v.InsertTotalMs != nil {
			inserts = fmt.Sprintf("%s (%s, %s)", pair(v.InsertMs, p50, p99, 1), num(float64(*v.InsertCount), 0), num(*v.InsertTotalMs, 0))
		}
		md.row(withFailedReads(s.label(), failedReads), trips, perUpdate, held, share, mdCell(batches), mdCell(sizes), kibPerS, written, inserts)
	}
	failedReadsNote(md, marked, "the room sampler's read of pg_locks and pg_stat_activity", "`rooms.connections.errors`")
	for _, n := range notes {
		md.line("\n%s.", strings.TrimSuffix(n, "."))
	}
}

func routesTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("p50 / p99 ms (failures, non-2xx or transport, / count; then the refusals among the failures, by code, when there were any).\n")
	// Each step's label stands in for the <step name> column in the help.
	cells := make([]string, 1, 1+len(steps))
	cells[0] = table.column(routeHeader).header
	routes := map[string]bool{}
	for _, s := range steps {
		cells = append(cells, s.label())
		for name := range s.sum.Requests.Routes {
			routes[name] = true
		}
	}
	md.header(cells...)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		cells := []string{mdEscape(name)}
		for _, s := range steps {
			r, ok := s.sum.Requests.Routes[name]
			if !ok {
				cells = append(cells, "-")
				continue
			}
			var refused []string
			for _, code := range refusalCodes {
				if n := r.Refusals[code]; n > 0 {
					refused = append(refused, code+" "+num(float64(n), 0))
				}
			}
			counts := num(float64(r.Failures), 0) + "/" + num(float64(r.Count), 0)
			if len(refused) > 0 {
				counts += "; " + strings.Join(refused, ", ")
			}
			cells = append(cells, fmt.Sprintf("%s (%s)", pair(r.LatencyMs, p50, p99, 0), counts))
		}
		md.row(cells...)
	}
}

// poolNames is the pools of a step's metrics in table order: requests first, then by name.
func poolNames(pools map[string]poolMetrics) []string {
	names := slices.Sorted(maps.Keys(pools))
	slices.SortStableFunc(names, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == "requests":
			return -1
		case b == "requests":
			return 1
		}
		return 0
	})
	return names
}

// optNum is *v with d decimals, "-" when v is nil.
func optNum(v *float64, d int) string {
	if v == nil {
		return "-"
	}
	return num(*v, d)
}

// keyedPair is "m[a] / m[b]", each "-" when absent, or "-" alone when m is empty.
func keyedPair(m map[string]float64, a, b string, d int) string {
	if len(m) == 0 {
		return "-"
	}
	cell := func(k string) string {
		if v, ok := m[k]; ok {
			return num(v, d)
		}
		return "-"
	}
	return cell(a) + " / " + cell(b)
}

func poolsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("From Dispatch's /metrics, scraped with each %s sample in the window: maxima over the samples, deltas from the first to the last. A step whose Dispatch serves no /metrics has every metrics sample skipped.\n", seconds(sampleInterval))
	table.header(md)
	for _, s := range steps {
		m := s.sum.Metrics
		scraped := num(float64(m.Scraped), 0) + " / " + num(float64(m.Skipped), 0)
		if m.Scraped == 0 {
			cells := []string{s.label(), scraped}
			for range len(table.columns) - 2 {
				cells = append(cells, "-")
			}
			md.row(cells...)
			continue
		}
		var waiting, inUse, acquire []string
		for _, p := range poolNames(m.Pools) {
			pm := m.Pools[p]
			waiting = append(waiting, p+" "+optNum(pm.WaitingMax, 0))
			inUse = append(inUse, p+" "+optNum(pm.InUseMax, 0))
			p99 := optNum(pm.AcquireP99Ms, 0)
			if pm.AcquireP99AboveMs != nil {
				p99 = ">" + num(*pm.AcquireP99AboveMs, 0)
			}
			acquire = append(acquire, p+" "+p99)
		}
		list := func(xs []string) string {
			if len(xs) == 0 {
				return "-"
			}
			return strings.Join(xs, ", ")
		}
		settlements := "-"
		if m.SettlementsRunningMax != nil || m.SettlementsWaitingMax != nil {
			settlements = optNum(m.SettlementsRunningMax, 0) + " / " + optNum(m.SettlementsWaitingMax, 0)
		}
		md.row(s.label(), scraped, list(waiting), list(inUse), list(acquire), optNum(m.CheckoutsPerRequest, 2),
			keyedPair(m.HTTPQueuedMax, "read", "write", 0), keyedPair(m.HTTPInFlightMax, "read", "write", 0),
			keyedPair(m.HTTPRefused, "queue_full", "wait_exceeded", 0), optNum(m.DocWriterQueuedMax, 0), settlements, optNum(m.LogDropped, 0))
	}
}

// factorText is a load factor as -schedule writes it.
func factorText(f float64) string { return fmt.Sprintf("%gx", f) }

func recoveryTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("The drop is the start of the last segment whose factor is lower than the preceding segment's. Recovery is the time from the drop to the first %s window from which every window in that segment is recovered (at least %s of requests 2xx, at least %s of offered events committed, request p99 at most %gx the reference).\n",
		seconds(recoveryWindow), percent(recoveryMinSuccess), percent(recoveryMinCommitted), recoveryMaxP99Ratio)
	table.header(md)
	unread := false
	for _, s := range steps {
		r := s.sum.Recovery
		if r == nil {
			sched := "-"
			if len(s.sum.Config.Schedule) > 0 {
				sched = s.sum.Config.Schedule.String()
			}
			md.row(s.label(), sched, "-", "-", "-")
			continue
		}
		ref := "-"
		if r.RefP99Ms != nil {
			ref = num(*r.RefP99Ms, 0)
		}
		ref += " (" + r.RefSource + ")"
		// Whether a window recovered depends on its committed events, so with no commit row read
		// there is no verdict.
		label, recovered := s.label(), "not recovered"
		switch {
		case s.sum.Events.commitsUnread():
			label, recovered, unread = s.commitsLabel(), "-", true
		case len(r.Windows) == 0:
			recovered = "-"
		case r.RecoverySeconds != nil:
			recovered = num(*r.RecoverySeconds, 0)
		}
		md.row(label, r.Schedule, fmt.Sprintf("%s (%s -> %s)", num(r.DropS, 0), factorText(r.FactorBefore), factorText(r.FactorAfter)), ref, recovered)
	}
	commitsUnreadNote(md, unread, "the recovery seconds", "shows")
}

func recoveryWindowsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Each whole %s window from the drop to the end of that segment. Requests count by their start, events by their scheduled arrival.\n", seconds(recoveryWindow))
	table.header(md)
	unread := false
	for _, s := range steps {
		r := s.sum.Recovery
		if r == nil || len(r.Windows) == 0 {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		if s.sum.Events.commitsUnread() {
			unread = true
		}
		for _, w := range r.Windows {
			success := "-"
			if w.Requests > 0 {
				success = num(100*float64(w.RequestsOK)/float64(w.Requests), 1) + "%"
			}
			p99 := "-"
			if w.ReqMs.N > 0 {
				p99 = num(w.ReqMs.P99, 0)
			}
			recovered := "no"
			if w.Recovered {
				recovered = "yes"
			}
			md.row(s.commitsLabel(), fmt.Sprintf("%s-%s", num(w.StartS, 0), num(w.StartS+r.WindowS, 0)), success,
				s.commitCount(num(float64(w.Committed), 0))+" / "+num(float64(w.Offered), 0), p99, s.commitCount(recovered))
		}
	}
	commitsUnreadNote(md, unread, "the committed events and whether the window recovered", "show")
}

// kib renders bytes as KiB.
func kib(bytes float64) string { return num(bytes/1024, 0) }

// scaled is st with every value divided by d, for a column in a larger unit.
func scaled(st stat, d float64) stat {
	return stat{N: st.N, P50: st.P50 / d, P90: st.P90 / d, P99: st.P99 / d, Max: st.Max / d}
}

// reconnectsTable is the live reconnects table: one row per step and reconnect kind.
func reconnectsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("The reconnects of the resuming dashboard live sockets (-live-resume) whose dial started in the window, by the resume they subscribed with: all, last_id (the last event id received), stale (max(id) - %d, at the restart), no_id (none). Replayed: the frames at or below the event log's max(id) read just before the dial. A reconnect whose events_start says `replay_complete: false` refetches the dashboard's routes once.\n", staleBacklog)
	table.header(md)
	for _, s := range steps {
		r := s.sum.LiveReconnects
		if r == nil {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		for _, kind := range append([]string{"all"}, reconnectKinds...) {
			g, ok := r.Groups[kind]
			if !ok && kind != "all" {
				continue
			}
			md.row(s.label(), kind, fmt.Sprintf("%s (%s)", num(float64(g.Reconnects), 0), num(float64(g.Complete), 0)),
				num(float64(g.AfterRestart), 0), num(float64(g.FailedAttempts), 0), pair(scaled(g.GapMs, 1000), p50, smax, 1),
				pair(g.StartMs, p50, smax, 0), pair(g.ReplayFrames, p50, smax, 0), pair(scaled(g.ReplayBytes, 1024), p50, smax, 0),
				kib(float64(g.ReplayBytesTotal)), pair(g.ReplayMs, p50, smax, 0), num(float64(g.Refetches), 0),
				fmt.Sprintf("%s (%s)", num(float64(g.RefetchRequests), 0), num(float64(g.RefetchFailures), 0)),
				kib(float64(g.RefetchBytes)), pair(g.RefetchMs, p50, p99, 0))
		}
	}
}

// restartTable is the restart table: one row per step.
func restartTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Dispatch restarted by stack.sh restart-dispatch at -restart-at into the window. CPU-seconds from the restart's start (Dispatch stopping) to %s after it, Dispatch's across its old and new pid; per %s from the restart's start.\n", seconds(afterRestart), seconds(restartBucket))
	table.header(md)
	for _, s := range steps {
		r := s.sum.Restart
		if r == nil {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		opt := func(v *float64) string {
			if v == nil {
				return "-"
			}
			return num(*v, 2)
		}
		list := func(vs []float64) string {
			if len(vs) == 0 {
				return "-"
			}
			out := make([]string, len(vs))
			for i, v := range vs {
				out[i] = num(v, 2)
			}
			return strings.Join(out, " ")
		}
		errText := "-"
		if r.Error != "" {
			errText = mdCell(r.Error)
		}
		md.row(s.label(), num(r.AtS, 0), num(r.DurationS, 1), fmt.Sprintf("%d → %d", r.OldPID, r.NewPID),
			opt(r.DispatchCPUS), list(r.DispatchCPUSPer5s), opt(r.PostgresCPUS), list(r.PostgresCPUSPer5s), errText)
	}
}

// mentionsTable is the comment mentions table: one row per step.
func mentionsTable(md *markdown, steps []stepData, table tableDefinition) {
	table.heading(md)
	md.line("Comment writes (comment, anchored, reply) with -mention-frac: write ms p50 / p99 over the 2xx ones, then 2xx / offered. Window: the writes scheduled in the window. After restart: the writes sent from the restart's start to %s after it.\n", seconds(afterRestart))
	table.header(md)
	group := func(g mentionGroup) string {
		if g.Offered == 0 {
			return "-"
		}
		return fmt.Sprintf("%s (%s / %s)", pair(g.WriteMs, p50, p99, 0), num(float64(g.OK2xx), 0), num(float64(g.Offered), 0))
	}
	for _, s := range steps {
		m := s.sum.CommentMentions
		if m == nil {
			md.emptyRow(s.label(), len(table.columns))
			continue
		}
		after := []string{"-", "-"}
		if m.AfterRestart != nil {
			after = []string{group(m.AfterRestart.With), group(m.AfterRestart.Without)}
		}
		md.row(s.label(), fmt.Sprintf("%s%% / %d", num(100*m.Frac, 0), m.PerComment), group(m.Window.With), group(m.Window.Without), after[0], after[1])
	}
}

// replayTable is one row per replay step (summary.json `replay`); absent when no step replayed.
func replayTable(md *markdown, steps []stepData, table tableDefinition) {
	var rows []stepData
	for _, s := range steps {
		if s.sum.Replay != nil {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		return
	}
	table.heading(md)
	md.line("F is the rate factor, rho the read actions per write, U the share of diff versions re-sent as uploads. Cores at full rate are Dispatch's CPU-seconds over the window divided by the window and by F; idle-corrected takes Dispatch's cores over the %s before the window off first. Substitutes are anchored quotes / version contents the client could not take from the log.\n", seconds(replayIdleBefore))
	table.header(md)
	opt := func(p *float64, d int) string {
		if p == nil {
			return "-"
		}
		return num(*p, d)
	}
	for _, s := range rows {
		r := s.sum.Replay
		sent, planned, failed := 0, 0, 0
		for _, w := range r.Writes {
			sent, planned, failed = sent+w.Sent, planned+w.Planned, failed+w.Failed
		}
		saturated := "no"
		if r.Saturated {
			saturated = "yes (" + strings.Join(r.SaturatedReasons, ", ") + ")"
		}
		md.row(s.label(), num(r.Inputs.RateFactor, 3), num(r.Inputs.ReadsPerWrite, 2), num(r.Inputs.UploadShare, 2), num(r.WindowS, 0),
			opt(r.DispatchCPUS, 1), opt(r.CoresFullRate, 2), opt(r.CoresFullRateIdleCorrected, 2), saturated,
			fmt.Sprintf("%s / %s", num(float64(sent), 0), num(float64(planned), 0)), num(float64(failed), 0),
			fmt.Sprintf("%s / %s", num(float64(r.Substitutes.Quote), 0), num(float64(r.Substitutes.Edit), 0)))
	}
}

// pprofTops writes cpu.top.txt, cpu.cum.txt and heap.top.txt beside each profile with go tool
// pprof. Go profiles carry their symbols, so the binary is passed only when it exists.
func pprofTops(dir, bin string) {
	runs := []struct {
		profile, out string
		args         []string
	}{
		{"cpu.pprof", "cpu.top.txt", []string{"-top", "-nodecount=40"}},
		{"cpu.pprof", "cpu.cum.txt", []string{"-top", "-cum", "-nodecount=80"}},
		{"heap.pprof", "heap.top.txt", []string{"-top", "-nodecount=40", "-sample_index=inuse_space"}},
	}
	for _, r := range runs {
		profile := filepath.Join(dir, r.profile)
		if fi, err := os.Stat(profile); err != nil || fi.Size() == 0 {
			continue
		}
		args := append([]string{"tool", "pprof"}, r.args...)
		if fi, err := os.Stat(bin); err == nil && !fi.IsDir() {
			args = append(args, bin)
		}
		args = append(args, profile)
		top, err := exec.Command("go", args...).Output()
		if err != nil {
			fmt.Fprintf(os.Stderr, "loadgen tables: go %s: %v\n", strings.Join(args, " "), err)
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, r.out), top, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "loadgen tables: %v\n", err)
		}
	}
}

var frameArgs = regexp.MustCompile(`\([^()]*\)$`)

// goroutineSummary summarizes a goroutine dump (/debug/pprof/goroutine?debug=2): the
// goroutines waiting for a shared-pool connection (pgx pool Acquire), those in
// events.(*Broker).Append (waiting for or holding the commit-order lock), other request and
// document goroutines, and the top states.
func goroutineSummary(step, dump string) string {
	const pkg = "github.com/sjawhar/envoy/internal/dispatch/"
	acq, lock, other, states := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	total := 0
	for block := range strings.SplitSeq(dump, "\n\n") {
		lines := strings.Split(strings.TrimLeft(block, "\n"), "\n")
		hdr := lines[0]
		if !strings.HasPrefix(hdr, "goroutine ") {
			continue
		}
		total++
		state := "?"
		if _, rest, ok := strings.Cut(hdr, "["); ok {
			state, _, _ = strings.Cut(rest, ",")
			state = strings.TrimRight(state, "]:")
		}
		states[state]++
		var frames, mine []string
		for _, l := range lines[1:] {
			if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "\t") {
				continue
			}
			f := frameArgs.ReplaceAllString(strings.TrimSpace(l), "")
			frames = append(frames, f)
			if strings.Contains(f, "sjawhar") {
				mine = append(mine, strings.ReplaceAll(f, pkg, ""))
			}
		}
		head := func(xs []string, from, to int) string {
			from, to = min(from, len(xs)), min(to, len(xs))
			return strings.Join(xs[from:to], " <- ")
		}
		joined := strings.Join(mine, " ")
		switch {
		case strings.Contains(block, "Pool[...]).Acquire"):
			acq[head(mine, 0, 4)]++
		case strings.Contains(joined, "events.(*Broker).Append"):
			lock["["+state+"] "+head(mine, 1, 4)]++
		case strings.Contains(joined, "api.") || strings.Contains(joined, "docs."):
			first := ""
			if len(frames) > 0 {
				first = frames[0]
				if len(first) > 45 {
					first = first[:45]
				}
			}
			other["["+state+"] "+first+" | "+head(mine, 0, 4)]++
		}
	}
	var b strings.Builder
	var top []string
	for i, kv := range byCount(states) {
		if i == 8 {
			break
		}
		top = append(top, fmt.Sprintf("%s %d", kv.k, kv.v))
	}
	fmt.Fprintf(&b, "# %s: %d goroutines; states: %s\n", step, total, strings.Join(top, ", "))
	section := func(title string, m map[string]int, limit int) {
		sum := 0
		for _, v := range m {
			sum += v
		}
		if title != "" {
			fmt.Fprintf(&b, "\n## %s: %d\n", title, sum)
		}
		for i, kv := range byCount(m) {
			if i == limit {
				break
			}
			fmt.Fprintf(&b, "%6d  %s\n", kv.v, kv.k)
		}
	}
	section("waiting for a shared-pool connection (puddle Acquire)", acq, 15)
	section("in events.(*Broker).Append (waiting for or holding the commit-order lock)", lock, 8)
	b.WriteString("\n## other request/document goroutines (top)\n")
	section("", other, 15)
	return b.String()
}

type countKV struct {
	k string
	v int
}

func byCount(m map[string]int) []countKV {
	out := make([]countKV, 0, len(m))
	for k, v := range m {
		out = append(out, countKV{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].v > out[j].v || (out[i].v == out[j].v && out[i].k < out[j].k) })
	return out
}

// mdCell is s as text in a markdown table cell: on one line, its runs of white space (newlines
// included) collapsed to one space, "|" escaped, "(none)" when empty.
func mdCell(s string) string {
	if s = strings.Join(strings.Fields(s), " "); s == "" {
		return "(none)"
	}
	return mdEscape(s)
}

// mdEscape escapes "|" in s, so s stays inside one markdown table cell.
func mdEscape(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

// batchSizesText is dispatch_rooms' batch-size histogram as "<updates>: <batches>" for each
// bucket that holds a batch, smallest bucket first; "0" when none does.
func batchSizesText(sizes map[string]uint64) string {
	lower := func(label string) int {
		n, _ := strconv.Atoi(strings.SplitN(label, "-", 2)[0])
		return n
	}
	labels := slices.SortedFunc(maps.Keys(sizes), func(a, b string) int { return lower(a) - lower(b) })
	var parts []string
	for _, label := range labels {
		if n := sizes[label]; n > 0 {
			parts = append(parts, label+": "+num(float64(n), 0))
		}
	}
	if len(parts) == 0 {
		return "0"
	}
	return strings.Join(parts, ", ")
}
