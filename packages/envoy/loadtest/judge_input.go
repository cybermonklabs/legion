package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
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
//                            replay's per-entry offered/sent/answered/dropped and the run's mix and
//                            copy sha256 and its three multiples.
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
//                            final_log and read by readFinalMetricsLog, and its request lines, which
//                            this command reads for request_line_p95 so the Job need not ship these
//                            logs to the issue pod.
//   - the mix document       the mix the run drove (mix-<day>.json, -mix): the families it drove
//                            and the routes of more than 1,000 requests a day in its source day.
//   - pg-statements.json     the window's ranked statements, statements_partial and the lock waits
//                            (pgStatementsOut); the count of lock waits is lock_waits.
//   - pod-restarts.json      {"restarts": N}: the pods that restarted in the window.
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
//                            snapshot and each side's open checks (copyFacts); absent for a run on
//                            no copy.
//   - layout.json            the copy's Dispatch Deployments, their roles, replicas, pod size and
//                            pool settings, and each pod's Deployment (stepLayout); absent for a run
//                            on no cluster copy, whose report skips its Layout and Sizing sections.
//   - background-start.json  loadgen background's counts of each background loop's owed work at
//     background-end.json    the window's start and end (backgroundFile); each absent for a run
//                            that counted none.
//   - rollout.json           the rollout's migrate Job and each pod's build and times
//                            (stepRollout); absent for a run that rolled no build.
//   - stand-ins.json         each stand-in's answer time, drawn from a sample of production's
//                            answers on a named day or the stated fallback (stepStandIns); absent
//                            for a run that states none, whose report says so.
//   - cgroup.jsonl           the run's cgroup samples, whose Dispatch containers' samples by their
//                            deployment the sizing reads each role's CPU and memory from
//                            (sizingReadingsOf), with layout split only.
//
// The CPU is not assembled here: loadgen judge reads the Postgres pod's db-cpu.json, which the
// run's Job writes beside this file, or for a database outside the pod reads Cloud SQL's from
// Cloud Monitoring in the issue pod (judge -job), over this file's window.

// The step files judge-input assembles from.
const (
	judgeProcessesFile = "envoy-processes.jsonl"
	podRestartsFile    = "pod-restarts.json"
	probeFile          = "probe.json"
	fleetFile          = "fleet.json"
	summaryFileName    = "summary.json"
)

// judgeProcessRecord is one Dispatch process in envoy-processes.jsonl: its address, its container
// start time (zero when it was up before the window), whether it ended in the window, its last
// unstamped total, the name of its final metrics log file (empty when it did not end whole), and
// its scrapes over the window and the drain.
type judgeProcessRecord struct {
	Address   string          `json:"address"`
	StartTime time.Time       `json:"start_time,omitempty"`
	Ended     bool            `json:"ended,omitempty"`
	Unstamped int64           `json:"unstamped,omitempty"`
	FinalLog  string          `json:"final_log,omitempty"`
	Scrapes   []processScrape `json:"scrapes"`
}

// podRestartsFileJSON is pod-restarts.json: the pods that restarted in the window.
type podRestartsFileJSON struct {
	Restarts int `json:"restarts"`
}

func runJudgeInput(args []string) error {
	fs := newCommandFlagSet("judge-input", "", "")
	step := fs.String("step", "", "the step directory holding the run's files (required)")
	mix := fs.String("mix", "", "the mix document the run drove (default the step's mix-<day>.json)")
	out := fs.String("out", "", "where judge-input.json is written (default <step>)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge-input -step <step dir> [-mix <mix doc>] [-out <dir>]")
		_, _ = fmt.Fprintln(fs.Output(), "Assembles the step's files (the per-process scrapes and final metrics logs, summary.json,")
		_, _ = fmt.Fprintln(fs.Output(), "the mix, pg-statements.json, the restarts and the probe lines) into judge-input.json, the one")
		_, _ = fmt.Fprintln(fs.Output(), "file loadgen judge reads; runs in the run's Job.")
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
	j, err := assembleJudgeInput(*step, *mix)
	if err != nil {
		return err
	}
	dst := filepath.Join(*out, judgeInputFile)
	if err := writeIndentedJSON(dst, j); err != nil {
		return err
	}
	newLogger("judge-input").Printf("wrote %s: %d families, %d routes over %d a day, %d replay entries, window %s to %s",
		dst, len(j.Families), len(j.RouteDaily), routeDailyJudged, len(j.Entries),
		j.Run.Window.From.UTC().Format(time.RFC3339), j.Run.Window.To.UTC().Format(time.RFC3339))
	return nil
}

// assembleJudgeInput reads the step's files into a judgeInputJSON. A file it needs but cannot read
// is an error naming it.
func assembleJudgeInput(step, mixFlag string) (judgeInputJSON, error) {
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

	stmts, partial, lockWaits, err := readStepStatements(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	restarts, err := readStepRestarts(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	probe, err := readStepProbe(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	effects, err := readStepEffects(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	requestLineP95, artifactsLargest, err := readStepRequestLines(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	fleet, err := readStepFleet(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	githubFake, found, err := readStepFile[githubFakeWindow](filepath.Join(step, githubFakeFile), "GitHub fake's counts", "a GitHub fake counts file", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	merges, mergesFound, err := readStepFile[mergesRecord](filepath.Join(step, mergesFile), "merges", "a merges record", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	copyFacts, err := readStepCopyFacts(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	layout, err := readStepLayout(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	bgStart, err := readBackgroundFile(step, backgroundStartFile)
	if err != nil {
		return judgeInputJSON{}, err
	}
	bgEnd, err := readBackgroundFile(step, backgroundEndFile)
	if err != nil {
		return judgeInputJSON{}, err
	}
	rollout, err := readStepRollout(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	standIns, err := readStepStandIns(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	sizing, err := sizingReadingsOf(step, layout, procs, sum, ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}

	j := judgeInputJSON{
		Run:                   runIdentity(meta, sum, ws, we),
		Window:                window,
		Families:              families,
		RouteDaily:            routeDaily,
		CPUMinutesExpected:    int(we.Sub(ws) / cloudsqlAlignment),
		PodRestarts:           restarts,
		Probe:                 probe,
		Statements:            stmts,
		Effects:               effects,
		StatementsPartial:     partial,
		OutboxOldestUnsentMax: outboxOldestUnsentMax(procs),
		LockWaits:             lockWaits,
		Entries:               replayEntries(sum),
		RequestLineP95:        requestLineP95,
		ArtifactsLargestBytes: artifactsLargest,
		Fleet:                 fleet,
		Copy:                  copyFacts,
		Load:                  loadFactsOf(meta, sum, mixDoc, ws, we),
		Layout:                layout,
		Background:            reportBackground{Start: bgStart, End: bgEnd},
		Rollout:               rollout,
		Minutes:               sum.Minutes,
		StandIns:              standIns,
		Sizing:                sizing,
	}
	j.ResultsMix = mixHolds(sum, keepResults)
	j.DeployMix = mixHolds(sum, keepDeploys)
	u := sum.UngrantedLocks
	j.DeployLock = &deployLockReading{Samples: u.Samples, Errors: u.Errors, LongestS: u.DeployLockLongestWaitS}
	if found {
		j.GitHubFake = &githubFake
	}
	if mergesFound {
		j.Merges = &merges
	}
	return j, nil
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
		// reads it as one process per run of the counter, not one summed process.
		segments := groupByProcess(r.Address, r.Scrapes)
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
		pod := podOfFinalLog(r.FinalLog)
		for i := range segments {
			p := segments[i]
			p.Pod = pod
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

// podOfFinalLog is the pod a final metrics log's name names, "" for a name of another shape.
func podOfFinalLog(name string) string {
	pod, ok := strings.CutPrefix(name, finalLogPrefix)
	if !ok {
		return ""
	}
	pod, ok = strings.CutSuffix(pod, finalLogSuffix)
	if !ok {
		return ""
	}
	return pod
}

// outboxOldestUnsentMax is the greatest envoy_dispatch_outbox_oldest_unsent_seconds gauge any
// scrape of any process reported, nil when no scrape held the gauge (no process held the outbox).
func outboxOldestUnsentMax(procs []dispatchProcess) *float64 {
	var max float64
	seen := false
	for _, p := range procs {
		for _, s := range p.Scrapes {
			for key, v := range s.Series {
				if name, _ := splitMetricKey(key); name == outbox.OldestUnsentMetric {
					if !seen || v > max {
						max, seen = v, true
					}
				}
			}
		}
	}
	if !seen {
		return nil
	}
	return &max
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

// readStepCopyFacts is what the step's copy.json says of the copy's multiple, its source and its
// open checks (copyFacts); nil for a step that holds none, as a run on no copy does.
func readStepCopyFacts(step string) (*copyFacts, error) {
	rec, found, err := readStepFile[copyRecord](filepath.Join(step, copyRecordFile), "copy record", "a copy record", true)
	if err != nil || !found {
		return nil, err
	}
	facts := &copyFacts{Multiple: rec.Multiple}
	if !rec.Source.SnapshotTime.IsZero() {
		snapshot := rec.Source.SnapshotTime
		facts.SourceKind, facts.SnapshotTime = rec.Source.Kind, &snapshot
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
// window's offered and sent requests and its length, the kept mix's daily total and the run's rate
// multiple, and the sessions the run held beside those its schedule named; nil for a run that
// drove no saved mix.
func loadFactsOf(meta metaFile, sum summary, doc mixDocument, ws, we time.Time) *loadFacts {
	if sum.Mix == nil {
		return nil
	}
	f := &loadFacts{
		RunStart: meta.Start, WindowSeconds: we.Sub(ws).Seconds(), RateMultiple: sum.Mix.RateMultiple,
		SessionsHeld: sum.Sessions.Registered, SessionsScheduled: sum.Mix.Sessions,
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

// readStepStatements reads pg-statements.json's ranked statements, its statements_partial flag and
// the count of lock waits it saw. An absent file is no statements and no lock waits: on a Cloud SQL
// clone the step may take none (the judge marks the statements unmeasured).
func readStepStatements(step string) ([]rankedStatement, bool, int, error) {
	f, _, err := readStepFile[pgStatementsOut](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil {
		return nil, false, 0, err
	}
	return f.Statements, f.StatementsPartial, len(f.LockWaits), nil
}

// readStepRestarts reads pod-restarts.json's count. An absent file is no restart record, which
// reads as 0: the plan's run records it, and a run that recorded none passes the restarts measure.
func readStepRestarts(step string) (int, error) {
	f, _, err := readStepFile[podRestartsFileJSON](filepath.Join(step, podRestartsFile), "pod restarts", "a pod-restarts file", true)
	if err != nil {
		return 0, err
	}
	return f.Restarts, nil
}

// readStepProbe reads probe.json's gated measures. An absent file is a run without -probe, which
// has no probe line.
func readStepProbe(step string) ([]measure, error) {
	probe, _, err := readStepFile[[]measure](filepath.Join(step, probeFile), "probe lines", "a probe-line array", true)
	return probe, err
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

// readStepRequestLines reads the copy's own request lines from the Dispatch pods' logs the run
// followed (final-metrics-<pod>.log, which hold the pods' request lines as well as their final
// metrics) into each family's p95 and the artifacts listing's largest answer; nil for each when
// the step holds no such log. judge-input writes them into judge-input.json so the Job need not
// ship those logs to the issue pod.
func readStepRequestLines(step string) (map[routeFamily]float64, *int64, error) {
	logs, err := filepath.Glob(filepath.Join(step, "final-metrics-*.log"))
	if err != nil {
		return nil, nil, err
	}
	if len(logs) == 0 {
		return nil, nil, nil
	}
	rl := requestLines{byFamily: map[routeFamily][]int64{}}
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, fmt.Errorf("the copy's request lines: %w", err)
		}
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return requestLineP95OfFamilies(rl.byFamily), rl.artifactsLargest, nil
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

// runIdentity is the report's run identity, from meta.json's build record and summary.json's mix
// block: what the measures were measured on.
func runIdentity(meta metaFile, sum summary, ws, we time.Time) reportRun {
	run := reportRun{
		RunID:             meta.Step,
		ServerCommit:      meta.DispatchCommit,
		ServerImageDigest: meta.DispatchBinarySHA256,
		HarnessCommit:     meta.BuildCommit,
		FamiliesVersion:   familiesVersion,
		Window:            reportWindow{From: ws, To: we},
	}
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
