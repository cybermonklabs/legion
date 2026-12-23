package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// loadgen judge-input assembles a step directory's files into judge-input.json (judgeInputJSON),
// the one file loadgen judge reads (readJudgeInput). It runs in the run's Job, where every input
// file is on disk; the Job then ships judge-input.json out through its own log (loadgen job-files),
// and loadgen judge in the issue pod reads it back, reads the clone's CPU, and judges.
//
// The step directory's layout, which this command assembles from and which the in-cluster sampler
// and the run write (where a file exists today under a name, that name is kept):
//
//   - meta.json              the measured window [window_start, window_end) and the run's build
//                            identity (metaFile); the window's whole minutes are
//                            cpu_minutes_expected.
//   - summary.json           the run's record (summary); its mix block (mixRecord) gives the
//                            replay's per-entry offered/sent/answered/dropped, the search entries'
//                            2xx answers that list their items and those that found one
//                            (search_found), the entries it sent short of their offer, and the
//                            run's mix and copy sha256 and its three multiples, and its parts
//                            (summary.Parts) the parts the run ran, each of whose files the step
//                            must hold or that part's lines are unmeasured.
//   - envoy-processes.jsonl  one JSON object per Dispatch process the sampler saw, each line a
//                            judgeProcessRecord: the process's address, its container start time
//                            (zero when it was already up at the window's start), whether it ended
//                            in the window, its last unstamped total, the name of its final metrics
//                            log file, and its scrapes over the window and the drain (metrics.go's
//                            processScrape, a null series for a scrape that failed). loadgen
//                            scrape-processes writes it, one record per address, merging each
//                            address's -pods record ({address, start_time, ended, final_log,
//                            unstamped}: cluster.sh's record of each Dispatch pod it saw) for the
//                            edges the scrapes do not hold.
//   - final-metrics-<pod>.log  each Dispatch pod's log the run followed (slog text): its process's
//                            final metrics (cmd/dispatch's writeFinalMetrics), named by a record's
//                            final_log and read by readFinalMetricsLog, its request lines, which
//                            this command reads for request_line_p95, and the lines of the server's
//                            compaction sweep passes, which it reads for the passes in the window
//                            (background.compaction_sweep), so the Job need not ship these logs to
//                            the issue pod.
//   - the mix document       the mix the run drove (mix-<day>.json, -mix): the families it drove,
//                            the routes of more than 1,000 requests a day in its source day, and
//                            that day, which each stand-in's sample is held to (mix_day).
//   - pg-statements.json     the window's ranked statements, statements_partial, the lock waits,
//                            pg_stat_io's window (io), the hot set's sizes (hot_set), the meaning
//                            graphs' walkability at each edge (meaning_graphs), the database's size
//                            and shared_buffers at the window's start, its extensions, the active
//                            backends by wait-event type by minute (activity) and the search
//                            route's statements (search_statements) (pgStatementsOut); the count of
//                            lock waits is lock_waits.
//   - pods-window-start.json the run's pods as the Kubernetes API listed them at the window's start
//     pods-window-end.json   and at its end, before a Dispatch process was stopped: the restarts
//                            of each container in the window (podRestartsOf), unread where the
//                            step holds one of the two alone, and with pods-window-deleted.json the
//                            image each Dispatch pod ran (serverBuildOf).
//   - images.json            each build commit of the run and its image reference by digest
//                            (cluster.sh's replay_images_json): the commit of the image the
//                            Dispatch pods ran.
//   - disturbed-pods.json    each pod of the run the cluster preempted, evicted or lost, as
//                            cluster.sh read the run's pods and their events before they could go
//                            (disturbedPodsRecord), each placed before the window, in it or after it
//                            (readStepDisturbedPods); absent where kubectl could not list the pods,
//                            whose report says it is unmeasured.
//   - probe.json             the access probe's gated measures (Part E), a JSON array of measure;
//                            absent for a run without -probe.
//   - fleet.json             the run's fleet.peers (reportFleet), one entry per Dispatch process of
//                            the copy's public.server_processes with the image digest of its build
//                            (loadgen fleet-peers); absent for a run with no fleet.json, when the
//                            report carries no fleet section.
//   - github-fake.json       the GitHub fake's counts at the window's start and end
//                            (githubFakeWindow, loadgen run -github-fake); absent for a run that
//                            named no fake, which has no per-read or budget measure.
//   - merges.json            the merges driver's record (mergesRecord, loadgen run
//                            -merges-per-day); absent for a run that published no merge, which has
//                            no hub measure.
//   - copy.json              the copy's record, of which judge-input keeps the multiple, the source's
//                            snapshot, the copy's build start and ready time and each side's open
//                            checks (copyFacts); absent for a run on no copy.
//   - layout.json            the copy's Dispatch Deployments, their roles, replicas, pod size and
//                            pool settings, and each pod's Deployment (stepLayout); absent for a run
//                            on no cluster copy, whose report skips its Layout and Sizing sections
//                            (its layout part).
//   - background-start.json  loadgen background's counts of each background loop's owed work at
//     background-end.json    the window's start and end (backgroundFile); each absent for a run
//                            that counted none (its background part).
//   - phase.json             the pre-window phase (prewindowRecord), with background-before.json,
//     background-drain.json  -drain.json and -held.json, its counts at steps 0 to 2, phase/, its
//     background-held.json   writes (meta.json, summary.json, merges.json, webhooks.json), and
//     background-base.json   optionally the multiple-1 run's start counts (readStepPrewindow);
//                            absent for a run with no phase (its phase part).
//   - webhooks.json          the window's webhook sender's record; absent for a run with none (its
//                            webhooks part).
//   - pr-subscribers.json    loadgen pr-subscribers' record (prSubscribersRecord): its sessions,
//                            which the live-sessions lines leave out of the listener's count
//                            (prSubscribersHeld); absent for a run with none (its pr_subscribers
//                            part).
//   - rollout.json           the rollout's migrate Job and each pod's build and times
//                            (stepRollout); absent for a run that rolled no build (its rollout
//                            part).
//   - stand-ins.json         by each stand-in's key, its answer time, drawn from a sample of
//                            production's answers on a named day or the stated fallback, and what
//                            it served in the window (stepStandIns), each judged on a line of its
//                            own (standInMeasures); absent for a run that states none (its
//                            stand_ins part).
//   - hub-store.json         each hub pod's claim and its peak use from up to the window's end, as
//                            the cluster copy's store watch read them (hubStoreRecord), the
//                            hub_store part's file.
//   - cgroup.jsonl           the run's cgroup samples, whose Dispatch containers' samples by their
//                            deployment the sizing reads each role's CPU and memory from
//                            (sizingReadingsOf), with layout split only, and by their pod each
//                            Dispatch pod's CPU against its limit (readDispatchPodCPU, the void
//                            block).
//   - stub-embed.log         the stub embedder's log, whose query calls' draws the void block holds
//                            to -embed-query-delays (readEmbedQueryReading).
//
// The CPU is not assembled here: loadgen judge reads the Postgres pod's db-cpu.json, which the
// run's Job writes beside this file, or for a database outside the pod reads Cloud SQL's CPU, and
// its disk reads, memory and data cache (cloudsql-io.json), from Cloud Monitoring in the issue pod
// (judge -job), over this file's window.

// The step files judge-input assembles from.
const (
	judgeProcessesFile = "envoy-processes.jsonl"
	probeFile          = "probe.json"
	fleetFile          = "fleet.json"
	summaryFileName    = "summary.json"
)

// judgeProcessRecord is one Dispatch process in envoy-processes.jsonl: its address, its pod, its
// container start time (zero when it was up before the window), whether it ended in the window,
// its last unstamped total, the name of its final metrics log file (empty when it did not end
// whole), and its scrapes over the window and the drain.
type judgeProcessRecord struct {
	Address   string          `json:"address"`
	Pod       string          `json:"pod,omitempty"`
	StartTime time.Time       `json:"start_time,omitempty"`
	Ended     bool            `json:"ended,omitempty"`
	Unstamped int64           `json:"unstamped,omitempty"`
	FinalLog  string          `json:"final_log,omitempty"`
	Scrapes   []processScrape `json:"scrapes"`
}

func runJudgeInput(args []string) error {
	fs := newCommandFlagSet("judge-input", "", "")
	step := fs.String("step", "", "the step directory holding the run's files (required)")
	mix := fs.String("mix", "", "the mix document the run drove (default the step's mix-<day>.json)")
	out := fs.String("out", "", "where judge-input.json is written (default <step>)")
	embedDelays := fs.String("embed-query-delays", "", "the stub embedder's -query-delays file, production's query-embedding answer times in whole microseconds, one a line, which void.embed.query.* hold the step's "+stubEmbedLogFile+" draws to (default: none, those lines unmeasured)")
	baseBuild := fs.Bool("base-build", false, "the run's build is the base's control build: judge-input.json says so (base_build), and the judge writes "+measureRunBaseBuild+" in place of the search's void lines, since "+baseBuildNote)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge-input -step <step dir> [-mix <mix doc>] [-out <dir>] [-embed-query-delays <file>] [-base-build]")
		_, _ = fmt.Fprintln(fs.Output(), "Assembles the step's files (the per-process scrapes and final metrics logs, summary.json,")
		_, _ = fmt.Fprintln(fs.Output(), "the mix, pg-statements.json, the restarts, the disturbed pods and the probe lines) into")
		_, _ = fmt.Fprintln(fs.Output(), "judge-input.json, the one file loadgen judge reads; runs in the run's Job.")
		_, _ = fmt.Fprintln(fs.Output(), "Its void block holds what a run void for counts for nothing on: the query-embedding answer")
		_, _ = fmt.Fprintln(fs.Output(), "times the stub embedder drew in the window ("+stubEmbedLogFile+"'s lines ending \", query delay <n>us\")")
		_, _ = fmt.Fprintln(fs.Output(), "beside -embed-query-delays', each p50, p95 and p99 by nearest rank in microseconds; each Dispatch")
		_, _ = fmt.Fprintln(fs.Output(), "pod's p95 minute of CPU cores and its CPU limit, from cgroup.jsonl and the pods envoy-processes.jsonl")
		_, _ = fmt.Fprintln(fs.Output(), "names; and, from the pods' logs, the search family's request lines in the window (its search_degraded:")
		_, _ = fmt.Fprintln(fs.Output(), "answers, every status; its 2xx answers degraded, by the first class whose line matches ("+searchClassBusy+": "+searchClassMarks(searchClassBusy)+";")
		_, _ = fmt.Fprintln(fs.Output(), searchClassEmbedderUnavailable+": "+searchClassMarks(searchClassEmbedderUnavailable)+"; "+searchClassMeaningTimeout+": "+searchClassMarks(searchClassMeaningTimeout)+";")
		_, _ = fmt.Fprintln(fs.Output(), searchClassOther+": any other nonempty "+searchDegradedField+"); those marked "+searchDegradedMeaningPartial+", by the "+searchMeaningPartialField+" cause; and, by")
		_, _ = fmt.Fprintln(fs.Output(), "route, each degraded answer's time with the counts by class and cause). A reading it cannot take says why in its unmeasured field.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory holding the run's files")
	}
	if *out == "" {
		*out = *step
	}
	j, err := assembleJudgeInput(*step, *mix, *embedDelays)
	if err != nil {
		return err
	}
	j.BaseBuild = *baseBuild
	dst := filepath.Join(*out, judgeInputFile)
	if err := writeIndentedJSON(dst, j); err != nil {
		return err
	}
	newLogger("judge-input").Printf("wrote %s: %d families, %d routes over %d a day, %d replay entries, window %s to %s",
		dst, len(j.Families), len(j.RouteDaily), routeDailyJudged, len(j.Entries),
		j.Run.Window.From.UTC().Format(time.RFC3339), j.Run.Window.To.UTC().Format(time.RFC3339))
	return nil
}

// assembleJudgeInput reads the step's files into a judgeInputJSON, with the stub embedder's draws
// held to embedDelays, its -query-delays file ("" for none). Optional evidence is judged by name
// even when it cannot be decoded; a broken run identity or request-series input still prevents
// assembling a report.
func assembleJudgeInput(step, mixFlag, embedDelays string) (judgeInputJSON, error) {
	meta, err := readStepMeta(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	ws, we, err := stepWindow(meta)
	if err != nil {
		return judgeInputJSON{}, err
	}

	procs, err := readEnvoyProcesses(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	window := sampleWindow(ws, procs, judgeScrapeInterval)

	mixPath, err := findMixFile(step, mixFlag)
	if err != nil {
		return judgeInputJSON{}, err
	}
	mixDoc, err := readMixDocument(mixPath)
	if err != nil {
		return judgeInputJSON{}, err
	}
	sum, err := readStepSummary(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	families, routeDaily := plannedFamiliesAndRouteDaily(sum.Mix)

	unread := make(map[string]string)
	recordUnread := func(part string, err error) {
		if err != nil {
			unread[part] = err.Error()
		}
	}

	stmts, err := readStepStatements(step)
	if err != nil {
		recordUnread(partPGStatements, err)
		stmts = nil
	}
	restarts, err := readStepPodRestarts(step, ws, we)
	if err != nil {
		recordUnread(partPodRestarts, err)
		restarts = nil
	}
	shorts, err := shortEntriesOf(sum.Mix)
	if err != nil {
		return judgeInputJSON{}, err
	}
	probe, err := readStepProbe(step)
	if err != nil {
		recordUnread(partProbe, err)
		probe = nil
	}
	effects, err := readStepEffects(step)
	if err != nil {
		recordUnread(partEffects, err)
		effects = nil
	}
	lines, compactionSweep, err := readStepPodLogs(step, reportWindow{From: ws, To: we})
	if err != nil {
		return judgeInputJSON{}, err
	}
	fleet, err := readStepFleet(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	githubFake, found, err := readStepFile[githubFakeWindow](filepath.Join(step, githubFakeFile), "GitHub fake's counts", "a GitHub fake counts file", true)
	if err != nil {
		recordUnread(partGitHubFake, err)
		githubFake, found = githubFakeWindow{}, false
	}
	merges, mergesFound, err := readStepFile[mergesRecord](filepath.Join(step, mergesFile), "merges", "a merges record", true)
	if err != nil {
		recordUnread(partMerges, err)
		merges, mergesFound = mergesRecord{}, false
	}
	copyFacts, err := readStepCopyFacts(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	layout, err := readStepLayout(step)
	if err != nil {
		recordUnread(partLayout, err)
		layout = nil
	}
	bgStart, err := readBackgroundFile(step, backgroundStartFile)
	if err != nil {
		recordUnread(partBackground, err)
		bgStart = nil
	}
	bgEnd, err := readBackgroundFile(step, backgroundEndFile)
	if err != nil {
		recordUnread(partBackground, err)
		bgEnd = nil
	}
	if bgStart != nil && len(bgStart.Loops) == 0 {
		unread[partBackground] = backgroundStartFile + " holds no loop count"
	}
	if bgEnd != nil && len(bgEnd.Loops) == 0 {
		unread[partBackground] = backgroundEndFile + " holds no loop count"
	}
	prewindow, err := readStepPrewindow(step, procs, window, ws, we)
	if err != nil {
		recordUnread(partPhase, err)
		prewindow = nil
	}
	windowWebhooks, err := readStepWebhooks(filepath.Join(step, webhooksFile))
	if err != nil {
		recordUnread(partWebhooks, err)
		windowWebhooks = nil
	}
	if windowWebhooks != nil && (windowWebhooks.Started.IsZero() || windowWebhooks.Ended.IsZero()) {
		unread[partWebhooks] = webhooksFile + " holds no sender start or end"
	}
	rollout, err := readStepRollout(step)
	if err != nil {
		recordUnread(partRollout, err)
		rollout = nil
	}
	standIns, err := readStepStandIns(step)
	if err != nil {
		recordUnread(partStandIns, err)
		standIns = nil
	}
	hubStore, hubStoreFound, err := readStepFile[hubStoreRecord](filepath.Join(step, hubStoreFile), "hub store", "a hub store record", true)
	if err != nil {
		recordUnread(partHubStore, err)
		hubStore, hubStoreFound = hubStoreRecord{}, false
	}
	subscribers, subscribersFound, err := readStepFile[prSubscribersRecord](filepath.Join(step, prSubscribersFile), "pull request subscribers", "loadgen pr-subscribers' record", true)
	if err != nil {
		recordUnread(partPRSubscribers, err)
		subscribers, subscribersFound = prSubscribersRecord{}, false
	}
	disturbed, err := readStepDisturbedPods(step, stepSpansBefore(meta, prewindow, bgStart, ws), ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	load := loadFactsOf(meta, sum, mixDoc, ws, we)
	if load != nil && subscribersFound {
		load.Subscribers, load.SubscribersReason = prSubscribersHeld(subscribers, we)
	}
	counted := restarts
	if restarts != nil && restarts.Unread != "" {
		counted = nil
	}
	sizing, err := sizingReadingsOf(step, layout, procs, sum, ws, we, counted)
	if err != nil {
		return judgeInputJSON{}, err
	}

	unsent := outboxOldestUnsentOf(procs, ws, we)
	j := judgeInputJSON{
		Run:                   runIdentity(step, meta, sum, ws, we),
		Window:                window,
		Families:              families,
		RouteDaily:            routeDaily,
		ShortEntries:          shorts,
		CPUMinutesExpected:    int(we.Sub(ws) / cloudsqlAlignment),
		Restarts:              restarts,
		Probe:                 probe,
		Effects:               effects,
		OutboxOldestUnsentMax: unsent.Max,
		OutboxBeforeWindow:    unsent.BeforeWindow,
		OutboxBeforeWindowMax: unsent.BeforeWindowMax,
		Entries:               replayEntries(sum),
		RequestLineP95:        requestLineP95OfFamilies(lines.byFamily),
		ArtifactsLargestBytes: lines.artifactsLargest,
		Fleet:                 fleet,
		Copy:                  copyFacts,
		Load:                  load,
		Layout:                layout,
		Background:            reportBackground{Start: bgStart, End: bgEnd, Prewindow: prewindow, Webhooks: windowWebhooks, CompactionSweep: compactionSweep},
		Rollout:               rollout,
		Minutes:               sum.Minutes,
		StandIns:              standIns,
		MixDay:                mixDayOf(mixDoc),
		Sizing:                sizing,
		SearchMinutes:         lines.searchMinutes(),
		SearchFound:           searchFoundOf(sum.Mix),
		DisturbedPods:         disturbed,
		FixturePreparation:    readStepFixturePreparation(step),
	}
	if stmts != nil {
		j.Statements, j.StatementsPartial, j.LockWaits = stmts.Statements, stmts.StatementsPartial, new(len(stmts.LockWaits))
		j.IO, j.HotSet, j.MeaningGraphs = stmts.IO, stmts.HotSet, stmts.MeaningGraphs
		j.DatabaseBytes, j.SharedBuffersBytes, j.Extensions = stmts.DatabaseBytes, stmts.SharedBuffersBytes, stmts.Extensions
		j.Activity, j.SearchStatements = stmts.Activity, stmts.SearchStatements
	}
	if j.MeaningGraphs == nil {
		note, found, err := readStepFile[stepMeaningGraphsNote](filepath.Join(step, meaningGraphsNoteFile), "meaning graphs", "a meaning-graphs record", true)
		if err != nil {
			return judgeInputJSON{}, err
		}
		if found {
			j.MeaningGraphsUnmeasured = note.Unmeasured
		}
	}
	j.ResultsMix = mixHolds(sum, keepResults)
	j.DeployMix = mixHolds(sum, keepDeploys)
	u := sum.UngrantedLocks
	j.DeployLock = &deployLockReading{Samples: u.Samples, Errors: u.Errors, LongestS: u.DeployLockLongestWaitS, IntervalS: u.IntervalS}
	if found {
		j.GitHubFake = &githubFake
	}
	if mergesFound {
		j.Merges = &merges
	}
	if hubStoreFound {
		j.HubStore = &hubStore
	}
	parts := slices.Clone(sum.Parts)
	for _, part := range sortedKeys(unread) {
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	for _, part := range parts {
		missing := unwrittenFiles(step, part)
		reason := unread[part]
		if reason == "" {
			if len(missing) == 0 {
				continue
			}
			reason = fmt.Sprintf("the run ran its %s part and the step holds no %s", part, strings.Join(missing, " and no "))
		}
		if part == partGitHubFake {
			j.GitHubFake = &githubFakeWindow{Error: reason}
			continue
		}
		if part == partPRSubscribers {
			if j.Load != nil {
				j.Load.SubscribersReason = reason
			}
			continue
		}
		if part == partPodRestarts && j.Restarts != nil {
			continue
		}
		j.Unwritten = append(j.Unwritten, unwrittenPartLines(part, reason)...)
	}
	embed, err := readEmbedQueryReading(step, embedDelays, ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	podCPU, err := readDispatchPodCPU(step, procs, ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	j.Void = &voidReadings{EmbedQuery: embed, DispatchCPU: podCPU, SearchDegraded: lines.searchDegraded()}
	return j, nil
}

// searchMinute is one minute of the measured window that holds a search answer: its answers, their
// nearest-rank p95, those marked degraded and those answered without a warm meaning graph.
type searchMinute struct {
	Minute    time.Time `json:"minute"`
	Answers   int       `json:"answers"`
	P95S      *float64  `json:"p95_s"`
	Degraded  int       `json:"degraded"`
	ColdGraph int       `json:"cold_graph"`
}

// searchFoundReading is the replay's 2xx answers of the search family in the window that list their
// items, Found those of them that list at least one, and Unlisted the 2xx answers that list none at
// all (mixEntryRecord's search counts); Unmeasured says why the run holds none to read.
type searchFoundReading struct {
	Unmeasured string `json:"unmeasured,omitempty"`
	Answers    int64  `json:"answers"`
	Found      int64  `json:"found"`
	Unlisted   int64  `json:"unlisted"`
}

// searchFoundOf sums the search entries' answers of rec, the run's mix; nil for a run that drove no
// saved mix, and unmeasured, naming why, for one that drove no search entry.
func searchFoundOf(rec *mixRecord) *searchFoundReading {
	if rec == nil {
		return nil
	}
	r := &searchFoundReading{}
	entries := 0
	for _, e := range rec.Entries {
		if e.Family != familySearch {
			continue
		}
		entries++
		r.Answers += e.SearchAnswers
		r.Found += e.SearchFound
		r.Unlisted += e.SearchUnlisted
	}
	if entries == 0 {
		r.Unmeasured = "the run's mix holds no entry of the search family"
	}
	return r
}

// stubEmbedLogFile is the stub embedder's log in a step, which cluster.sh copies from the runner.
const stubEmbedLogFile = "stub-embed.log"

// stubEmbedDrawnRE is the end of the stub embedder's line for a query call: the answer time it drew
// from its -query-delays file, which only a build whose stub embedder takes that flag writes.
var stubEmbedDrawnRE = regexp.MustCompile(`, query delay (\d+)us$`)

// voidReadings are what a run void for counts for nothing on (the judge's void.* lines): the stub
// embedder's query answer times against production's, each Dispatch pod's CPU against its limit,
// and the search answers of the measured window by their degraded marks; SearchDegraded is nil in a
// judge input written before judge-input read it.
type voidReadings struct {
	EmbedQuery     embedQueryReading      `json:"embed_query"`
	DispatchCPU    []podCPUReading        `json:"dispatch_cpu"`
	SearchDegraded *searchDegradedReading `json:"search_degraded,omitempty"`
}

// searchDegradedReading is the search family's answers in the measured window, every request line
// of any status, those whose line carries the degraded mark at all (Marked, an empty mark
// included), its 2xx answers degraded by class (degradedClass), those marked meaning_partial by the
// cause named, and each search route's degraded answers; Unmeasured says why the step holds none
// to read.
type searchDegradedReading struct {
	Unmeasured            string                `json:"unmeasured,omitempty"`
	Answers               int                   `json:"answers"`
	Marked                int                   `json:"marked"`
	ByClass               map[string]int        `json:"by_class,omitempty"`
	MeaningPartialByCause map[string]int        `json:"meaning_partial_by_cause,omitempty"`
	Routes                []searchRouteDegraded `json:"routes,omitempty"`
}

// searchRouteDegraded is one search route's 2xx answers degraded in the measured window: each one's
// elapsed time in ms, ascending, which the judge counts above every limit in the route's and its
// family's p95 and p99, and their counts by class and, for meaning_partial, by cause.
type searchRouteDegraded struct {
	Method    string         `json:"method"`
	Route     string         `json:"route"`
	ElapsedMS []int64        `json:"elapsed_ms"`
	ByClass   map[string]int `json:"by_class"`
	ByCause   map[string]int `json:"by_cause,omitempty"`
}

// embedQueryReading is the stub embedder's query answer times drawn in the window beside
// production's, the -query-delays file's; Unmeasured says why either is missing.
type embedQueryReading struct {
	Unmeasured string          `json:"unmeasured,omitempty"`
	Production *delayQuantiles `json:"production,omitempty"`
	Drawn      *delayQuantiles `json:"drawn,omitempty"`
}

// delayQuantiles are answer times' count and nearest-rank p50, p95 and p99, in microseconds.
type delayQuantiles struct {
	Count int   `json:"count"`
	P50Us int64 `json:"p50_us"`
	P95Us int64 `json:"p95_us"`
	P99Us int64 `json:"p99_us"`
}

// podCPUReading is one Dispatch pod's p95 minute of CPU cores over the window and its CPU limit;
// Unmeasured says why either is missing.
type podCPUReading struct {
	Pod        string   `json:"pod"`
	Minutes    int      `json:"minutes"`
	CoresP95   *float64 `json:"cores_p95_1m"`
	LimitCores *float64 `json:"limit_cores"`
	Unmeasured string   `json:"unmeasured,omitempty"`
}

// quantilesOf is values' count and quantiles, sorting values.
func quantilesOf(values []int64) *delayQuantiles {
	slices.Sort(values)
	return &delayQuantiles{Count: len(values), P50Us: nearestRank(values, 0.5), P95Us: nearestRank(values, 0.95), P99Us: nearestRank(values, 0.99)}
}

// readEmbedQueryReading reads production's answer times from delaysFile and the draws of the
// step's stub embedder log in [ws, we). A delays file that is not one whole number a line is
// refused; no file, an empty one, no log or no draw in the window leaves the reading unmeasured.
func readEmbedQueryReading(step, delaysFile string, ws, we time.Time) (embedQueryReading, error) {
	if delaysFile == "" {
		return embedQueryReading{Unmeasured: "judge-input was given no -embed-query-delays, production's query answer times the stub embedder draws from"}, nil
	}
	b, err := os.ReadFile(delaysFile)
	if err != nil {
		return embedQueryReading{}, fmt.Errorf("-embed-query-delays: %w", err)
	}
	var production []int64
	for i, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		us, err := strconv.ParseInt(line, 10, 64)
		if err != nil || us < 0 {
			return embedQueryReading{}, fmt.Errorf("-embed-query-delays %s line %d is %q, not a whole number of microseconds", delaysFile, i+1, line)
		}
		production = append(production, us)
	}
	if len(production) == 0 {
		return embedQueryReading{Unmeasured: fmt.Sprintf("-embed-query-delays %s holds no answer time", delaysFile)}, nil
	}
	r := embedQueryReading{Production: quantilesOf(production)}
	logPath := filepath.Join(step, stubEmbedLogFile)
	f, err := os.Open(logPath)
	if errors.Is(err, os.ErrNotExist) {
		r.Unmeasured = "the step holds no " + stubEmbedLogFile + ", the stub embedder's log of its draws"
		return r, nil
	}
	if err != nil {
		return embedQueryReading{}, err
	}
	defer f.Close()
	var drawn []int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		m := stubEmbedDrawnRE.FindStringSubmatch(line)
		if m == nil || len(line) < len(logTimeLayout) {
			continue
		}
		at, err := time.Parse(logTimeLayout, line[:len(logTimeLayout)])
		if err != nil || at.Before(ws) || !at.Before(we) {
			continue
		}
		us, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return embedQueryReading{}, fmt.Errorf("%s: %q draws no whole number of microseconds", logPath, line)
		}
		drawn = append(drawn, us)
	}
	if err := sc.Err(); err != nil {
		return embedQueryReading{}, fmt.Errorf("%s: %w", logPath, err)
	}
	if len(drawn) == 0 {
		r.Unmeasured = fmt.Sprintf("%s holds no query delay the stub embedder drew in the window", stubEmbedLogFile)
		return r, nil
	}
	r.Drawn = quantilesOf(drawn)
	return r, nil
}

// readDispatchPodCPU is each Dispatch pod of the window's p95 minute of CPU cores (cgroupMinutes)
// and its CPU limit, from the step's cgroup.jsonl: every pod whose envoy-dispatch container has a
// sample in [ws, we], and every pod procs names. A pod with no sample, no whole minute of them or
// no limit is unmeasured, naming why.
func readDispatchPodCPU(step string, procs []dispatchProcess, ws, we time.Time) ([]podCPUReading, error) {
	pods := map[string]*roleSamples{}
	samplesPath := filepath.Join(step, "cgroup.jsonl")
	noSamples := ""
	if _, err := os.Stat(samplesPath); errors.Is(err, os.ErrNotExist) {
		noSamples = "the step holds no cgroup.jsonl"
	} else {
		var err error
		pods, err = readCgroupSamplesBy(samplesPath, ws, we, we, func(s *cgroupSample) string {
			if s.Role != "dispatch" || s.Container != cgroupDispatchContainer {
				return ""
			}
			return s.Pod
		})
		if err != nil {
			return nil, err
		}
	}
	names := map[string]bool{}
	for pod, rs := range pods {
		if slices.ContainsFunc(rs.in, func(s cgroupSample) bool { return !s.At.Before(ws) && !s.At.After(we) }) {
			names[pod] = true
		}
	}
	for _, p := range procs {
		if p.Pod != "" {
			names[p.Pod] = true
		}
	}
	out := []podCPUReading{}
	for _, pod := range slices.Sorted(maps.Keys(names)) {
		r := podCPUReading{Pod: pod}
		rs := pods[pod]
		switch {
		case noSamples != "":
			r.Unmeasured = noSamples
		case rs == nil || len(rs.in) == 0:
			r.Unmeasured = "cgroup.jsonl holds no sample of its " + cgroupDispatchContainer + " container in the window"
		}
		if r.Unmeasured != "" {
			out = append(out, r)
			continue
		}
		w := rs.window(ws, we)
		for i := len(w.good) - 1; i >= 0 && r.LimitCores == nil; i-- {
			r.LimitCores = cpuMaxCores(w.good[i].CPUMax)
		}
		var cores []float64
		for _, m := range cgroupMinutes(w.good, w.cut, ws, we) {
			if m != nil {
				cores = append(cores, m.Cores)
			}
		}
		r.Minutes = len(cores)
		if len(cores) > 0 {
			slices.Sort(cores)
			r.CoresP95 = new(nearestRank(cores, 0.95))
		}
		switch {
		case r.CoresP95 == nil:
			r.Unmeasured = "its samples span no whole minute of the window without a gap"
		case r.LimitCores == nil:
			r.Unmeasured = "no sample of its " + cgroupDispatchContainer + " container states a CPU limit (cpu.max)"
		}
		out = append(out, r)
	}
	return out, nil
}

// mixDayOf is the day the mix document was read over, nil for one that names none.
func mixDayOf(doc mixDocument) *reportWindow {
	if doc.Source.From.IsZero() || doc.Source.To.IsZero() {
		return nil
	}
	return &reportWindow{From: doc.Source.From, To: doc.Source.To}
}

// shortEntriesOf are the planned entries rec names as sent under mixUnmeasuredBelow of their offer
// (mixRecord.UnmeasuredEntries), refused by name where one names no entry of the plan.
func shortEntriesOf(rec *mixRecord) ([]shortEntry, error) {
	if rec == nil {
		return nil, nil
	}
	var out []shortEntry
	for _, name := range rec.UnmeasuredEntries {
		i := slices.IndexFunc(rec.Entries, func(e mixEntryRecord) bool { return e.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("summary.json's mix names the unmeasured entry %q, which is no entry of its plan", name)
		}
		e := rec.Entries[i]
		out = append(out, shortEntry{Entry: e.Name, Method: e.Method, Route: e.Route, Offered: e.Offered, Sent: e.Sent})
	}
	return out, nil
}

// readEnvoyProcesses reads envoy-processes.jsonl into the sampler's dispatchProcesses, each with
// its final metrics log attached when its record names one.
func readEnvoyProcesses(step string) ([]dispatchProcess, error) {
	path := filepath.Join(step, judgeProcessesFile)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the run's per-process scrapes: %w", err)
	}
	defer func() { _ = f.Close() }()
	var procs []dispatchProcess
	dec := json.NewDecoder(f)
	for rec := 1; ; rec++ {
		var r judgeProcessRecord
		if err := dec.Decode(&r); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("%s record %d is not a process record: %w", path, rec, err)
		}
		// A counter that goes down at the same address is a container that restarted: the window
		// reads it as one process per run of the counter, not one summed process. A pod the sampler
		// never scraped (it started and ended between two scrapes) is the one process its record
		// and final log describe.
		segments := groupByProcess(r.Address, r.Scrapes)
		if len(segments) == 0 {
			segments = []dispatchProcess{{Address: r.Address}}
		}
		var final *finalMetrics
		unstamped := r.Unstamped
		if r.FinalLog != "" {
			logPath := filepath.Join(step, r.FinalLog)
			lf, oerr := os.Open(logPath)
			if oerr != nil {
				return nil, fmt.Errorf("the final metrics log of the process at %s: %w", r.Address, oerr)
			}
			fm, un, rerr := readFinalMetricsLog(lf)
			_ = lf.Close()
			if rerr != nil {
				return nil, fmt.Errorf("%s: %w", logPath, rerr)
			}
			final, unstamped = fm, un
		}
		for i := range segments {
			p := segments[i]
			p.Pod = r.Pod
			if i == len(segments)-1 {
				// The last process at the address is the one the record's edges describe: its
				// container start, whether it ended, its final metrics log and unstamped total.
				// Each earlier process ended when the container restarted, with no final log.
				p.StartTime = r.StartTime
				p.Ended = r.Ended
				p.Unstamped = unstamped
				p.Final = final
			} else {
				p.Ended = true
			}
			procs = append(procs, p)
		}
	}
	if len(procs) == 0 {
		return nil, fmt.Errorf("%s holds no process", path)
	}
	return procs, nil
}

// The name cluster.sh gives each Dispatch pod's log it follows, final-metrics-<pod>.log.
const (
	finalLogPrefix = "final-metrics-"
	finalLogSuffix = ".log"
)

// compactionSweepMessage is the msg of the line each pass of the server's compaction sweep logs
// (docs' compactionSweepPass), and compactionSweepCounts the counts a whole pass's line names; a
// failed pass's line names its error alone. compactionSweepMsgField is that msg as slog writes it,
// which still names a sweep line cut short past it.
const compactionSweepMessage = "dispatch: document compaction sweep"

var (
	compactionSweepCounts   = []string{"candidates", "compacted", "rows_deleted", "left_to_queue", "forgotten"}
	compactionSweepMsgField = "msg=" + strconv.Quote(compactionSweepMessage)
)

// compactionSweepPass is one pass of the server's compaction sweep as its line gives it: its time,
// and its counts, or the error that failed it.
type compactionSweepPass struct {
	At          time.Time `json:"at"`
	Candidates  int64     `json:"candidates"`
	Compacted   int64     `json:"compacted"`
	RowsDeleted int64     `json:"rows_deleted"`
	LeftToQueue int64     `json:"left_to_queue"`
	Forgotten   int64     `json:"forgotten"`
	Error       string    `json:"error,omitempty"`
}

// compactionSweepReading is the passes of the server's compaction sweep in the window, in time
// order, or why they are unmeasured. Only that sweep compacts an owed document whose artifact is
// deleted or has no row, which the pre-window phase's drains leave to it, so the report says
// whether it ran.
type compactionSweepReading struct {
	Passes     []compactionSweepPass `json:"passes"`
	Unmeasured string                `json:"unmeasured,omitempty"`
}

// oldestUnsentReadings are the window's envoy_dispatch_outbox_oldest_unsent_seconds readings, each
// a reading v at scrape time t of an event committed at t − v: the greatest of those of an event
// committed in the window, nil when none was, and the count and the greatest of those of an event
// committed before it, which a run with owed outbox work at its start reads in its first minutes.
type oldestUnsentReadings struct {
	Max             *float64
	BeforeWindow    int
	BeforeWindowMax *float64
}

// outboxOldestUnsentOf sorts every scrape's oldest-unsent reading in [ws, we] by whether its event
// was committed before ws.
func outboxOldestUnsentOf(procs []dispatchProcess, ws, we time.Time) oldestUnsentReadings {
	var out oldestUnsentReadings
	for _, p := range procs {
		for _, s := range p.Scrapes {
			if s.At.Before(ws) || s.At.After(we) {
				continue
			}
			for key, v := range s.Series {
				if name, _ := splitMetricKey(key); name != outbox.OldestUnsentMetric {
					continue
				}
				if s.At.Add(-time.Duration(v * float64(time.Second))).Before(ws) {
					out.BeforeWindow++
					if out.BeforeWindowMax == nil || v > *out.BeforeWindowMax {
						out.BeforeWindowMax = new(v)
					}
				} else if out.Max == nil || v > *out.Max {
					out.Max = new(v)
				}
			}
		}
	}
	return out
}

// findMixFile is the mix document to read: -mix when given, else the step's one mix-<day>.json.
func findMixFile(step, mixFlag string) (string, error) {
	if mixFlag != "" {
		return mixFlag, nil
	}
	matches, err := filepath.Glob(filepath.Join(step, "mix-*.json"))
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("%s holds no mix-<day>.json; name the mix the run drove with -mix", step)
	default:
		return "", fmt.Errorf("%s holds %d mix-<day>.json files; name the one the run drove with -mix", step, len(matches))
	}
}

// readMixDocument reads a mix document, refused by name when it cannot be read or does not decode.
func readMixDocument(path string) (mixDocument, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return mixDocument{}, fmt.Errorf("the mix the run drove: %w", err)
	}
	var doc mixDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return mixDocument{}, fmt.Errorf("%s is not a mix document: %w", path, err)
	}
	return doc, nil
}

// plannedFamiliesAndRouteDaily are the (family, kind) the run's plan sent, in the order they
// first appear, and the routes of more than routeDailyJudged requests a day of the named day it
// sent, keyed "<method> <route>" as the judge names them: its entries with a rate after the
// changes, and the socket routes it held sockets of. A route of family none is neither, and a run
// that drove no saved mix (rec nil) has neither.
func plannedFamiliesAndRouteDaily(rec *mixRecord) ([]routeClass, map[string]int64) {
	var families []routeClass
	seen := map[routeClass]bool{}
	perDay := map[string]float64{}
	sent := func(method, route string, family routeFamily, kind routeKind, day float64) {
		if family == familyNone {
			return
		}
		class := routeClass{Family: family, Kind: kind}
		if !seen[class] {
			seen[class] = true
			families = append(families, class)
		}
		perDay[method+" "+route] += day
	}
	if rec != nil {
		for _, e := range rec.Entries {
			if e.PerSecond > 0 {
				sent(e.Method, e.Route, e.Family, e.Kind, e.RequestsPerDay)
			}
		}
		for _, s := range rec.Sockets {
			if s.Sockets > 0 {
				sent(s.Method, s.Route, s.Family, s.Kind, s.RequestsPerDay)
			}
		}
	}
	daily := map[string]int64{}
	for route, day := range perDay {
		if n := int64(math.Round(day)); n > routeDailyJudged {
			daily[route] = n
		}
	}
	return families, daily
}

// mixHolds is whether the run's plan sent a route keep accepts: an entry with a rate after the
// changes, the saved mix's own or one a -mix-change added.
func mixHolds(sum summary, keep func(map[string]string) bool) bool {
	if sum.Mix == nil {
		return false
	}
	for _, e := range sum.Mix.Entries {
		if e.PerSecond > 0 && keep(map[string]string{"method": e.Method, "route": e.Route}) {
			return true
		}
	}
	return false
}

// readStepCopyFacts is what the step's copy.json says of the copy's multiple, its source, its
// build's start, its ready time and its open checks (copyFacts); nil for a step that holds none,
// as a run on no copy does.
func readStepCopyFacts(step string) (*copyFacts, error) {
	rec, found, err := readStepFile[copyRecord](filepath.Join(step, copyRecordFile), "copy record", "a copy record", true)
	if err != nil || !found {
		return nil, err
	}
	facts := &copyFacts{Multiple: rec.Multiple, MultipleRule: rec.MultipleRule.Rule, ReadyAt: rec.ReadyAt}
	if !rec.Source.SnapshotTime.IsZero() {
		snapshot := rec.Source.SnapshotTime
		facts.SourceKind, facts.SnapshotTime = rec.Source.Kind, &snapshot
	}
	if !rec.Source.BuildStartedAt.IsZero() {
		built := rec.Source.BuildStartedAt
		facts.BuildStartedAt = &built
	}
	if n, ok := rec.MultipleRule.SourceCounts[copyKindOpenChecks]; ok {
		facts.SourceOpenChecks = &n
	}
	if n, ok := rec.MultipleRule.CopyCounts[copyKindOpenChecks]; ok {
		facts.CopyOpenChecks = &n
	}
	return facts, nil
}

// loadFactsOf is what the load lines read of a run that drove a saved mix: the run's start, the
// window's offered and sent requests and its length, the kept mix's daily total, the run's rate
// multiple and R2's of the kept mix, and the sessions the listener held at the window's end beside
// those the run's schedule named; nil for a run that drove no saved mix.
func loadFactsOf(meta metaFile, sum summary, doc mixDocument, ws, we time.Time) *loadFacts {
	if sum.Mix == nil {
		return nil
	}
	f := &loadFacts{
		RunStart: meta.Start, WindowSeconds: we.Sub(ws).Seconds(), RateMultiple: sum.Mix.RateMultiple,
		TenfoldRateMultiple: sum.Mix.Tenfold.RateMultiple, BusiestHour: sum.Mix.Tenfold.Hour, BusiestHourRPS: sum.Mix.Tenfold.PerSecond,
		MixHour: sum.Mix.MixHour, SessionsScheduled: sum.Mix.Sessions,
	}
	switch s := sum.Sessions; {
	case s.ActiveAtWindowEnd != nil:
		f.SessionsHeld = s.ActiveAtWindowEnd
	case s.ActiveError != "":
		f.SessionsHeldReason = "the listener's live sessions were not read at the window's end: " + s.ActiveError
	default:
		f.SessionsHeldReason = "summary.json holds no reading of the listener's live sessions at the window's end"
	}
	for _, e := range sum.Mix.Entries {
		f.Offered += e.Offered
		f.Sent += e.Sent
	}
	for _, r := range doc.Routes {
		f.MixDailyTotal += r.RequestsPerDay
	}
	return f
}

// readStepSummary reads summary.json, refused by name when it cannot be read or does not decode.
func readStepSummary(step string) (summary, error) {
	path := filepath.Join(step, summaryFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		return summary{}, fmt.Errorf("the run's summary: %w", err)
	}
	var sum summary
	if err := json.Unmarshal(b, &sum); err != nil {
		return summary{}, fmt.Errorf("%s is not a run summary: %w", path, err)
	}
	return sum, nil
}

// readStepMeta reads meta.json, refused by name when it cannot be read or does not decode.
func readStepMeta(step string) (metaFile, error) {
	path := filepath.Join(step, "meta.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return metaFile{}, fmt.Errorf("the run's meta: %w", err)
	}
	var meta metaFile
	if err := json.Unmarshal(b, &meta); err != nil {
		return metaFile{}, fmt.Errorf("%s is not a run meta: %w", path, err)
	}
	return meta, nil
}

// stepWindow is the measured window of meta, refused when meta names none.
func stepWindow(meta metaFile) (ws, we time.Time, err error) {
	if meta.WindowStart.IsZero() || !meta.WindowEnd.After(meta.WindowStart) {
		return ws, we, fmt.Errorf("meta.json has no window: window_start %s, window_end %s",
			meta.WindowStart.UTC().Format(time.RFC3339), meta.WindowEnd.UTC().Format(time.RFC3339))
	}
	return meta.WindowStart, meta.WindowEnd, nil
}

// readStepFile reads path into T. optional makes a missing file no error, with found false; a read
// error names the run's readNoun and a decode error the path and parseNoun, each caller's wording
// exactly. It is the one reader the step's optional JSON files share.
func readStepFile[T any](path, readNoun, parseNoun string, optional bool) (v T, found bool, err error) {
	b, err := os.ReadFile(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, fmt.Errorf("the run's %s: %w", readNoun, err)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return v, false, fmt.Errorf("%s is not %s: %w", path, parseNoun, err)
	}
	return v, true, nil
}

// readStepStatements reads pg-statements.json, nil for a step that holds no such file: on a Cloud
// SQL clone the step may take none, and for a run that ran its pg_statements part the judge's lines
// say the file is missing (unwrittenPartLines). A file without its statements or lock_waits array
// is refused.
func readStepStatements(step string) (*stepStatements, error) {
	f, found, err := readStepFile[stepStatements](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil || !found {
		return nil, err
	}
	if f.Statements == nil || f.LockWaits == nil {
		return nil, fmt.Errorf("%s lacks its statements or lock_waits array", pgStatementsFileName)
	}
	return &f, nil
}

// stepStatements is pg-statements.json as judge-input reads it: the statements file, and its
// meaning_graphs in the judge's own shape, which the outer field decodes in place of any the
// statements file holds.
type stepStatements struct {
	pgStatementsOut
	MeaningGraphs *judgeMeaningGraphs `json:"meaning_graphs"`
}

// meaningGraphsNoteFile is the step's record of a replay that read no meaning graph (cluster.sh's
// replay-mix given no --graph-bound), and stepMeaningGraphsNote its fields: meaning_graphs null
// and why.
const meaningGraphsNoteFile = "meaning-graphs.json"

type stepMeaningGraphsNote struct {
	Unmeasured string `json:"meaning_graphs_unmeasured"`
}

// judgeMeaningGraphs is pg-statements.json's meaning_graphs, loadgen graph-walkable's reading of
// the meaning graphs at the window's start and end, of which the judge holds whether every large
// graph was walkable (void.search.graph_not_walkable); an edge is nil where the file holds none.
type judgeMeaningGraphs struct {
	Start *judgeMeaningGraphsReading `json:"start"`
	End   *judgeMeaningGraphsReading `json:"end"`
}

// judgeMeaningGraphsReading is one edge's reading: each kind's exact-read bound and comparison, why
// the reading could not be taken, and each graph.
type judgeMeaningGraphsReading struct {
	Unmeasured string                  `json:"unmeasured,omitempty"`
	Bounds     map[string]meaningBound `json:"bounds"`
	Graphs     []judgeMeaningGraph     `json:"graphs"`
}

// judgeMeaningGraph is one graph: its partition's copies of each kind and whether it is walkable.
type judgeMeaningGraph struct {
	Graph    string           `json:"graph"`
	Copies   map[string]int64 `json:"copies"`
	Walkable bool             `json:"walkable"`
}

// coldLarge are the reading's graphs that are large by their kinds' bounds and not walkable, and
// unbounded each kind a graph holds copies of that Bounds gives no bound for, as "kind (graph)":
// whether such a graph is large cannot be told.
func (r *judgeMeaningGraphsReading) coldLarge() (cold, unbounded []string) {
	for _, g := range r.Graphs {
		large := false
		for _, kind := range sortedKeys(g.Copies) {
			b, ok := r.Bounds[kind]
			switch {
			case !ok && g.Copies[kind] > 0:
				unbounded = append(unbounded, kind+" ("+g.Graph+")")
			case ok && b.large(g.Copies[kind]):
				large = true
			}
		}
		if large && !g.Walkable {
			cold = append(cold, g.Graph)
		}
	}
	return cold, unbounded
}

// readStepProbe reads probe.json's gated measures. An absent file is a run without -probe, which
// has no probe line.
func readStepProbe(step string) ([]measure, error) {
	probe, found, err := readStepFile[[]measure](filepath.Join(step, probeFile), "probe lines", "a probe-line array", true)
	if err != nil || !found {
		return nil, err
	}
	byID := make(map[string]measure, len(probe))
	for _, m := range probe {
		byID[m.ID] = m
	}
	var complete []measure
	for _, family := range probeFamilies() {
		id := fmt.Sprintf(measureProbeIDFormat, family)
		m, held := byID[id]
		if !held {
			limit := 0.0
			m = measure{ID: id, Unit: unitCount, Limit: &limit, Comparison: compareAtMost,
				State: measureUnmeasured, Reason: probeFile + " holds no line for this family"}
		} else if m.State == measurePass && m.Value == nil {
			m.State, m.Reason = measureUnmeasured, probeFile+" gives a passing line with no reading"
		}
		m.Gated = true
		complete = append(complete, m)
	}
	return complete, nil
}

// readStepEffects reads effects.json's record (effectsInput) and returns Part D's six effects
// measures (evaluateEffects). An absent file is a run that drove no mix, which has no effects line.
func readStepEffects(step string) ([]measure, error) {
	input, found, err := readStepFile[effectsInput](filepath.Join(step, effectsInputFile), "effects", "an effects record", true)
	if err != nil || !found {
		return nil, err
	}
	return evaluateEffects(input), nil
}

// readStepFleet reads fleet.json's fleet.peers (loadgen fleet-peers) as the report's reportFleet.
// An absent file is a run with no fleet section: the report carries none.
func readStepFleet(step string) (*reportFleet, error) {
	fleet, found, err := readStepFile[reportFleet](filepath.Join(step, fleetFile), "fleet peers", "a fleet record", true)
	if err != nil || !found {
		return nil, err
	}
	return &fleet, nil
}

// readStepPodLogs reads the Dispatch pods' logs the run followed (final-metrics-<pod>.log, which
// hold each pod's lines as well as its final metrics): the copy's own request lines, each family's
// elapsed times, the artifacts listing's largest answer, and the window's search answers by their
// degraded marks, by minute and by their tail, a step with no such log reading none; and the passes
// of the server's compaction sweep in the window, unmeasured when it holds no log or a sweep line in
// one does not read, naming the log and the line. judge-input writes them into judge-input.json so
// the Job need not ship those logs to the issue pod.
func readStepPodLogs(step string, window reportWindow) (*requestLines, *compactionSweepReading, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, nil, err
	}
	rl := &requestLines{byFamily: map[routeFamily][]int64{}, window: window}
	if len(logs) == 0 {
		return rl, &compactionSweepReading{Unmeasured: "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"}, nil
	}
	var unread string
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, fmt.Errorf("the Dispatch pods' logs: %w", err)
		}
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if unread == "" && rl.sweepUnread != "" {
			unread = filepath.Base(path) + "'s " + rl.sweepUnread
		}
	}
	if unread != "" {
		return rl, &compactionSweepReading{Unmeasured: unread}, nil
	}
	sweep := &compactionSweepReading{Passes: []compactionSweepPass{}}
	for _, p := range rl.sweeps {
		if !p.At.Before(window.From) && !p.At.After(window.To) {
			sweep.Passes = append(sweep.Passes, p)
		}
	}
	slices.SortStableFunc(sweep.Passes, func(a, b compactionSweepPass) int { return a.At.Compare(b.At) })
	return rl, sweep, nil
}

// compactionSweepPassOf is the pass a compaction sweep line's fields give, and whether they are
// such a line; a sweep line with no time, or with neither its error nor each of its counts as a
// whole number, answers an error, with the pass's time where the line gave one.
func compactionSweepPassOf(fields []lineField) (compactionSweepPass, bool, error) {
	var pass compactionSweepPass
	if !slices.Contains(fields, lineField{Key: "msg", Value: compactionSweepMessage}) {
		return pass, false, nil
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	at, err := time.Parse(time.RFC3339Nano, values["time"])
	if err != nil {
		return pass, true, fmt.Errorf("it has no time: %w", err)
	}
	pass.At = at
	if pass.Error = values["error"]; pass.Error != "" {
		return pass, true, nil
	}
	into := map[string]*int64{"candidates": &pass.Candidates, "compacted": &pass.Compacted, "rows_deleted": &pass.RowsDeleted,
		"left_to_queue": &pass.LeftToQueue, "forgotten": &pass.Forgotten}
	for _, key := range compactionSweepCounts {
		if *into[key], err = strconv.ParseInt(values[key], 10, 64); err != nil {
			return pass, true, fmt.Errorf("it has no whole %s: %w", key, err)
		}
	}
	return pass, true, nil
}

// replayEntries are the run's per-entry offered/sent/answered/dropped counts, from summary.json's
// mix block; empty for a run that drove no saved mix.
func replayEntries(sum summary) []replayEntryCounts {
	if sum.Mix == nil {
		return nil
	}
	out := make([]replayEntryCounts, 0, len(sum.Mix.Entries))
	for _, e := range sum.Mix.Entries {
		out = append(out, replayEntryCounts{Entry: e.Name, Offered: e.Offered, Sent: e.Sent, Answered: e.Answered, Dropped: e.Dropped})
	}
	return out
}

// runIdentity is the report's run identity, from the step's record of the Dispatch build it served
// from (serverBuildOf), meta.json and summary.json's mix block: what the measures were measured on.
func runIdentity(step string, meta metaFile, sum summary, ws, we time.Time) reportRun {
	run := reportRun{
		RunID: meta.Step,
		// loadgen run's -build-commit: on a local stack the checkout's commit (stack.sh build-info),
		// the harness's unless LOADTEST_DISPATCH_SRC names another; on a cluster the Dispatch build's,
		// since a cluster step records no commit of the harness itself.
		HarnessCommit:   meta.BuildCommit,
		FamiliesVersion: familiesVersion,
		Window:          reportWindow{From: ws, To: we},
	}
	run.ServerCommit, run.ServerImageDigest, run.ServerCommitUnread = serverBuildOf(step, meta)
	if sum.Mix != nil {
		run.MixSHA256 = sum.Mix.MixSHA256
		run.CopyRecordSHA256 = sum.Mix.CopySHA256
		run.Multiples = reportMultiples{
			Corpus:  sum.Mix.CorpusMultiple,
			Rate:    sum.Mix.RateMultiple,
			Session: sum.Mix.SessionMultiple,
		}
		for _, c := range sum.Mix.Changes {
			run.MixChanges = append(run.MixChanges, c.Text)
		}
	}
	return run
}

// imagesFileName is cluster.sh's map of each build commit of the run to its image reference by
// digest (replay_images_json), the map loadgen fleet-peers reads as -images.
const imagesFileName = "images.json"

// dispatchRoleLabel is the label whose value dispatch marks the run's Dispatch servers. A migrate
// Job's pods and the ranking Dispatch's run the same container under another value.
const dispatchRoleLabel = "dispatch-loadtest/role"

// serverBuildOf is the Dispatch build the run served from: the commit, the image digest, and why
// the commit is empty where it is. A cluster step's pod listings give the digest the kubelet
// reports each Dispatch pod ran, and images.json the one build commit of an image of that digest; a
// build record names what was built, not what served. A step whose listings name no image a
// Dispatch pod ran is a local stack's, whose meta.json names the binary the stack ran, or else
// names no build.
func serverBuildOf(step string, meta metaFile) (commit, digest, unread string) {
	ran, err := dispatchImagesRan(step)
	if err != nil {
		return "", "", err.Error()
	}
	switch {
	case len(ran) == 0 && meta.DispatchCommit != "":
		return meta.DispatchCommit, meta.DispatchBinarySHA256, ""
	case len(ran) == 0:
		return "", "", fmt.Sprintf("the step's pod listings (%s, %s, %s) name no image a Dispatch pod ran and meta.json names no Dispatch build, so the image the run served from is unknown",
			podsWindowStartFile, podsWindowEndFile, podsWindowDeletedFile)
	case len(ran) > 1:
		var each []string
		for _, d := range sortedKeys(ran) {
			each = append(each, fmt.Sprintf("%s (%s)", d, strings.Join(ran[d], ", ")))
		}
		return "", "", fmt.Sprintf("the Dispatch pods ran %d images: %s", len(ran), strings.Join(each, "; "))
	}
	digest = sortedKeys(ran)[0]
	images, found, err := readStepFile[map[string]string](filepath.Join(step, imagesFileName), "images", "a map of build commit to image reference", true)
	switch {
	case err != nil:
		return "", digest, err.Error()
	case !found:
		return "", digest, fmt.Sprintf("the step holds no %s to name the build of %s, the image the Dispatch pods ran", imagesFileName, digest)
	}
	var commits []string
	for c, ref := range images {
		if imageDigestOf(ref) == digest {
			commits = append(commits, c)
		}
	}
	slices.Sort(commits)
	switch len(commits) {
	case 1:
		return commits[0], digest, ""
	case 0:
		return "", digest, fmt.Sprintf("%s names no build of %s, the image the Dispatch pods ran", imagesFileName, digest)
	default:
		return "", digest, fmt.Sprintf("%s names %d builds of %s, the image the Dispatch pods ran: %s", imagesFileName, len(commits), digest, strings.Join(commits, ", "))
	}
}

// dispatchImagesRan is, by the digest of each image the kubelet reports a Dispatch pod's server
// container ran, the pods that ran it: the pods listed at the window's start and end and those the
// watch saw deleted between, so a pod that came and went in the window counts too.
func dispatchImagesRan(step string) (map[string][]string, error) {
	var pods []kubePod
	for _, f := range []struct{ name, noun string }{{podsWindowStartFile, "pods at the window's start"}, {podsWindowEndFile, "pods at the window's end"}} {
		l, _, err := readStepFile[kubePodList](filepath.Join(step, f.name), f.noun, "a pod listing", true)
		if err != nil {
			return nil, err
		}
		pods = append(pods, l.Items...)
	}
	deleted, _, err := readStepFile[podDeletionRecord](filepath.Join(step, podsWindowDeletedFile), "deleted pods", "a deleted-pod watch record", true)
	if err != nil {
		return nil, err
	}
	for _, e := range deleted.Events {
		pods = append(pods, e.Object)
	}
	ran := map[string][]string{}
	for _, p := range pods {
		if p.Metadata.Labels[dispatchRoleLabel] != "dispatch" {
			continue
		}
		for _, c := range p.Status.ContainerStatuses {
			if c.Name != cgroupDispatchContainer || c.ImageID == "" {
				continue
			}
			d := imageDigestOf(c.ImageID)
			if !slices.Contains(ran[d], p.Metadata.Name) {
				ran[d] = append(ran[d], p.Metadata.Name)
			}
		}
	}
	for _, names := range ran {
		slices.Sort(names)
	}
	return ran, nil
}

// imageDigestOf is the digest an image reference names after its last @, whatever its registry,
// repository or the runtime's scheme prefix (docker-pullable://); a reference with no @ is taken
// whole.
func imageDigestOf(ref string) string {
	if i := strings.LastIndexByte(ref, '@'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}
