package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
)

// maxRequestsInFlight caps the request generator: above 600 req/s times the 30 s client
// timeout. A request the cap refuses is counted as dropped, never sent.
const maxRequestsInFlight = 25000

// The request sources: the route mix (runRequests) or a replay bundle's logged writes (runReplay).
const (
	sourceRequests = "requests"
	sourceReplay   = "replay"
)

type runConfig struct {
	ep           endpoints
	allowForeign bool
	name, out    string
	seedPath     string
	// loopSeedPath is the -loop-seed file and loop what it holds: the Verified Linux spec loop's
	// own seed, whose proposals are the step's issues (loopseed_export.go). Both are empty
	// without the flag, where every path is seed.json's.
	loopSeedPath string
	loop         *loopSeed
	// pollsSeedPath is -polls-seed (or $LOADTEST_ROOT/polls-seed.json when the route mix names a
	// polls placeholder) and polls what it holds.
	pollsSeedPath string
	polls         *pollsSeed
	// bothSeeds says the step drives both populations: production's own load, drawn from
	// seed.json's issues with mix and the production routes loadgen holds embedded
	// (baselineRoutes), and the spec loop's, drawn from the loop seed with loopMix and routes.
	// It is set by -seed and -loop-seed together. Then events and requests are the step's
	// totals and baselineEvents and baselineRequests the portion of each the baseline sends,
	// the loop's being the remainder; with one seed the step has one population, which sends
	// the whole of events and requests over routes, as it always has, with mix for seed.json and
	// loopMix for the loop seed (loopMix is mix unless the step names -loop-event-mix).
	bothSeeds                        bool
	loopMix                          eventMix
	baselineRoutes                   routeMix
	baselineEvents, baselineRequests float64
	// The spec loop's own sessions (loopsessions.go), beside the flat population: unitStarts is
	// the rate the unit sessions start at, which is 0 for a step that runs none of them, unitLife
	// how long each lives, loopListeners the endpoints they register on (the units over all but
	// the last, the driver on the last), driverTopics how many issue topics the driver follows,
	// and receiptDeadline the deadline a receipt is expected by, which the delivery join's
	// expectation rule takes (delivery.go).
	unitStarts      float64
	unitLife        time.Duration
	loopListeners   []string
	driverTopics    int
	receiptDeadline time.Duration
	// loopFactor is -loop-factor, the load factor of its series' grid that the step stands at,
	// and generatorRole -generator-role, the cgroup.json role of the machine this generator runs
	// on. Both are recorded in summary.json for loadgen curves to judge the step by
	// (configFactor, markVoid); loopFactor is 0 and generatorRole empty without the flags.
	loopFactor    float64
	generatorRole string
	sessions      int
	events        float64
	requests      float64
	warmup        time.Duration
	// warmupMin and warmupEndFile are -warmup-min and -warmup-end-file: with the file the warm-up
	// ends at the first look for it, every endFilePoll from warmupMin on, that finds it, or at
	// warmup (newWarmupGate); without it the warm-up is warmup. windowEndFile is -window-end-file:
	// with it the window ends at the first look for it from the window's opening on that finds it,
	// or at duration (newWindowEnd).
	warmupMin     time.Duration
	warmupEndFile string
	windowEndFile string
	endFilePoll   time.Duration
	duration      time.Duration
	grace         time.Duration
	mix           eventMix
	routes        routeMix
	human         float64
	live          int
	// liveResume makes each dashboard live socket reopen as the dashboard does, subscribing with
	// since its last event id, and records each reconnect; liveStale sockets resume once, at the
	// restart, from staleBacklog below the event log's max(id).
	liveResume bool
	liveStale  int
	// restartAt is when, into the window, stackSh restarts Dispatch; 0 for no restart.
	restartAt time.Duration
	stackSh   string
	// mentionFrac of the comment writes mention mentions live sessions.
	mentionFrac float64
	mentions    int
	// dashboard is the dashboard stream the build under test serves, probed once before the
	// window (probeDashboard): dashboardLive or dashboardSSE.
	dashboard string
	rngSeed   uint64
	natsConns int
	// heapSamples turns on the sampler's periodic read of Dispatch's heap profile inside the
	// window (-heap-samples); without it no sample carries a heap read.
	heapSamples bool
	buildCommit string
	buildDirty  bool
	// serverCPUs and generatorCPUs are LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS, the CPU
	// lists stack.sh pinned the stack and this loadgen to (the generator's as common.sh's
	// check_cpu_lists settled it), recorded in summary.json and meta.json; "" unpinned.
	// serverCPUCount is the server list's CPU count (serverCPUCountOf), 0 unpinned: the GOMAXPROCS
	// Dispatch must run with (gomaxprocsRefusal).
	serverCPUs, generatorCPUs string
	serverCPUCount            int
	// boxBusyBefore is the box's busy fraction read before Dispatch started (run-step.sh reads it
	// with `loadgen box-busy` before its reset); negative means collectMeta reads it itself.
	boxBusyBefore float64
	// busyGate is what run-step.sh's quiet-box gate read before the step (-box-busy-gate,
	// -box-busy-gate-max); no readings for a step run without the gate.
	busyGate busyGate
	// xactInterval is the transaction-id hold sampler's interval; 0 turns the sampler off.
	xactInterval time.Duration
	editors      editorConfig
	// probe is -probe: the access probe's reader (Part E), "" for a run without the probe,
	// probeModeOne (probe-a@probe.invalid) or probeModeBoth (probe-ab@probe.invalid). It needs
	// -source mix, whose copy.json holds the probe projects and the expected counts.
	probe string
	// githubFake is -github-fake: the GitHub fake's base URL, whose counts the run reads at the
	// window's start and end into github-fake.json; "" for a run that names no fake.
	githubFake string
	// merges is the merges driver (-merges-per-day, -merge-heads, -merge-settings, -merge-views):
	// perDay 0 for a run that publishes no merge.
	merges mergesConfig
	// stepParts are -step-parts: the parts the harness around the run runs and writes into -out,
	// which summary.json's parts records beside the run's own (parts).
	stepParts []string
	// args are the run's flags as meta.json records them: the normalized flag list, the token
	// values redacted and the URL passwords removed (recordedArgs).
	args []string

	// schedule is -schedule: the window's load factors, empty for the rates as given.
	schedule schedule
	// recoveryRefP99 is -recovery-ref-p99, the reference request p99 in ms of the recovery
	// criterion; nil takes it from the last three recovery windows (computeRecovery).
	recoveryRefP99 *float64
	// copyMeta is the -copy-meta file's JSON object, which meta.json records under copy; nil
	// without the flag.
	copyMeta json.RawMessage
	// replay is the replay's plan and roster under -source replay; nil under -source requests.
	replay *replaySetup
	// mixReplay is the saved mix's replay under -source mix (mix_replay.go), planned without the
	// copy's own pools until the step reads them (prepareMix); nil under any other source.
	mixReplay *mixSetup
}

// sourceName is the request source: the replay or the saved mix when the run has one, else the
// route mix.
func (c runConfig) sourceName() string {
	switch {
	case c.replay != nil:
		return sourceReplay
	case c.mixReplay != nil:
		return sourceMix
	}
	return sourceRequests
}

// loopPlanID is the plan the step's loop seed was exported from, "" without -loop-seed.
func (c runConfig) loopPlanID() string {
	if c.loop == nil {
		return ""
	}
	return c.loop.PlanID
}

const (
	replayDefaultLive = 2
	requestsPerLive   = 30
	lockProbeDelay    = 20 * time.Second
)

// writeMix is the event mix the step's one population draws its writes with, or the baseline's
// in a step that drives both: loopMix for a step whose only population is the loop's, which is
// -loop-event-mix when the step names it and -event-mix otherwise, and mix for every other step.
// newStep draws with it, and summary.json's config and run.log's config line record it.
func (c runConfig) writeMix() eventMix {
	if c.loop != nil && !c.bothSeeds {
		return c.loopMix
	}
	return c.mix
}

func runLoad(args []string) error {
	fs := newCommandFlagSet("run", "-out <dir> -events <rate> -requests <rate> [flags]", fmt.Sprintf(`Measures one load step against a test stack. There are no positional arguments.

Workloads:
  -source requests (default) sends synthetic writes and weighted GETs. Give -sessions.
  -event-mix accepts a preset or kind=weight,... with relative weights. A zero or
    omitted weight disables a kind. The baseline kinds are comment, anchored, reply,
    edit and upload. The loop seed adds verdict, requirement and status.
  -route-mix rows are: <weight> <caller> <person|agent> GET <path template>.
    Weights must be positive. Blank lines and # comments are ignored. Templates
    use seed values such as {key}, {project}, {artifact_id} or {key_ref}.
  With both -seed and -loop-seed, -baseline-events and -baseline-requests set
    the baseline rate for each total. The baseline reads the embedded routes.
    The loop gets the remainder, using -loop-event-mix and -route-mix.
    Both populations share the sessions. summary.json reports them separately
    and together.
  -source replay sends a bundle's logged writes and planned reads using -replay-*.
    A replay measures -replay-to minus -replay-from in place of -duration.
    -duration must still be greater than 0 and greater than -restart-at.
    -replay-read-mix weights these kinds of GET requests:
      read: /issues/{key} and its /references in parallel, then its /events
        after last_seq minus %d (limit %d), then /references by to and from in
        parallel. The last group also gets /agents if a session holds the claim.
      docread: /issues/{key}, then /artifacts/{id}/text and the issue's
        /comments?artifact={id} in parallel.
      commentref: /comments/{id}, then /references by to and from in parallel.
      search: /search with two synthetic words in the replay's project,
        limit %d, offset 0.
    Without a document or comment to read, docread and commentref use read instead.
  -source mix drives a mix from loadgen mix-fetch on a copy from loadgen copy.
    Use -mix, -copy and the rate or session multipliers to scale it.
  Replay and mix both require -events 0 and -requests 0. They set their own
    sessions and do not take -schedule. Use loadgen replay-plan to count them offline.

Schedule and recovery:
  -schedule 1x:60s,5x:60s,1x:120s scales event and request rates, not sessions or
  editors. Warm-up stays at 1x. The schedule sets the window, and an explicit
  -duration must match. Recovery uses whole %s windows after the last drop.
  A window recovers with at least %s request success, %s event commits and a
  request p99 at most %g times the reference. Recovery time is the start of the
  first window after which all the remaining windows also recover.

  Each generator draws on its own stream from -rng-seed. The sole or baseline
  population uses streams %d for writes and %d for reads. Unit session starts
  use %d. With both populations, the loop uses %d for writes and %d for reads.
  Editor i draws its update times and words on (%d<<32) + i, and where its
  updates land on (%d<<32) + i. Live socket i uses (%d<<32) + i for reconnect jitter.
  A loop-only step draws writes with -loop-event-mix if set, or -event-mix otherwise.

Warm-up and window end:
  The window opens -warmup after the generators start. With -warmup-end-file it
  opens at the first look for that file, every %s from -warmup-min on, that
  finds it, or at -warmup if no look does. The window ends -duration after it
  opens; with -window-end-file at the first look for that file, as often from
  the opening on, that finds it, if that comes first. Everything keyed to the
  window follows its actual start and end: the -schedule factors, the in-window
  counts and rates, the probes and samplers, and meta.json's window. Under
  -window-end-file the step takes no CPU profile, since a profile request is
  fixed at the window's length when it starts. summary.json's warmup records
  start, end, ended_by (file or bound), min_s and max_s, and its window ended_by
  (file or duration) and end. Neither end file can be used with -source replay,
  -editors or -unit-starts, whose schedules are fixed at the start.

Set-aside rule:
  The step is neither a pass nor a failure if either generator sends more than
  %s over its schedule in any measured second (minimum denominator %d).
  Arrivals at most %s late count in their scheduled second. Later sends count
  in the second they were sent. Warm-up bursts are not judged. A workload due
  to run that recorded no scheduled arrivals also sets the step aside.
  The command still exits 0 and records why.

Delivery latency:
  Times issue-topic receipts of a write's primary event from client send,
  request arrival, and database commit. Arrival comes from HTTP tracing and
  includes server queueing before the commit. Commit timing needs the trigger
  from loadgen seed-finish and Postgres track_commit_timestamp. A failed read
  of the commit rows leaves those measurements unavailable and fails the step.

Files under -out:
  meta.json records the window, build and arguments with credentials redacted.
  summary.json records counts, latencies, resources, pacing and recovery.
  samples.json records %s resource samples. run.log records progress and failures.
  If the step cannot capture a file, it leaves the file out and logs the reason in run.log.
  A profile download that starts and then fails can leave a partial file.
  arrivals.json sums all populations and replay actions. Its warmup and window
  arrays have one row per second, with second counted from the start of that
  span. Rows have requests_scheduled, requests_sent, events_scheduled and
  events_sent. requests_sent_after_window and events_sent_after_window count
  late sends after the window. requests_max_lateness_ms and events_max_lateness_ms
  give the largest send minus scheduled time in the window. In warm-up, the fields
  are requests_warmup_max_lateness_ms and events_warmup_max_lateness_ms. Each
  maximum is null when that span had no arrivals of that kind.
  accept-backlog.json records listener backlog and TCP opens: port, limit,
  limit_source, limit_error, backlog_error and readings. Each reading has at,
  in_window, rx_queue, tx_queue, active_opens, passive_opens, active_opens_per_s,
  passive_opens_per_s and error. Unread numeric values are null. Error fields
  are omitted when empty.
  relay-frames.csv has one row per relay frame. Columns in order: session,
  subject, stream_seq, delivered, stored_at_ns, recv_ns, event_id, duplicate,
  identity, done.
  lost-pairs.json records up to %s lost event/session pairs when there are
  losses. Its fields are lost, written, limit, truncated and pairs. Each pair
  has event_id, kind, marker, issue, commit_ns, session, class, sub_sent_ns,
  sub_ack_ns, unsub_sent_ns, unsub_ack_ns, write_status, write_error (when set),
  event_receipts, event_relay_frames, session_received and session_last_recv_ns.
  envelope-*.json holds sample receipts. -live-resume adds reconnects.json.
  -probe writes probe.json.
  Profiles include cpu.pprof, heap.pprof, heap.txt and goroutines.txt. Replay
  also captures heap-start.pprof, heap-end.pprof and end_state.json. Heap
  sampling during the window is off unless -heap-samples is set.
  In the step directory, run this to see bytes allocated by function during
  the replay window. Check the binary's SHA-256 in meta.json's dispatch_build.
  Save the binary before the next stack.sh setup rebuilds it.
    go tool pprof -sample_index=alloc_space -diff_base=heap-start.pprof -top "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/bin/envoy-dispatch" heap-end.pprof
  Run loadgen tables for TABLES.md and pprof tops.

Target guard:
  The stack and seed default to files under $LOADTEST_ROOT, otherwise
  ${TMPDIR:-/tmp}/dispatch-loadtest. Never use the pod's live listener or production.
  -allow-foreign requires explicit endpoints and credential files from the test
  copy. -metrics is optional and does not fall back to the local stack.
  Use mode-600 files with -token-file, -listener-token-file and -pg-file.
  -pg accepts only a URL without a password. Do not pass credentials in arguments.
  Before writing, the guard checks Dispatch and the listener's tokens, and
  checks the NATS server name when one is configured. For -restart-at on the
  local stack, invoke through stack.sh loadgen (sets LOADTEST_STACK_SH).

Other environment:
  LOADTEST_NO_RESUME=1 omits relay resume points from session registrations.
  LOADTEST_SERVER_CPUS, LOADTEST_SERVER_CPU_COUNT and LOADTEST_GENERATOR_CPUS
  record CPU pinning from the shell driver. LOADTEST_GOMAXPROCS gives the replay
  report Dispatch's processor count when it cannot read Dispatch's GOMAXPROCS.
`, replayReadEventLimit, replayReadEventLimit, replaySearchLimit,
		recoveryWindow, percent(recoveryMinSuccess), percent(recoveryMinCommitted), recoveryMaxP99Ratio,
		eventStream, requestStream, unitStartStream, loopEventStream, loopRequestStream,
		editorUpdateStreams, editorPositionStreams, socketJitterStreams, endFilePoll,
		percent(overScheduleLimit), minJudgedSchedule, lateTolerance, sampleInterval, num(float64(lostPairLimit), 0)))
	var ef endpointFlags
	ef.register(fs)
	events := fs.Float64("events", -1, "events per second, the step's total over both populations (required; 0 starts no event generator)")
	sessions := fs.Int("sessions", -1, "sessions (required)")
	requests := fs.Float64("requests", -1, "requests per second, the step's total over both populations (required; 0 starts no request generator)")
	warmup := fs.Duration("warmup", 30*time.Second, "warm-up before the measured window; with -warmup-end-file, the longest warm-up")
	warmupMin := fs.Duration("warmup-min", 0, "with -warmup-end-file, the shortest warm-up: the first look for the file is this long after the start; 0 to -warmup")
	warmupEndFile := fs.String("warmup-end-file", "", fmt.Sprintf("a file whose appearance ends the warm-up: looked for every %s from -warmup-min on, the window opening at the first look that finds it, or at -warmup", endFilePoll))
	duration := fs.Duration("duration", 180*time.Second, "measured window; must be greater than 0 and -restart-at even when a replay measures its own window; with -window-end-file, the longest window")
	windowEndFile := fs.String("window-end-file", "", fmt.Sprintf("a file whose appearance ends the window: looked for every %s from the window's opening on, the window ending at the first look that finds it, or at -duration", endFilePoll))
	grace := fs.Duration("grace", 20*time.Second, "wait for late deliveries once the generators finish")
	mixFlag := fs.String("event-mix", defaultEventMix, "event mix of the baseline population, drawn from seed.json: a preset ("+eventMixPresetNames()+") or kind=weight,... (a step whose only population is the loop's draws it with this mix too, unless it names -loop-event-mix)")
	loopMixFlag := fs.String("loop-event-mix", loopEventMix, "event mix of the loop population, drawn from the loop seed, when the step drives both (-seed with -loop-seed), or when the step's only population is the loop's and the step names it: a preset ("+eventMixPresetNames()+") or kind=weight,...; it applies only with -loop-seed")
	routeFlag := fs.String("route-mix", "", "route-mix file for a step with one population, or for the loop only with both -seed and -loop-seed (default: the committed "+defaultRouteMixName+"); with both seeds the baseline uses the embedded production routes")
	human := fs.Float64("human", 0.1, "share of writes made by a person")
	live := fs.Int("live", -1, fmt.Sprintf("dashboard live sockets (default: max(1, round(requests × the highest -schedule factor / %d)) for synthetic steps; %d for replay; saved-mix steps use the mix)", requestsPerLive, replayDefaultLive))
	liveResume := fs.Bool("live-resume", false, "each dashboard live socket reopens subscribing with since its last event id, after the dashboard's backoff, and its reconnects are recorded")
	liveStale := fs.Int("live-stale", 0, fmt.Sprintf("live sockets that reopen once, at the restart, with since %d below the event log's max(id) (needs -live-resume and -restart-at)", staleBacklog))
	restartAt := fs.Duration("restart-at", 0, "restart Dispatch (stack.sh restart-dispatch) this long into the window; 0 restarts nothing")
	mentionFrac := fs.Float64("mention-frac", 0, "share of comment writes that mention -mentions live sessions")
	mentions := fs.Int("mentions", 3, "sessions each mentioning comment mentions")
	scheduleFlag := fs.String("schedule", "", "load factors over the window, <factor>x:<duration>,... (such as 1x:60s,5x:60s,1x:120s); each factor multiplies -events and -requests, and the window is their total")
	recoveryRefP99 := fs.Float64("recovery-ref-p99", 0, fmt.Sprintf("with a -schedule that has a drop: the reference request p99 in ms of the recovery criterion (default: the last %d recovery windows of %s)", recoveryRefWindows, recoveryWindow))
	rngSeed := fs.Uint64("rng-seed", 1, "seed for the step's random streams")
	natsConns := fs.Int("nats-conns", 50, "NATS connections the sessions share")
	heapSamples := fs.Bool("heap-samples", false, fmt.Sprintf("read Dispatch's heap profile (/debug/pprof/heap) every %s inside the window; off by default, since Dispatch writes the profile itself and the write is charged to the CPU this harness measures", heapReadEvery))
	out := fs.String("out", "", "output directory (required)")
	name := fs.String("name", "", "step name (default: the -out directory's name)")
	seedPath := fs.String("seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	loopSeedPath := fs.String("loop-seed", "", "the Verified Linux spec loop's own seed (loadgen loop-seed-export): the step's issues are its proposals, and a read or a write lands on one in proportion to its requirement ids")
	pollsSeedPath := fs.String("polls-seed", "", "polls-seed.json path (default $LOADTEST_ROOT/polls-seed.json when -route-mix uses a polls placeholder)")
	baselineEvents := fs.Float64("baseline-events", -1, "the portion of -events the baseline population sends, drawn from seed.json's issues with -event-mix; the remainder is the loop's. Required with -seed and -loop-seed together, and refused without them")
	baselineRequests := fs.Float64("baseline-requests", -1, "the portion of -requests the baseline population sends, over the production routes loadgen holds embedded; the remainder is the loop's, over -route-mix. Required with -seed and -loop-seed together, and refused without them")
	unitStarts := fs.Float64("unit-starts", 0, "unit sessions started per second: the spec loop's short-lived sessions, each following one proposal for -unit-life (0 runs the flat -sessions population alone, as a step always has)")
	unitLife := fs.Duration("unit-life", 5*time.Minute, "how long a unit session lives before it publishes its exit message, unsubscribes and stops heartbeating")
	loopListeners := fs.String("loop-listeners", "", "the listener endpoints the loop's sessions register on, comma separated: the unit sessions round-robin over all but the last, and the driver session takes the last")
	driverTopics := fs.Int("driver-topics", 614, "issue topics the driver session follows: every proposal the loop's driver is live on first, then the others by the size of their part documents")
	receiptDeadline := fs.Duration("receipt-deadline", time.Second, fmt.Sprintf("the deadline a receipt is expected by, from the write's commit: a session whose unsubscribe was acknowledged inside it is counted on the boundary, not lost (the pass rule judges delivery p99 from arrival at %s ms); the dashboard's live sockets read frames for it after the window's end, so a write answered at the end has it too", num(curveDeliveryP99Ms, 0)))
	loopFactor := fs.Float64("loop-factor", 0, fmt.Sprintf("the load factor of its series' grid that this step stands at, recorded in summary.json as config.loop_factor: loadgen curves draws the step's curve at it (0 leaves the factor to the step's own rates, requests/s ÷ %d or events/s ÷ %d, which is the cluster series' baseline)", clusterBaselineRPS, clusterBaselineEPS))
	generatorRole := fs.String("generator-role", "", "the cgroup.json role of the machine that runs this generator (vm-<host>, as loadgen vm-sample names a VM's own series), recorded in summary.json as config.generator_role: loadgen curves voids a step whose generator was starved, and the application VMs report a vm- role too, so no name can be guessed")
	buildCommit := fs.String("build-commit", "", "commit Dispatch was built from, for meta.json")
	buildDirty := fs.Bool("build-dirty", false, "the build's tree had uncommitted changes, for meta.json")
	boxBusyBefore := fs.Float64("box-busy-before", -1, "the box's busy fraction read before Dispatch started (loadgen box-busy); default: read it now")
	boxBusyGate := fs.String("box-busy-gate", "", "the readings of the box's busy fraction that run-step.sh's quiet-box gate took before the step (loadgen box-busy), comma separated, the last the one the step started on; default: no gate ran")
	boxBusyGateMax := fs.Float64("box-busy-gate-max", -1, "the busy fraction the quiet-box gate held its readings to (LOADTEST_MAX_BUSY_BEFORE); required with -box-busy-gate")
	xactInterval := fs.Duration("xact-interval", defaultXactInterval, "interval of the transaction-id hold sampler (0 turns it off). For a hold shorter than the interval, the chance of seeing it is about its length divided by the interval")
	editors := fs.Int("editors", 0, "browser editors on document websockets (0: none)")
	editorRate := fs.Float64("editor-rate", 2, "updates per second per editor")
	editorDocs := fs.Int("editor-docs", 10, "documents the editors share: the first N seeded specs in key order")
	copyMetaPath := fs.String("copy-meta", "", "JSON object file that describes the copy a foreign run measures, recorded verbatim in meta.json under copy")
	source := fs.String("source", sourceRequests, "request source: "+sourceRequests+" (the route mix), "+sourceReplay+" (a replay bundle's logged writes, replay_plan.go) or "+sourceMix+" (a saved mix of loadgen mix-fetch on the copy of loadgen copy, mix_replay.go)")
	probe := fs.String("probe", "", "access probe of the measured window (Part E, needs -source mix): "+string(probeModeOne)+" reads as "+probeReaderA+" (a member of "+probeProjectA+" alone), "+string(probeModeBoth)+" as "+probeReaderAB+" (of both); each foreign item, count, rank or event it sees is a leak in the step's probe.json")
	githubFake := fs.String("github-fake", "", "the GitHub fake's base URL (loadgen github-fake, which the server's DISPATCH_GITHUB_API_BASE names): its counts at the window's start and end go into the step's "+githubFakeFile+", from which the judge reads the GitHub budgets and judges the requests of each results read")
	mergesPerDay := fs.Float64("merges-per-day", 0, fmt.Sprintf("merges a day the merges driver publishes in the measured window, open loop with exponential gaps (0: none; %d is ten times the live hub's window): each a pull request envelope closing an open head of -merge-heads as merged by an author of the copy's delivery population, which -github-fake's fake is told of first, and the completed run of the copy's deploy workflow, on the notification stream of -nats; its counts go into the step's %s", mergesPerDayTenfold, mergesFile))
	mergeHeadsPath := fs.String("merge-heads", "", "seeded-heads.json of loadgen pr-heads, whose open heads of the copy's deploy repository the merges close (required with -merges-per-day)")
	mergeSettingsPath := fs.String("merge-settings", "", "delivery-settings.json of loadgen delivery-settings, which says whether the load test gave the copy the delivery settings the merges name, as the step's "+mergesFile+" settings_given then says (required with -merges-per-day)")
	mergeViews := fs.Int("merge-views", 0, fmt.Sprintf("delivery views the run holds open on /ws/live while it publishes merges, each a timeline of the deploy repository (0: %d for each multiple of -copy's copy.json, %d without one)", mergeViewsPerMultiple, mergeViewsPerMultiple))
	stepPartsFlag := fs.String("step-parts", "", "the parts the harness around this run runs and writes into -out, comma-separated; a missing or unread file leaves that part unmeasured: "+strings.Join(harnessParts, ", "))
	rf := registerReplayFlags(fs)
	mf := registerMixFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	// Every input is validated before the first connection.
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	given := map[string]bool{}
	var replayOnly []string
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if strings.HasPrefix(f.Name, "replay-") {
			replayOnly = append(replayOnly, "-"+f.Name)
		}
	})
	replay := *source == sourceReplay
	fromMix := *source == sourceMix
	if (replay || fromMix) && given["schedule"] {
		return fmt.Errorf("-schedule cannot be used with -source %s: a replay does not follow schedule factors", *source)
	}
	var mixOnly []string
	for _, name := range mixFlagNames() {
		if given[name] {
			mixOnly = append(mixOnly, "-"+name)
		}
	}
	// bothSeeds: -seed names production's own seed beside the loop's, so the step drives both
	// populations. -seed alone names the one population a step has always had.
	bothSeeds := *loopSeedPath != "" && *seedPath != ""
	var baselineOnly []string
	for _, name := range []string{"baseline-events", "baseline-requests"} {
		if given[name] {
			baselineOnly = append(baselineOnly, "-"+name)
		}
	}
	// The endpoint guard, then the mixes, the schedule, then the rates: each refusal names its
	// input.
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	mix, err := parseEventMix(*mixFlag)
	if err != nil {
		return err
	}
	// The loop population's own mix is -loop-event-mix when the step drives both populations,
	// and when a step whose one population is the loop's names it; otherwise it is -event-mix,
	// the flag a loop step has always named its mix with. Without a loop seed the flag applies
	// to nothing and is refused below by its name rather than read here.
	loopMix := mix
	if *loopSeedPath != "" && (bothSeeds || given["loop-event-mix"]) {
		if loopMix, err = parseEventMix(*loopMixFlag); err != nil {
			return err
		}
	}
	// -route-mix is the loop population's reads. The baseline population reads the production
	// routes loadgen holds embedded, which is -route-mix's own default, and reads -route-mix
	// when it is the step's one population, as it always has.
	routes, err := loadRouteMix(*routeFlag)
	if err != nil {
		return err
	}
	baselineRoutes := routes
	if bothSeeds {
		if baselineRoutes, err = loadRouteMix(""); err != nil {
			return err
		}
	}
	sched, err := parseSchedule(*scheduleFlag)
	if err != nil {
		return err
	}
	*duration, err = scheduleWindow(sched, *duration, given["duration"])
	if err != nil {
		return err
	}
	refP99, err := recoveryReference(sched, *recoveryRefP99, given["recovery-ref-p99"])
	if err != nil {
		return err
	}
	if !replay && !fromMix && *source != sourceRequests {
		return fmt.Errorf("-source must be %s, %s or %s, not %q", sourceRequests, sourceReplay, sourceMix, *source)
	}
	switch {
	case *events < 0 || !finite(*events):
		return fmt.Errorf("-events is required and must be 0 or more")
	case *requests < 0 || !finite(*requests):
		return fmt.Errorf("-requests is required and must be 0 or more")
	case replay && (*events != 0 || *requests != 0):
		return fmt.Errorf("-source replay sends the replay alone: -events 0 and -requests 0 are required")
	case replay && *sessions != -1:
		return fmt.Errorf("-sessions does not apply to -source replay: -replay-roster sets the sessions")
	case fromMix && (*events != 0 || *requests != 0):
		return fmt.Errorf("-source mix sends the mix alone: -events 0 and -requests 0 are required")
	case fromMix && (*sessions != -1 || given["live"]):
		return fmt.Errorf("-sessions and -live do not apply to -source mix: the mix's sessions and sockets times -session-multiple set them")
	case !fromMix && len(mixOnly) > 0:
		return fmt.Errorf("%s applies only to -source mix", strings.Join(mixOnly, ", "))
	case fromMix && (*loopSeedPath != "" || *editors > 0 || *mentionFrac > 0 || *restartAt > 0):
		return fmt.Errorf("-source mix sends the mix alone: -loop-seed, -editors, -mention-frac and -restart-at do not apply")
	case !replay && len(replayOnly) > 0:
		return fmt.Errorf("%s applies only to -source replay", strings.Join(replayOnly, ", "))
	case replay && *loopSeedPath != "":
		return fmt.Errorf("-loop-seed applies only to -source %s: a replay sends the bundle's own writes", sourceRequests)
	case replay && *pollsSeedPath != "":
		return fmt.Errorf("-polls-seed applies only to -source %s: a replay sends the bundle's own writes", sourceRequests)
	case *loopSeedPath != "" && !bothSeeds && *pollsSeedPath != "":
		return fmt.Errorf("-polls-seed cannot be used with -loop-seed alone: polls placeholders read from seed.json's stack")
	case !bothSeeds && len(baselineOnly) > 0:
		applies := "applies"
		if len(baselineOnly) > 1 {
			applies = "apply"
		}
		return fmt.Errorf("%s %s only with -seed and -loop-seed together, which give the step the two populations a portion splits: a step given one seed draws the whole of -events and -requests from it",
			strings.Join(baselineOnly, " and "), applies)
	case bothSeeds && (!given["baseline-events"] || !given["baseline-requests"]):
		return fmt.Errorf("-baseline-events and -baseline-requests are required with -seed and -loop-seed together: they are the portion of -events and of -requests that production's own population sends from seed.json, and the loop seed sends the rest")
	case bothSeeds && (*baselineEvents < 0 || !finite(*baselineEvents)):
		return fmt.Errorf("-baseline-events must be 0 or more")
	case bothSeeds && (*baselineRequests < 0 || !finite(*baselineRequests)):
		return fmt.Errorf("-baseline-requests must be 0 or more")
	case bothSeeds && *baselineEvents > *events:
		return fmt.Errorf("-baseline-events %g is more than -events %g: -events is the step's total, production's own portion and the loop's together", *baselineEvents, *events)
	case bothSeeds && *baselineRequests > *requests:
		return fmt.Errorf("-baseline-requests %g is more than -requests %g: -requests is the step's total, production's own portion and the loop's together", *baselineRequests, *requests)
	case given["loop-event-mix"] && *loopSeedPath == "":
		return fmt.Errorf("-loop-event-mix applies only with -loop-seed: it is the mix of the loop population, whose writes read records only the loop's own seed holds")
	case *loopFactor < 0 || !finite(*loopFactor):
		return fmt.Errorf("-loop-factor must be 0 or more, not %g", *loopFactor)
	case !replay && !fromMix && *sessions < 1:
		return fmt.Errorf("-sessions is required and must be at least 1")
	case *human < 0 || *human > 1 || !finite(*human):
		return fmt.Errorf("-human must be between 0 and 1")
	case *warmup < 0 || *grace < 0 || *duration <= 0:
		return fmt.Errorf("-warmup and -grace must be 0 or more, -duration more than 0")
	case *warmupMin < 0:
		return fmt.Errorf("-warmup-min must be 0 or more, not %s", *warmupMin)
	case *warmupMin > *warmup:
		return fmt.Errorf("-warmup-min %s is more than -warmup %s: -warmup is the longest warm-up", *warmupMin, *warmup)
	case *warmupEndFile != "" && replay:
		return fmt.Errorf("-warmup-end-file cannot be used with -source replay: the replay's window is fixed at the step's start")
	case *warmupEndFile != "" && *editors > 0:
		return fmt.Errorf("-warmup-end-file cannot be used with -editors: the editors' schedule is fixed at the step's start")
	case *warmupEndFile != "" && *unitStarts > 0:
		return fmt.Errorf("-warmup-end-file cannot be used with -unit-starts: the unit sessions' schedule is fixed at the step's start")
	case *windowEndFile != "" && replay:
		return fmt.Errorf("-window-end-file cannot be used with -source replay: the replay's window is fixed at the step's start")
	case *windowEndFile != "" && *editors > 0:
		return fmt.Errorf("-window-end-file cannot be used with -editors: the editors' schedule is fixed at the step's start")
	case *windowEndFile != "" && *unitStarts > 0:
		return fmt.Errorf("-window-end-file cannot be used with -unit-starts: the unit sessions' schedule is fixed at the step's start")
	case *natsConns < 1:
		return fmt.Errorf("-nats-conns must be at least 1")
	case *live < -1:
		return fmt.Errorf("-live must be 0 or more")
	case *boxBusyBefore > 1 || !finite(*boxBusyBefore):
		return fmt.Errorf("-box-busy-before must be a fraction between 0 and 1")
	case *xactInterval < 0:
		return fmt.Errorf("-xact-interval must be 0 or more")
	case *restartAt < 0 || *restartAt >= *duration:
		return fmt.Errorf("-restart-at must be 0 (no restart) or inside the window (less than -duration)")
	case *mentionFrac < 0 || *mentionFrac > 1 || !finite(*mentionFrac):
		return fmt.Errorf("-mention-frac must be between 0 and 1")
	case *mentionFrac > 0 && (*mentions < 1 || *mentions > maxMentions || *mentions > *sessions-1):
		return fmt.Errorf("-mentions must be 1 to %d, and less than -sessions (a comment mentions sessions other than its author)", maxMentions)
	case *editors < 0:
		return fmt.Errorf("-editors must be 0 or more")
	case *editorRate <= 0 || !finite(*editorRate):
		return fmt.Errorf("-editor-rate must be more than 0")
	case *editorDocs < 1:
		return fmt.Errorf("-editor-docs must be at least 1")
	case *probe != "" && *probe != string(probeModeOne) && *probe != string(probeModeBoth):
		return fmt.Errorf("-probe must be %s or %s, not %q", probeModeOne, probeModeBoth, *probe)
	case *probe != "" && !fromMix:
		return fmt.Errorf("-probe reads the probe projects of the copy: it needs -source %s, whose -copy copy.json holds them and their expected counts", sourceMix)
	}
	stepParts, err := parseStepParts(*stepPartsFlag)
	if err != nil {
		return err
	}
	loopFlags := loopSessionFlags{unitStarts: *unitStarts, unitLife: *unitLife, listeners: *loopListeners,
		driverTopics: *driverTopics, deadline: *receiptDeadline}
	loopEndpoints, err := loopFlags.check(*loopSeedPath != "")
	if err != nil {
		return err
	}
	gate, err := parseBusyGate(*boxBusyGate, *boxBusyGateMax, given["box-busy-gate-max"])
	if err != nil {
		return err
	}
	stackSh := os.Getenv("LOADTEST_STACK_SH")
	if *restartAt > 0 && (ef.allowForeign || stackSh == "") {
		return fmt.Errorf("-restart-at restarts the local stack's Dispatch through stack.sh: run loadgen under `stack.sh loadgen` (it sets LOADTEST_STACK_SH), without -allow-foreign")
	}
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	var copyMeta json.RawMessage
	if *copyMetaPath != "" {
		if copyMeta, err = readCopyMeta(*copyMetaPath); err != nil {
			return err
		}
	}
	var sf seedFile
	var loop *loopSeed
	var polls *pollsSeed
	var rs *replaySetup
	var ms *mixSetup
	switch {
	case fromMix:
		// The mix and the copy record are read and the replay planned before the first
		// connection; the copy's own pools are read once the stack is known (prepareMix).
		o, err := mf.options(*rngSeed)
		if err != nil {
			return err
		}
		if ms, err = newMixSetup(o, mixPools{}); err != nil {
			return err
		}
		if ms.sessions < 1 {
			return fmt.Errorf("-mix %s at -mix-hour %s times -session-multiple %g registers no live session", o.mixPath, o.hour, o.sessions)
		}
		*sessions, *live = ms.sessions, ms.liveSockets
	case replay:
		// The window is the sub-window; the roster is the sessions; seed.json is not read.
		o, err := rf.options(*rngSeed)
		if err != nil {
			return err
		}
		if rs, err = newReplaySetup(o); err != nil {
			return err
		}
		*duration = o.to - o.from
		*sessions = len(rs.roster)
		if *live < 0 {
			*live = replayDefaultLive
		}
	default:
		// Each population is read, and refused, on its own: the loop's seed with the loop's
		// mix and read mix, seed.json with the baseline's, and a kind one seed cannot serve is
		// refused for that population rather than drawn from the other. A step given both
		// seeds reads both; given one, it reads that one alone, as it always has.
		if *loopSeedPath != "" {
			if loop, err = readLoopSeed(*loopSeedPath); err != nil {
				return err
			}
			if dropped := loop.prepare(); dropped > 0 {
				fmt.Fprintf(os.Stderr, "loadgen run: loop seed %s: %d proposals have no issue key and are left out\n", *loopSeedPath, dropped)
			}
			if err := checkSeedMix(loop, loopMix, *loopSeedPath); err != nil {
				return err
			}
			if err := checkRouteMixSeed(routes, loop); err != nil {
				return err
			}
		}
		if *loopSeedPath == "" || bothSeeds {
			if *seedPath == "" {
				*seedPath = filepath.Join(loadtestRoot(), "seed.json")
			}
			if sf, err = readSeed(*seedPath); err != nil {
				return err
			}
			if err := checkSeedMix(sf, mix, *seedPath); err != nil {
				return err
			}
			if err := checkRouteMixSeed(baselineRoutes, nil); err != nil {
				return err
			}
			if baselineRoutes.usesPolls() || *pollsSeedPath != "" {
				if *pollsSeedPath == "" {
					*pollsSeedPath = filepath.Join(loadtestRoot(), "polls-seed.json")
				}
				if polls, err = readPollsSeed(*pollsSeedPath); err != nil {
					return err
				}
			}
			if err := checkRouteMixPolls(baselineRoutes, polls); err != nil {
				return err
			}
		}
		if !bothSeeds && loop != nil {
			// The loop is the step's one population: its proposals are the step's issues.
			sf = loop.seedFile()
		}
	}
	if *editors > 0 && *editorDocs > len(sf.Issues) {
		return fmt.Errorf("-editor-docs %d is more than the seed's %d specs", *editorDocs, len(sf.Issues))
	}
	if *live < 0 {
		*live = defaultLiveSockets(*requests, sched)
	}
	if *liveStale < 0 || *liveStale > *live || (*liveStale > 0 && (!*liveResume || *restartAt == 0)) {
		return fmt.Errorf("-live-stale must be 0 to -live (%d), and needs -live-resume and -restart-at", *live)
	}
	switch {
	case *mergesPerDay < 0 || *mergeViews < 0:
		return fmt.Errorf("-merges-per-day %g and -merge-views %d may not be negative", *mergesPerDay, *mergeViews)
	case *mergesPerDay > 0 && *mergeHeadsPath == "":
		return errors.New("-merge-heads is required with -merges-per-day: the seeded heads whose open ones the merges close")
	case *mergesPerDay > 0 && *mergeSettingsPath == "":
		return errors.New("-merge-settings is required with -merges-per-day: the record of loadgen delivery-settings, which says whether the load test gave the copy its delivery settings")
	case *mergesPerDay > 0 && *githubFake == "":
		return errors.New("-github-fake is required with -merges-per-day: the driver tells the GitHub fake of each merge before it publishes it, so the server's read of the pull request finds it merged")
	case *mergesPerDay == 0 && (*mergeHeadsPath != "" || *mergeSettingsPath != "" || *mergeViews != 0):
		return errors.New("-merge-heads, -merge-settings and -merge-views are only for a run that publishes merges (-merges-per-day)")
	}
	var heads []prHead
	var settingsGiven bool
	if *mergesPerDay > 0 {
		if heads, err = readMergeHeads(*mergeHeadsPath); err != nil {
			return err
		}
		if settingsGiven, err = readMergeSettings(*mergeSettingsPath); err != nil {
			return err
		}
		if *mergeViews == 0 {
			*mergeViews = mergeViewsPerMultiple
			if ms != nil {
				*mergeViews *= max(ms.copy.Multiple, 1)
			}
		}
	}
	if *name == "" {
		*name = filepath.Base(filepath.Clean(*out))
	}
	serverCPUs := os.Getenv("LOADTEST_SERVER_CPUS")
	serverCPUCount, err := serverCPUCountOf(serverCPUs, os.Getenv("LOADTEST_SERVER_CPU_COUNT"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	return execute(runConfig{
		ep: ep, allowForeign: ef.allowForeign, name: *name, out: *out, seedPath: *seedPath,
		loopSeedPath: *loopSeedPath, loop: loop,
		pollsSeedPath: *pollsSeedPath, polls: polls,
		bothSeeds: bothSeeds, loopMix: loopMix, baselineRoutes: baselineRoutes,
		baselineEvents: *baselineEvents, baselineRequests: *baselineRequests,
		sessions: *sessions, events: *events, requests: *requests,
		warmup: *warmup, warmupMin: *warmupMin, warmupEndFile: *warmupEndFile, windowEndFile: *windowEndFile, endFilePoll: endFilePoll,
		duration: *duration, grace: *grace, mix: mix, routes: routes,
		loopFactor: *loopFactor, generatorRole: *generatorRole,
		human: *human, live: *live, liveResume: *liveResume, liveStale: *liveStale,
		restartAt: *restartAt, stackSh: stackSh, mentionFrac: *mentionFrac, mentions: *mentions,
		rngSeed: *rngSeed, natsConns: *natsConns, schedule: sched, recoveryRefP99: refP99,
		heapSamples: *heapSamples, unitStarts: *unitStarts, unitLife: *unitLife,
		loopListeners: loopEndpoints, driverTopics: *driverTopics, receiptDeadline: *receiptDeadline,
		buildCommit: *buildCommit, buildDirty: *buildDirty, boxBusyBefore: *boxBusyBefore, busyGate: gate,
		serverCPUs: serverCPUs, serverCPUCount: serverCPUCount, generatorCPUs: os.Getenv("LOADTEST_GENERATOR_CPUS"),
		xactInterval: *xactInterval,
		// Fewer editors than documents edit only as many documents as there are editors.
		editors:    editorConfig{editors: *editors, rate: *editorRate, docs: min(*editorDocs, max(*editors, 1))},
		args:       recordedArgs(fs),
		copyMeta:   copyMeta,
		replay:     rs,
		mixReplay:  ms,
		probe:      *probe,
		githubFake: *githubFake,
		merges:     mergesConfig{perDay: *mergesPerDay, headsPath: *mergeHeadsPath, heads: heads, views: *mergeViews, settingsGiven: settingsGiven},
		stepParts:  stepParts,
	}, sf)
}

// scheduleWindow is the measured window of a step with schedule s: the schedule's total. A
// -duration given (durationSet) must equal it. With no schedule it is duration.
func scheduleWindow(s schedule, duration time.Duration, durationSet bool) (time.Duration, error) {
	if len(s) == 0 {
		return duration, nil
	}
	total := s.total()
	if durationSet && duration != total {
		return 0, fmt.Errorf("-duration %s differs from the -schedule total %s; the schedule fills the window, so give no -duration or one equal to that total", duration, total)
	}
	return total, nil
}

// recoveryReference is -recovery-ref-p99 when given (set), nil otherwise. The flag requires
// a schedule with a drop and a finite reference p99 greater than 0 ms.
func recoveryReference(s schedule, ms float64, set bool) (*float64, error) {
	switch {
	case !set:
		return nil, nil
	case len(s) == 0:
		return nil, fmt.Errorf("-recovery-ref-p99 applies only with -schedule: a step without one has no drop to recover from")
	case s.lastDrop() == 0:
		return nil, fmt.Errorf("-recovery-ref-p99 requires a -schedule with a drop: %s has none. A drop starts when a segment's factor is lower than the previous segment's factor", s)
	case !finite(ms) || ms <= 0:
		return nil, fmt.Errorf("-recovery-ref-p99 must be a number of ms more than 0")
	}
	return &ms, nil
}

// defaultLiveSockets is the dashboard live sockets when -live is not given: one per 30 requests
// per second at the schedule's highest factor (1 with no schedule), at least one.
func defaultLiveSockets(requests float64, s schedule) int {
	return max(1, int(math.Round(requests*s.maxFactor()/requestsPerLive)))
}

// redacted replaces a value whose password cannot be found in what a step records.
const redacted = "<redacted>"

// recordedArgs is every flag given to fs, once parsed, as "-name=value" in fs's (lexical) order:
// each urlFlags flag's value without its credentials (redactEndpoint: -pg as its hosts, ports and
// database alone). No flag holds a token: each comes from its -…-file form, recorded as that
// file's path (readCredentials). -loop-listeners is a list of URLs, and every element of it is
// recorded without its credentials too. runLoad takes no positional argument, so these are all of
// its arguments.
func recordedArgs(fs *flag.FlagSet) []string {
	var out []string
	fs.Visit(func(f *flag.Flag) {
		name, value := "-"+f.Name, f.Value.String()
		switch {
		case slices.Contains(urlFlags, name):
			value = redactEndpoint(name, value)
		case name == "-loop-listeners":
			eps := strings.Split(value, ",")
			for i, ep := range eps {
				eps[i] = redactURL(strings.TrimSpace(ep))
			}
			value = strings.Join(eps, ",")
		}
		out = append(out, name+"="+value)
	})
	return out
}

// session is where one simulated session works in one population: the issue it works on and the
// issues it watches, as indices of that population's own issues. The session's id is its index
// in the step's roster (step.ids), which every population shares.
type session struct {
	home    int
	watched []int
}

// reqRec is one request the request generator sent in the window.
type reqRec struct {
	route  string
	status int
	// code is the refusal code of an answer outside 2xx (callResult.code); "" for none.
	code string
	// tolerated says the action expected this non-2xx answer (the CLI's own 404 on an absent
	// optional resource): it is no failure.
	tolerated bool
	transport bool
	// connFailure is the class of a request that got no complete response (connFailureOf).
	connFailure string
	// at is when the client began the request, Unix ns.
	at       int64
	latency  time.Duration // arrival (or start, when the write never completed) to response read
	connWait time.Duration
}

type routeSummary struct {
	Count int `json:"count"`
	// Scheduled counts the route's in-window arrivals the generator drew, before the in-flight
	// cap (routeSchedule), and DroppedInflightCap those of them the cap dropped.
	Scheduled          int `json:"scheduled"`
	DroppedInflightCap int `json:"dropped_inflight_cap"`
	Failures           int `json:"failures"` // non-2xx or transport error, tolerated answers apart
	// Tolerated counts the non-2xx answers the action expected (reqRec.tolerated).
	Tolerated int            `json:"tolerated,omitempty"`
	LatencyMs stat           `json:"latency_ms"`
	Status    map[string]int `json:"status"`
	// Codes counts the non-2xx answers by "<status> <code>", the code read from the error body
	// ("<status>" alone when the body named none).
	Codes           map[string]int `json:"codes,omitempty"`
	TransportErrors int            `json:"transport_errors"`
	// Refusals counts the route's answers that carry a refusal code (refusalCodes), by code; a
	// code with none is absent.
	Refusals map[string]int `json:"refusals,omitempty"`
}

type requestsSummary struct {
	TargetPerS float64 `json:"target_per_s"`
	Sent       int     `json:"sent"`
	SentPerS   float64 `json:"sent_per_s"`
	// BelowTarget is set when the generator sent under 95% of the target rate.
	BelowTarget        bool `json:"below_target"`
	OK2xx              int  `json:"ok_2xx"`
	DroppedInflightCap int  `json:"dropped_inflight_cap"`
	LatencyMs          stat `json:"latency_ms"`
	ConnWaitMs         stat `json:"conn_wait_ms"`
	// Refusals splits the sent requests that failed: by refusal code, then by connection failure,
	// with the latency of the 429 and 503 answers.
	Refusals refusalSummary `json:"refusals"`
	// Answered counts the sent requests that got an HTTP status, whatever it was.
	Answered int                     `json:"answered"`
	Routes   map[string]routeSummary `json:"routes"`
}

type summaryConfig struct {
	Step string `json:"step"`
	// EventsPerS and RequestsPerS are the step's targets over every population it drove
	// (-events, -requests); what each one was given is under populations (populationSummary).
	EventsPerS   float64 `json:"events_per_s"`
	Sessions     int     `json:"sessions"`
	RequestsPerS float64 `json:"requests_per_s"`
	Live         int     `json:"live"`
	// Dashboard is the dashboard stream those live streams ran on: live (one socket per tab on
	// /ws/live) or sse (GET /api/v1/events, a build before that route was removed). The harness
	// probes the build under test once before the window (probeDashboard).
	Dashboard string `json:"dashboard"`
	// EventMix is the event mix the step's one population drew its writes with (writeMix):
	// -event-mix for seed.json, and for a step whose only population is the loop's,
	// -loop-event-mix when the step named it, else -event-mix. RouteMix is the source of
	// -route-mix. For a step that drove both populations they are the baseline's write mix and
	// the loop's read mix, the two flags name; each population's own pair is under populations.
	EventMix eventMix `json:"event_mix"`
	RouteMix string   `json:"route_mix"`
	// LoopSeed is the -loop-seed file the step's proposals and their records came from, and
	// LoopPlanID the plan those records were written from (loopPlanID): a step's summary says
	// which seed it ran against. Both are absent without the flag.
	LoopSeed   string `json:"loop_seed,omitempty"`
	LoopPlanID string `json:"loop_plan_id,omitempty"`
	PollsSeed  string `json:"polls_seed,omitempty"`
	// LoopFactor is -loop-factor, the load factor of its series' grid this step stands at: the
	// curves draw the step at it rather than at its rates over the cluster series' baseline
	// (configFactor). GeneratorRole is -generator-role, the cgroup.json role of the machine that
	// ran this generator, which the curves void a starved step by (markVoid). Both are absent
	// without their flag, where the curves read the step as they always have.
	LoopFactor    float64 `json:"loop_factor,omitempty"`
	GeneratorRole string  `json:"generator_role,omitempty"`
	Human         float64 `json:"human"`
	WarmupS       float64 `json:"warmup_s"`
	DurationS     float64 `json:"duration_s"`
	GraceS        float64 `json:"grace_s"`
	RNGSeed       uint64  `json:"rng_seed"`
	NATSConns     int     `json:"nats_conns"`
	LiveResume    bool    `json:"live_resume"`
	LiveStale     int     `json:"live_stale"`
	// Schedule is -schedule, absent without one. EventsPerS and RequestsPerS are the 1x rates the
	// factors multiply.
	Schedule schedule `json:"schedule,omitempty"`
	// Editors, EditorRate and EditorDocs are the editors workload's flags; EditorDocs is the
	// documents it edited, at most Editors.
	Editors    int     `json:"editors"`
	EditorRate float64 `json:"editor_rate"`
	EditorDocs int     `json:"editor_docs"`
	// RestartAtS is -restart-at in seconds; 0 for no restart.
	RestartAtS  float64 `json:"restart_at_s"`
	MentionFrac float64 `json:"mention_frac"`
	Mentions    int     `json:"mentions"`
	// MarkerNonce is the run's marker nonce (markerTag): every marker the run wrote starts with it,
	// and the run counts only the commit rows that carry it.
	MarkerNonce string `json:"marker_nonce"`
	// Source is the request source: requests or replay.
	Source string `json:"source,omitempty"`
	// ServerCPUs and GeneratorCPUs are the CPU lists the step ran under (LOADTEST_SERVER_CPUS,
	// LOADTEST_GENERATOR_CPUS): stack.sh started Dispatch, Postgres, NATS, the listener and the
	// latency proxies under taskset -c ServerCPUs, and loadgen under taskset -c GeneratorCPUs.
	// Empty when the list was not set, and then nothing was pinned.
	ServerCPUs    string `json:"server_cpus"`
	GeneratorCPUs string `json:"generator_cpus"`
}

type sessionsSummary struct {
	Registered        int   `json:"registered"`
	RegisterErrors    int   `json:"register_errors"`
	HeartbeatErrors   int64 `json:"heartbeat_errors"`
	NATSSubscriptions int   `json:"nats_subscriptions"`
	NATSConnections   int   `json:"nats_connections"`
	// Delivery is how the sessions' consumer delivery went, which is the only delivery there is.
	Delivery *sessionDeliverySummary `json:"delivery,omitempty"`
	// StreamConsumers is ENVOY_NOTIFICATIONS's own consumer_count at the step's start and end,
	// beside Registered, the sessions this step registered: the stream's consumer population
	// against the fleet that asked for it.
	StreamConsumers streamConsumers `json:"stream_consumers"`
	// ActiveAtWindowEnd is the listener's envoy_active_sessions as the generators finish at the
	// window's end, the live sessions it lists, which is the count production's mix reads its
	// sessions from (mixSessionsMetric); null where the read failed, and ActiveError says why.
	ActiveAtWindowEnd *int64 `json:"active_at_window_end"`
	ActiveError       string `json:"active_error,omitempty"`
}

type summary struct {
	Config   summaryConfig   `json:"config"`
	Events   eventsSummary   `json:"events"`
	Requests requestsSummary `json:"requests"`
	// Warmup is the warm-up the window opened after: -warmup, or under -warmup-end-file the look
	// that found the file. Window is how the window ended: at -duration, or under
	// -window-end-file the look that found the file.
	Warmup warmupRecord `json:"warmup"`
	Window windowRecord `json:"window"`
	// Populations is each population's own counts and latencies, in the order the step drove
	// them, for a step that drove both (-seed with -loop-seed): production's own load from
	// seed.json beside the spec loop's from the loop seed. Events and Requests above count the
	// two together, which is what the pass rule reads (curves.go). It is absent for a step that
	// drove one population, whose whole load is already counted above.
	Populations     []populationSummary `json:"populations,omitempty"`
	Resources       *resourcesSummary   `json:"resources"`
	CommitOrderLock lockSummary         `json:"commit_order_lock"`
	// XIDHolds is the transaction-id hold sampler's summary; null only in a summary.json written
	// by a loadgen without the sampler.
	XIDHolds       *xactSummary     `json:"xid_holds"`
	UngrantedLocks ungrantedSummary `json:"ungranted_locks"`
	Sessions       sessionsSummary  `json:"sessions"`
	// BoxBusyBefore and BoxBusyGate are meta.json's box_busy_before and box_busy_gate side by
	// side: the box's busy fraction just before the step, and the reading of run-step.sh's
	// quiet-box gate the step started on. Each is null when it was not read, the gate's for a step
	// run without the gate, and both in a summary.json from before them.
	BoxBusyBefore *float64 `json:"box_busy_before"`
	BoxBusyGate   *float64 `json:"box_busy_gate"`
	// LoopSessions is how the spec loop's own sessions went (-unit-starts), absent for a step
	// that ran the flat population alone; what each of their classes was owed and what it got is
	// under events.by_class (classDelivery).
	LoopSessions *loopSessionsSummary `json:"loop_sessions,omitempty"`
	Live         liveSummary          `json:"live"`
	LiveBytes    int64                `json:"live_bytes"`
	// Metrics is Dispatch's /metrics over the window: the Pools and admission table.
	Metrics metricsSummary `json:"metrics"`
	// Recovery measures the step after the schedule's last drop. It is absent without a drop.
	Recovery *recoverySummary `json:"recovery,omitempty"`
	// LiveReconnects is nil without -live-resume, Restart without -restart-at and
	// CommentMentions without -mention-frac, and each is nil in a summary.json from before it.
	LiveReconnects  *reconnectSummary `json:"live_reconnects"`
	Restart         *restartSummary   `json:"restart"`
	CommentMentions *mentionSummary   `json:"comment_mentions"`
	// Editors is nil in a step without editors, and in a summary.json older than them; Rooms is
	// nil in a summary.json older than it.
	Editors *editorsSummary `json:"editors"`
	Rooms   *roomsSummary   `json:"rooms"`
	// StackExits are the stack processes that exited during the step; such a step fails and its
	// row does not measure the load.
	StackExits []stackExit `json:"stack_exits,omitempty"`
	// Pacing is what the generators sent each second against their schedule (pacing.go), and
	// SetAside, present only when a second of the window broke the set-aside rule or a kind the
	// step was to send recorded nothing scheduled (judgePacing), why the step is set aside:
	// neither a pass nor a failure. Accept is the API listener's accept backlog and the box's TCP
	// opens over the window (accept.go). All three are nil in a summary.json from before them.
	Pacing   *pacingSummary   `json:"pacing"`
	SetAside *setAsideSummary `json:"set_aside,omitempty"`
	Accept   *acceptSummary   `json:"accept"`
	// Replay is the replay's record under -source replay (replay_record.go), and Loop what the
	// loop's writes sent under -loop-seed (events.go loopRun): the requests of each class, which
	// are not the writes, since a status change sends a reply and a resolve.
	Replay *replayRecord `json:"replay,omitempty"`
	// Mix is the saved mix's replay under -source mix (mix_replay_run.go mixRecord).
	Mix  *mixRecord `json:"mix,omitempty"`
	Loop *loopRun   `json:"loop,omitempty"`
	// Minutes are the 5xx answers and the requests that got no complete answer in each minute of
	// the measured window (minuteFailuresOf), from every request and event write the run sent.
	Minutes []minuteFailures `json:"minutes,omitempty"`
	// Parts are the parts of the step the run ran whose files the judge reads (runConfig.parts):
	// a part named here whose file the step lacks makes that part's lines unmeasured.
	Parts []string `json:"parts,omitempty"`
}

// populationSummary is one population's share of a step: the seed its writes and reads were
// drawn from, the mixes they were drawn with, the rates it was driven at, and what it alone
// sent. The two populations' counts add up to the step's own.
type populationSummary struct {
	Name     string   `json:"name"`
	Seed     string   `json:"seed"`
	EventMix eventMix `json:"event_mix"`
	RouteMix string   `json:"route_mix"`
	// EventsPerS and RequestsPerS are this population's own target rates: the portion of the
	// step's -events and -requests it was given (-baseline-events, -baseline-requests, and the
	// remainder for the loop).
	EventsPerS   float64         `json:"events_per_s"`
	RequestsPerS float64         `json:"requests_per_s"`
	Events       eventsSummary   `json:"events"`
	Requests     requestsSummary `json:"requests"`
}

type metaFile struct {
	Step        string    `json:"step"`
	Args        []string  `json:"args"`
	Start       time.Time `json:"start"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	End         time.Time `json:"end,omitzero"`
	Nproc       int       `json:"nproc"`
	CPUModel    string    `json:"cpu_model"`
	Kernel      string    `json:"kernel"`
	// BoxBusyBefore is the box's busy fraction over the BoxBusyBeforeWindowS seconds before the
	// step, from /proc/stat; null when /proc/stat gave no ticks.
	BoxBusyBefore        *float64 `json:"box_busy_before"`
	BoxBusyBeforeWindowS float64  `json:"box_busy_before_window_s"`
	// BoxBusyGate is the reading of run-step.sh's quiet-box gate (common.sh wait_for_quiet_box)
	// the step started on, measured as BoxBusyBefore is and before it, and at or under
	// BoxBusyGateMax, the bar (LOADTEST_MAX_BUSY_BEFORE). BoxBusyGateReadings is every reading the
	// gate took, in order, the last of them BoxBusyGate: more than one when the box was busy and
	// the step waited for it. All three are null for a step run without the gate (loadgen run on
	// its own) and in a meta.json from before it.
	BoxBusyGate         *float64  `json:"box_busy_gate"`
	BoxBusyGateReadings []float64 `json:"box_busy_gate_readings"`
	BoxBusyGateMax      *float64  `json:"box_busy_gate_max"`
	// GOMAXPROCS is the GOMAXPROCS Dispatch runs with, read back from the running process's
	// /proc/<pid>/environ (readDispatchGOMAXPROCS): "unset" when its environment holds none, and
	// Go's own default holds; "" when it could not be read, and GOMAXPROCSError says why.
	// ServerCPUs and ServerCPUCount are the server CPU list Dispatch is pinned to
	// (LOADTEST_SERVER_CPUS) and its CPU count, "" and null unpinned; with the list set, a step
	// whose GOMAXPROCS is not that count is refused before its window (gomaxprocsRefusal).
	GOMAXPROCS      string `json:"gomaxprocs"`
	GOMAXPROCSError string `json:"gomaxprocs_error,omitempty"`
	ServerCPUs      string `json:"server_cpus"`
	ServerCPUCount  *int   `json:"server_cpu_count"`
	// GeneratorCPUs is the CPU list this loadgen ran on (LOADTEST_GENERATOR_CPUS as common.sh's
	// check_cpu_lists settled it: `auto`, or an unset list beside the server list under a CPU
	// quota, is the list it stands for), "" unpinned. CPUQuota is the CPU quota of the pod this
	// loadgen runs in (on the local stack the server's too, on a cluster copy the runner's alone)
	// as its cgroup gives it (podCPUQuota): cgroup v2's cpu.max text, "max 100000" for none, else
	// cgroup v1's cpu.cfs_quota_us and cpu.cfs_period_us as "<quota> <period>", "-1 100000" for
	// none; null when neither can be read. QuotaCPUs is that quota in whole CPUs, rounded down, as
	// common.sh's quota_cpus sizes the generator's list by; null without a quota.
	GeneratorCPUs string  `json:"generator_cpus"`
	CPUQuota      *string `json:"cpu_quota"`
	QuotaCPUs     *int    `json:"quota_cpus"`
	// PostgresVersion is select version() on -pg, "" when it could not be read, and then
	// PostgresVersionError is why.
	PostgresVersion      string `json:"postgres_version"`
	PostgresVersionError string `json:"postgres_version_error,omitempty"`
	BuildCommit          string `json:"build_commit"`
	BuildDirty           bool   `json:"build_dirty"`
	// DispatchCommit, DispatchBinarySHA256 and DispatchBuild are the Dispatch the step ran, from
	// $LOADTEST_ROOT/bin/envoy-dispatch.json (stack.sh's build record): the commit that binary was
	// built from, which LOADTEST_DISPATCH_COMMIT (--dispatch-commit) sets otherwise than
	// BuildCommit, its sha256, and the whole record. Empty when that file is missing or not JSON.
	DispatchCommit       string          `json:"dispatch_commit"`
	DispatchBinarySHA256 string          `json:"dispatch_binary_sha256"`
	DispatchBuild        json.RawMessage `json:"dispatch_build,omitempty"`
	SeedMeta             json.RawMessage `json:"seed_meta,omitempty"`
	Stack                string          `json:"stack"`
	PGDirect             bool            `json:"pg_direct"`
	// EnvoyRTT is the round trip of the latency proxy Dispatch's ENVOY_URL went through
	// (run-step.sh --envoy-rtt, stack.json envoy_rtt); "" when Dispatch reached the listener
	// directly.
	EnvoyRTT     string         `json:"envoy_rtt"`
	AllowForeign bool           `json:"allow_foreign"`
	PIDs         map[string]int `json:"pids"`
	MarkerNonce  string         `json:"marker_nonce"`
	// PGClock is Postgres's clock against loadgen's on -pg, read at the step's start and after its
	// window (readPGClock).
	PGClock *pgClocks `json:"pg_clock,omitempty"`
	// Copy is the -copy-meta file's JSON object, verbatim; absent without the flag.
	Copy json.RawMessage `json:"copy,omitempty"`
	// Replay is the replay's inputs, build and heap-profile times under -source replay.
	Replay *replayMetaRecord `json:"replay,omitempty"`
}

func execute(cfg runConfig, sf seedFile) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logf, err := os.Create(filepath.Join(cfg.out, "run.log"))
	if err != nil {
		return err
	}
	defer logf.Close()
	lg := newLogger("run", os.Stderr, logf)
	nonce := newMarkerNonce()
	schedText := "none"
	if len(cfg.schedule) > 0 {
		schedText = cfg.schedule.String()
	}
	lg.Printf("config: step=%s source=%s sessions=%d events=%g/s requests=%g/s schedule=%s event-mix=%s route-mix=%s warmup=%s duration=%s grace=%s human=%.2f live=%d live-resume=%t live-stale=%d restart-at=%s mention-frac=%.2f mentions=%d rng-seed=%d xact-interval=%s editors=%d editor-rate=%g editor-docs=%d heap-samples=%t marker-nonce=%s",
		cfg.name, cfg.sourceName(), cfg.sessions, cfg.events, cfg.requests, schedText, cfg.writeMix().Name, cfg.routes.Source, cfg.warmup, cfg.duration, cfg.grace, cfg.human,
		cfg.live, cfg.liveResume, cfg.liveStale, cfg.restartAt, cfg.mentionFrac, cfg.mentions, cfg.rngSeed, cfg.xactInterval,
		cfg.editors.editors, cfg.editors.rate, cfg.editors.docs, cfg.heapSamples, formatNonce(nonce))
	if cfg.loop != nil {
		lg.Printf("loop seed %s: %d proposals of project %s, plan %s", cfg.loopSeedPath, len(cfg.loop.Proposals), cfg.loop.Project, cfg.loop.PlanID)
	}

	if err := checkStack(ctx, cfg.ep); err != nil {
		return err
	}
	lg.Printf("guard: NATS, Dispatch and the listener are the stack's own (%s)", cfg.ep.stack)
	if cfg.liveStale > 0 {
		if err := checkStaleBacklog(ctx, cfg.ep.pg); err != nil {
			return err
		}
	}
	dashboard, dashURL, err := probeDashboard(ctx, cfg.ep.dispatch)
	if err != nil {
		return err
	}
	if dashboard == dashboardSSE && cfg.liveResume {
		return fmt.Errorf("-live-resume needs the live socket: the Dispatch at %s serves the SSE feed (%s), which the harness reads without resuming", redactURL(cfg.ep.dispatch), ssePath)
	}
	cfg.dashboard = dashboard
	lg.Printf("dashboard: %d %s stream(s) on %s", cfg.live, dashboard, redactURL(dashURL))
	meta := collectMeta(ctx, cfg, lg)
	meta.MarkerNonce = formatNonce(nonce)
	writeJSONFile(filepath.Join(cfg.out, "meta.json"), meta, metaMode, lg)
	lg.Printf("meta: Dispatch's GOMAXPROCS %s on server CPUs %q", meta.gomaxprocsText(), meta.ServerCPUs)
	if err := gomaxprocsRefusal(meta); err != nil {
		lg.Print(err)
		return err
	}
	logSamplerStart(lg, cfg.ep)
	st := newStep(cfg, sf, lg, nonce)
	for _, p := range st.pops {
		lg.Printf("population %s: seed %s, %g events/s with mix %s, %g requests/s over %s, streams %d and %d",
			p.name, p.seedPath, p.events, p.mix.Name, p.requests, p.routes.Source, p.eventStream, p.requestStream)
	}
	a := newAPI(cfg.ep.dispatch, cfg.ep.token, 2048)
	if cfg.mixReplay != nil {
		if err := st.prepareMix(ctx); err != nil {
			return err
		}
	}
	if cfg.replay != nil {
		if err := st.prepareReplay(ctx, a); err != nil {
			return err
		}
		meta.Replay = &st.replay.meta
	}
	var merges *mergesRun
	if cfg.merges.perDay > 0 {
		if merges, err = st.startMerges(ctx, a); err != nil {
			return err
		}
		defer merges.stop()
	}

	st.consumers.Start, st.consumers.StartError = st.readStreamConsumers("start")

	ns, err := st.subscribeSessions()
	defer ns.close()
	if err != nil {
		return err
	}
	reg := st.registerSessions(ctx, ns)
	st.startHeartbeat(ctx, reg)
	lp := st.startLoopSessions(ctx, ns)

	st.openWindow(time.Now())
	go st.warm.watch(ctx)
	go st.windowEnd.watch(ctx)
	if cfg.warmupEndFile != "" {
		lg.Printf("warm-up: %s to %s, ending at the first look for %s, every %s from its minimum on, that finds it",
			cfg.warmupMin, cfg.warmup, cfg.warmupEndFile, cfg.endFilePoll)
	}
	if cfg.windowEndFile != "" {
		lg.Printf("window: %s at the longest, ending at the first look for %s, every %s from its opening on, that finds it",
			cfg.duration, cfg.windowEndFile, cfg.endFilePoll)
	}
	// winCtx ends where the window end file ends the window, for the parts that run to its end.
	winCtx, endWindow := context.WithCancel(ctx)
	defer endWindow()
	go func() {
		if _, ok := st.windowEnd.wait(ctx); ok {
			if _, by := st.windowEnd.endedAs(); by == endedByFile {
				endWindow()
			}
		}
	}()

	live := st.startDashboard(ctx, dashURL, a)
	// Part E's access probe starts here, inside the measured window's run, and stops below once the
	// generators and the grace are done. Part D's samplers are separate processes cluster.sh runs.
	accessProbe := st.startAccessProbe(ctx)
	// Each population's writes and reads are sent by generators of its own, from its own seed
	// with its own mixes (newStep): one population under one seed, two under both. A replay
	// sends the bundle's own writes in place of the route mix, and its step has the one
	// population, whose event rate is 0.
	var generators []<-chan struct{}
	for _, p := range st.pops {
		p.wr = newWriter(a, p.sf, p.loop, nonce, lg)
		generators = append(generators, st.runEvents(ctx, p))
		var done <-chan struct{}
		switch {
		case cfg.replay != nil:
			p.reqs, done = st.runReplay(ctx, a)
		case st.mix != nil:
			p.reqs, done = st.runMix(ctx, a, p)
		default:
			p.reqs, done = st.runRequests(ctx, a, p)
		}
		generators = append(generators, done)
	}
	var mixSockets, mixMessages *sync.WaitGroup
	if st.mix != nil {
		generators = append(generators, st.startLiveOpens(ctx, live, st.pops[0].reqs.recs))
		mixSockets = st.startDocSockets(ctx)
	}
	ed := st.startEditors(ctx)
	pr := st.startProbes(ctx, winCtx, ns.pulls)

	// A window known at the start is set already, and read by goroutines running since.
	if winStart, _ := st.warm.wait(ctx); st.winStart.IsZero() {
		st.setWindow(winStart)
	}
	meta.Start, meta.WindowStart, meta.WindowEnd = st.start, st.winStart, st.winEnd
	writeJSONFile(filepath.Join(cfg.out, "meta.json"), meta, metaMode, lg)
	lg.Printf("window %s to %s: the warm-up ended after %s, by its %s", st.winStart.UTC().Format(time.RFC3339), st.winEnd.UTC().Format(time.RFC3339),
		st.winStart.Sub(st.start).Round(time.Second), st.warm.record().EndedBy)
	var githubFake chan githubFakeWindow
	if cfg.githubFake != "" {
		githubFake = make(chan githubFakeWindow, 1)
		go func() {
			githubFake <- readGitHubFakeWindow(ctx, shortClient, cfg.githubFake, st.winStart, st.winEnd, st.windowEnd.waitUntil)
		}()
	}
	if merges != nil {
		merges.publish(winCtx, st.winStart, st.winEnd)
	}
	if st.mix != nil {
		mixMessages = st.startMessages(ctx, a)
	}
	st.startWindowProbes(ctx, winCtx, pr)
	var unitsDone <-chan struct{}
	if lp != nil {
		unitsDone = lp.runUnits(ctx, st.start, st.winStart, st.winEnd)
	}
	if st.restart != nil {
		go st.restart.run(ctx, pr.smp, lg)
	}

	for _, done := range generators {
		<-done
	}
	if unitsDone != nil {
		// The unit sessions' schedule ends with the window; the sessions it started live on
		// until their life runs out or the step's context ends (loopSessions.stop).
		<-unitsDone
	}
	if ed != nil {
		ed.waitSchedules()
	}
	if mixMessages != nil {
		mixMessages.Wait()
	}
	activeAtEnd, activeErr := readListenerSessions(cfg.ep.listener)
	if activeErr != nil {
		lg.Printf("the listener's live sessions at the window's end: %v", activeErr)
	}
	lg.Printf("generators done at %s; grace %s", time.Since(st.start).Round(time.Second), cfg.grace)
	time.Sleep(cfg.grace)
	if accessProbe != nil {
		accessProbe.stop()
	}
	if githubFake != nil {
		window := <-githubFake
		if window.Error != "" {
			lg.Printf("the GitHub fake's counts: %s; the GitHub budgets are unmeasured", window.Error)
		}
		writeJSONFile(filepath.Join(cfg.out, githubFakeFile), window, 0o644, lg)
	}
	if merges != nil {
		merges.finish(cfg.out, lg)
	}
	pr.wait()
	// A -grace shorter than -receipt-deadline ends before the dashboard's post-window read does.
	sleepUntil(ctx, st.framesUntil())
	// The sockets close on cancel, so their open counts are read now, while they are still open at
	// the window's end; buildSummary and the mix record carry them.
	liveSocketsOpen := live.sockets.open.Load()
	if st.mix != nil {
		st.mix.docs.Open = st.mix.docOpen.Load()
	}
	cancel()
	if ed != nil {
		ed.wait()
	}
	pr.waitSampler()
	if mixSockets != nil {
		mixSockets.Wait()
	}
	live.wait()
	if st.restart != nil {
		<-st.restart.done
	}
	ns.close()
	st.consumers.End, st.consumers.EndError = st.readStreamConsumers("end")
	ns.envelopes.write(cfg.out, lg)
	if ns.relay != nil {
		ns.relay.writeFrames(cfg.out, st.ids, lg)
	}
	if lp != nil {
		lp.stop()
	}
	st.windowEnded(&meta)
	_, endedBy := st.windowEnd.endedAs()
	lg.Printf("window ended at %s, by its %s", st.winEnd.UTC().Format(time.RFC3339), endedBy)

	sum := st.buildSummary(ns, lp, reg, live, ed, pr, liveSocketsOpen)
	sum.BoxBusyBefore, sum.BoxBusyGate = meta.BoxBusyBefore, meta.BoxBusyGate
	sum.Sessions.ActiveAtWindowEnd = activeAtEnd
	if activeErr != nil {
		sum.Sessions.ActiveError = activeErr.Error()
	}
	writeJSONFile(filepath.Join(cfg.out, "summary.json"), sum, 0o644, lg)
	end := readPGClock(context.Background(), cfg.ep.pg)
	logPGClock(lg, "end", end)
	meta.PGClock.End = &end
	meta.End = time.Now()
	writeJSONFile(filepath.Join(cfg.out, "meta.json"), meta, metaMode, lg)
	committed := fmt.Sprintf("committed %d, receipts %d of %d", sum.Events.Committed, sum.Events.IssueTopicReceipts, sum.Events.ExpectedIssueTopicReceipts)
	if d := sum.Sessions.Delivery; d != nil {
		committed += fmt.Sprintf(", sessions on consumer delivery %d of %d (no consumer %d, unanswered %d)", d.ConsumerSessions, cfg.sessions, d.NoConsumerSessions, d.Unanswered)
	}
	if sum.Events.commitsUnread() {
		committed = "committed and receipts not read"
	}
	editorsSent := 0
	if sum.Editors != nil {
		editorsSent = sum.Editors.Sent
	}
	lg.Printf("step %s done: events offered %d %s, requests sent %d (%.1f/s of %g), editor updates sent %d",
		cfg.name, sum.Events.Offered, committed, sum.Requests.Sent, sum.Requests.SentPerS, cfg.requests, editorsSent)
	lg.Printf("pacing: requests %s; events %s", sum.Pacing.Requests.text(), sum.Pacing.Events.text())
	lg.Printf("accept: %s", sum.Accept.text())
	if sum.SetAside != nil {
		lg.Printf("step %s SET ASIDE, neither a pass nor a failure: %s (summary.json set_aside, arrivals.json)", cfg.name, sum.SetAside.Why)
	}
	if err := stepFailure(sum); err != nil {
		lg.Print(err)
		return err
	}
	return nil
}

// step is what a run's phases share: the configuration, the populations it drives, the log, the
// marker nonce, the session roster and, once it opens, the window and the restart.
type step struct {
	cfg   runConfig
	lg    *log.Logger
	nonce int64
	// sf is the seed the step was given, which the editors workload reads for the specs it types
	// into (editorWorkload). Under both populations it is production's own seed.json, the one
	// -seed names; each population's own seed is on its population.
	sf seedFile
	// pops is the step's load: one population under one seed, and two - production's own from
	// seed.json, then the spec loop's from the loop seed - under both. Every population shares
	// the step's sessions, window and marker counter, and is counted apart in summary.json.
	pops []*population
	// ids are the simulated sessions, by index: sessionID(i), or the replay roster's own ids.
	ids []string
	// marker counts the writes of the whole step: one counter over the populations, since a
	// write is read back by its marker (markerTag) and two counters would name one row twice.
	marker atomic.Int64
	// inflight counts the requests the step holds open, over both populations: the in-flight
	// cap is one loadgen's, not one generator's (maxRequestsInFlight).
	inflight atomic.Int64
	// start is when the generators start; the window runs from winStart to winEnd, which are set
	// once the warm-up has ended (setWindow), winEnd to the actual end once every part of the
	// window has stopped (windowEnded). Until then only warm, the warm-up's end, and windowEnd, the
	// window's, say where the window is (openLoop, windowAt).
	start, winStart, winEnd time.Time
	warm, windowEnd         *spanEnd
	// consumers is ENVOY_NOTIFICATIONS's consumer_count at the step's start and at its end
	// (readStreamConsumers), which summary.json carries under sessions.stream_consumers.
	consumers streamConsumers
	// restart is the restart of Dispatch at -restart-at into the window; nil without it.
	restart *restarter
	// replay is the replay's run state under -source replay.
	replay *replayRun
	// mix is the saved mix's replay state under -source mix.
	mix *mixRun
}

// The populations a step can drive, as summary.json names them.
const (
	populationBaseline = "baseline"
	populationLoop     = "loop"
)

// The PRNG streams a step draws under its -rng-seed. Every generator of a step draws
// rand.NewPCG(-rng-seed, stream) on a stream that no other generator of the step draws, so no
// generator repeats another's draws, and a new generator takes a stream, or a range of streams,
// that no other one draws.
//
// The fixed streams are 1 to 5. A step's one population draws its writes on stream 1 and its
// reads on stream 2, whichever seed it is, so one -rng-seed gives the schedule it always has; the
// unit sessions' starts are stream 3 (planUnitStarts); and a step that drives both populations
// draws the loop's writes and reads on streams 4 and 5, the baseline keeping 1 and 2. -source mix
// also draws its rest keys, its document rooms, its messages' times and its live sockets' opens on
// streams 0x6d6978, 0x646f63, 0x6d7367 and 0x6c6976 (restKeys, docRooms, startMessages,
// startLiveOpens), and -source replay each uploaded file's bytes on the 64-bit hash of the file's
// logged id (fileBytes), which meets another stream only by a collision of that hash.
//
// A generator with one instance per editor or per live socket has a range of streams of its own
// and draws instance i on instanceStream(streams, i), streams<<32 | i: the range in the high half
// of the stream id and the instance in the low half, as loopStream lays out a plan's streams.
// Editor i's positions are in range 1, editor i's updates and their words in range 2, and live
// socket i's reconnect jitter in range 3. Streams 1 to 5 and -source mix's are below 1<<32, so no
// instance draws one of them or a stream of another range.
const (
	eventStream       = 1
	requestStream     = 2
	unitStartStream   = 3
	loopEventStream   = 4
	loopRequestStream = 5

	editorPositionStreams = 1
	editorUpdateStreams   = 2
	socketJitterStreams   = 3
)

// instanceStream is instance i's stream in a per-instance generator's range of streams.
func instanceStream(streams uint64, i int) uint64 { return streams<<32 | uint64(i) }

// population is one of the step's two load populations: the seed its writes and reads are drawn
// from, the mixes they are drawn with, the rates they are driven at, the streams their schedules
// come from, where its sessions work in its issues, and what it sent.
type population struct {
	name     string
	seedPath string
	sf       seedFile
	// loop is the exported loop seed for the spec loop's population, nil for a population drawn
	// from seed.json: it holds the records the loop's kinds and read routes address.
	loop   *loopSeed
	polls  *pollsSeed
	mix    eventMix
	routes routeMix
	// events and requests are this population's own rates, which with one population are the
	// step's whole -events and -requests.
	events, requests           float64
	eventStream, requestStream uint64
	active                     int       // the issues in use: min(sessions, this seed's issues)
	sessions                   []session // by session index
	watchers                   [][]int   // by issue, the sessions that watch it
	// wr sends this population's writes, writes records each one, eventPace counts when its event
	// generator sent each write against the schedule, and reqs is what its request generator
	// sent; all four are set when the step starts it (execute).
	wr        *writer
	writes    *collector[writeRec]
	eventPace *pacer
	reqs      *requestLoad
	// ws and rs are those two records as the summary reads them, snapshotted once when the
	// step's own counts are taken (step.sent), so no record is copied twice.
	ws []writeRec
	rs []reqRec
}

// newPopulation lays out one population's sessions over its own issues: session i works on issue
// i (mod the issues in use) and watches four others, so it comments on other sessions'
// documents. The seed routed issue i to session i. A step that drives both populations lays out
// both, so every session follows issues of each and takes the writes of each.
func newPopulation(name, seedPath string, sf seedFile, loop *loopSeed, mix eventMix, routes routeMix,
	events, requests float64, eventStream, requestStream uint64, sessions int) *population {
	p := &population{name: name, seedPath: seedPath, sf: sf, loop: loop, mix: mix, routes: routes,
		events: events, requests: requests, eventStream: eventStream, requestStream: requestStream,
		active: min(sessions, len(sf.Issues)), sessions: make([]session, sessions), watchers: make([][]int, len(sf.Issues))}
	for i := range p.sessions {
		s := session{home: i % p.active}
		s.watched = []int{s.home}
		for k := 1; k <= 4; k++ {
			s.watched = append(s.watched, (s.home+k*37)%p.active)
		}
		for _, w := range s.watched {
			p.watchers[w] = append(p.watchers[w], i)
		}
		p.sessions[i] = s
	}
	return p
}

// newStep lays out the step's populations and its session roster. A step given both seeds drives
// production's own population, drawn from seed.json at -baseline-events and -baseline-requests
// with -event-mix and the embedded production routes, and the spec loop's, drawn from the loop
// seed at the remainder of the step's rates with -loop-event-mix and -route-mix. A step given
// one seed drives that one population at the step's whole rates, on streams 1 and 2, exactly as
// it always has, with the mix runLoad checked against its seed: -event-mix for seed.json, and for
// the loop seed loopMix (-loop-event-mix when the step names it, else -event-mix).
func newStep(cfg runConfig, sf seedFile, lg *log.Logger, nonce int64) *step {
	switch {
	case cfg.replay != nil:
		return newReplayStep(cfg, lg, nonce)
	case cfg.mixReplay != nil:
		return newMixStep(cfg, lg, nonce)
	}
	st := &step{cfg: cfg, sf: sf, lg: lg, nonce: nonce, ids: make([]string, cfg.sessions)}
	for i := range st.ids {
		st.ids[i] = sessionID(i)
	}
	if cfg.bothSeeds {
		basePop := newPopulation(populationBaseline, cfg.seedPath, sf, nil, cfg.mix, cfg.baselineRoutes,
			cfg.baselineEvents, cfg.baselineRequests, eventStream, requestStream, cfg.sessions)
		basePop.polls = cfg.polls
		st.pops = []*population{
			basePop,
			newPopulation(populationLoop, cfg.loopSeedPath, cfg.loop.seedFile(), cfg.loop, cfg.loopMix, cfg.routes,
				cfg.events-cfg.baselineEvents, cfg.requests-cfg.baselineRequests, loopEventStream, loopRequestStream, cfg.sessions),
		}
		return st
	}
	name, seedPath := populationBaseline, cfg.seedPath
	if cfg.loop != nil {
		name, seedPath = populationLoop, cfg.loopSeedPath
	}
	pop := newPopulation(name, seedPath, sf, cfg.loop, cfg.writeMix(), cfg.routes,
		cfg.events, cfg.requests, eventStream, requestStream, cfg.sessions)
	if cfg.loop == nil {
		pop.polls = cfg.polls
	}
	st.pops = []*population{pop}
	return st
}

// loopPop is the population drawn from the loop seed, nil for a step that drives none.
func (st *step) loopPop() *population {
	for _, p := range st.pops {
		if p.loop != nil {
			return p
		}
	}
	return nil
}

func (p *population) issueTopic(i int) string { return issueTopicOf(p.sf.Issues[i].Key) }

// topics are the notification topics one session follows in this population.
func (p *population) topics(s session) []string {
	out := make([]string, 0, len(s.watched))
	for _, w := range s.watched {
		out = append(out, p.issueTopic(w))
	}
	return out
}

// issueTopicOf is the notification topic of one issue and everything under it, which a session
// subscribes and registers to follow that issue (internal/dispatch/outbox routes an issue's
// events to notifications.dispatch.issue.<key>.<kind>).
func issueTopicOf(key string) string { return "notifications.dispatch.issue." + key + ".>" }

// openWindow starts the generators' clock at start. The window opens when the warm-up ends: -warmup
// after start, set here, or under -warmup-end-file once watch finds the file or reaches -warmup,
// which execute then sets (setWindow). It ends -duration after it opens, or under -window-end-file
// once watch finds that file, which execute sets once the window's parts have stopped
// (windowEnded).
func (st *step) openWindow(start time.Time) {
	st.start = start
	st.warm = newWarmupGate(start, st.cfg.warmupMin, st.cfg.warmup, st.cfg.warmupEndFile, st.cfg.endFilePoll)
	st.windowEnd = newWindowEnd(st.warm, st.cfg.duration, st.cfg.windowEndFile, st.cfg.endFilePoll)
	if st.cfg.restartAt > 0 {
		st.restart = &restarter{stackSh: st.cfg.stackSh, done: make(chan struct{}), sum: restartSummary{AtS: st.cfg.restartAt.Seconds()}}
	}
	if winStart, ok := st.warm.ended(); ok {
		st.setWindow(winStart)
	}
}

// setWindow sets the window from its start, the warm-up's end, to -duration after it. The restart
// of -restart-at is due that long after its start. A saved mix's replay keeps the window's end, at
// or after which a write's answer is owed no frame (liveOwed).
func (st *step) setWindow(winStart time.Time) {
	st.winStart, st.winEnd = winStart, winStart.Add(st.cfg.duration)
	if st.restart != nil {
		st.restart.at = winStart.Add(st.cfg.restartAt)
	}
	if st.mix != nil {
		st.mix.winEnd = st.winEnd.UnixNano()
	}
}

// windowEnded sets the window's end, and meta's and the replay's, to the one windowEnd set, once
// every part of the window has stopped.
func (st *step) windowEnded(meta *metaFile) {
	if end, ok := st.windowEnd.ended(); ok {
		st.winEnd = end
	}
	meta.WindowEnd = st.winEnd
	if st.mix != nil {
		st.mix.winEnd = st.winEnd.UnixNano()
	}
}

// framesUntil is when the dashboard's streams stop being read: the receipt deadline after the
// window's end, the one a window end file brought where it did, so a write answered at the window's
// last instant has the deadline for its frames.
func (st *step) framesUntil() time.Time {
	end, ok := st.windowEnd.ended()
	if !ok {
		end = st.winEnd
	}
	return end.Add(st.cfg.receiptDeadline)
}

// ratePlan is a generator's rate plan for its 1x rate: the warm-up at 1x, then the window's
// -schedule factors, or the 1x rate throughout without a schedule.
func (st *step) ratePlan(base float64) []rateSegment {
	return ratePlan(base, st.start, st.winStart, st.cfg.schedule)
}

// knownWindow answers the measured window as it is known at t, a time that has come: zero times
// and false while t is before its start.
type knownWindow func(t time.Time) (winStart, winEnd time.Time, ok bool)

// windowAt is the step's knownWindow, which the warm-up's end and the window's set: it reads no
// field the window's opening or end writes, so a goroutine started before them asks it.
func (st *step) windowAt(t time.Time) (winStart, winEnd time.Time, ok bool) {
	if winStart, ok = st.warm.endBy(t); !ok {
		return time.Time{}, time.Time{}, false
	}
	winEnd, _ = st.windowEnd.endBy(t)
	return winStart, winEnd, true
}

// inWindow says whether t, a time that has come, is in the window.
func (st *step) inWindow(t time.Time) bool {
	winStart, winEnd, ok := st.windowAt(t)
	return ok && inWindow(t, winStart, winEnd)
}

func inWindow(t, winStart, winEnd time.Time) bool { return !t.Before(winStart) && t.Before(winEnd) }

// endFilePoll is how often a span with an end file (-warmup-end-file, -window-end-file) looks for
// it.
const endFilePoll = 10 * time.Second

// What ended a span: its end file, found by a look, or its bound, -warmup for the warm-up and
// -duration for the window.
const (
	endedByFile           = "file"
	warmupEndedByBound    = "bound"
	windowEndedByDuration = "duration"
)

// warmupRecord is a warm-up as summary.json and neighbour.json record it: when it started and
// ended, what ended it, and its shortest and longest length in seconds. End and EndedBy are absent
// for a warm-up the run stopped in.
type warmupRecord struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end,omitzero"`
	EndedBy string    `json:"ended_by,omitempty"`
	MinS    float64   `json:"min_s"`
	MaxS    float64   `json:"max_s"`
}

// windowRecord is how the window ended, as summary.json records it.
type windowRecord struct {
	EndedBy string    `json:"ended_by,omitempty"`
	End     time.Time `json:"end,omitzero"`
}

// spanEnd is the end of a span, the warm-up or the window, that starts at start, or at after's
// end: length after its start at the latest, and with an end file the first look for it, every
// `every` from minimum after the start on, that finds it (watch). The end is set once, under mu,
// and opened closes then. A look's end is the time it is set, so an end not yet set is later than
// every time that has come, and the bound is known once the start is: a generator tells an arrival
// inside the span from one past it by the time it is due (endBy).
type spanEnd struct {
	after           *spanEnd
	start           time.Time
	minimum, length time.Duration
	every           time.Duration
	file            string
	boundBy         string
	opened          chan struct{}
	mu              sync.Mutex
	end             time.Time
	endedBy         string
}

// newWarmupGate is a warm-up from start of minimum to maximum, ended early by file; without a file
// its end, maximum after start, is set at once.
func newWarmupGate(start time.Time, minimum, maximum time.Duration, file string, every time.Duration) *spanEnd {
	g := &spanEnd{start: start, minimum: minimum, length: maximum, every: every, file: file, boundBy: warmupEndedByBound, opened: make(chan struct{})}
	if file == "" {
		g.open(start.Add(maximum), false)
	}
	return g
}

// newWindowEnd is the end of a window that opens at warm's end and lasts length, ended early by
// file.
func newWindowEnd(warm *spanEnd, length time.Duration, file string, every time.Duration) *spanEnd {
	return &spanEnd{after: warm, length: length, every: every, file: file, boundBy: windowEndedByDuration, opened: make(chan struct{})}
}

// startBy is the span's start when that is at or before t.
func (g *spanEnd) startBy(t time.Time) (time.Time, bool) {
	if g.after == nil {
		return g.start, !t.Before(g.start)
	}
	return g.after.endBy(t)
}

// watch looks for the end file from start + minimum on, every `every`, and ends the span at the
// first look that finds it, else at the bound. It returns once the span has ended or ctx has.
func (g *spanEnd) watch(ctx context.Context) {
	if _, ok := g.ended(); ok {
		return
	}
	start := g.start
	if g.after != nil {
		var ok bool
		if start, ok = g.after.wait(ctx); !ok {
			return
		}
	}
	bound := start.Add(g.length)
	if g.file != "" {
		for at := start.Add(g.minimum); at.Before(bound); at = at.Add(g.every) {
			if !sleepUntil(ctx, at) {
				return
			}
			if _, err := os.Stat(g.file); err == nil {
				g.open(bound, true)
				return
			}
		}
	}
	if sleepUntil(ctx, bound) {
		g.open(bound, false)
	}
}

// open ends the span: by the file now, unless the look that found it ran to the bound or past it,
// and otherwise at the bound.
func (g *spanEnd) open(bound time.Time, byFile bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.end, g.endedBy = bound, g.boundBy
	if now := time.Now(); byFile && now.Before(bound) {
		g.end, g.endedBy = now, endedByFile
	}
	close(g.opened)
}

// ended is the span's end, once it is set.
func (g *spanEnd) ended() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.end, !g.end.IsZero()
}

// endedAs is the span's end and what ended it, zero and "" until it is set.
func (g *spanEnd) endedAs() (time.Time, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.end, g.endedBy
}

// endBy is the span's end when that is at or before t: the end set, or the bound, which no end is
// after. Otherwise it is false, with the end or the bound where the start is known. For a t that
// has come, false means t is in the span or before it.
func (g *spanEnd) endBy(t time.Time) (time.Time, bool) {
	if end, ok := g.ended(); ok {
		return end, !t.Before(end)
	}
	start, ok := g.startBy(t)
	if !ok {
		return time.Time{}, false
	}
	bound := start.Add(g.length)
	return bound, !t.Before(bound)
}

// wait waits for the span's end to be set; false when ctx ended first.
func (g *spanEnd) wait(ctx context.Context) (time.Time, bool) {
	select {
	case <-g.opened:
		return g.ended()
	case <-ctx.Done():
		return time.Time{}, false
	}
}

// waitBefore waits for t before the span's end: true once t has come inside the span, false once
// the span has ended at or before t, or ctx has.
func (g *spanEnd) waitBefore(ctx context.Context, t time.Time) bool {
	if _, ended := g.endBy(t); ended {
		return false
	}
	timer := time.NewTimer(time.Until(t))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	case <-g.opened:
		// An end set from the start, the warm-up's without an end file, can still be after t.
		if _, ended := g.endBy(t); ended || !sleepUntil(ctx, t) {
			return false
		}
	}
	_, ended := g.endBy(t)
	return !ended
}

// waitUntil waits for t, or for the span's end if that comes first; false when ctx ended first.
func (g *spanEnd) waitUntil(ctx context.Context, t time.Time) bool {
	if end, ended := g.endBy(t); ended {
		t = end
	}
	timer := time.NewTimer(time.Until(t))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	case <-g.opened:
		if end, _ := g.ended(); end.Before(t) {
			t = end
		}
		return sleepUntil(ctx, t)
	}
}

// record is the warm-up as summary.json and neighbour.json record it.
func (g *spanEnd) record() warmupRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return warmupRecord{Start: g.start, End: g.end, EndedBy: g.endedBy, MinS: g.minimum.Seconds(), MaxS: g.length.Seconds()}
}

// window is how the window ended, as summary.json records it.
func (g *spanEnd) window() windowRecord {
	end, by := g.endedAs()
	return windowRecord{EndedBy: by, End: end}
}

// startAccessProbe starts Part E's access probe when -probe is given (and the run drove a mix), and
// returns it (nil otherwise). The probe reads copy.json's probe block from the mix setup
// (-source mix), reads as its mode's reader (setPerson), and writes the
// step's probe.json when it stops. Part D's samplers are separate processes cluster.sh runs, not
// started here. A nil client gives the probe newProbe's own timeout, not one that never times out.
func (st *step) startAccessProbe(ctx context.Context) *probe {
	if st.cfg.probe == "" || st.mix == nil {
		return nil
	}
	p := newProbe(probeMode(st.cfg.probe), st.cfg.ep.dispatch, nil, st.mix.setup.copy.Probe, st.cfg.out, st.lg)
	p.start(ctx)
	return p
}

// dashboard is the step's dashboard streams, live sockets or SSE streams (probeDashboard), the
// event frames of theirs that arrived from the window's start until framesUntil, and the routes a
// reconnect's refetch issues.
type dashboard struct {
	sockets *liveSockets
	frames  *collector[liveFrame]
	refetch []route
	head    *eventHead
	done    sync.WaitGroup
}

// startDashboard opens the dashboard's streams on url, as many as -live: the live sockets of a
// build that serves /ws/live (liveSockets.stand), else the SSE streams of one that serves GET
// /api/v1/events (probeDashboard, followSSE). Each stream subscribes to the event feed as a
// dashboard tab does, until ctx ends. Every event frame is timed on arrival (readLive, readSSE),
// and those that arrive from the window's start until framesUntil are kept. With -live-resume each
// live socket reopens as the dashboard does, and each reconnect whose subscription did not replay
// in full refetches the dashboard's routes through a. A saved mix's run opens more live sockets in
// place of these (startLiveOpens).
func (st *step) startDashboard(ctx context.Context, url string, a *api) *dashboard {
	d := &dashboard{frames: newCollector[liveFrame](1 << 14), refetch: refetchRoutes(st.cfg.routes), head: &eventHead{url: st.cfg.ep.pg}}
	onFrame := func(f liveFrame) {
		at := time.Unix(0, f.at)
		if winStart, winEnd, ok := st.windowAt(at); ok && inWindow(at, winStart, winEnd.Add(st.cfg.receiptDeadline)) {
			d.frames.add(f)
		}
	}
	d.sockets = &liveSockets{
		url: url,
		// A browser offers permessage-deflate, and Dispatch accepts it.
		dialer: &websocket.Dialer{HandshakeTimeout: 10 * time.Second, EnableCompression: true},
		nonce:  st.nonce, retry: time.Second, seed: st.cfg.rngSeed,
		resume: st.cfg.liveResume, stale: st.cfg.liveStale, standing: st.cfg.live,
		head:         d.head.read,
		restartBegun: func() bool { return st.restart != nil && st.restart.begun.Load() },
		frame:        onFrame,
	}
	if st.cfg.liveResume {
		names := make([]string, len(d.refetch))
		for i, r := range d.refetch {
			names[i] = r.Name
		}
		st.lg.Printf("live: sockets resume; a reconnect whose subscription does not replay in full refetches %d dashboard routes: %s", len(d.refetch), strings.Join(names, ", "))
		if len(d.refetch) > 0 {
			// A refetch reads the issues the first population works in: the seed the step was
			// given, and that population's count of the issues in use (newPopulation).
			p := st.pops[0]
			d.sockets.refetch = refetcher{a: a, routes: d.refetch, issues: p.sf.Issues[:p.active]}.do
		}
	}
	client := &http.Client{}
	for i := range st.cfg.live {
		if st.cfg.dashboard == dashboardSSE {
			d.done.Go(func() {
				header, err := personHeader(ctx, url, viewerName(i))
				for err != nil && ctx.Err() == nil {
					sleepUntil(ctx, time.Now().Add(time.Second))
					header, err = personHeader(ctx, url, viewerName(i))
				}
				if err != nil {
					return
				}
				header.Set("Accept", "text/event-stream")
				followSSE(ctx, client, url, header, st.nonce, time.Second, onFrame, func(n int64) { d.sockets.bytes.Add(n) })
			})
			continue
		}
		d.sockets.stand(ctx, &d.done)
	}
	return d
}

// wait waits, once ctx has ended, for every socket to return, then closes the event-head
// connection.
func (d *dashboard) wait() {
	d.done.Wait()
	d.head.close()
}

// openLoopPlan walks an open-loop Poisson schedule whose rate per second the plan gives
// (ratePlan), from stream `stream` of rngSeed, without a clock: it draws the next arrival from
// the plan's start until one is at or after winEnd, and calls fn with the stream, the arrival and
// whether it is in the window [winStart, winEnd). fn draws what the arrival does from the same
// stream, so the draws alternate, an arrival then its plan, and one seed gives one schedule; it
// returns false to end the walk. A plan whose rates are all 0 or less plans nothing. The schedule
// is a pure function of the seed, the stream, the rate plan and the two window times. With the
// same inputs, loadgen plan-docs walks the same event arrivals as loadgen run (plandocs.go).
func openLoopPlan(rngSeed, stream uint64, plan []rateSegment, winStart, winEnd time.Time, fn func(r *rand.Rand, next time.Time, in bool) bool) {
	if !slices.ContainsFunc(plan, func(s rateSegment) bool { return s.rate > 0 }) {
		return
	}
	r := rand.New(rand.NewPCG(rngSeed, stream))
	for next := plan[0].from; ; {
		var ok bool
		next, ok = nextArrival(plan, next, r.ExpFloat64())
		if !ok || !next.Before(winEnd) || !fn(r, next, inWindow(next, winStart, winEnd)) {
			return
		}
	}
}

// openLoop is openLoopPlan's schedule, sent: it sleeps until each arrival and calls fire with the
// stream, the arrival and whether it is in the window. It returns when the schedule ends or ctx
// does.
func openLoop(ctx context.Context, rngSeed, stream uint64, plan []rateSegment, winStart, winEnd time.Time, fire func(r *rand.Rand, at time.Time, in bool)) {
	openLoopPlan(rngSeed, stream, plan, winStart, winEnd, func(r *rand.Rand, next time.Time, in bool) bool {
		if !sleepUntil(ctx, next) {
			return false
		}
		fire(r, next, in)
		return true
	})
}

// openLoop sends one generator's open loop at its 1x rate base (ratePlan) from the step's start,
// as openLoop does with a window fixed from the start. While the warm-up's end is not known the
// plan is the warm-up's rate alone; the arrival it puts at or past that end is drawn again, from
// the same draw, under the window's plan, so the schedule is the one openLoopPlan walks with the
// window there. The window's arrivals stop at its end, which a window end file can bring before
// -duration. pace is the generator's pacer, or nil for one whose pace nothing reads, which this
// loop's goroutine owns: the loop moves its window as it learns it, and with no rate at all waits
// for the window for that alone.
func (st *step) openLoop(ctx context.Context, stream uint64, base float64, pace *pacer, fire func(r *rand.Rand, at time.Time, in bool)) {
	warm, closing := st.warm, st.windowEnd
	window := func(winStart time.Time) []rateSegment {
		pace.open(winStart, winStart.Add(st.cfg.duration))
		return ratePlan(base, st.start, winStart, st.cfg.schedule)
	}
	winStart, known := warm.ended()
	if known && st.cfg.windowEndFile == "" {
		openLoop(ctx, st.cfg.rngSeed, stream, window(winStart), winStart, winStart.Add(st.cfg.duration), fire)
		return
	}
	defer func() {
		if end, ok := closing.ended(); ok {
			pace.endAt(end)
		}
	}()
	if base <= 0 {
		if winStart, ok := warm.wait(ctx); ok {
			window(winStart)
			if st.cfg.windowEndFile != "" {
				closing.wait(ctx)
			}
		}
		return
	}
	r := rand.New(rand.NewPCG(st.cfg.rngSeed, stream))
	plan := []rateSegment{{from: st.start, rate: base}}
	if known {
		plan = window(winStart)
	}
	next, e := st.start, r.ExpFloat64()
	at, ok := nextArrival(plan, next, e)
	for ok && warm.waitBefore(ctx, at) {
		if winStart, ended := warm.ended(); ended && !known {
			// A warm-up arrival sent once the window has opened is counted sent in the window.
			pace.open(winStart, winStart.Add(st.cfg.duration))
		}
		fire(r, at, false)
		next, e = at, r.ExpFloat64()
		at, ok = nextArrival(plan, next, e)
	}
	if !ok || ctx.Err() != nil {
		return
	}
	if !known {
		if winStart, known = warm.wait(ctx); !known {
			return
		}
		plan = window(winStart)
		at, ok = nextArrival(plan, next, e)
	}
	for ; ok && closing.waitBefore(ctx, at); at, ok = nextArrival(plan, at, r.ExpFloat64()) {
		if end, ended := closing.ended(); ended {
			// A window arrival sent once the window has ended is counted sent after it.
			pace.endAt(end)
		}
		fire(r, at, true)
	}
}

// newPacer is a generator's pacer: its window the step's, or while the warm-up lasts one from
// -warmup after the start, the latest the window can open. openLoop moves it to the window it
// learns, and ends it where a window end file ends the window.
func (st *step) newPacer() *pacer {
	winStart, ok := st.warm.ended()
	if !ok {
		winStart = st.start.Add(st.cfg.warmup)
	}
	return newPacer(st.start, winStart, winStart.Add(st.cfg.duration))
}

// runEvents starts one population's event generator, open-loop on its own stream; done closes
// once every write it sent has returned. Its records go to the population's own collector, and
// its markers come from the step's one counter, which every population's writes share.
func (st *step) runEvents(ctx context.Context, p *population) (done <-chan struct{}) {
	p.writes = newCollector[writeRec](1 << 14)
	p.eventPace = st.newPacer()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		st.openLoop(ctx, p.eventStream, p.events, p.eventPace, func(r *rand.Rand, at time.Time, in bool) {
			p.eventPace.record(at, time.Now())
			plan := planEvent(r, p, st.cfg, st.marker.Add(1))
			wg.Go(func() {
				rec := p.wr.do(ctx, plan)
				rec.Scheduled, rec.InWindow = at.UnixNano(), in
				p.writes.add(rec)
			})
		})
	}()
	return closed
}

// planWrites walks one population's event schedule without a clock and calls fn with every write
// it plans and whether its arrival is in the window: the plans runEvents sends, in its order,
// since both walk openLoopPlan's stream for that population and draw each plan with planEvent.
// The markers it gives are its own population's, counted from 1, since no second generator is
// walking beside it.
func (st *step) planWrites(p *population, fn func(plan eventPlan, in bool)) {
	var marker int64
	openLoopPlan(st.cfg.rngSeed, p.eventStream, st.ratePlan(p.events), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, in bool) bool {
		marker++
		fn(planEvent(r, p, st.cfg, marker), in)
		return true
	})
}

// routeSchedule counts one route's in-window arrivals and how many of them the in-flight cap
// dropped, keyed by route.Name on requestLoad.
type routeSchedule struct {
	scheduled int
	dropped   int
}

// requestLoad is what the request generator sent in the window, what the in-flight cap dropped,
// each route's in-window schedule and drops, and when the generator sent each arrival against its
// schedule (pace).
type requestLoad struct {
	recs    *collector[reqRec]
	dropped atomic.Int64
	// routes is written only by runRequests's single openLoop goroutine before done closes, and
	// read only after done closes.
	routes map[string]routeSchedule
	pace   *pacer
}

// runRequests starts one population's request generator at its own route mix, open-loop on its
// own stream; done closes once every request it sent has returned. The in-flight cap is the
// step's, over both populations: it bounds the requests one loadgen holds open at once. An
// arrival the cap drops is paced as sent when the generator reached it, as every other is.
func (st *step) runRequests(ctx context.Context, a *api, p *population) (load *requestLoad, done <-chan struct{}) {
	load = &requestLoad{
		recs:   newCollector[reqRec](1 << 16),
		routes: map[string]routeSchedule{},
		pace:   st.newPacer(),
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		st.openLoop(ctx, p.requestStream, p.requests, load.pace, func(r *rand.Rand, at time.Time, in bool) {
			load.pace.record(at, time.Now())
			rt, path := st.requestPath(p, r)
			id := who{}
			if rt.Person {
				id.person = fmt.Sprintf("person-%d", r.IntN(7))
			}
			if in {
				rs := load.routes[rt.Name]
				rs.scheduled++
				load.routes[rt.Name] = rs
			}
			if st.inflight.Load() >= maxRequestsInFlight {
				if in {
					rs := load.routes[rt.Name]
					rs.dropped++
					load.routes[rt.Name] = rs
					load.dropped.Add(1)
				}
				return
			}
			st.inflight.Add(1)
			wg.Go(func() {
				defer st.inflight.Add(-1)
				res := a.call(ctx, "GET", path, id, nil)
				if !in {
					return
				}
				load.recs.add(reqRec{route: rt.Name, status: res.status, transport: res.err != nil, code: res.code, connFailure: res.connFailure,
					at: res.start, latency: time.Duration(res.end - res.arrival()), connWait: res.connWait})
			})
		})
	}()
	return load, closed
}

// requestPath draws one request of a population's route mix: the route, and the path it reads.
// In the loop's population the request lands on a proposal drawn in proportion to its
// requirement ids, among those that hold the record the route reads (loopSeed.pick); in
// production's own it lands on an issue of seed.json and a project of it, each drawn evenly, as
// a step has always drawn them. Every draw is from the one stream, in this order, so one
// -rng-seed gives one schedule of reads.
func (st *step) requestPath(p *population, r *rand.Rand) (*route, string) {
	rt := p.routes.pick(r.Float64())
	if p.loop != nil {
		return rt, rt.renderLoop(p.loop, p.loop.pick(rt.need, r.Float64()), r)
	}
	is, project := p.sf.Issues[r.IntN(p.active)], p.sf.Projects[r.IntN(len(p.sf.Projects))]
	if rt.usesPolls() {
		return rt, rt.renderPolls(is, project, p.polls, r)
	}
	return rt, rt.render(is, project)
}

// probes are the 5 s sampler, the lock probe (1 s), the ungranted-lock sampler (1 s), the
// accept-backlog sampler (1 s), the transaction-id hold sampler (-xact-interval), the
// transaction-id probe, the profiles, the rooms' and the pod's cpu.stat window readings and, in a
// step with editors, the room sampler (100 ms).
type probes struct {
	smp      *sampler
	smpDone  chan struct{} // closed when the sampler, which runs until ctx ends, has returned
	accDone  chan struct{} // closed when the accept-backlog sampler has returned
	lp       *lockProbe
	ls       *lockSampler
	acc      *acceptSampler
	xs       *xactSampler
	xidsPerS *float64
	xidErr   error // why xidsPerS is nil
	// roomsStart and roomsEnd are the rooms' counters at the window's start and end (readWindow);
	// rs is nil in a step without editors.
	roomsStart, roomsEnd windowReading
	rs                   *roomSampler
	wg                   sync.WaitGroup // every probe but the sampler and the accept-backlog sampler
	// throttleStart and throttleEnd are the pod's cgroup cpu.stat at the window's start and end
	// (readCPUThrottle), whose difference summary.json records (throttledOver).
	throttleStart, throttleEnd cpuThrottle
}

// startProbes starts the probes that run from the step's start: the sampler, until ctx ends, and
// the accept-backlog sampler, to the latest end the window can have, or until winCtx ends where a
// window end file ends the window, each marking its readings by the window as it is known at each
// (windowAt). The sampler reads pulls' counts at each sample, when pulls is not nil, and Dispatch's
// heap every 15 s under -heap-samples.
func (st *step) startProbes(ctx, winCtx context.Context, pulls *pullSpy) *probes {
	p := &probes{smp: newSampler(st.cfg.ep), smpDone: make(chan struct{}), accDone: make(chan struct{}), lp: &lockProbe{}, ls: &lockSampler{},
		acc: newAcceptSampler(st.cfg.ep.dispatch), xs: &xactSampler{tr: newXactTracker(st.cfg.xactInterval)}}
	p.smp.pulls = pulls
	p.smp.heapSamples = st.cfg.heapSamples
	go func() {
		defer close(p.accDone)
		p.acc.loop(winCtx, st.start, st.start.Add(st.cfg.warmup+st.cfg.duration), st.windowAt, st.lg)
	}()
	go func() {
		defer close(p.smpDone)
		p.smp.loop(ctx, st.windowAt, st.lg)
	}()
	return p
}

// startWindowProbes starts, once the window is set, the probes of the window, each stopping at its
// end: the polling ones when winCtx ends where a window end file ends the window, the reads at its
// end then. The two lock samplers run from 20 s into the window to its end, the room sampler from
// the window's start to its end, and the transaction-id hold sampler, unless -xact-interval 0
// turned it off, over the whole window.
func (st *step) startWindowProbes(ctx, winCtx context.Context, p *probes) {
	lockFrom := st.winStart.Add(lockProbeDelay)
	if lockFrom.After(st.winEnd) {
		lockFrom = st.winStart
	}
	pg := st.cfg.ep.pg
	p.wg.Go(func() { p.lp.loop(winCtx, pg, lockFrom, st.winEnd, st.lg) })
	p.wg.Go(func() { p.ls.loop(winCtx, pg, lockFrom, st.winEnd, st.lg) })
	if st.cfg.xactInterval > 0 {
		p.wg.Go(func() { p.xs.loop(winCtx, pg, "dispatch", st.winStart, st.winEnd, st.lg) })
	}
	p.wg.Go(func() { p.xidsPerS, p.xidErr = xidRate(ctx, pg, st.winStart, st.winEnd, st.windowEnd.waitUntil, st.lg) })
	p.wg.Go(func() { st.profile(ctx) })
	p.wg.Go(func() {
		if !sleepUntil(ctx, st.winStart) {
			return
		}
		// cpu.stat first: a file read, at the window's edge, where the rooms' read goes to the
		// database.
		p.throttleStart = readCPUThrottle(cgroupCPURoot)
		p.roomsStart = readWindow(ctx, st.cfg.ep)
		if !st.windowEnd.waitUntil(ctx, st.winEnd) {
			return
		}
		p.throttleEnd = readCPUThrottle(cgroupCPURoot)
		p.roomsEnd = readWindow(ctx, st.cfg.ep)
	})
	if st.cfg.editors.editors > 0 {
		p.rs = &roomSampler{}
		p.wg.Go(func() { p.rs.loop(ctx, pg, st.winStart, st.winEnd, st.lg) })
	}
}

// wait checks once more, after the grace, that every stack process is alive, then waits for the
// window's probes and the profiles.
func (p *probes) wait() {
	p.smp.checkAlive(time.Now())
	p.wg.Wait()
}

// waitSampler waits, once ctx has ended, for the sampler to take its last sample and log the
// totals of its failed reads, and for the accept-backlog sampler.
func (p *probes) waitSampler() {
	<-p.smpDone
	<-p.accDone
}

// profile fetches Dispatch's profiles. The CPU profile covers the whole window, or with a restart
// the window from the restarted Dispatch's /healthz to the window's end (a profile cannot span two
// processes); under -window-end-file there is none, since its one request is fixed at the window's
// length. The goroutine dump and the heap profile are taken once the window has ended, outside it,
// and under -source replay after the replay's window-end reads (heap-end.pprof, then Dispatch's
// /proc read). heap.txt is the run's one read of /debug/pprof/heap?debug=1 (the sampler reads the
// binary profile), for codepaths' runtime.MemStats; it has 10 minutes: with a heap of tens of GiB
// it is over 500 MB, and 60 s cut it before its runtime.MemStats block.
func (st *step) profile(ctx context.Context) {
	if !sleepUntil(ctx, st.winStart) {
		return
	}
	pprof, out := st.cfg.ep.pprof, st.cfg.out
	if st.cfg.windowEndFile != "" {
		st.lg.Printf("cpu profile: none under -window-end-file, whose end a request fixed at the window's length would run past")
		if !st.windowEnd.waitUntil(ctx, st.winEnd) {
			return
		}
	} else {
		from := st.winStart
		if st.restart != nil {
			select {
			case <-st.restart.done:
			case <-ctx.Done():
				return
			}
			from = time.Now()
		}
		if secs := int(math.Ceil(st.winEnd.Sub(from).Seconds())); secs > 0 {
			fetchTo(pprof+"/debug/pprof/profile?seconds="+strconv.Itoa(secs), filepath.Join(out, "cpu.pprof"), st.winEnd.Sub(from)+60*time.Second, st.lg)
		} else {
			st.lg.Printf("cpu profile: none, the restart ended after the window")
		}
	}
	if st.replay != nil {
		select {
		case <-st.replay.endRead:
		case <-ctx.Done():
			return
		}
	}
	fetchTo(pprof+"/debug/pprof/goroutine?debug=2", filepath.Join(out, "goroutines.txt"), 120*time.Second, st.lg)
	fetchTo(pprof+"/debug/pprof/heap", filepath.Join(out, "heap.pprof"), 60*time.Second, st.lg)
	fetchTo(pprof+"/debug/pprof/heap?debug=1", filepath.Join(out, "heap.txt"), 10*time.Minute, st.lg)
}

// buildSummary joins what the phases recorded into summary.json, and writes samples.json,
// arrivals.json, accept-backlog.json and, for a step a loop session lost a notification in,
// lost-pairs.json (delivery.go). It
// reads the run's commit rows and names the ungranted locks' relations, so it runs after the
// load, and it reads the loop sessions' windows, so it runs after they have all stopped
// (loopSessions.stop). lp is nil for a step that ran the flat population alone, and ed is nil in
// a step without editors.
//
// The step's events and requests count both populations together, which is what the pass rule
// reads (curves.go); a step that drove both also carries each population's own counts and
// latencies under populations, joined from that population's writes alone.
func (st *step) buildSummary(ns *natsSessions, lp *loopSessions, reg *registrar, live *dashboard, ed *editorWorkload, pr *probes, liveSocketsOpen int64) summary {
	cfg := st.cfg
	ws, reqs, dropped := st.sent()
	frames := live.frames.snapshot()
	pr.ls.resolveRelations(cfg.ep.pg)

	var markers []int64
	for _, w := range ws {
		if w.InWindow {
			markers = append(markers, w.Marker)
		}
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), time.Minute)
	if st.mix != nil {
		markers = append(markers, st.mix.markers()...)
	}
	commits, commitsErr := readCommits(readCtx, cfg.ep.pg, st.nonce, markers)
	readCancel()
	watcherCount := map[string]int{}
	for _, p := range st.pops {
		for i, subscribed := range p.watchers {
			watcherCount[p.sf.Issues[i].Key] = len(subscribed)
		}
	}
	durS := st.winEnd.Sub(st.winStart).Seconds()
	receipts := ns.receipts.snapshot()
	var windows []sessionWindow
	if lp != nil {
		windows = lp.windows.snapshot()
	}
	join := deliveryJoin{writes: ws, commits: commits, receipts: receipts,
		watchers: watcherCount, windows: windows, deadline: cfg.receiptDeadline, durationS: durS}
	events, lost := join.join()
	sum := summary{
		Config:   st.summaryConfig(),
		Warmup:   st.warm.record(),
		Window:   st.windowEnd.window(),
		Events:   events,
		Requests: summarizeRequests(reqs, dropped, st.routeSchedules(), cfg.requests*cfg.schedule.meanFactor(), durS),
		Sessions: sessionsSummary{
			Registered: int(reg.ok.Load()), RegisterErrors: int(reg.errs.Load()), HeartbeatErrors: reg.heartbeatErrs.Load(),
			NATSSubscriptions: ns.subs, NATSConnections: len(ns.conns), StreamConsumers: st.consumers,
		},
		CommitOrderLock: summarizeLock(pr.lp.samples, pr.lp.errors),
		UngrantedLocks:  summarizeUngranted(pr.ls.samples, pr.ls.errors),
		Live:            summarizeLive(frames, st.winEnd.UnixNano(), ws, commits),
		LiveBytes:       live.sockets.bytes.Load(),
		Minutes:         minuteFailuresOf(st.winStart, st.winEnd, reqs, ws),
		Parts:           cfg.parts(),
	}
	if cfg.liveResume {
		recs := live.sockets.reconnects()
		writeJSONFile(filepath.Join(cfg.out, "reconnects.json"), recs, 0o644, st.lg)
		sum.LiveReconnects = summarizeReconnects(recs, cfg.liveStale, live.refetch, st.inWindow)
	}
	var restartAt time.Time
	if st.restart != nil {
		restartAt = st.restart.sum.At
	}
	if cfg.mentionFrac > 0 {
		sum.CommentMentions = summarizeMentions(ws, cfg.mentionFrac, cfg.mentions, restartAt)
	}
	writeLostPairs(cfg.out, lost, st.lg)
	if len(st.pops) > 1 {
		sum.Populations = st.populationSummaries(commits, receipts, watcherCount, windows, durS)
	}
	if lp != nil {
		s := lp.summary()
		sum.LoopSessions = &s
	}
	if lo := st.loopPop(); lo != nil {
		sum.Loop = lo.wr.loopRecord()
	}
	if ns.relay != nil {
		d := ns.relay.summary()
		sum.Sessions.Delivery = &d
	}
	if commitsErr != nil {
		sum.Events.CommitsError = commitsErr.Error()
		st.lg.Printf("commits: %v", commitsErr)
	}
	xh := pr.xs.tr.summary(pr.xs.errors, sum.Events.Committed)
	sum.XIDHolds = &xh
	editorsSent := 0
	if ed != nil {
		sum.Editors = ed.summary(durS)
		editorsSent = sum.Editors.Sent
	}
	sum.Rooms = summarizeRooms(pr.roomsStart, pr.roomsEnd, pr.rs, editorsSent)
	ss := pr.smp.all()
	writeJSONFile(filepath.Join(cfg.out, "samples.json"), ss, 0o644, st.lg)
	arrivals := st.arrivals()
	writeJSONFile(filepath.Join(cfg.out, "arrivals.json"), arrivals, 0o644, st.lg)
	pacing, aside := judgePacing(arrivals, st.paceTargets())
	sum.Pacing, sum.SetAside = &pacing, aside
	writeJSONFile(filepath.Join(cfg.out, "accept-backlog.json"), pr.acc.file(), 0o644, st.lg)
	accept := pr.acc.summary()
	sum.Accept = &accept
	sum.Resources = summarizeResources(ss, sum.Events.Committed+sum.Requests.Sent, durS)
	if sum.Resources != nil {
		sum.Resources.XIDsPerS = pr.xidsPerS
		sum.Resources.CPUThrottledPeriods, sum.Resources.CPUThrottledMs = throttledOver(pr.throttleStart, pr.throttleEnd)
		if pr.xidErr != nil {
			sum.Resources.XIDReadError = pr.xidErr.Error()
		}
		if commitsErr != nil {
			// Its operations count the committed events, which were not read.
			sum.Resources.DispatchCPUSPerOp = nil
		}
	}
	sum.Metrics = summarizeMetrics(ss, sum.Requests.Answered+sum.Events.Answered)
	if len(cfg.schedule) >= 2 {
		sum.Recovery = computeRecovery(cfg.schedule, st.winStart, st.winEnd, reqs, ws, commits, cfg.recoveryRefP99)
	}
	if st.restart != nil {
		st.restart.sum.fillCPU(ss)
		sum.Restart = &st.restart.sum
	}
	sum.StackExits = pr.smp.stackExits()
	if st.replay != nil {
		sum.Replay = st.replay.record(ss, durS)
	}
	if st.mix != nil {
		live := mixSocketCounts{Registered: cfg.live, Open: liveSocketsOpen, Reconnected: live.sockets.reconnected.Load()}
		sum.Mix = st.mix.record(reqs, commits, frames, live)
		// effects.json: the run's own record of what it wrote and the counts it read back, so the
		// Job's judge-input and loadgen effects judge Part D's six effects measures; beside it
		// effects-faults.json, its faults with their times, which job-files ships, each missed
		// event with what the copy's events table holds of it.
		eff := st.mix.effects(st.nonce, commits, sum.Mix.Frames)
		rowsCtx, rowsCancel := context.WithTimeout(context.Background(), time.Minute)
		eff.readMissedEventRows(rowsCtx, cfg.ep.pg)
		rowsCancel()
		writeEffectsFiles(cfg.out, eff, st.winEnd, st.lg)
	}
	return sum
}

// summaryConfig is summary.json's config: what the step was asked to run, as it ran it.
func (st *step) summaryConfig() summaryConfig {
	cfg := st.cfg
	return summaryConfig{
		Step: cfg.name, EventsPerS: cfg.events, Sessions: cfg.sessions, RequestsPerS: cfg.requests, Live: cfg.live,
		Dashboard: cfg.dashboard,
		EventMix:  cfg.writeMix(), RouteMix: cfg.routes.Source, Human: cfg.human, WarmupS: cfg.warmup.Seconds(),
		LoopSeed: cfg.loopSeedPath, LoopPlanID: cfg.loopPlanID(),
		PollsSeed:  cfg.pollsSeedPath,
		LoopFactor: cfg.loopFactor, GeneratorRole: cfg.generatorRole,
		DurationS: cfg.duration.Seconds(), GraceS: cfg.grace.Seconds(), RNGSeed: cfg.rngSeed, NATSConns: cfg.natsConns,
		Schedule:   cfg.schedule,
		LiveResume: cfg.liveResume, LiveStale: cfg.liveStale, RestartAtS: cfg.restartAt.Seconds(),
		MentionFrac: cfg.mentionFrac, Mentions: cfg.mentions,
		Editors: cfg.editors.editors, EditorRate: cfg.editors.rate, EditorDocs: cfg.editors.docs,
		MarkerNonce: formatNonce(st.nonce), Source: cfg.sourceName(),
		ServerCPUs: cfg.serverCPUs, GeneratorCPUs: cfg.generatorCPUs,
	}
}

// arrivals sums every generator's pacer, the requests' and the event writes' of each population,
// into arrivals.json. It runs once the generators have returned, so no pacer is still written.
func (st *step) arrivals() arrivalsFile {
	var requests, events []*pacer
	for _, p := range st.pops {
		requests = append(requests, p.reqs.pace)
		events = append(events, p.eventPace)
	}
	return arrivalsOf(requests, events)
}

// paceTargets are the kinds the step was to send (judgePacing): the requests when a population's
// request rate is above 0 or the replay's plan holds an action, the event writes when a
// population's event rate is above 0.
func (st *step) paceTargets() paceTargets {
	var t paceTargets
	for _, p := range st.pops {
		t.requests = t.requests || p.requests > 0
		t.events = t.events || p.events > 0
	}
	if st.mix != nil && st.mix.setup.totalPerSecond() > 0 {
		t.requests = true
	}
	if st.replay != nil && len(st.replay.setup.plan.Actions) > 0 {
		t.requests = true
	}
	return t
}

// sent snapshots what each population sent, into that population's own ws and rs, and answers
// the step's totals over them: every write record, every request record and the requests the
// in-flight cap dropped. With one population the totals are that population's own slices,
// without a copy.
func (st *step) sent() (writes []writeRec, reqs []reqRec, dropped int) {
	for _, p := range st.pops {
		p.ws, p.rs = p.writes.snapshot(), p.reqs.recs.snapshot()
		dropped += int(p.reqs.dropped.Load())
	}
	if len(st.pops) == 1 {
		return st.pops[0].ws, st.pops[0].rs, dropped
	}
	for _, p := range st.pops {
		writes = append(writes, p.ws...)
		reqs = append(reqs, p.rs...)
	}
	return writes, reqs, dropped
}

// routeSchedules sums every population's per-route in-window arrival and drop counts once the
// generators have returned.
func (st *step) routeSchedules() map[string]routeSchedule {
	if len(st.pops) == 1 {
		return st.pops[0].reqs.routes
	}
	out := map[string]routeSchedule{}
	for _, p := range st.pops {
		for name, sc := range p.reqs.routes {
			cur := out[name]
			cur.scheduled += sc.scheduled
			cur.dropped += sc.dropped
			out[name] = cur
		}
	}
	return out
}

// populationSummaries is each population's own share of the step, in the order the step drives
// them: its seed, its mixes, the rates it was driven at, and the events and requests it alone
// sent (step.sent snapshots each one's records first). Each join reads that population's writes
// against the step's commit rows and receipts, so the two add up to the step's own: a receipt of
// another population's event belongs to no write of this one and is left out. The loop sessions'
// windows are the loop population's, since those sessions follow its proposals alone. The lost
// pairs each join finds are left here: the step's own join already named every one of them in
// lost-pairs.json, and a population's would name the same pairs again.
func (st *step) populationSummaries(commits []commitRow, receipts []receipt, watchers map[string]int,
	windows []sessionWindow, durS float64) []populationSummary {
	out := make([]populationSummary, 0, len(st.pops))
	for _, p := range st.pops {
		join := deliveryJoin{writes: p.ws, commits: commits, receipts: receipts,
			watchers: watchers, deadline: st.cfg.receiptDeadline, durationS: durS}
		if p.loop != nil {
			join.windows = windows
		}
		events, _ := join.join()
		out = append(out, populationSummary{
			Name: p.name, Seed: p.seedPath, EventMix: p.mix, RouteMix: p.routes.Source,
			EventsPerS: p.events, RequestsPerS: p.requests,
			Events:   events,
			Requests: summarizeRequests(p.rs, int(p.reqs.dropped.Load()), p.reqs.routes, p.requests*st.cfg.schedule.meanFactor(), durS),
		})
	}
	return out
}

// stepFailure is why the step failed, nil when it did not: a stack process exited during it
// (errStackExits), the run's commit rows were not read (events.commits_error), so its committed,
// receipt and delivery columns measure nothing, or the stream gained more consumers over the step
// than its sessions account for (errStreamConsumers). The other reads of the run's database, the
// lock probe, the ungranted-lock sampler, the 5 s sampler's pg_stat_activity, the transaction-id
// probe and the Postgres version, feed none of those columns: a failure of one marks its own
// table, or meta.json, and does not fail the step.
func stepFailure(sum summary) error {
	var why []string
	if err := errStackExits(sum.StackExits); err != nil {
		why = append(why, err.Error())
	}
	if sum.Events.commitsUnread() {
		why = append(why, fmt.Sprintf("the run's commit rows were not read (summary.json events.commits_error: %s); this row's committed, receipt and delivery columns do not measure the load",
			sum.Events.CommitsError))
	}
	if err := errStreamConsumers(sum.Sessions); err != nil {
		why = append(why, err.Error())
	}
	if len(why) == 0 {
		return nil
	}
	return errors.New(strings.Join(why, "; "))
}

// errStackExits is the step's failure when a stack process exited during it, nil otherwise.
func errStackExits(exits []stackExit) error {
	if len(exits) == 0 {
		return nil
	}
	gone := make([]string, len(exits))
	for i, x := range exits {
		gone[i] = fmt.Sprintf("%s (pid %d) exited during the step (first seen gone at %s)", x.Name, x.PID, x.FirstSeenGone.UTC().Format(time.RFC3339))
	}
	return fmt.Errorf("%s; this row does not measure the load", strings.Join(gone, ", "))
}

// consumersPerSession is how many consumers ENVOY_NOTIFICATIONS may gain over a step for each
// session the step registered.
const consumersPerSession = 2

// errStreamConsumers is the step's failure when ENVOY_NOTIFICATIONS gained more than
// consumersPerSession consumers for each session the step registered, nil otherwise.
//
// The judgement is on the difference, the end count minus the start count, and that difference
// counts the consumers that exist because of this step. It is the number the step owns: the
// start count is the population the step inherited, the listener's durable and Dispatch's among
// it, and `stack.sh loadgen run` resets nothing, so an earlier run's
// consumers stand in it too. The end count holds that population as well as the step's own work,
// so judging it holds a step to a server it did not make, and refuses a healthy step of one or
// two sessions, whose standing consumers alone reach the bound.
//
// The denominator is the sessions this step registered, and those are the sessions within the
// gone horizon (session.GoneHorizon, one hour): a step runs for minutes, so every session it
// registered is inside the horizon when it ends.
//
// A session's consumer goes with its record, at a clean stop and at the session reaper's pass, so
// the stream's population follows the fleet rather than its churn. The step's own sessions stop
// registering when the step ends while their consumers stand until that pass, so the difference
// holds the step's sessions and the consumers of sessions that stopped inside the step. Twice the
// sessions leaves room for those and still refuses a step whose consumers follow the churn:
// before this change production carried 6,100 to 6,450 consumers over 72 hours against about 650
// live sessions, at 75 to 80 consumer births an hour (dispatch://INFRA-777), about ten times its
// fleet.
//
// A step that registered no session has no denominator, and a step whose start or end read failed
// has no difference: none of them is refused, since the rule refuses nothing on a number it does
// not have.
func errStreamConsumers(s sessionsSummary) error {
	start, end := s.StreamConsumers.Start, s.StreamConsumers.End
	if start == nil || end == nil || s.Registered == 0 {
		return nil
	}
	gained := *end - *start
	bound := consumersPerSession * s.Registered
	if gained <= bound {
		return nil
	}
	return fmt.Errorf("%s gained %d consumers over the step, %d at its start and %d at its end (summary.json sessions.stream_consumers), above the %d that the %d sessions this step registered allow: the stream's consumers follow the step's churn rather than its sessions",
		bus.Stream, gained, *start, *end, bound, s.Registered)
}

// summarizeRequests reduces the requests sent in the window alongside each route's in-window
// scheduled and dropped counts, which it reads in place; target is the requests per second the
// generator aimed at over the window: the 1x rate times the schedule's mean factor. A route whose
// every arrival was dropped at the cap still appears in out.Routes with its scheduled and dropped
// counts.
func summarizeRequests(reqs []reqRec, dropped int, routes map[string]routeSchedule, target, durationS float64) requestsSummary {
	out := requestsSummary{TargetPerS: target, Sent: len(reqs), DroppedInflightCap: dropped, Routes: map[string]routeSummary{}}
	refusals := newRefusalTally()
	byRoute := map[string][]float64{}
	var all, wait []float64
	for _, r := range reqs {
		ms := float64(r.latency) / 1e6
		byRoute[r.route] = append(byRoute[r.route], ms)
		all = append(all, ms)
		wait = append(wait, float64(r.connWait)/1e6)
		refusals.add(r.transport, r.connFailure, r.status, r.code, ms)
		if r.status != 0 {
			out.Answered++
		}
		rs := out.Routes[r.route]
		if rs.Status == nil {
			rs.Status = map[string]int{}
		}
		rs.Count++
		rs.Status[strconv.Itoa(r.status)]++
		if r.transport {
			rs.TransportErrors++
		}
		switch {
		case !r.transport && r.status/100 == 2:
			out.OK2xx++
		case !r.transport && r.tolerated:
			rs.Tolerated++
		default:
			rs.Failures++
		}
		if !r.transport && r.status/100 != 2 {
			if rs.Codes == nil {
				rs.Codes = map[string]int{}
			}
			rs.Codes[strings.TrimSpace(strconv.Itoa(r.status)+" "+r.code)]++
		}
		if !r.transport && slices.Contains(refusalCodes, r.code) {
			if rs.Refusals == nil {
				rs.Refusals = map[string]int{}
			}
			rs.Refusals[r.code]++
		}
		out.Routes[r.route] = rs
	}
	for name, sc := range routes {
		rs := out.Routes[name]
		if rs.Status == nil {
			rs.Status = map[string]int{}
		}
		rs.Scheduled += sc.scheduled
		rs.DroppedInflightCap += sc.dropped
		out.Routes[name] = rs
	}
	for name, rs := range out.Routes {
		rs.LatencyMs = mkStat(byRoute[name])
		out.Routes[name] = rs
	}
	out.LatencyMs = mkStat(all)
	out.ConnWaitMs = mkStat(wait)
	out.Refusals = refusals.summary()
	if durationS > 0 {
		out.SentPerS = float64(out.Sent) / durationS
	}
	out.BelowTarget = target > 0 && out.SentPerS < curveMinRequestRate*target
	return out
}

// boxBusyBeforeWindow is the interval of the box-busy reading before a step, and
// boxBusyBeforeWarn the busy fraction above which run.log warns that the box is not idle. On
// gVisor /proc/loadavg always reads 0.00 and each Legion role has its own PID namespace, so only
// /proc/stat shows another role's CPU use. run-step.sh's quiet-box gate holds a step to the same
// 10% by default (busyGate), so the warning is for a box that got busy between the gate and
// box_busy_before, or for a bar raised above it.
const (
	boxBusyBeforeWindow = 5 * time.Second
	boxBusyBeforeWarn   = 0.10
)

// busyGate is what run-step.sh's quiet-box gate (common.sh wait_for_quiet_box) read before the
// step: readings, every reading it took of the box's busy fraction, in order, each measured as
// box_busy_before is (loadgen box-busy, over boxBusyBeforeWindow); and bar, the most it let a
// reading be (LOADTEST_MAX_BUSY_BEFORE). The gate starts a step only on a reading at or under the
// bar, so the last reading is the one the step started on. No readings: the step ran without the
// gate.
type busyGate struct {
	readings []float64
	bar      float64
}

// parseBusyGate reads -box-busy-gate, the gate's readings separated by commas, and
// -box-busy-gate-max, the bar (barGiven says that flag was given): neither flag is no gate. The
// two come together, every reading and the bar are fractions between 0 and 1, and the last
// reading is at or under the bar, since that is the reading a gate starts a step on.
func parseBusyGate(readings string, bar float64, barGiven bool) (busyGate, error) {
	if readings == "" {
		if barGiven {
			return busyGate{}, fmt.Errorf("-box-busy-gate-max needs -box-busy-gate, the readings the quiet-box gate held to it")
		}
		return busyGate{}, nil
	}
	if !barGiven || bar < 0 || bar > 1 || !finite(bar) {
		return busyGate{}, fmt.Errorf("-box-busy-gate needs -box-busy-gate-max, a fraction between 0 and 1: the bar the quiet-box gate held its readings to")
	}
	g := busyGate{bar: bar}
	for f := range strings.SplitSeq(readings, ",") {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil || v < 0 || v > 1 || !finite(v) {
			return busyGate{}, fmt.Errorf("-box-busy-gate %q: %q is not a fraction between 0 and 1", readings, f)
		}
		g.readings = append(g.readings, v)
	}
	if last := g.readings[len(g.readings)-1]; last > bar {
		return busyGate{}, fmt.Errorf("-box-busy-gate %q ends on %g, above -box-busy-gate-max %g: the quiet-box gate starts a step only on a reading at or under its bar", readings, last, bar)
	}
	return g, nil
}

// collectMeta records the machine, how busy it was over the 5 s before the step, the build and
// the seed, before the step starts.
func collectMeta(ctx context.Context, cfg runConfig, lg *log.Logger) metaFile {
	m := metaFile{
		Step: cfg.name, Args: cfg.args, Nproc: runtime.NumCPU(), BuildCommit: cfg.buildCommit, BuildDirty: cfg.buildDirty,
		Stack: cfg.ep.stack, PGDirect: cfg.ep.pgDirect, EnvoyRTT: cfg.ep.envoyRTT, AllowForeign: cfg.allowForeign, PIDs: cfg.ep.pids,
		ServerCPUs: cfg.serverCPUs, GeneratorCPUs: cfg.generatorCPUs,
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.SplitSeq(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				m.CPUModel = strings.TrimSpace(v)
				break
			}
		}
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		m.Kernel = strings.TrimSpace(string(b))
	}
	m.BoxBusyBeforeWindowS = boxBusyBeforeWindow.Seconds()
	busy, ok := cfg.boxBusyBefore, cfg.boxBusyBefore >= 0
	if !ok {
		busy, ok = boxBusy(ctx, boxBusyBeforeWindow)
	}
	if ok {
		m.BoxBusyBefore = &busy
		if busy > boxBusyBeforeWarn {
			lg.Printf("warning: the box was %.0f%% busy over the %s before the step (above %.0f%%): another process on the machine is using CPU, so this step shares it",
				100*busy, boxBusyBeforeWindow, 100*boxBusyBeforeWarn)
		}
	} else {
		lg.Printf("meta: box busy before: /proc/stat gave no ticks")
	}
	if g := cfg.busyGate; len(g.readings) > 0 {
		start, bar := g.readings[len(g.readings)-1], g.bar
		m.BoxBusyGate, m.BoxBusyGateReadings, m.BoxBusyGateMax = &start, g.readings, &bar
		read := make([]string, len(g.readings))
		for i, v := range g.readings {
			read[i] = fmt.Sprintf("%.0f%%", 100*v)
		}
		lg.Printf("meta: quiet-box gate: the step started on a box %.0f%% busy, at or under its bar of %.0f%% (LOADTEST_MAX_BUSY_BEFORE); its readings %s",
			100*start, 100*bar, strings.Join(read, ", "))
	}
	// The quota of the pod loadgen runs in, beside how busy the box was before the step: on the
	// local stack a pinned server is throttled with the rest of that pod once they together pass it.
	m.CPUQuota, m.QuotaCPUs = podCPUQuota(cgroupCPURoot)
	m.GOMAXPROCS, m.GOMAXPROCSError = readDispatchGOMAXPROCS(cfg.ep.pids["dispatch"])
	if cfg.serverCPUs != "" {
		m.ServerCPUCount = &cfg.serverCPUCount
	}
	pgCtx, pgCancel := context.WithTimeout(ctx, 10*time.Second)
	defer pgCancel()
	if v, err := postgresVersion(pgCtx, cfg.ep.pg); err != nil {
		m.PostgresVersionError = err.Error()
		lg.Printf("meta: postgres version: %v", err)
	} else {
		m.PostgresVersion = v
	}
	start := readPGClock(ctx, cfg.ep.pg)
	logPGClock(lg, "start", start)
	m.PGClock = &pgClocks{Start: &start}
	m.Copy = cfg.copyMeta
	if b, err := os.ReadFile(filepath.Join(loadtestRoot(), "seed.meta.json")); err == nil && json.Valid(b) {
		m.SeedMeta = b
	}
	// The Dispatch binary the step ran, which is this checkout's build only when the step set no
	// LOADTEST_DISPATCH_COMMIT.
	if bld, ok := readDispatchBuild(loadtestRoot()); ok {
		m.DispatchCommit, m.DispatchBinarySHA256, m.DispatchBuild = bld.commit, bld.binarySHA256, bld.raw
	} else {
		lg.Printf("meta: no Dispatch build record at %s", filepath.Join(loadtestRoot(), "bin", "envoy-dispatch.json"))
	}
	return m
}

// readDispatchGOMAXPROCS is the GOMAXPROCS the running Dispatch of pid runs with, read back from
// its /proc/<pid>/environ: the first GOMAXPROCS entry, the one Go's runtime reads, or "unset" when
// its environment holds none. Dispatch exposes GOMAXPROCS on none of its endpoints and never
// sets it itself, so the runtime uses the value it read from its environment at start. why
// says why the environment could not be read: no pid (a foreign Dispatch, -allow-foreign),
// or the read failed.
func readDispatchGOMAXPROCS(pid int) (value, why string) {
	if pid <= 0 {
		return "", "no Dispatch pid (a foreign Dispatch, -allow-foreign), so its environment cannot be read"
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return "", fmt.Sprintf("read Dispatch's environment: %v", err)
	}
	for kv := range strings.SplitSeq(string(b), "\x00") {
		if v, ok := strings.CutPrefix(kv, "GOMAXPROCS="); ok {
			return v, ""
		}
	}
	return "unset", ""
}

// gomaxprocsText is meta.json's GOMAXPROCS as run.log and a refusal give it: the value, or why it
// was not read.
func (m metaFile) gomaxprocsText() string {
	if m.GOMAXPROCS == "" {
		return "unread (" + m.GOMAXPROCSError + ")"
	}
	return m.GOMAXPROCS
}

// gomaxprocsRefusal refuses a step whose Dispatch, pinned to the server CPU list, does not run
// with as many processors as the list holds CPUs (meta.json gomaxprocs against server_cpu_count),
// or whose GOMAXPROCS could not be read back, since nothing then shows it does: a Dispatch pinned
// to N CPUs with M processors is not the bed any reading names. execute calls this check
// before the window opens. It returns nil without a server list.
func gomaxprocsRefusal(m metaFile) error {
	if m.ServerCPUCount == nil || m.GOMAXPROCS == strconv.Itoa(*m.ServerCPUCount) {
		return nil
	}
	n := *m.ServerCPUCount
	return fmt.Errorf("refused before the window: Dispatch runs with GOMAXPROCS %s (meta.json gomaxprocs, read from its /proc/<pid>/environ) and is pinned to LOADTEST_SERVER_CPUS='%s', %s: a Dispatch pinned to %s with GOMAXPROCS %s is not the bed any reading names",
		m.gomaxprocsText(), m.ServerCPUs, plural(n, "CPU"), plural(n, "CPU"), m.gomaxprocsText())
}

// serverCPUCountOf is the server list's CPU count, which stack.sh's loadgen_env passes as
// LOADTEST_SERVER_CPU_COUNT beside LOADTEST_SERVER_CPUS, counted by the same reading of the list
// that gives Dispatch its GOMAXPROCS (common.sh server_cpu_count); 0 without a list. A list
// without a positive count is refused, since the step could not hold Dispatch's GOMAXPROCS to it.
func serverCPUCountOf(list, count string) (int, error) {
	if list == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("LOADTEST_SERVER_CPUS='%s' is set without its CPU count (LOADTEST_SERVER_CPU_COUNT='%s'): stack.sh loadgen sets the two together, so run loadgen run through it", list, count)
	}
	return n, nil
}

// podCPUQuota is meta.json's cpu_quota and quota_cpus, read under root (readCgroupCPUQuota): the
// text cgroup v2's cpu.max holds, else cgroup v1's quota and period as "<quota> <period>", nil
// when neither can be read; and the quota in whole CPUs, rounded down, as common.sh's quota_cpus
// counts it, nil without a quota.
func podCPUQuota(root string) (text *string, cpus *int) {
	q, cpuMax, ok := readCgroupCPUQuota(root)
	switch {
	case cpuMax != "":
		text = &cpuMax
	case ok:
		v1 := fmt.Sprintf("%d %d", q.QuotaUS, q.PeriodUS)
		text = &v1
	}
	if c, ok := q.cores(); ok {
		n := int(c)
		cpus = &n
	}
	return text, cpus
}

// cpuThrottle is one read of the pod's cgroup cpu.stat (readCPUThrottle): periods is nr_throttled,
// the CFS periods in which the pod's processes used up its quota and were stopped until the next,
// and throttledNs how long they were stopped in all; ok is false when cpu.stat was not read.
type cpuThrottle struct {
	ok                   bool
	periods, throttledNs int64
}

// readCPUThrottle reads the pod's cpu.stat under root: cgroup v2's cpu.stat, whose nr_throttled
// and throttled_usec it takes, else cgroup v1's cpu/cpu.stat, whose nr_throttled and
// throttled_time (nanoseconds) it takes. Not ok when the file it reads lacks either counter, as a
// cgroup v2 cpu.stat does when the cpu controller is off.
func readCPUThrottle(root string) cpuThrottle {
	for _, f := range []struct {
		path, throttled string
		ns              int64 // nanoseconds in one unit of the throttled counter
	}{
		{filepath.Join(root, "cpu.stat"), "throttled_usec", 1000},
		{filepath.Join(root, "cpu", "cpu.stat"), "throttled_time", 1},
	} {
		b, err := os.ReadFile(f.path)
		if err != nil {
			continue
		}
		var t cpuThrottle
		var periods, throttled bool
		for line := range strings.SplitSeq(string(b), "\n") {
			k, v, _ := strings.Cut(line, " ")
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				continue
			}
			switch k {
			case "nr_throttled":
				t.periods, periods = n, true
			case f.throttled:
				t.throttledNs, throttled = n*f.ns, true
			}
		}
		t.ok = periods && throttled
		return t
	}
	return cpuThrottle{}
}

// throttledOver is the pod's throttling over the window, from its cpu.stat reads at the window's
// start and end: the periods throttled and the milliseconds stopped, summary.json's
// resources.cpu_throttled_periods and resources.cpu_throttled_ms. Both are nil when either read
// failed: a step that read no cpu.stat records null, never 0.
func throttledOver(start, end cpuThrottle) (periods *int64, ms *float64) {
	if !start.ok || !end.ok {
		return nil, nil
	}
	p, m := end.periods-start.periods, float64(end.throttledNs-start.throttledNs)/1e6
	return &p, &m
}

// dispatchBuild is $LOADTEST_ROOT/bin/envoy-dispatch.json, stack.sh's record of the Dispatch binary
// the stack runs: dispatch_commit, dispatch_tree, build_dirty, patch, patch_sha256,
// dispatch_pprof_overlay, dispatch_binary_sha256, go_version and newest_migration.
type dispatchBuild struct {
	raw          json.RawMessage
	commit       string
	binarySHA256 string
}

// readDispatchBuild reads bin/envoy-dispatch.json under root; ok is false when it is absent or
// holds no JSON.
func readDispatchBuild(root string) (dispatchBuild, bool) {
	b, err := os.ReadFile(filepath.Join(root, "bin", "envoy-dispatch.json"))
	if err != nil || !json.Valid(b) {
		return dispatchBuild{}, false
	}
	var r struct {
		Commit       string `json:"dispatch_commit"`
		BinarySHA256 string `json:"dispatch_binary_sha256"`
	}
	_ = json.Unmarshal(b, &r)
	return dispatchBuild{raw: b, commit: r.Commit, binarySHA256: r.BinarySHA256}, true
}

// postgresVersion reads select version() on the Postgres at url.
func postgresVersion(ctx context.Context, url string) (string, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.Background())
	var v string
	err = conn.QueryRow(ctx, "select version()").Scan(&v)
	return v, err
}
