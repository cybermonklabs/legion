package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/pprof/profile"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/processor"
	"github.com/sjawhar/envoy/testnatsstream"
)

const maxRequestsInFlight = 25000

const (
	sourceRequests = "requests"
	sourceReplay   = "replay"
)

var stepNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,184}$`)

type runConfig struct {
	ep                               endpoints
	allowForeign                     bool
	name, out                        string
	phaseProbe                       string
	seedPath                         string
	loopSeedPath                     string
	loop                             *loopSeed
	pollsSeedPath                    string
	polls                            *pollsSeed
	bothSeeds                        bool
	loopMix                          eventMix
	baselineRoutes                   routeMix
	baselineEvents, baselineRequests float64
	unitStarts                       float64
	unitLife                         time.Duration
	loopListeners                    []string
	driverTopics                     int
	receiptDeadline                  time.Duration
	loopFactor                       float64
	generatorRole                    string
	sessions                         int
	events                           float64
	requests                         float64
	warmup                           time.Duration
	warmupMin                        time.Duration
	warmupEndFile                    string
	warmupFrom                       time.Time
	warmupFromFile                   string
	windowEndFile                    string
	endFilePoll                      time.Duration
	groupWarmup                      time.Duration
	duration                         time.Duration
	grace                            time.Duration
	mix                              eventMix
	routes                           routeMix
	tokens                           personTokens
	eventHead                        string
	readersPath                      string
	readers                          []string
	beforeGenerators                 string
	listenerPopulation               *listenerPopulation
	human                            float64
	live                             int
	liveResume                       bool
	liveStale                        int
	restartAt                        time.Duration
	stackSh                          string
	mentionFrac                      float64
	mentions                         int
	dashboard                        string
	rngSeed                          uint64
	natsConns                        int
	heapSamples                      bool
	buildCommit                      string
	harnessCommit, harnessImageRef   string
	buildDirty                       bool
	serverCPUs, generatorCPUs        string
	serverCPUCount                   int
	boxBusyBefore                    float64
	busyGate                         busyGate
	xactInterval                     time.Duration
	goroutineInterval                time.Duration
	editors                          editorConfig
	probe                            string
	githubFake                       string
	standIns                         []standInAddress
	merges                           mergesConfig
	stepParts                        []string
	attributionStage                 int
	attributionRepos                 []string
	args                             []string
	journal                          *writeJournal

	schedule       schedule
	recoveryRefP99 *float64
	copyMeta       json.RawMessage
	replay         *replaySetup
	mixReplay      *mixSetup
}

func (c runConfig) sourceName() string {
	switch {
	case c.replay != nil:
		return sourceReplay
	case c.mixReplay != nil:
		return sourceMix
	}
	return sourceRequests
}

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

func (c runConfig) writeMix() eventMix {
	if c.loop != nil && !c.bothSeeds {
		return c.loopMix
	}
	return c.mix
}

const (
	loadWarmupDefault   = 30 * time.Second
	loadDurationDefault = 180 * time.Second
)

func runLoad(args []string) error { return runLoadJournaled(args, nil) }

func runLoadJournaled(args []string, journal *writeJournal) error {
	fs := newCommandFlagSet("run", "-out <dir> -events <rate> -requests <rate> [flags]", fmt.Sprintf(`Measures one load step against a test stack. There are no positional arguments.

Workloads:
  -source requests (default) sends synthetic writes and weighted GETs. Give -sessions.
  -event-mix accepts a preset or kind=weight,... with relative weights. A zero or
    omitted weight disables a kind. The baseline kinds are comment, anchored, reply,
    edit and upload. The loop seed adds verdict, requirement and status.
  -route-mix rows are: <weight> <caller> <person|agent> <GET|GET-IF> <path template>.
    GET-IF sends its reader's retained ETag; its 304 is a tolerated answer.
    See loadgen route-cost -h for priming and conditional-read report semantics.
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
    -schedule FILE shapes measured requests, polls and live opens by source minute.
    -schedule-start-minute N starts at minute N (0 to 59); warm-up stays at the mean.
    The window must fit inside that hour. -mix-hour defaults to the file's hour;
    day and a different hour are refused. -phase-copies cannot use -schedule.
    -mean-rate sends a step after the measured hour, which has no schedule, at the mean
    rate of -mix-hour, also from a load by agents that names the measured hour's schedule.
    -plan FILE, printed by replay-plan -source mix, refuses a run of any other load
    before it sends anything, and names each input and entry that differs.
  Replay and mix both require -events 0 and -requests 0 and set their own sessions.
    Bundle replay refuses -schedule. Use loadgen replay-plan to count offline.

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
  opens at the first look for that file, every -end-file-poll from -warmup-min
  on, that finds it, or at -warmup if no look does. The window ends -duration
  after it opens; with -window-end-file at the first look for that file, as often
  from the opening on, that finds it, if that comes first. Everything keyed to the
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
  Its start is zero until the load begins, and is written at that moment. With
  -source mix its lists_s gives the seconds from the command's start until then,
  which the run spends on the lists it makes from the copy. With -warmup-from-file
  lists_s is written when the lists are made, and start once the file is there.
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
  With -source mix, failed-requests.tsv has one line per request of the window
  that got no answer (status 0) or a 5xx one: sent_at, method, route, address,
  status, error, took_ms and pod, the Dispatch pod that answered. An address
  names each query field, without its value where that can be a text. The first
  line counts the failed requests, the lines kept and those dropped at the
  file's bounds.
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
  Profiles include cpu.pprof, heap.pprof, heap.txt (gzip) and goroutines.txt. Replay
  also captures heap-start.pprof, heap-end.pprof and end_state.json. Heap
  sampling during the window is off unless -heap-samples is set.
  When -dispatch-pods names several pods, each of these has a file of its own,
  as in cpu-<pod>.pprof and heap-<pod>.txt. A .pprof file without a pod's name
  is then the merge of every pod's, left out when it would lack one, and no
  .txt file is without a pod's name.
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
		editorUpdateStreams, editorPositionStreams, socketJitterStreams,
		percent(overScheduleLimit), minJudgedSchedule, lateTolerance, sampleInterval, num(float64(lostPairLimit), 0)))
	var ef endpointFlags
	ef.register(fs)
	events := fs.Float64("events", -1, "events per second, the step's total over both populations (required; 0 starts no event generator)")
	sessions := fs.Int("sessions", -1, "sessions (required)")
	requests := fs.Float64("requests", -1, "requests per second, the step's total over both populations (required; 0 starts no request generator)")
	warmup := fs.Duration("warmup", loadWarmupDefault, "warm-up before the measured window; with -warmup-end-file, the longest warm-up")
	warmupMin := fs.Duration("warmup-min", 0, "with -warmup-end-file, the shortest warm-up: the first look for the file is this long after the start; 0 to -warmup")
	warmupEndFile := fs.String("warmup-end-file", "", "a file whose appearance ends the warm-up: looked for every -end-file-poll from -warmup-min on, the window opening at the first look that finds it, or at -warmup")
	warmupFrom := fs.String("warmup-from", "", "an RFC 3339 time, such as the one in neighbour-drive -full-minute's \"driving\" line, that the warm-up counts from in place of this command's own start, so that two loads open their windows at one moment; "+fullMinuteUsage)
	warmupFromFile := fs.String("warmup-from-file", "", "a file that gives -warmup-from's time and a newline once another load has started: with its lists made and its sessions registered the run writes lists_s to meta.json, then looks for the file every second, "+warmupFromWait.String()+" at most, and starts its load when it is there")
	groupWarmup := fs.Duration("group-warmup", 0, "each group's warm-up, for a -route-mix whose rows run in groups (a row's group=<n>): the groups run one after another, each for its warm-up and then its judged minutes, group 1's warm-up the last of -warmup and the window running from group 1's judged start to the last group's judged end, so each group's judged minutes are -duration less the later groups' warm-ups, over the groups; a row of a group runs in its group's span alone, a row with no group throughout, and a request in a warm-up is sent and not recorded")
	duration := fs.Duration("duration", loadDurationDefault, "measured window; must be greater than 0 and -restart-at even when a replay measures its own window; with -window-end-file, the longest window")
	windowEndFile := fs.String("window-end-file", "", "a file whose appearance ends the window: looked for every -end-file-poll from the window's opening on, the window ending at the first look that finds it, or at -duration")
	poll := fs.Duration("end-file-poll", endFilePoll, "how often the step looks for -warmup-end-file and for -window-end-file; must be more than 0")

	grace := fs.Duration("grace", 20*time.Second, "wait for late deliveries once the generators finish")
	mixFlag := fs.String("event-mix", defaultEventMix, "event mix of the baseline population, drawn from seed.json: a preset ("+eventMixPresetNames()+") or kind=weight,... (a step whose only population is the loop's draws it with this mix too, unless it names -loop-event-mix)")
	loopMixFlag := fs.String("loop-event-mix", loopEventMix, "event mix of the loop population, drawn from the loop seed, when the step drives both (-seed with -loop-seed), or when the step's only population is the loop's and the step names it: a preset ("+eventMixPresetNames()+") or kind=weight,...; it applies only with -loop-seed")
	routeFlag := fs.String("route-mix", "", "route-mix file for a step with one population, or for the loop only with both -seed and -loop-seed (default: the committed "+defaultRouteMixName+"); with both seeds the baseline uses the embedded production routes")
	readersPath := fs.String("readers", "", "file of reader logins, one per line (default: person-0 through person-6)")
	beforeGenerators := fs.String("before-generators", "", "Bash command to run after listener setup, before the generators start; a non-zero exit refuses the step")
	listenerCensusPath := fs.String("listener-census", os.Getenv("LOADTEST_LISTENER_CENSUS"), "counts-only listener census for a local, read-only step without request warmup")
	preflightMix := fs.String("preflight-mix", "", "send one request per -route-mix line and exit (judged|reported subscriber mode)")

	human := fs.Float64("human", 0.1, "share of writes made by a person")
	live := fs.Int("live", -1, fmt.Sprintf("dashboard live sockets (default: max(1, round(requests × the highest -schedule factor / %d)) for synthetic steps; %d for replay; saved-mix steps use the mix)", requestsPerLive, replayDefaultLive))
	liveResume := fs.Bool("live-resume", false, "each dashboard live socket reopens subscribing with since its last event id, after the dashboard's backoff, and its reconnects are recorded; an event that the server sends again then is delivered, and one that it does not is missed")
	liveStale := fs.Int("live-stale", 0, fmt.Sprintf("live sockets that reopen once, at the restart, with since the event %d rows below the event log's newest (needs -live-resume and -restart-at)", staleBacklog))
	restartAt := fs.Duration("restart-at", 0, "restart Dispatch (stack.sh restart-dispatch) this long into the window; 0 restarts nothing")
	mentionFrac := fs.Float64("mention-frac", 0, "share of comment writes that mention -mentions live sessions")
	mentions := fs.Int("mentions", 3, "sessions each mentioning comment mentions")
	scheduleFlag := fs.String("schedule", "", "with -source mix: schema-1 per-minute schedule file; otherwise load factors <factor>x:<duration>,... that multiply -events and -requests and set the window to their total")
	recoveryRefP99 := fs.Float64("recovery-ref-p99", 0, fmt.Sprintf("with a -schedule that has a drop: the reference request p99 in ms of the recovery criterion (default: the last %d recovery windows of %s)", recoveryRefWindows, recoveryWindow))
	rngSeed := fs.Uint64("rng-seed", 1, "seed for the step's random streams")
	planPath := fs.String("plan", "", "with -source mix: the JSON that loadgen replay-plan -source mix printed for this run's flags. A run that would send another load is refused before it reaches a target, and the record names the file's SHA-256 (plan_sha256)")
	natsConns := fs.Int("nats-conns", 50, "NATS connections the sessions share")
	heapSamples := fs.Bool("heap-samples", false, fmt.Sprintf("read Dispatch's heap profile (/debug/pprof/heap) every %s inside the window; off by default, since Dispatch writes the profile itself and the write is charged to the CPU this harness measures", heapReadEvery))
	goroutineInterval := fs.Duration("goroutine-interval", sampleInterval, fmt.Sprintf("read Dispatch's goroutines (/debug/pprof/goroutine?debug=1) this often, at least %s; the read's cost grows with the goroutines and is charged to the CPU this harness measures", sampleInterval))
	out := fs.String("out", "", "output directory (required)")
	name := fs.String("name", "", "step name: at most 184 ASCII letters, digits, '.', '_' or '-' (default: the -out directory's name)")
	phaseProbe := fs.String("phase-probe", "", "unix socket for causal send snapshots in a -phase-copies run; wait for the coordinator's first snapshot before starting")

	seedPath := fs.String("seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	tokensPath := fs.String("tokens", "", "the people's own agent tokens, which a route of the token identity sends (default $LOADTEST_ROOT/"+tokensFileName+", which loadgen seed-tokens writes, and loadgen seed-lists runs it too); read only when a route mix holds such a route")
	issueListCorpusPath := fs.String("issue-list-corpus", "", "the issue list's corpus, whose values the {il_...} placeholders of a route take (default $LOADTEST_ROOT/"+issueListCorpusFileName+", which loadgen seed-issue-lists writes); read only when a route mix holds such a placeholder")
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
	generatorRole := fs.String("generator-role", "", "the cgroup.json role of the container that runs this generator (runner on a cluster copy), recorded in summary.json as config.generator_role: loadgen curves voids a step whose generator was starved")
	buildCommit := fs.String("build-commit", "", "commit Dispatch was built from, for meta.json")
	harnessCommit := fs.String("harness-commit", os.Getenv("LOADTEST_CLUSTER_COMMIT"), "the source commit stamped into the load-test image at build time; absent stays absent")
	harnessImage := fs.String("harness-image-ref", os.Getenv("LOADTEST_IMAGE_REF"), "the load-test image reference with its sha256 digest, recorded by run-job")
	buildDirty := fs.Bool("build-dirty", false, "the build's tree had uncommitted changes, for meta.json")
	boxBusyBefore := fs.Float64("box-busy-before", -1, "the box's busy fraction read before Dispatch started (loadgen box-busy); default: read it now")
	boxBusyGate := fs.String("box-busy-gate", "", "the readings of the box's busy fraction that run-step.sh's quiet-box gate took before the step (loadgen box-busy), comma separated, the last the one the step started on; default: no gate ran")
	boxBusyGateMax := fs.Float64("box-busy-gate-max", -1, "the busy fraction the quiet-box gate held its readings to (LOADTEST_MAX_BUSY_BEFORE); required with -box-busy-gate")
	xactInterval := fs.Duration("xact-interval", defaultXactInterval, "interval of the transaction-id hold sampler (0 turns it off). For a hold shorter than the interval, the chance of seeing it is about its length divided by the interval")
	editors := fs.Int("editors", 0, "browser editors on document websockets, dialled before the warm-up, which waits up to "+seconds(editorConnectWait)+" for every one to sync (0: none)")
	editorRate := fs.Float64("editor-rate", 2, "updates per second per editor")
	editorDocs := fs.Int("editor-docs", 10, "documents the editors share: the first N seeded specs in key order")
	copyMetaPath := fs.String("copy-meta", "", "JSON object file that describes the copy a foreign run measures, recorded verbatim in meta.json under copy")
	source := fs.String("source", sourceRequests, "request source: "+sourceRequests+" (the route mix), "+sourceReplay+" (a replay bundle's logged writes, replay_plan.go) or "+sourceMix+" (a saved mix of loadgen mix-fetch on the copy of loadgen copy, mix_replay.go)")
	probe := fs.String("probe", "", "access probe of the measured window (Part E, needs -source mix): "+string(probeModeOne)+" reads as "+probeReaderA+" (a member of "+probeProjectA+" alone), "+string(probeModeBoth)+" as "+probeReaderAB+" (of both); each foreign item, count, rank or event it sees is a leak in the step's probe.json")
	githubFake := fs.String("github-fake", "", "the GitHub fake's base URL (loadgen github-fake, which the server's DISPATCH_GITHUB_API_BASE names): its counts at the window's start and end go into the step's "+githubFakeFile+", from which the judge reads the GitHub budgets and judges the requests of each results read")
	standInsFlag := fs.String("stand-ins", "", "the stand-ins that serve the server, KEY=URL separated by commas: what each had served when the window opens goes into the step's "+standInsServedStartFile+", so that the warm-up's calls are not in what the window served")
	mergesPerDay := fs.Float64("merges-per-day", 0, fmt.Sprintf("merges a day the merges driver publishes in the measured window, open loop with exponential gaps (0: none; %d is ten times the live hub's window): each a pull request envelope closing an open head of -merge-heads as merged by an author of the copy's delivery population, which -github-fake's fake is told of first, and the completed run of the copy's deploy workflow, on the notification stream of -nats; its counts go into the step's %s", mergesPerDayTenfold, mergesFile))
	mergeHeadsPath := fs.String("merge-heads", "", "seeded-heads.json of loadgen pr-heads, whose open heads of the copy's deploy repository the merges close (required with -merges-per-day)")
	mergeSettingsPath := fs.String("merge-settings", "", "delivery-settings.json of loadgen delivery-settings, which says whether the load test gave the copy the delivery settings the merges name, as the step's "+mergesFile+" settings_given then says (required with -merges-per-day)")
	mergeViews := fs.Int("merge-views", 0, fmt.Sprintf("views the run holds open on /ws/live while it publishes merges, each the Legion state (legion_issue) of an issue whose pull request is an open head of the deploy repository (0: %d for each multiple of -copy's copy.json, %d without one)", mergeViewsPerMultiple, mergeViewsPerMultiple))
	stepPartsFlag := fs.String("step-parts", "", "the parts the harness around this run runs and writes into -out, comma-separated; a missing or unread file leaves that part unmeasured: "+strings.Join(harnessParts, ", "))
	attributionStage := fs.Int("attribution-stage", 0, fmt.Sprintf("stored pull requests the run writes into the copy (-pg) as its window opens, after the warm-up, for delivery reconcile's next attribution pass to move inside the window in one transaction (0: none; else %d to %d): each credits the first issue of no repository, which its body trailer names, so the pass moves it to nobody and all their events are that issue's, one outbox lane; it needs -source mix and -attribution-repos", attributionPassFloor, delivery.AttributionResolveBatch))
	attributionReposFlag := fs.String("attribution-repos", "", "the comma-separated owner/name repositories -attribution-stage's stored pull requests are in, in turn")
	rf := registerReplayFlags(fs)
	mf := registerMixFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *harnessImage != "" && !campaignDigestRef(*harnessImage) {
		return fmt.Errorf("-harness-image-ref %q must be REF@sha256:<64 hex digits>", *harnessImage)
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
	var attributionRepos []string
	if *attributionStage != 0 {
		if err := checkAttributionStage(*attributionStage); err != nil {
			return err
		}
		if !fromMix {
			return fmt.Errorf("-attribution-stage stages a pass inside a saved mix's window: it needs -source %s", sourceMix)
		}
		var err error
		if attributionRepos, err = parseAttributionRepos(*attributionReposFlag); err != nil {
			return err
		}
	} else if *attributionReposFlag != "" {
		return errors.New("-attribution-repos belongs to -attribution-stage")
	}
	if replay && given["schedule"] {
		return fmt.Errorf("-schedule cannot be used with -source %s: a replay does not follow schedule factors", *source)
	}
	if given["schedule-start-minute"] && !fromMix {
		return fmt.Errorf("-schedule-start-minute applies only to -source mix")
	}
	var mixOnly []string
	for _, name := range append(mixFlagNames(), "plan") {
		if given[name] {
			mixOnly = append(mixOnly, "-"+name)
		}
	}
	bothSeeds := *loopSeedPath != "" && *seedPath != ""
	var baselineOnly []string
	for _, name := range []string{"baseline-events", "baseline-requests"} {
		if given[name] {
			baselineOnly = append(baselineOnly, "-"+name)
		}
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	mix, err := parseEventMix(*mixFlag)
	if err != nil {
		return err
	}
	loopMix := mix
	if *loopSeedPath != "" && (bothSeeds || given["loop-event-mix"]) {
		if loopMix, err = parseEventMix(*loopMixFlag); err != nil {
			return err
		}
	}
	routes, err := loadRouteMix(*routeFlag)
	if err != nil {
		return err
	}
	if *preflightMix != "" {
		if !validSubscriberMode(*preflightMix) || *routeFlag == "" || *loopSeedPath != "" || replay {
			return errors.New("-preflight-mix needs judged or reported, an explicit -route-mix and a single seed.json population")
		}
		return preflightRouteMix(ep, routes, *seedPath, *readersPath, *preflightMix, *rngSeed)
	}
	baselineRoutes := routes
	if bothSeeds {
		if baselineRoutes, err = loadRouteMix(""); err != nil {
			return err
		}
	}
	var sched schedule
	if !fromMix {
		sched, err = parseSchedule(*scheduleFlag)
		if err != nil {
			return err
		}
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
	var warmFrom time.Time
	if *warmupFrom != "" {
		least := *warmup
		if *warmupEndFile != "" {
			least = *warmupMin
		}
		at, err := parseWarmupFrom(*warmupFrom, least)
		if err != nil {
			return err
		}
		warmFrom = at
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
	case replay && *readersPath != "":
		return fmt.Errorf("-readers applies only to -source %s: a replay uses the bundle's own callers", sourceRequests)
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
	case *poll <= 0:
		return fmt.Errorf("-end-file-poll must be more than 0, not %s", *poll)
	case *warmupFrom != "" && !fromMix:
		return errors.New("-warmup-from applies only to -source mix")
	case *warmupFromFile != "" && (!fromMix || *warmupFrom != ""):
		return errors.New("-warmup-from-file applies only to -source mix, and without -warmup-from")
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
	case *goroutineInterval < sampleInterval:
		return fmt.Errorf("-goroutine-interval must be %s or more, the interval of the samples it is read with", sampleInterval)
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
	case *groupWarmup < 0:
		return fmt.Errorf("-group-warmup must be 0 or more")
	case given["group-warmup"] && routes.groupCount() == 0:
		return fmt.Errorf("-group-warmup applies only to a -route-mix whose rows run in groups (%s<n>), and %s has none", groupMarker, routes.Source)
	case routes.groupCount() > 0 && *groupWarmup > *warmup:
		return fmt.Errorf("-group-warmup %s is longer than -warmup %s: group 1's warm-up is the last of the step's", *groupWarmup, *warmup)
	case routes.groupCount() > 0 && groupJudged(routes.groupCount(), *duration, *groupWarmup) <= 0:
		return fmt.Errorf("-duration %s leaves no judged minutes to the %d groups of %s once the later groups' warm-ups of %s are out of it", *duration, routes.groupCount(), routes.Source, *groupWarmup)
	case (*warmupEndFile != "" || *windowEndFile != "") && routes.fixedWindow():
		return fmt.Errorf("-warmup-end-file and -window-end-file cannot be used with %s: its groups or its slow readers are laid out over a window fixed at the step's start", routes.Source)
	}
	stepParts, err := parseStepParts(*stepPartsFlag)
	if err != nil {
		return err
	}
	var listenerPlan *listenerPopulation
	if *listenerCensusPath != "" {
		if replay || *loopSeedPath != "" || ef.allowForeign || *events != 0 || *warmup != 0 || *editors != 0 || *live > 0 || *restartAt != 0 || *warmupEndFile != "" || *windowEndFile != "" {
			return errors.New("--listener-census needs a local read-only run with --warmup 0 and no editors, dashboard sockets or in-window restart")
		}
		*live = 0
		listenerPlan, err = readListenerPopulation(*listenerCensusPath, *sessions, *duration)
		if err != nil {
			return err
		}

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
	if *name == "" {
		*name = filepath.Base(filepath.Clean(*out))
	}
	if !stepNamePattern.MatchString(*name) {
		return fmt.Errorf("-name must contain at most 184 ASCII letters, digits, '.', '_' or '-': the user agent must fit Dispatch's 256-byte access-log field with a uint64 sequence and the longest conditional tag")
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
	var readers []string
	switch {
	case fromMix:
		o, err := mf.options(*rngSeed)
		if err != nil {
			return err
		}
		o, err = mf.scheduleOptions(o, *scheduleFlag, *duration)
		if err != nil {
			return err
		}
		if given["plan"] {
			plan, err := dryMixPlan(o, *duration)
			if err != nil {
				return err
			}
			if o.planSHA256, err = checkMixPlan(*planPath, plan); err != nil {
				return err
			}
		}
		if ms, err = newMixSetup(o, mixPools{}); err != nil {
			return err
		}
		ms.opt.loadSeconds = warmup.Seconds() + ms.plannedLoadSeconds(*duration)
		if ms.registered < 1 {
			return fmt.Errorf("-mix %s at -mix-hour %s times -session-multiple %g and -registered-session-multiple %g registers no live session", o.mixPath, o.hour, o.sessions, o.registered)
		}
		*sessions, *live = ms.registered, ms.liveSockets
	case replay:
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
		if readers, err = readReaders(*readersPath); err != nil {
			return err
		}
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
			if err := bindRouteSeedIDs(routes, ""); err != nil {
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
			if err := bindRouteSeedIDs(baselineRoutes, *seedPath); err != nil {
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
			sf = loop.seedFile()
		}
	}
	var tokens personTokens
	if routesUse(identityToken, routes, baselineRoutes) {
		if *tokensPath, err = personalTokenPath(ep, ef.allowForeign, *tokensPath, "-tokens"); err != nil {
			return err
		}
		if tokens, err = readTokens(*tokensPath); err != nil {
			return err
		}
	}
	if routesUseIssueList(routes, baselineRoutes) {
		if *issueListCorpusPath == "" {
			*issueListCorpusPath = filepath.Join(loadtestRoot(), issueListCorpusFileName)
		}
		corpus, err := readIssueListCorpus(*issueListCorpusPath)
		if err != nil {
			return err
		}
		if err := bindIssueList(corpus, *issueListCorpusPath, routes, baselineRoutes); err != nil {
			return err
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
	standIns, err := parseStandIns(*standInsFlag)
	if err != nil {
		return err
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
	if *phaseProbe != "" && (ms == nil || ms.opt.phaseCopies == 0) {
		return errors.New("-phase-probe belongs to a saved-mix pre-window phase (-phase-copies)")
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
		journal: journal,
		ep:      ep, allowForeign: ef.allowForeign, name: *name, out: *out, seedPath: *seedPath,
		phaseProbe:   *phaseProbe,
		loopSeedPath: *loopSeedPath, loop: loop,
		pollsSeedPath: *pollsSeedPath, polls: polls,
		bothSeeds: bothSeeds, loopMix: loopMix, baselineRoutes: baselineRoutes,
		baselineEvents: *baselineEvents, baselineRequests: *baselineRequests,
		sessions: *sessions, events: *events, requests: *requests,
		warmup: *warmup, groupWarmup: *groupWarmup, warmupMin: *warmupMin, warmupEndFile: *warmupEndFile, warmupFrom: warmFrom, warmupFromFile: *warmupFromFile, windowEndFile: *windowEndFile, endFilePoll: *poll,
		duration: *duration, grace: *grace, mix: mix, routes: routes, tokens: tokens,
		readersPath: *readersPath, readers: readers, beforeGenerators: *beforeGenerators,
		listenerPopulation: listenerPlan,
		loopFactor:         *loopFactor, generatorRole: *generatorRole,

		human: *human, live: *live, liveResume: *liveResume, liveStale: *liveStale,
		restartAt: *restartAt, stackSh: stackSh, mentionFrac: *mentionFrac, mentions: *mentions,
		rngSeed: *rngSeed, natsConns: *natsConns, schedule: sched, recoveryRefP99: refP99,
		heapSamples: *heapSamples, unitStarts: *unitStarts, unitLife: *unitLife,
		loopListeners: loopEndpoints, driverTopics: *driverTopics, receiptDeadline: *receiptDeadline,
		buildCommit: *buildCommit, buildDirty: *buildDirty, boxBusyBefore: *boxBusyBefore, busyGate: gate,
		harnessCommit: *harnessCommit, harnessImageRef: *harnessImage,
		serverCPUs: serverCPUs, serverCPUCount: serverCPUCount, generatorCPUs: os.Getenv("LOADTEST_GENERATOR_CPUS"),
		xactInterval: *xactInterval, goroutineInterval: *goroutineInterval,
		editors:          editorConfig{editors: *editors, rate: *editorRate, docs: min(*editorDocs, max(*editors, 1))},
		args:             recordedArgs(fs),
		copyMeta:         copyMeta,
		replay:           rs,
		mixReplay:        ms,
		probe:            *probe,
		githubFake:       *githubFake,
		standIns:         standIns,
		merges:           mergesConfig{perDay: *mergesPerDay, headsPath: *mergeHeadsPath, heads: heads, views: *mergeViews, settingsGiven: settingsGiven},
		stepParts:        stepParts,
		attributionStage: *attributionStage,
		attributionRepos: attributionRepos,
	}, sf)
}

func personalTokenPath(ep endpoints, foreign bool, path, flagName string) (string, error) {
	if path != "" {
		return path, nil
	}
	if !foreign {
		root, err := filepath.EvalSymlinks(loadtestRoot())
		if err != nil {
			return "", fmt.Errorf("%s: resolve the default stack root: %w", flagName, err)
		}
		stack, err := filepath.EvalSymlinks(ep.stack)
		if err != nil {
			return "", fmt.Errorf("%s: resolve the selected stack: %w", flagName, err)
		}
		root, err = filepath.Abs(root)
		if err != nil {
			return "", err
		}
		stack, err = filepath.Abs(stack)
		if err != nil {
			return "", err
		}
		foreign = stack != filepath.Join(root, "stack.json")
	}
	if foreign {
		return "", fmt.Errorf("%s is required for another stack: personal tokens must be selected explicitly", flagName)
	}
	return filepath.Join(loadtestRoot(), tokensFileName), nil
}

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

func defaultLiveSockets(requests float64, s schedule) int {
	return max(1, int(math.Round(requests*s.maxFactor()/requestsPerLive)))
}

const redacted = "<redacted>"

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

type session struct {
	home    int
	watched []int
}

type reqRec struct {
	route        string
	value        string
	seq          uint64
	status       int
	code         string
	tolerated    bool
	transport    bool
	connFailure  string
	cut          bool
	cursor       string
	at           int64
	latency      time.Duration
	connWait     time.Duration
	answerBytes  int64
	decodedBytes int64
	whole        *wholeRead
}

type routeSummary struct {
	Count              int                     `json:"count"`
	Scheduled          int                     `json:"scheduled"`
	DroppedInflightCap int                     `json:"dropped_inflight_cap"`
	Failures           int                     `json:"failures"`
	Answered           int                     `json:"answered"`
	Tolerated          int                     `json:"tolerated,omitempty"`
	LatencyMs          stat                    `json:"latency_ms"`
	Status             map[string]int          `json:"status"`
	Codes              map[string]int          `json:"codes,omitempty"`
	TransportErrors    int                     `json:"transport_errors"`
	EarlyEnds          int                     `json:"early_ends,omitempty"`
	Refusals           map[string]int          `json:"refusals,omitempty"`
	Cursor             *cursorSummary          `json:"cursor,omitempty"`
	Whole              *wholeSummary           `json:"whole,omitempty"`
	LaterPages         *int                    `json:"later_pages,omitempty"`
	Values             map[string]routeSummary `json:"values,omitempty"`
}

type requestsSummary struct {
	TargetPerS         float64                 `json:"target_per_s"`
	Sent               int                     `json:"sent"`
	SentPerS           float64                 `json:"sent_per_s"`
	BelowTarget        bool                    `json:"below_target"`
	OK2xx              int                     `json:"ok_2xx"`
	DroppedInflightCap int                     `json:"dropped_inflight_cap"`
	LatencyMs          stat                    `json:"latency_ms"`
	ConnWaitMs         stat                    `json:"conn_wait_ms"`
	Refusals           refusalSummary          `json:"refusals"`
	Answered           int                     `json:"answered"`
	Routes             map[string]routeSummary `json:"routes"`
	LastSent           *time.Time              `json:"last_sent,omitempty"`
	PhaseReceipts      *phaseReceiptLedger     `json:"phase_receipts,omitempty"`
}

type summaryConfig struct {
	Step          string   `json:"step"`
	EventsPerS    float64  `json:"events_per_s"`
	Sessions      int      `json:"sessions"`
	RequestsPerS  float64  `json:"requests_per_s"`
	Live          int      `json:"live"`
	Dashboard     string   `json:"dashboard"`
	EventMix      eventMix `json:"event_mix"`
	RouteMix      string   `json:"route_mix"`
	Readers       string   `json:"readers,omitempty"`
	ReaderCount   int      `json:"reader_count,omitempty"`
	LoopSeed      string   `json:"loop_seed,omitempty"`
	LoopPlanID    string   `json:"loop_plan_id,omitempty"`
	PollsSeed     string   `json:"polls_seed,omitempty"`
	LoopFactor    float64  `json:"loop_factor,omitempty"`
	GeneratorRole string   `json:"generator_role,omitempty"`
	Human         float64  `json:"human"`
	WarmupS       float64  `json:"warmup_s"`
	DurationS     float64  `json:"duration_s"`
	GraceS        float64  `json:"grace_s"`
	RNGSeed       uint64   `json:"rng_seed"`
	NATSConns     int      `json:"nats_conns"`
	LiveResume    bool     `json:"live_resume"`
	LiveStale     int      `json:"live_stale"`
	Schedule      schedule `json:"schedule,omitempty"`
	Editors       int      `json:"editors"`
	EditorRate    float64  `json:"editor_rate"`
	EditorDocs    int      `json:"editor_docs"`
	RestartAtS    float64  `json:"restart_at_s"`
	MentionFrac   float64  `json:"mention_frac"`
	Mentions      int      `json:"mentions"`
	MarkerNonce   string   `json:"marker_nonce"`
	Source        string   `json:"source,omitempty"`
	ServerCPUs    string   `json:"server_cpus"`
	GeneratorCPUs string   `json:"generator_cpus"`
}

type sessionsSummary struct {
	Registered        int                     `json:"registered"`
	RegisterErrors    int                     `json:"register_errors"`
	HeartbeatErrors   int64                   `json:"heartbeat_errors"`
	NATSSubscriptions int                     `json:"nats_subscriptions"`
	NATSConnections   int                     `json:"nats_connections"`
	Delivery          *sessionDeliverySummary `json:"delivery,omitempty"`
	StreamConsumers   streamConsumers         `json:"stream_consumers"`
	ActiveAtWindowEnd *int64                  `json:"active_at_window_end"`
	ActiveError       string                  `json:"active_error,omitempty"`
	Listed            *listedSessions         `json:"listed,omitempty"`
}

type summary struct {
	Config          summaryConfig        `json:"config"`
	Events          eventsSummary        `json:"events"`
	Requests        requestsSummary      `json:"requests"`
	Warmup          warmupRecord         `json:"warmup"`
	Window          windowRecord         `json:"window"`
	Populations     []populationSummary  `json:"populations,omitempty"`
	Resources       *resourcesSummary    `json:"resources"`
	CommitOrderLock lockSummary          `json:"commit_order_lock"`
	XIDHolds        *xactSummary         `json:"xid_holds"`
	UngrantedLocks  ungrantedSummary     `json:"ungranted_locks"`
	Sessions        sessionsSummary      `json:"sessions"`
	BoxBusyBefore   *float64             `json:"box_busy_before"`
	BoxBusyGate     *float64             `json:"box_busy_gate"`
	LoopSessions    *loopSessionsSummary `json:"loop_sessions,omitempty"`
	Live            liveSummary          `json:"live"`
	LiveBytes       int64                `json:"live_bytes"`
	Metrics         metricsSummary       `json:"metrics"`
	Recovery        *recoverySummary     `json:"recovery,omitempty"`
	LiveReconnects  *reconnectSummary    `json:"live_reconnects"`
	Restart         *restartSummary      `json:"restart"`
	CommentMentions *mentionSummary      `json:"comment_mentions"`
	Editors         *editorsSummary      `json:"editors"`
	Rooms           *roomsSummary        `json:"rooms"`
	StackExits      []stackExit          `json:"stack_exits,omitempty"`
	Pacing          *pacingSummary       `json:"pacing"`
	SetAside        *setAsideSummary     `json:"set_aside,omitempty"`
	Accept          *acceptSummary       `json:"accept"`
	Replay          *replayRecord        `json:"replay,omitempty"`
	Mix             *mixRecord           `json:"mix,omitempty"`
	Loop            *loopRun             `json:"loop,omitempty"`
	Minutes         []minuteFailures     `json:"minutes,omitempty"`
	Parts           []string             `json:"parts,omitempty"`
}

type populationSummary struct {
	Name         string          `json:"name"`
	Seed         string          `json:"seed"`
	EventMix     eventMix        `json:"event_mix"`
	RouteMix     string          `json:"route_mix"`
	EventsPerS   float64         `json:"events_per_s"`
	RequestsPerS float64         `json:"requests_per_s"`
	Events       eventsSummary   `json:"events"`
	Requests     requestsSummary `json:"requests"`
}

type metaFile struct {
	Step                 string            `json:"step"`
	Args                 []string          `json:"args"`
	Start                time.Time         `json:"start"`
	ListsS               *float64          `json:"lists_s,omitempty"`
	WindowStart          time.Time         `json:"window_start"`
	WindowEnd            time.Time         `json:"window_end"`
	End                  time.Time         `json:"end,omitzero"`
	Nproc                int               `json:"nproc"`
	CPUModel             string            `json:"cpu_model"`
	Kernel               string            `json:"kernel"`
	BoxBusyBefore        *float64          `json:"box_busy_before"`
	BoxBusyBeforeWindowS float64           `json:"box_busy_before_window_s"`
	BoxBusyGate          *float64          `json:"box_busy_gate"`
	BoxBusyGateReadings  []float64         `json:"box_busy_gate_readings"`
	BoxBusyGateMax       *float64          `json:"box_busy_gate_max"`
	GOMAXPROCS           string            `json:"gomaxprocs"`
	GOMAXPROCSError      string            `json:"gomaxprocs_error,omitempty"`
	ServerCPUs           string            `json:"server_cpus"`
	ServerCPUCount       *int              `json:"server_cpu_count"`
	GeneratorCPUs        string            `json:"generator_cpus"`
	CPUQuota             *string           `json:"cpu_quota"`
	QuotaCPUs            *int              `json:"quota_cpus"`
	PostgresVersion      string            `json:"postgres_version"`
	PostgresVersionError string            `json:"postgres_version_error,omitempty"`
	BuildCommit          string            `json:"build_commit"`
	BuildDirty           bool              `json:"build_dirty"`
	HarnessCommit        string            `json:"harness_commit"`
	HarnessDirty         *bool             `json:"harness_dirty,omitempty"`
	HarnessImageRef      string            `json:"harness_image_ref"`
	DispatchCommit       string            `json:"dispatch_commit"`
	DispatchBinarySHA256 string            `json:"dispatch_binary_sha256"`
	DispatchBuild        json.RawMessage   `json:"dispatch_build,omitempty"`
	SeedMeta             json.RawMessage   `json:"seed_meta,omitempty"`
	Stack                string            `json:"stack"`
	PGDirect             bool              `json:"pg_direct"`
	EnvoyRTT             string            `json:"envoy_rtt"`
	AllowForeign         bool              `json:"allow_foreign"`
	PIDs                 map[string]int    `json:"pids"`
	MarkerNonce          string            `json:"marker_nonce"`
	PGClock              *pgClocks         `json:"pg_clock,omitempty"`
	Copy                 json.RawMessage   `json:"copy,omitempty"`
	Replay               *replayMetaRecord `json:"replay,omitempty"`
}

func execute(cfg runConfig, sf seedFile) error {
	launched := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logf, err := os.Create(filepath.Join(cfg.out, "run.log"))
	if err != nil {
		return err
	}
	defer logf.Close()
	lg := newLogger("run", os.Stderr, logf)
	if cfg.phaseProbe != "" {
		stop, ready, err := servePhaseProbe(context.Background(), cfg.phaseProbe)
		if err != nil {
			return err
		}
		defer stop()
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	nonce := newMarkerNonce()
	schedText := "none"
	if len(cfg.schedule) > 0 {
		schedText = cfg.schedule.String()
	}
	lg.Printf("config: step=%s source=%s sessions=%d events=%g/s requests=%g/s schedule=%s event-mix=%s route-mix=%s warmup=%s duration=%s grace=%s human=%.2f live=%d live-resume=%t live-stale=%d restart-at=%s mention-frac=%.2f mentions=%d rng-seed=%d xact-interval=%s goroutine-interval=%s editors=%d editor-rate=%g editor-docs=%d heap-samples=%t marker-nonce=%s",
		cfg.name, cfg.sourceName(), cfg.sessions, cfg.events, cfg.requests, schedText, cfg.writeMix().Name, cfg.routes.Source, cfg.warmup, cfg.duration, cfg.grace, cfg.human,
		cfg.live, cfg.liveResume, cfg.liveStale, cfg.restartAt, cfg.mentionFrac, cfg.mentions, cfg.rngSeed, cfg.xactInterval, cfg.goroutineInterval,
		cfg.editors.editors, cfg.editors.rate, cfg.editors.docs, cfg.heapSamples, formatNonce(nonce))
	if cfg.loop != nil {
		lg.Printf("loop seed %s: %d proposals of project %s, plan %s", cfg.loopSeedPath, len(cfg.loop.Proposals), cfg.loop.Project, cfg.loop.PlanID)
	}
	if cfg.mixReplay != nil && cfg.mixReplay.opt.planSHA256 != "" {
		lg.Printf("mix: the run sends the load of the plan file of SHA-256 %s", cfg.mixReplay.opt.planSHA256)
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
	var dashboard, dashURL string
	if cfg.mixReplay == nil || cfg.mixReplay.opt.phaseCopies == 0 {
		if dashboard, dashURL, err = probeDashboard(ctx, cfg.ep.dispatch); err != nil {
			return err
		}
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
	if routesUseHole(eventHeadHole, cfg.routes, cfg.baselineRoutes) {
		if cfg.eventHead, err = readEventHead(ctx, cfg.ep.pg); err != nil {
			return err
		}
		lg.Printf("event head: {%s} is event id %s, the newest when the run began", eventHeadHole, cfg.eventHead)
	}
	logSamplerStart(lg, cfg.ep)
	st := newStep(cfg, sf, lg, nonce)
	st.pods = newDispatchPods(cfg.ep)
	if st.podsAtStart, err = st.pods.find(ctx); err != nil {
		return err
	}
	for _, p := range st.podsAtStart {
		lg.Printf("Dispatch pod %s: profiles from %s", p.name, redactURL(p.pprof))
	}
	for _, p := range st.pops {
		lg.Printf("population %s: seed %s, %g events/s with mix %s, %g requests/s over %s, streams %d and %d",
			p.name, p.seedPath, p.events, p.mix.Name, p.requests, p.routes.Source, p.eventStream, p.requestStream)
	}
	a := newAPI(cfg.ep.dispatch, cfg.ep.token, driverIdleConns)
	a.journal = cfg.journal
	defer a.client.CloseIdleConnections()
	if cfg.mixReplay != nil {
		if err := checkMovedRoutes(ctx, a, cfg.mixReplay.changes); err != nil {
			return err
		}
		served, err := servedRoutes(ctx, a)
		if err != nil {
			return err
		}
		cfg.mixReplay.moveAddresses(served)
		if err := cfg.mixReplay.missingRoutes(served); err != nil {
			return err
		}
		if err := st.prepareCloses(ctx, a); err != nil {
			return err
		}
		if err := st.preparePersonClaims(ctx, a); err != nil {
			return err
		}
		if err := st.prepareMix(ctx); err != nil {
			return err
		}
		if err := st.prepareMixCallers(ctx); err != nil {
			return err
		}
		if err := st.mix.setup.measureRedraws(ctx, a, lg); err != nil {
			return err
		}
		if err := st.mix.setup.measureSizedReads(ctx, a, st.mix.ids, lg); err != nil {
			return err
		}
		if err := st.primeAgentSessions(ctx, a, st.cfg.mixReplay.opt.multiple()); err != nil {
			return err
		}
	}
	if err := st.readLaterPages(ctx, a); err != nil {
		return err
	}
	if cfg.replay != nil {
		if err := st.prepareReplay(ctx, a); err != nil {
			return err
		}
		meta.Replay = &st.replay.meta
	} else if err := a.primeConditionalRoutes(ctx, st); err != nil {
		return err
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
	if err := st.checkSubscribers(ctx, a, reg); err != nil {
		cancel()
		return err
	}
	var census *censusRegistrar
	if cfg.listenerPopulation != nil {
		census = &censusRegistrar{plan: cfg.listenerPopulation, listener: reg.listener, log: lg}
		if err := census.start(ctx, sf.Issues[0]); err != nil {
			cancel()
			return err
		}
		if err := census.readBack(ctx, "start"); err != nil {
			cancel()
			return err
		}
	}
	lp := st.startLoopSessions(ctx, ns)
	var stopLoop func()
	if lp != nil {
		stopLoop = sync.OnceFunc(lp.stop)
		defer func() {
			cancel()
			stopLoop()
		}()
	}
	if cfg.beforeGenerators != "" {
		lg.Print("running -before-generators command")
		if err := runBeforeGenerators(ctx, cfg.beforeGenerators, lg.Writer()); err != nil {
			cancel()
			return err
		}
		if !cfg.allowForeign {
			stack, err := loadStack(cfg.ep.stack)
			if err != nil {
				cancel()
				return fmt.Errorf("read stack after -before-generators: %w", err)
			}
			pids := stack.PIDs.byName()
			for _, name := range []string{"dispatch", "postgres"} {
				st.cfg.ep.pids[name] = pids[name]
			}
			meta.PIDs = st.cfg.ep.pids
			meta.GOMAXPROCS, meta.GOMAXPROCSError = readDispatchGOMAXPROCS(meta.PIDs["dispatch"])
			if err := gomaxprocsRefusal(meta); err != nil {
				writeJSONFile(filepath.Join(cfg.out, "meta.json"), meta, metaMode, lg)
				lg.Print(err)
				cancel()
				return err
			}
		}
	}

	if cfg.warmupFromFile != "" {
		if err := st.awaitWarmupFrom(ctx, &meta, launched); err != nil {
			cancel()
			return err
		}
	}
	ed := st.startEditors(ctx)
	st.beginLoad(&meta, launched)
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
	winCtx, endWindow := context.WithCancel(ctx)
	defer endWindow()
	go func() {
		if _, ok := st.windowEnd.wait(ctx); ok {
			if _, by := st.windowEnd.endedAs(); by == endedByFile {
				endWindow()
			}
		}
	}()
	var censusEnd chan error
	if census != nil {
		censusEnd = make(chan error, 1)
		go func() {
			if !sleepUntil(ctx, st.winEnd) {
				censusEnd <- ctx.Err()
				return
			}
			censusEnd <- census.readBack(ctx, "end")
		}()
	}

	live := st.startDashboard(ctx, dashURL, a)
	accessProbe := st.startAccessProbe(ctx)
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
		generators = append(generators, st.startLiveOpens(ctx, live, st.pops[0].reqs))
		mixSockets = st.startDocSockets(ctx)
	}
	if ed != nil {
		ed.startTyping(ctx, st)
	}
	pr := st.startProbes(ctx, winCtx, ns.pulls)

	if winStart, _ := st.warm.wait(ctx); st.winStart.IsZero() {
		st.setWindow(winStart)
	}
	if st.mix != nil {
		st.mix.sessions.measure(st.winStart, nil)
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
	var standInsServed chan map[string]json.RawMessage
	if len(cfg.standIns) > 0 {
		standInsServed = make(chan map[string]json.RawMessage, 1)
		go func() {
			standInsServed <- readStandInsServedAt(ctx, standInsClient(), cfg.standIns, st.winStart, st.windowEnd.waitUntil)
		}()
	}
	if merges != nil {
		merges.publish(winCtx, st.winStart, st.winEnd)
	}
	var listed chan *listedSessions
	if st.mix != nil && st.mix.setup.registered < st.mix.setup.sessions {
		listed = make(chan *listedSessions, 1)
		go func() {
			inWindow, done := context.WithDeadline(winCtx, st.winEnd)
			defer done()
			listed <- watchListedSessions(inWindow, a, listedSessionsEvery)
		}()
	}
	var staged chan struct{}
	if cfg.attributionStage > 0 {
		staged = make(chan struct{})
		go func() {
			defer close(staged)
			st.stageAttributionAtWindow(ctx)
		}()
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
	if staged != nil {
		<-staged
	}
	if unitsDone != nil {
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
	if standInsServed != nil {
		writeJSONFile(filepath.Join(cfg.out, standInsServedStartFile), <-standInsServed, 0o644, lg)
	}
	if merges != nil {
		merges.finish(cfg.out, lg)
	}
	var censusErr error
	if censusEnd != nil {
		censusErr = <-censusEnd
	}
	pr.wait()
	sleepUntil(ctx, st.framesUntil())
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
	if stopLoop != nil {
		stopLoop()
	}
	if censusErr != nil {
		return censusErr
	}
	st.windowEnded(&meta)
	_, endedBy := st.windowEnd.endedAs()
	lg.Printf("window ended at %s, by its %s", st.winEnd.UTC().Format(time.RFC3339), endedBy)

	sum := st.buildSummary(ns, lp, reg, live, ed, pr, liveSocketsOpen)
	sum.BoxBusyBefore, sum.BoxBusyGate = meta.BoxBusyBefore, meta.BoxBusyGate
	sum.Sessions.ActiveAtWindowEnd = activeAtEnd
	if listed != nil {
		sum.Sessions.Listed = <-listed
	}
	if activeErr != nil {
		sum.Sessions.ActiveError = activeErr.Error()
	}
	writeJSONFile(filepath.Join(cfg.out, "summary.json"), sum, 0o644, lg)
	if st.mix != nil {
		if err := st.mix.failed.write(cfg.out); err != nil {
			lg.Printf("write %s: %v", failedRequestsFile, err)
		}
	}
	if cfg.replay == nil {
		if err := st.writeWindowRequests(); err != nil {
			return fmt.Errorf("write %s: %w", windowRequestsFile, err)
		}
	}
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
	st.reportAgentSessions()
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

func runBeforeGenerators(ctx context.Context, command string, output io.Writer) error {
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("-before-generators: %w", err)
	}
	return nil
}

func checkPreflightMix(m routeMix) error {
	for _, rt := range m.Routes {
		if rt.Identity == identityToken {
			return fmt.Errorf("route mix %s: %s reads with a person's own token, which the preflight does not load", m.Source, rt.Name)
		}
		for _, hole := range rt.holes {
			if hole != laterPageHole && !slices.Contains(seedPlaceholders, hole) && !isRouteSeedID(hole) {
				return fmt.Errorf("route mix %s: %s uses {%s}, which the preflight does not fill", m.Source, rt.Name, hole)
			}
		}
	}
	return nil
}

func preflightRouteMix(ep endpoints, routes routeMix, seedPath, readersPath, mode string, seed uint64) error {
	if err := checkPreflightMix(routes); err != nil {
		return err
	}
	if seedPath == "" {
		seedPath = filepath.Join(loadtestRoot(), "seed.json")
	}
	sf, err := readSeed(seedPath)
	if err != nil {
		return err
	}
	if err := checkRouteMixSeed(routes, nil); err != nil {
		return err
	}
	if err := bindRouteSeedIDs(routes, seedPath); err != nil {
		return err
	}
	readers, err := readReaders(readersPath)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	a := newAPI(ep.dispatch, ep.token, 1)
	defer a.client.CloseIdleConnections()
	a.client.CheckRedirect = refuseRedirect
	return preflightRoutes(ctx, a, routes, sf, readers, mode, seed, os.Stdout)
}

func preflightRoutes(ctx context.Context, a *api, routes routeMix, sf seedFile, readers []string, mode string, seed uint64, out io.Writer) error {
	if err := routes.readLaterPages(ctx, a, sf.Issues); err != nil {
		return err
	}
	rng := rand.New(rand.NewPCG(seed, requestStream))
	for _, rt := range routes.Routes {
		path := rt.render(sf.Issues[rng.IntN(len(sf.Issues))], sf.Projects[rng.IntN(len(sf.Projects))], rng, "")
		who := rt.reader(readers, rng)
		rt.Conditional = false
		res := rt.call(ctx, a, path, who, "loadgen-preflight/1")
		if res.err != nil {
			return fmt.Errorf("preflight %s: %w", rt.Name, res.err)
		}
		if res.status != http.StatusOK && !reportedSubscriberRefusal(rt.Template, mode, res) {
			return fmt.Errorf("preflight %s: HTTP %d %s, want 200", rt.Name, res.status, res.errorCode())
		}
		if _, err := fmt.Fprintf(out, "preflight %s: HTTP %d %s\n", rt.Name, res.status, res.errorCode()); err != nil {
			return err
		}
	}
	return nil
}

func reportedSubscriberRefusal(template, mode string, res callResult) bool {
	route := verdictHole.ReplaceAllStringFunc(routeTemplatePath(template), func(hole string) string {
		if hole == "{key}" || hole == "{largest_asks_key}" {
			return "{key}"
		}
		return "{id}"
	})
	return reportOnly("GET "+route, mode) && res.status == http.StatusServiceUnavailable &&
		(res.code == apicode.EnvoyUnavailable.Name() || res.code == apicode.EnvoyRefilling.Name())
}

type step struct {
	cfg                     runConfig
	lg                      *log.Logger
	nonce                   int64
	sf                      seedFile
	pops                    []*population
	ids                     []string
	marker                  atomic.Int64
	inflight                atomic.Int64
	requestSeq              atomic.Uint64
	start, winStart, winEnd time.Time
	warm, windowEnd         *spanEnd
	groups                  []groupSpan
	consumers               streamConsumers
	restart                 *restarter
	replay                  *replayRun
	mix                     *mixRun
	pods                    *dispatchPods
	podsAtStart             []dispatchPod
}

const (
	populationBaseline = "baseline"
	populationLoop     = "loop"
)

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

func instanceStream(streams uint64, i int) uint64 { return streams<<32 | uint64(i) }

type population struct {
	name                       string
	seedPath                   string
	sf                         seedFile
	loop                       *loopSeed
	polls                      *pollsSeed
	mix                        eventMix
	routes                     routeMix
	events, requests           float64
	eventStream, requestStream uint64
	active                     int
	sessions                   []session
	watchers                   [][]int
	wr                         *writer
	writes                     *collector[writeRec]
	eventPace                  *pacer
	reqs                       *requestLoad
	ws                         []writeRec
	rs                         []reqRec
	sent                       requestSendSnapshot
}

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

func newStep(cfg runConfig, sf seedFile, lg *log.Logger, nonce int64) *step {
	switch {
	case cfg.replay != nil:
		return newReplayStep(cfg, lg, nonce)
	case cfg.mixReplay != nil:
		return newMixStep(cfg, lg, nonce)
	}
	stable := cfg.sessions
	if cfg.listenerPopulation != nil {
		stable -= cfg.listenerPopulation.churn
	}
	st := &step{cfg: cfg, sf: sf, lg: lg, nonce: nonce, ids: make([]string, stable)}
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
		cfg.events, cfg.requests, eventStream, requestStream, stable)

	if cfg.loop == nil {
		pop.polls = cfg.polls
	}
	st.pops = []*population{pop}
	return st
}

func (st *step) loopPop() *population {
	for _, p := range st.pops {
		if p.loop != nil {
			return p
		}
	}
	return nil
}

func (p *population) issueTopic(i int) string { return issueTopicOf(p.sf.Issues[i].Key) }

func (p *population) topics(s session) []string {
	out := make([]string, 0, len(s.watched))
	for _, w := range s.watched {
		out = append(out, p.issueTopic(w))
	}
	return out
}

func issueTopicOf(key string) string { return "notifications.dispatch.issue." + key + ".>" }

// beginLoad starts the warm-up and writes the load's start to meta.json at once, since the command
// that launched the run counts its own times from it.
func (st *step) beginLoad(meta *metaFile, launched time.Time) {
	st.openWindow(time.Now())
	meta.Start = st.start
	if st.cfg.mixReplay != nil && meta.ListsS == nil {
		st.listsMade(meta, launched)
	}
	writeJSONFile(filepath.Join(st.cfg.out, "meta.json"), *meta, metaMode, st.lg)
}

func (st *step) listsMade(meta *metaFile, launched time.Time) {
	took := time.Since(launched).Round(time.Millisecond).Seconds()
	meta.ListsS = &took
	st.lg.Printf("lists: made from the copy in %.0f s from the command's start", took)
}

// awaitWarmupFrom writes lists_s to meta.json, by which the launcher knows that it can start the other
// load, and takes the time that both warm-ups count from out of the file that the launcher then makes.
func (st *step) awaitWarmupFrom(ctx context.Context, meta *metaFile, launched time.Time) error {
	st.listsMade(meta, launched)
	writeJSONFile(filepath.Join(st.cfg.out, "meta.json"), *meta, metaMode, st.lg)
	least := st.cfg.warmup
	if st.cfg.warmupEndFile != "" {
		least = st.cfg.warmupMin
	}
	for last := time.Now().Add(warmupFromWait); ; {
		b, err := os.ReadFile(st.cfg.warmupFromFile)
		if text, whole := strings.CutSuffix(string(b), "\n"); err == nil && whole {
			if st.cfg.warmupFrom, err = parseWarmupFrom(text, least); err != nil {
				return fmt.Errorf("-warmup-from-file %s: %w", st.cfg.warmupFromFile, err)
			}
			return nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !time.Now().Before(last) {
			return fmt.Errorf("-warmup-from-file %s gave no time within %s of the lists' end, so no load was sent", st.cfg.warmupFromFile, warmupFromWait)
		}
		if !sleepUntil(ctx, time.Now().Add(time.Second)) {
			return ctx.Err()
		}
	}
}

func parseWarmupFrom(text string, least time.Duration) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("-warmup-from %q is not an RFC 3339 time", text)
	}
	if !time.Now().Before(at.Add(least)) {
		return time.Time{}, fmt.Errorf("-warmup-from %s and a warm-up of %s leave none of it: the window would open before the load starts", text, least)
	}
	return at, nil
}

func (st *step) openWindow(start time.Time) {
	st.start = start
	from := cmp.Or(st.cfg.warmupFrom, start)
	st.warm = newWarmupGate(from, st.cfg.warmupMin, st.cfg.warmup, st.cfg.warmupEndFile, st.cfg.endFilePoll, !st.cfg.warmupFrom.IsZero())
	st.windowEnd = newWindowEnd(st.warm, st.cfg.duration, st.cfg.windowEndFile, st.cfg.endFilePoll)
	if st.cfg.restartAt > 0 {
		st.restart = &restarter{stackSh: st.cfg.stackSh, done: make(chan struct{}), sum: restartSummary{AtS: st.cfg.restartAt.Seconds()}}
	}
	if winStart, ok := st.warm.ended(); ok {
		st.setWindow(winStart)
	}
}

func (st *step) setWindow(winStart time.Time) {
	st.winStart, st.winEnd = winStart, winStart.Add(st.cfg.duration)
	if st.restart != nil {
		st.restart.at = winStart.Add(st.cfg.restartAt)
	}
	if st.mix != nil {
		st.mix.winEnd = st.winEnd.UnixNano()
	}
	st.groups = groupSpans(st.cfg.routes.groupCount(), st.winStart, st.winEnd, st.cfg.groupWarmup)
}

func (st *step) windowEnded(meta *metaFile) {
	if end, ok := st.windowEnd.ended(); ok {
		st.winEnd = end
	}
	meta.WindowEnd = st.winEnd
	if st.mix != nil {
		st.mix.winEnd = st.winEnd.UnixNano()
	}
}

func (st *step) framesUntil() time.Time {
	end := st.winEnd
	if st.windowEnd != nil {
		if ended, ok := st.windowEnd.ended(); ok {
			end = ended
		}
	}
	return end.Add(st.cfg.receiptDeadline)
}

func (st *step) ratePlan(base float64) []rateSegment {
	return ratePlan(base, st.start, st.winStart, st.cfg.schedule)
}

func (st *step) schedulePlan(base float64, start, winStart, _ time.Time) []rateSegment {
	return ratePlan(base, start, winStart, st.cfg.schedule)
}

type knownWindow func(t time.Time) (winStart, winEnd time.Time, ok bool)

func (st *step) windowAt(t time.Time) (winStart, winEnd time.Time, ok bool) {
	if st.warm == nil {
		return st.winStart, st.winEnd, !t.Before(st.winStart)
	}
	if winStart, ok = st.warm.endBy(t); !ok {
		return time.Time{}, time.Time{}, false
	}
	winEnd, _ = st.windowEnd.endBy(t)
	return winStart, winEnd, true
}

func (st *step) inWindow(t time.Time) bool {
	winStart, winEnd, ok := st.windowAt(t)
	return ok && inWindow(t, winStart, winEnd)
}

func (st *step) requestPlan(p *population) []rateSegment {
	return st.requestPlanOf(p)(p.requests, st.start, st.winStart, st.winEnd)
}

func (st *step) requestPlanOf(p *population) func(base float64, start, winStart, winEnd time.Time) []rateSegment {
	return func(base float64, start, winStart, winEnd time.Time) []rateSegment {
		return st.grouped(p, start, st.schedulePlan(base, start, winStart, winEnd))
	}
}

func (st *step) grouped(p *population, start time.Time, plan []rateSegment) []rateSegment {
	if len(st.groups) == 0 || p.routes.groupCount() == 0 {
		return plan
	}
	running := []rateSegment{{from: start, rate: p.routes.running(0) / p.routes.total}}
	for _, s := range st.groups {
		running = append(running, rateSegment{from: s.Start, rate: p.routes.running(s.Group) / p.routes.total})
	}
	return scalePlan(plan, running)
}

func (st *step) requestGroup(at time.Time) (group int, judged bool) {
	if len(st.groups) == 0 {
		return 0, st.inWindow(at)
	}
	for _, s := range st.groups {
		if !at.Before(s.Start) && at.Before(s.To) {
			return s.Group, !at.Before(s.From)
		}
	}
	return 0, false
}

func (st *step) judgedShare(p *population) float64 {
	if len(st.groups) == 0 || p.routes.groupCount() == 0 {
		return 1
	}
	judged := 0.0
	for _, s := range st.groups {
		judged += p.routes.running(s.Group) * s.To.Sub(s.From).Seconds()
	}
	return judged / (p.routes.total * st.winEnd.Sub(st.winStart).Seconds())
}

func exactNanoseconds(d time.Duration) *big.Rat { return new(big.Rat).SetInt64(int64(d)) }

func overlapIntegral(plan []rateSegment, s groupSpan) *big.Rat {
	sum := new(big.Rat)
	for i, seg := range plan {
		from, to := seg.from, s.To
		if from.Before(s.From) {
			from = s.From
		}
		if i+1 < len(plan) && plan[i+1].from.Before(to) {
			to = plan[i+1].from
		}
		if from.Before(to) {
			rate := new(big.Rat).SetFloat64(seg.rate)
			sum.Add(sum, rate.Mul(rate, exactNanoseconds(to.Sub(from))))
		}
	}
	return sum
}

func (st *step) targetIsProduct(p *population) bool {
	if len(st.groups) == 0 {
		return true
	}
	factors := st.ratePlan(1)
	scheduled := overlapIntegral(factors, groupSpan{From: st.winStart, To: st.winEnd})
	judged, running := new(big.Rat), new(big.Rat)
	if p.routes.groupCount() == 0 {
		for _, s := range st.groups {
			judged.Add(judged, overlapIntegral(factors, s))
		}
		return judged.Cmp(scheduled) == 0
	}
	for _, s := range st.groups {
		weight := new(big.Rat).SetFloat64(p.routes.running(s.Group))
		judged.Add(judged, new(big.Rat).Mul(weight, overlapIntegral(factors, s)))
		running.Add(running, weight.Mul(weight, exactNanoseconds(s.To.Sub(s.From))))
	}
	judged.Mul(judged, exactNanoseconds(st.winEnd.Sub(st.winStart)))
	return judged.Cmp(running.Mul(running, scheduled)) == 0
}

func (st *step) populationRequestTarget(p *population) float64 {
	plan := st.requestPlan(p)
	overflowed := p.routes.groupCount() > 0 && !finite(p.routes.total) ||
		slices.ContainsFunc(plan, func(seg rateSegment) bool { return !finite(seg.rate) })
	if overflowed || st.targetIsProduct(p) {
		return p.requests * st.judgedShare(p) * st.cfg.schedule.meanFactor()
	}
	expected := new(big.Rat)
	for _, s := range st.groups {
		expected.Add(expected, overlapIntegral(plan, s))
	}
	target, _ := expected.Quo(expected, exactNanoseconds(st.winEnd.Sub(st.winStart))).Float64()
	return target
}

func (st *step) requestTarget() float64 {
	if len(st.groups) == 0 {
		return st.cfg.requests * st.cfg.schedule.meanFactor()
	}
	target := 0.0
	for _, p := range st.pops {
		target += st.populationRequestTarget(p)
	}
	return target
}

func inWindow(t, winStart, winEnd time.Time) bool { return !t.Before(winStart) && t.Before(winEnd) }

const endFilePoll = 10 * time.Second

const warmupFromWait = 15 * time.Minute

const fullMinuteUsage = "the window opens on the first full clock minute at or after the warm-up's end, since Cloud Monitoring reads an instance's CPU in full clock minutes"

const (
	endedByFile           = "file"
	warmupEndedByBound    = "bound"
	windowEndedByDuration = "duration"
)

type warmupRecord struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end,omitzero"`
	EndedBy string    `json:"ended_by,omitempty"`
	MinS    float64   `json:"min_s"`
	MaxS    float64   `json:"max_s"`
}

type windowRecord struct {
	EndedBy string    `json:"ended_by,omitempty"`
	End     time.Time `json:"end,omitzero"`
}

type spanEnd struct {
	after           *spanEnd
	start           time.Time
	minimum, length time.Duration
	every           time.Duration
	file            string
	fullMinute      bool
	boundBy         string
	opened          chan struct{}
	mu              sync.Mutex
	end             time.Time
	endedBy         string
}

func newWarmupGate(start time.Time, minimum, maximum time.Duration, file string, every time.Duration, fullMinute bool) *spanEnd {
	g := &spanEnd{start: start, minimum: minimum, length: maximum, every: every, file: file, fullMinute: fullMinute, boundBy: warmupEndedByBound, opened: make(chan struct{})}
	if file == "" {
		g.open(g.bound(start), g.boundBy)
	}
	return g
}

func (g *spanEnd) bound(start time.Time) time.Time { return g.onMinute(start.Add(g.length)) }

func (g *spanEnd) onMinute(t time.Time) time.Time {
	if up := t.Truncate(time.Minute); g.fullMinute && up.Before(t) {
		return up.Add(time.Minute)
	}
	return t
}

// byFile is the end that the file gives at a look that found it. On full minutes it is counted from
// the file's own time, and past the look that finds it, so that two commands whose looks fall at
// different moments open on the same minute.
func (g *spanEnd) byFile(start time.Time, file os.FileInfo) time.Time {
	if !g.fullMinute {
		return time.Now()
	}
	from := start.Add(g.minimum)
	if file.ModTime().After(from) {
		from = file.ModTime()
	}
	return g.onMinute(from.Add(g.every + time.Second))
}

func newWindowEnd(warm *spanEnd, length time.Duration, file string, every time.Duration) *spanEnd {
	return &spanEnd{after: warm, length: length, every: every, file: file, boundBy: windowEndedByDuration, opened: make(chan struct{})}
}

func (g *spanEnd) startBy(t time.Time) (time.Time, bool) {
	if g.after == nil {
		return g.start, !t.Before(g.start)
	}
	return g.after.endBy(t)
}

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
	bound := g.bound(start)
	if g.file != "" {
		for at := start.Add(g.minimum); at.Before(bound); at = at.Add(g.every) {
			if !sleepUntil(ctx, at) {
				return
			}
			if file, err := os.Stat(g.file); err == nil {
				if end := g.byFile(start, file); end.Before(bound) {
					g.open(end, endedByFile)
				} else {
					g.open(bound, g.boundBy)
				}
				return
			}
		}
	}
	if sleepUntil(ctx, bound) {
		g.open(bound, g.boundBy)
	}
}

func (g *spanEnd) open(end time.Time, by string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.end, g.endedBy = end, by
	close(g.opened)
}

func (g *spanEnd) ended() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.end, !g.end.IsZero()
}

func (g *spanEnd) endedAs() (time.Time, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.end, g.endedBy
}

func (g *spanEnd) endBy(t time.Time) (time.Time, bool) {
	if end, ok := g.ended(); ok {
		return end, !t.Before(end)
	}
	start, ok := g.startBy(t)
	if !ok {
		return time.Time{}, false
	}
	bound := g.bound(start)
	return bound, !t.Before(bound)
}

func (g *spanEnd) wait(ctx context.Context) (time.Time, bool) {
	select {
	case <-g.opened:
		return g.ended()
	case <-ctx.Done():
		return time.Time{}, false
	}
}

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
		if _, ended := g.endBy(t); ended || !sleepUntil(ctx, t) {
			return false
		}
	}
	_, ended := g.endBy(t)
	return !ended
}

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

func (g *spanEnd) record() warmupRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return warmupRecord{Start: g.start, End: g.end, EndedBy: g.endedBy, MinS: g.minimum.Seconds(), MaxS: g.length.Seconds()}
}

func (g *spanEnd) window() windowRecord {
	end, by := g.endedAs()
	return windowRecord{EndedBy: by, End: end}
}

func (st *step) startAccessProbe(ctx context.Context) *probe {
	if st.cfg.probe == "" || st.mix == nil {
		return nil
	}
	recorded := st.mix.setup.copy.Probe
	p := newProbe(probeMode(st.cfg.probe), st.cfg.ep.dispatch, nil, recorded, st.cfg.out, st.lg)
	p.recount = func(ctx context.Context) ([]copyProbeExpectation, error) {
		return countProbeExpectations(ctx, st.cfg.ep.pg, recorded.Nonce)
	}
	p.start(ctx)
	return p
}

type dashboard struct {
	sockets *liveSockets
	frames  *collector[liveFrame]
	refetch []route
	head    *eventHead
	done    sync.WaitGroup
}

func (st *step) startDashboard(ctx context.Context, url string, a *api) *dashboard {
	d := &dashboard{frames: newCollector[liveFrame](1 << 14), head: &eventHead{url: st.cfg.ep.pg}}
	if st.mix == nil {
		d.refetch = refetchRoutes(st.cfg.routes)
	}
	onFrame := func(f liveFrame) {
		at := time.Unix(0, f.at)
		if winStart, winEnd, ok := st.windowAt(at); ok && inWindow(at, winStart, winEnd.Add(st.cfg.receiptDeadline)) {
			d.frames.add(f)
		}
	}
	d.sockets = &liveSockets{
		url:    url,
		dialer: websocket.Dialer{HandshakeTimeout: 10 * time.Second, EnableCompression: true},
		nonce:  st.nonce, retry: time.Second, seed: st.cfg.rngSeed,
		resume: st.cfg.liveResume, stale: st.cfg.liveStale, standing: st.cfg.live,
		head:         d.head.read,
		staleHead:    d.head.readStale,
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
			p := st.pops[0]
			d.sockets.refetch = refetcher{a: a, routes: d.refetch, issues: p.sf.Issues[:p.active], eventHead: st.cfg.eventHead}.do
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
				followSSE(ctx, client, url, header, st.nonce, time.Second, func(f liveFrame) {
					f.socket = i
					onFrame(f)
				}, func(n int64) { d.sockets.bytes.Add(n) })
			})
			continue
		}
		d.sockets.stand(ctx, &d.done)
	}
	return d
}

func (d *dashboard) wait() {
	d.done.Wait()
	d.head.close()
}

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

func openLoop(ctx context.Context, rngSeed, stream uint64, plan []rateSegment, winStart, winEnd time.Time, fire func(r *rand.Rand, at time.Time, in bool)) {
	openLoopPlan(rngSeed, stream, plan, winStart, winEnd, func(r *rand.Rand, next time.Time, in bool) bool {
		if !sleepUntil(ctx, next) {
			return false
		}
		fire(r, next, in)
		return true
	})
}

func (st *step) openLoop(ctx context.Context, stream uint64, base float64, planOf func(base float64, start, winStart, winEnd time.Time) []rateSegment, pace *pacer, fire func(r *rand.Rand, at time.Time, in bool)) {
	warm, closing := st.warm, st.windowEnd
	if warm == nil {
		openLoop(ctx, st.cfg.rngSeed, stream, planOf(base, st.start, st.winStart, st.winEnd), st.winStart, st.winEnd, fire)
		return
	}
	window := func(winStart time.Time) []rateSegment {
		winEnd := winStart.Add(st.cfg.duration)
		pace.open(winStart, winEnd)
		return planOf(base, st.start, winStart, winEnd)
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
			pace.endAt(end)
		}
		fire(r, at, true)
	}
}

func (st *step) newPacer() *pacer {
	if st.warm == nil {
		return newPacer(st.start, st.winStart, st.winEnd)
	}
	winStart, ok := st.warm.ended()
	if !ok {
		winStart = st.warm.bound(st.warm.start)
	}
	return newPacer(st.start, winStart, winStart.Add(st.cfg.duration))
}

func (st *step) runEvents(ctx context.Context, p *population) (done <-chan struct{}) {
	p.writes = newCollector[writeRec](1 << 14)
	p.eventPace = st.newPacer()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		st.openLoop(ctx, p.eventStream, p.events, st.schedulePlan, p.eventPace, func(r *rand.Rand, at time.Time, in bool) {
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

func (st *step) planWrites(p *population, fn func(plan eventPlan, in bool)) {
	var marker int64
	openLoopPlan(st.cfg.rngSeed, p.eventStream, st.ratePlan(p.events), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, in bool) bool {
		marker++
		fn(planEvent(r, p, st.cfg, marker), in)
		return true
	})
}

type routeSchedule struct {
	scheduled int
	dropped   int
}

type requestLoad struct {
	recs    *collector[reqRec]
	sends   requestSendTally
	dropped atomic.Int64
	routes  map[string]routeSchedule
	pace    *pacer
}

func (l *requestLoad) settle(rec reqRec, wrote int64) {
	l.sends.record(wrote)
	l.recs.add(rec)
}

type requestSendSnapshot struct {
	count  int
	latest int64
}

type requestSendTally struct {
	mu sync.Mutex
	requestSendSnapshot
}

func (t *requestSendTally) record(wrote int64) bool {
	if wrote == 0 {
		return false
	}
	t.mu.Lock()
	t.count++
	t.latest = max(t.latest, wrote)
	t.mu.Unlock()
	return true
}

func (t *requestSendTally) snapshot() requestSendSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requestSendSnapshot
}

func (st *step) runRequests(ctx context.Context, a *api, p *population) (load *requestLoad, done <-chan struct{}) {
	load = &requestLoad{
		recs:   newCollector[reqRec](1 << 16),
		routes: make(map[string]routeSchedule, len(p.routes.Routes)),
		pace:   st.newPacer(),
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		var wg sync.WaitGroup
		defer wg.Wait()
		agentPrefix := "loadgen/1 " + st.cfg.name + " "
		st.startSlowReaders(ctx, a, p, load, agentPrefix, &wg)
		picker := st.newRequestPicker(p)
		st.openLoop(ctx, p.requestStream, p.requests, st.requestPlanOf(p), load.pace, func(r *rand.Rand, at time.Time, _ bool) {

			load.pace.record(at, time.Now())
			rt, path, in := picker.pick(r, at)
			id := st.cfg.requestIdentity(rt, r)
			send := st.takeRequestSlot()
			if in {
				rs := load.routes[rt.Name]
				rs.scheduled++
				if !send {
					rs.dropped++
					load.dropped.Add(1)
				}
				load.routes[rt.Name] = rs
			}
			if !send {
				return
			}
			seq := st.requestSeq.Add(1)
			wg.Go(func() {
				defer st.inflight.Add(-1)
				res, cursor := rt.send(ctx, a, path, id, agentPrefix+strconv.FormatUint(seq, 10))
				if !in {
					return
				}
				rec := requestRecord(rt, res, cursor)
				rec.seq = seq
				load.settle(rec, res.wrote)
			})
		})
	}()
	return load, closed
}

func (st *step) startSlowReaders(ctx context.Context, a *api, p *population, load *requestLoad, agentPrefix string, wg *sync.WaitGroup) {
	from := st.winEnd.Add(-lastSpan)
	if from.Before(st.winStart) {
		from = st.winStart
	}
	for i := range p.routes.Routes {
		rt := &p.routes.Routes[i]
		for n := range rt.Readers {
			id := st.cfg.requestIdentity(rt, rand.New(rand.NewPCG(st.cfg.rngSeed, uint64(n))))
			wg.Go(func() {
				path := rt.render(seedIssue{}, "", nil, st.cfg.eventHead)
				for more := sleepUntil(ctx, from); more && time.Now().Before(st.winEnd); {
					seq := st.requestSeq.Add(1)
					res, _ := rt.send(ctx, a, path, id, agentPrefix+strconv.FormatUint(seq, 10))
					rec := requestRecord(rt, res, "")
					rec.seq = seq
					load.settle(rec, res.wrote)
					more = res.ok() || sleepUntil(ctx, time.Now().Add(time.Second))
				}
			})
		}
	}
}

func requestRecord(rt *route, res callResult, cursor string) reqRec {
	return reqRec{route: rt.Name, value: rt.value, status: res.status, transport: res.err != nil && !res.cut, cut: res.cut, cursor: cursor,
		tolerated: rt.Conditional && res.err == nil && !res.cut && res.status == http.StatusNotModified,
		code:      res.code, connFailure: res.connFailure, at: res.start,
		latency: time.Duration(res.end - res.arrival()), connWait: res.connWait, whole: res.whole}
}

func (st *step) takeRequestSlot() bool {
	for n := st.inflight.Load(); n < maxRequestsInFlight; n = st.inflight.Load() {
		if st.inflight.CompareAndSwap(n, n+1) {
			return true
		}
	}
	return false
}

const windowRequestsFile = "window-requests.txt"

func (st *step) writeWindowRequests() (err error) {
	f, err := os.Create(filepath.Join(st.cfg.out, windowRequestsFile))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	w := bufio.NewWriter(f)
	for _, p := range st.pops {
		for _, r := range p.rs {
			line := strconv.AppendUint(w.AvailableBuffer(), r.seq, 10)
			line = append(line, ' ')
			line = append(line, r.route...)
			if r.status == 0 {
				line = append(line, unansweredRequest...)
			}
			line = append(line, '\n')
			if _, err := w.Write(line); err != nil {
				return err
			}
		}
	}
	return w.Flush()
}

func requestAgentParts(agent string) (step string, seq uint64, tag string, ok bool) {
	rest, found := strings.CutPrefix(agent, "loadgen/1 ")
	if !found {
		return
	}
	step, rest, found = strings.Cut(rest, " ")
	if !found || step == "" {
		return
	}
	number, tag, _ := strings.Cut(rest, " ")
	seq, err := strconv.ParseUint(number, 10, 64)
	if err != nil || seq == 0 {
		return
	}
	switch tag {
	case "", "loadgen-route-cost/references-to", "loadgen-route-cost/references-from", conditionalAgent, conditionalUnvalidatedAgent:
		ok = true
	default:
		ok = strings.HasPrefix(tag, issueListUserAgent)
	}
	return
}

type requestPicker struct {
	st    *step
	p     *population
	reset map[int]bool
}

func (st *step) newRequestPicker(p *population) *requestPicker {
	return &requestPicker{st: st, p: p, reset: map[int]bool{}}
}

func (rp *requestPicker) pick(r *rand.Rand, at time.Time) (*route, string, bool) {
	group, judged := rp.st.requestGroup(at)
	if judged {
		for _, g := range []int{0, group} {
			if !rp.reset[g] {
				resetIssueListCycles(rp.p.routes, g)
				rp.reset[g] = true
			}
		}
	}
	rt, path := rp.st.requestPath(rp.p, r, group)
	return rt, path, judged
}

func (st *step) requestPath(p *population, r *rand.Rand, group int) (*route, string) {
	var rt *route
	if p.routes.inTurn {
		rt = p.routes.nextInTurn().nextRequest()
	} else {
		rt = p.routes.pickIn(r.Float64(), group).nextRequest()
	}
	if p.loop != nil {
		return rt, rt.renderLoop(p.loop, p.loop.pick(rt.need, r.Float64()), r, st.cfg.eventHead)
	}
	is, project := p.sf.Issues[r.IntN(p.active)], p.sf.Projects[r.IntN(len(p.sf.Projects))]
	if rt.usesPolls() {
		return rt, rt.renderPolls(is, project, p.polls, r, st.cfg.eventHead)
	}
	return rt, rt.render(is, project, r, st.cfg.eventHead)
}

type probes struct {
	smp                        *sampler
	smpDone                    chan struct{}
	accDone                    chan struct{}
	lp                         *lockProbe
	ls                         *lockSampler
	acc                        *acceptSampler
	xs                         *xactSampler
	xidsPerS                   *float64
	xidErr                     error
	roomsStart, roomsEnd       windowReading
	rs                         *roomSampler
	wg                         sync.WaitGroup
	throttleStart, throttleEnd cpuThrottle
}

func (st *step) startProbes(ctx, winCtx context.Context, pulls *pullSpy) *probes {
	p := &probes{smp: newSampler(st.cfg.ep), smpDone: make(chan struct{}), accDone: make(chan struct{}), lp: &lockProbe{}, ls: &lockSampler{},
		acc: newAcceptSampler(st.cfg.ep.dispatch), xs: &xactSampler{tr: newXactTracker(st.cfg.xactInterval)}}
	p.smp.pulls = pulls
	p.smp.heapSamples = st.cfg.heapSamples
	p.smp.goroutines.every = st.cfg.goroutineInterval
	p.smp.pods = st.pods
	go func() {
		defer close(p.accDone)
		p.acc.loop(winCtx, st.start, st.warm.bound(st.warm.start).Add(st.cfg.duration), st.windowAt, st.lg)
	}()
	go func() {
		defer close(p.smpDone)
		p.smp.loop(ctx, st.windowAt, st.lg)
	}()
	return p
}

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
		p.throttleStart = readCPUThrottle(cgroupCPURoot)
		p.roomsStart = readWindow(ctx, st.cfg.ep, st.podsNow(ctx))
		if !st.windowEnd.waitUntil(ctx, st.winEnd) {
			return
		}
		p.throttleEnd = readCPUThrottle(cgroupCPURoot)
		p.roomsEnd = readWindow(ctx, st.cfg.ep, st.podsNow(ctx))
	})
	if st.cfg.editors.editors > 0 {
		p.rs = &roomSampler{}
		p.wg.Go(func() { p.rs.loop(ctx, pg, st.winStart, st.winEnd, st.lg) })
	}
}

func (p *probes) wait() {
	p.smp.checkAlive(time.Now())
	p.wg.Wait()
}

func (p *probes) waitSampler() {
	<-p.smpDone
	<-p.accDone
}

func (st *step) profile(ctx context.Context) {
	if !sleepUntil(ctx, st.winStart) {
		return
	}
	fetch := func(pods []dispatchPod, query, name string, compressed bool, timeout time.Duration) {
		fetchProfiles(pods, st.cfg.ep.pprof, "/debug/pprof/"+query, filepath.Join(st.cfg.out, name), compressed, timeout, st.lg)
	}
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
			fetch(st.podsNow(ctx), "profile?seconds="+strconv.Itoa(secs), "cpu.pprof", false, st.winEnd.Sub(from)+60*time.Second)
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
	pods := st.podsNow(ctx)
	fetch(pods, "goroutine?debug=2", "goroutines.txt", false, 120*time.Second)
	fetch(pods, "heap", "heap.pprof", false, 60*time.Second)
	fetch(pods, "heap?debug=1", "heap.txt", true, 10*time.Minute)
}

// podsNow keeps the pods found as the run began when a later read fails or finds fewer than two of
// several, since the Service's one pod would then stand for all of them.
func (st *step) podsNow(ctx context.Context) []dispatchPod {
	pods, err := st.pods.find(ctx)
	if err == nil && (len(pods) > 1 || len(st.podsAtStart) < 2) {
		return pods
	}
	st.lg.Printf("found %d of the %d Dispatch pods the run began with, so those are read by name: %v", len(pods), len(st.podsAtStart), err)
	return st.podsAtStart
}

func podFile(path, pod string) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "-" + pod + ext
}

func fetchProfiles(pods []dispatchPod, pprof, query, path string, compressed bool, timeout time.Duration, lg *log.Logger) {
	if len(pods) < 2 {
		fetchTo(pprof+query, path, compressed, timeout, lg)
		return
	}
	var wg sync.WaitGroup
	for _, p := range pods {
		wg.Go(func() { fetchTo(p.pprof+query, podFile(path, p.name), compressed, timeout, lg) })
	}
	wg.Wait()
	if filepath.Ext(path) != ".pprof" {
		return
	}
	if err := mergeProfiles(pods, path); err != nil {
		lg.Printf("%s: not written, since it would lack a pod: %v", filepath.Base(path), err)
	}
}

func mergeProfiles(pods []dispatchPod, path string) error {
	var each []*profile.Profile
	for _, pod := range pods {
		b, err := os.ReadFile(podFile(path, pod.name))
		if err != nil {
			return err
		}
		p, err := profile.ParseData(b)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(podFile(path, pod.name)), err)
		}
		each = append(each, p)
	}
	merged, err := profile.Merge(each)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := merged.Write(&b); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func (st *step) buildSummary(ns *natsSessions, lp *loopSessions, reg *registrar, live *dashboard, ed *editorWorkload, pr *probes, liveSocketsOpen int64) summary {
	cfg := st.cfg
	ws, reqs, sent, dropped := st.sent()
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
		Requests: st.summarizeSent(reqs, sent, dropped, durS),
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
		sum.Events.CommitsError = recordedError(commitsErr)
		st.lg.Printf("commits: %s", sum.Events.CommitsError)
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
		busCtx, busCancel := context.WithTimeout(context.Background(), time.Minute)
		sum.Live.Bus = readBusDeliveries(busCtx, cfg.ep.pg, st.winStart, st.winEnd)
		busCancel()
		live := mixSocketCounts{Registered: cfg.live, Open: liveSocketsOpen, Reconnected: live.sockets.reconnected.Load()}
		sum.Mix = st.mix.record(reqs, commits, frames, live)
		sum.Mix.Closes = st.mix.closesRecord(cfg.ep.pg)
		if st.mix.phaseReceipts != nil {
			ledger := st.mix.phaseReceipts.snapshot()
			sum.Requests.PhaseReceipts = &ledger
		}
		eff := st.mix.effects(st.nonce, commits, sum.Mix.Frames)
		rowsCtx, rowsCancel := context.WithTimeout(context.Background(), time.Minute)
		eff.readMissedEventRows(rowsCtx, cfg.ep.pg)
		rowsCancel()
		writeEffectsFiles(cfg.out, eff, st.winEnd, st.lg)
	}
	return sum
}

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
		Readers: cfg.readersPath, ReaderCount: len(cfg.readers),
	}
}

func (st *step) arrivals() arrivalsFile {
	var requests, events []*pacer
	for _, p := range st.pops {
		requests = append(requests, p.reqs.pace)
		events = append(events, p.eventPace)
	}
	return arrivalsOf(requests, events)
}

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

func (st *step) sent() (writes []writeRec, reqs []reqRec, sent requestSendSnapshot, dropped int) {
	for _, p := range st.pops {
		p.ws, p.rs = p.writes.snapshot(), p.reqs.recs.snapshot()
		p.sent = p.reqs.sends.snapshot()
		sent.count += p.sent.count
		sent.latest = max(sent.latest, p.sent.latest)
		dropped += int(p.reqs.dropped.Load())
	}
	if len(st.pops) == 1 {
		return st.pops[0].ws, st.pops[0].rs, sent, dropped
	}
	for _, p := range st.pops {
		writes = append(writes, p.ws...)
		reqs = append(reqs, p.rs...)
	}
	return writes, reqs, sent, dropped
}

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
		requests := summarizeRequests(p.rs, p.sent, int(p.reqs.dropped.Load()), p.reqs.routes, st.populationRequestTarget(p), durS)
		requests.countLaterPages(p)
		out = append(out, populationSummary{
			Name: p.name, Seed: p.seedPath, EventMix: p.mix, RouteMix: p.routes.Source,
			EventsPerS: p.events, RequestsPerS: p.requests,
			Events:   events,
			Requests: requests,
		})
	}
	return out
}

// A step's files go to the Job's log, and the message of a Postgres error can quote a stored value.
func recordedError(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return "SQLSTATE " + refused.Code
	}
	return err.Error()
}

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
	if sum.Mix != nil && sum.Mix.TargetRecordFailures > 0 {
		why = append(why, fmt.Sprintf("%d successful mix writes failed to record their replay target families (summary.json mix.target_record_error: %s)",
			sum.Mix.TargetRecordFailures, sum.Mix.TargetRecordError))
	}
	if len(why) == 0 {
		return nil
	}
	return errors.New(strings.Join(why, "; "))
}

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

const consumersPerSession = 2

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
		testnatsstream.NotificationsStream, gained, *start, *end, bound, s.Registered)
}

func (st *step) summarizeSent(reqs []reqRec, sent requestSendSnapshot, dropped int, durationS float64) requestsSummary {
	out := summarizeRequests(reqs, sent, dropped, st.routeSchedules(), st.requestTarget(), durationS)
	out.countLaterPages(st.pops...)
	return out
}

func summarizeRequests(reqs []reqRec, sent requestSendSnapshot, dropped int, routes map[string]routeSchedule, target, durationS float64) requestsSummary {
	out := requestsSummary{TargetPerS: target, Sent: sent.count, DroppedInflightCap: dropped, Routes: map[string]routeSummary{}}
	if sent.latest != 0 {
		at := time.Unix(0, sent.latest).UTC()
		out.LastSent = &at
	}
	refusals := newRefusalTally()
	byRoute := map[string][]float64{}
	var all, wait []float64
	byValue := map[string][]reqRec{}
	for _, r := range reqs {
		if r.value != "" {
			byValue[r.route] = append(byValue[r.route], r)
		}
		ms := float64(r.latency) / 1e6
		byRoute[r.route] = append(byRoute[r.route], ms)
		all = append(all, ms)
		wait = append(wait, float64(r.connWait)/1e6)
		refusals.add(r.transport, r.connFailure, r.status, r.code, ms)
		rs := out.Routes[r.route]
		if r.status != 0 {
			out.Answered++
			rs.Answered++
		}
		if rs.Status == nil {
			rs.Status = map[string]int{}
		}
		rs.Count++
		rs.Status[strconv.Itoa(r.status)]++
		if r.transport {
			rs.TransportErrors++
		}
		switch {
		case r.cut:
			rs.EarlyEnds++
			rs.Failures++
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
		if r.cursor != "" {
			if rs.Cursor == nil {
				rs.Cursor = &cursorSummary{}
			}
			rs.Cursor.add(r.cursor)
		}
		if r.whole != nil {
			if rs.Whole == nil {
				rs.Whole = &wholeSummary{}
			}
			rs.Whole.add(*r.whole)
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
	for name, records := range byValue {
		values := map[string][]reqRec{}
		for _, record := range records {
			value := record.value
			record.value = ""
			values[value] = append(values[value], record)
		}
		rs := out.Routes[name]
		rs.Values = make(map[string]routeSummary, len(values))
		for value, records := range values {
			rs.Values[value] = summarizeRequests(records, requestSendSnapshot{}, 0, nil, 0, 0).Routes[name]
		}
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

const (
	boxBusyBeforeWindow = 5 * time.Second
	boxBusyBeforeWarn   = 0.10
)

type busyGate struct {
	readings []float64
	bar      float64
}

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

// builtCommit is the commit that this loadgen was built from, as its image or its own build says, or ""
// where neither does.
func builtCommit() string {
	if commit := os.Getenv("LOADTEST_CLUSTER_COMMIT"); commit != "" {
		return commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

func collectMeta(ctx context.Context, cfg runConfig, lg *log.Logger) metaFile {
	m := metaFile{
		Step: cfg.name, Args: cfg.args, Nproc: runtime.NumCPU(), BuildCommit: cfg.buildCommit, BuildDirty: cfg.buildDirty,
		Stack: cfg.ep.stack, PGDirect: cfg.ep.pgDirect, EnvoyRTT: cfg.ep.envoyRTT, AllowForeign: cfg.allowForeign, PIDs: cfg.ep.pids,
		ServerCPUs: cfg.serverCPUs, GeneratorCPUs: cfg.generatorCPUs, CPUModel: processor.Name(),
		HarnessImageRef: cfg.harnessImageRef,
	}
	info, _ := debug.ReadBuildInfo()
	m.HarnessCommit, m.HarnessDirty = harnessBuild(cmp.Or(cfg.harnessCommit, builtCommit()), info)
	if m.HarnessImageRef == "" {
		m.HarnessImageRef = os.Getenv("LOADTEST_IMAGE_REF")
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
	if bld, ok := readDispatchBuild(loadtestRoot()); ok {
		m.DispatchCommit, m.DispatchBinarySHA256, m.DispatchBuild = bld.commit, bld.binarySHA256, bld.raw
	} else {
		lg.Printf("meta: no Dispatch build record at %s", filepath.Join(loadtestRoot(), "bin", "envoy-dispatch.json"))
	}
	return m
}

func harnessBuild(commit string, info *debug.BuildInfo) (string, *bool) {
	if info == nil {
		return commit, nil
	}
	var revision string
	var dirty *bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			if modified, err := strconv.ParseBool(setting.Value); err == nil {
				dirty = &modified
			}
		}
	}
	if revision == "" || (commit != "" && commit != revision) {
		return commit, nil
	}
	return revision, dirty
}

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

func (m metaFile) gomaxprocsText() string {
	if m.GOMAXPROCS == "" {
		return "unread (" + m.GOMAXPROCSError + ")"
	}
	return m.GOMAXPROCS
}

func gomaxprocsRefusal(m metaFile) error {
	if m.ServerCPUCount == nil || m.GOMAXPROCS == strconv.Itoa(*m.ServerCPUCount) {
		return nil
	}
	n := *m.ServerCPUCount
	return fmt.Errorf("refused before the window: Dispatch runs with GOMAXPROCS %s (meta.json gomaxprocs, read from its /proc/<pid>/environ) and is pinned to LOADTEST_SERVER_CPUS='%s', %s: a Dispatch pinned to %s with GOMAXPROCS %s is not the bed any reading names",
		m.gomaxprocsText(), m.ServerCPUs, plural(n, "CPU"), plural(n, "CPU"), m.gomaxprocsText())
}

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

type cpuThrottle struct {
	ok                   bool
	periods, throttledNs int64
}

func readCPUThrottle(root string) cpuThrottle {
	for _, f := range []struct {
		path, throttled string
		ns              int64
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

func throttledOver(start, end cpuThrottle) (periods *int64, ms *float64) {
	if !start.ok || !end.ok {
		return nil, nil
	}
	p, m := end.periods-start.periods, float64(end.throttledNs-start.throttledNs)/1e6
	return &p, &m
}

type dispatchBuild struct {
	raw          json.RawMessage
	commit       string
	binarySHA256 string
}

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
