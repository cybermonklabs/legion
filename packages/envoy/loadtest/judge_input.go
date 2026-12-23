package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const (
	judgeProcessesFile = "envoy-processes.jsonl"
	probeFile          = "probe.json"
	fleetFile          = "fleet.json"
	summaryFileName    = "summary.json"
)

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
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge-input -step <step dir> [-mix <mix doc>] [-out <dir>]")
		_, _ = fmt.Fprintln(fs.Output(), "Assembles the step's files (the per-process scrapes and final metrics logs, summary.json,")
		_, _ = fmt.Fprintln(fs.Output(), "the mix, pg-statements.json, the restarts, the disturbed pods and the probe lines) into")
		_, _ = fmt.Fprintln(fs.Output(), "judge-input.json, the one file loadgen judge reads; runs in the run's Job.")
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

	unread := make(map[string]string)
	recordUnread := func(part string, err error) {
		if err != nil {
			unread[part] = err.Error()
		}
	}

	stmts, partial, lockWaits, err := readStepStatements(step)
	if err != nil {
		recordUnread(partPGStatements, err)
		stmts, partial, lockWaits = nil, false, nil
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
	requestLineP95, artifactsLargest, compactionSweep, sentBatches, err := readStepPodLogs(step, ws, we)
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
	busStream, err := readStepBusStream(step)
	if err != nil {
		recordUnread(partBusStream, err)
		busStream = nil
	}
	attribution, attributionFound, err := readStepFile[attributionPassesRecord](filepath.Join(step, attributionPassesFile), "attribution passes", "an attribution passes record", true)
	if err != nil {
		recordUnread(partAttribution, err)
		attributionFound = false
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
		Statements:            stmts,
		Effects:               effects,
		StatementsPartial:     partial,
		OutboxOldestUnsentMax: unsent.Max,
		OutboxBeforeWindow:    unsent.BeforeWindow,
		OutboxBeforeWindowMax: unsent.BeforeWindowMax,
		LockWaits:             lockWaits,
		Entries:               replayEntries(sum),
		RequestLineP95:        requestLineP95,
		ArtifactsLargestBytes: artifactsLargest,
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
		DisturbedPods:         disturbed,
		FixturePreparation:    readStepFixturePreparation(step),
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
	j.BusStream = busStream
	if attributionFound {
		attribution.withSentBatches(sentBatches)
		j.AttributionPasses = &attribution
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
	return j, nil
}

func mixDayOf(doc mixDocument) *reportWindow {
	if doc.Source.From.IsZero() || doc.Source.To.IsZero() {
		return nil
	}
	return &reportWindow{From: doc.Source.From, To: doc.Source.To}
}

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

const (
	finalLogPrefix = "final-metrics-"
	finalLogSuffix = ".log"
)

const compactionSweepMessage = "dispatch: document compaction sweep"

var (
	compactionSweepCounts   = []string{"candidates", "compacted", "rows_deleted", "left_to_queue", "forgotten"}
	compactionSweepMsgField = "msg=" + strconv.Quote(compactionSweepMessage)
)

type compactionSweepPass struct {
	At          time.Time `json:"at"`
	Candidates  int64     `json:"candidates"`
	Compacted   int64     `json:"compacted"`
	RowsDeleted int64     `json:"rows_deleted"`
	LeftToQueue int64     `json:"left_to_queue"`
	Forgotten   int64     `json:"forgotten"`
	Error       string    `json:"error,omitempty"`
}

type compactionSweepReading struct {
	Passes     []compactionSweepPass `json:"passes"`
	Unmeasured string                `json:"unmeasured,omitempty"`
}

type oldestUnsentReadings struct {
	Max             *float64
	BeforeWindow    int
	BeforeWindowMax *float64
}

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

func stepWindow(meta metaFile) (ws, we time.Time, err error) {
	if meta.WindowStart.IsZero() || !meta.WindowEnd.After(meta.WindowStart) {
		return ws, we, fmt.Errorf("meta.json has no window: window_start %s, window_end %s",
			meta.WindowStart.UTC().Format(time.RFC3339), meta.WindowEnd.UTC().Format(time.RFC3339))
	}
	return meta.WindowStart, meta.WindowEnd, nil
}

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

func readStepStatements(step string) ([]rankedStatement, bool, *int, error) {
	f, found, err := readStepFile[struct {
		Statements        *[]rankedStatement `json:"statements"`
		StatementsPartial bool               `json:"statements_partial"`
		LockWaits         *[]pgLockWaitGroup `json:"lock_waits"`
	}](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil || !found {
		return nil, false, nil, err
	}
	if f.Statements == nil || f.LockWaits == nil {
		return nil, false, nil, fmt.Errorf("%s lacks its statements or lock_waits array", pgStatementsFileName)
	}
	return *f.Statements, f.StatementsPartial, new(len(*f.LockWaits)), nil
}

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

func readStepEffects(step string) ([]measure, error) {
	input, found, err := readStepFile[effectsInput](filepath.Join(step, effectsInputFile), "effects", "an effects record", true)
	if err != nil || !found {
		return nil, err
	}
	return evaluateEffects(input), nil
}

func readStepFleet(step string) (*reportFleet, error) {
	fleet, found, err := readStepFile[reportFleet](filepath.Join(step, fleetFile), "fleet peers", "a fleet record", true)
	if err != nil || !found {
		return nil, err
	}
	return &fleet, nil
}

func readStepPodLogs(step string, ws, we time.Time) (map[routeFamily]float64, *int64, *compactionSweepReading, []outboxSentBatch, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if len(logs) == 0 {
		return nil, nil, &compactionSweepReading{Unmeasured: "the step holds no " + finalLogPrefix + "<pod>" + finalLogSuffix + ", the Dispatch pods' logs the run followed"}, nil, nil
	}
	rl := requestLines{byFamily: map[routeFamily][]int64{}}
	var unread string
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("the Dispatch pods' logs: %w", err)
		}
		err = rl.read(f)
		_ = f.Close()
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if unread == "" && rl.sweepUnread != "" {
			unread = filepath.Base(path) + "'s " + rl.sweepUnread
		}
	}
	p95, largest := requestLineP95OfFamilies(rl.byFamily), rl.artifactsLargest
	if unread != "" {
		return p95, largest, &compactionSweepReading{Unmeasured: unread}, rl.sentBatches, nil
	}
	sweep := &compactionSweepReading{Passes: []compactionSweepPass{}}
	for _, p := range rl.sweeps {
		if !p.At.Before(ws) && !p.At.After(we) {
			sweep.Passes = append(sweep.Passes, p)
		}
	}
	slices.SortStableFunc(sweep.Passes, func(a, b compactionSweepPass) int { return a.At.Compare(b.At) })
	return p95, largest, sweep, rl.sentBatches, nil
}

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

func runIdentity(step string, meta metaFile, sum summary, ws, we time.Time) reportRun {
	run := reportRun{
		RunID:           meta.Step,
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

const imagesFileName = "images.json"

const dispatchRoleLabel = "dispatch-loadtest/role"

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

func imageDigestOf(ref string) string {
	if i := strings.LastIndexByte(ref, '@'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}
