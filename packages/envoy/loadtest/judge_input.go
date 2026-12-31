package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const (
	judgeProcessesFile = "envoy-processes.jsonl"
	probeFile          = "probe.json"
	fleetFile          = "fleet.json"
	summaryFileName    = "summary.json"

	statementTextLeftOut = "(text left out)"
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

type reportNotes []string

func (n *reportNotes) String() string { return strings.Join(*n, "; ") }

func (n *reportNotes) Set(v string) error {
	if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\r\n") {
		return fmt.Errorf("a report note is one line of text, not %q", v)
	}
	*n = append(*n, v)
	return nil
}

func runJudgeInput(args []string) error {
	fs := newCommandFlagSet("judge-input", "", "")
	step := fs.String("step", "", "the step directory holding the run's files (required)")
	mix := fs.String("mix", "", "the mix document the run drove (default the step's mix-<day>.json)")
	out := fs.String("out", "", "where judge-input.json is written (default <step>)")
	noStatementText := fs.Bool("no-statement-text", false, "leave the text of Postgres's slowest statements out of judge-input.json, where queryid still names each: a utility statement's text holds the values it was given")
	var notes reportNotes
	fs.Var(&notes, "report-note", "a note the run's report states as a line under REPORT.md's header and in report.json's notes, in the order given; repeatable, and it decides nothing")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge-input -step <step dir> [-mix <mix doc>] [-out <dir>] [-no-statement-text] [-report-note <text>]...")
		_, _ = fmt.Fprintln(fs.Output(), "Assembles the step's files (the per-process scrapes and final metrics logs, summary.json,")
		_, _ = fmt.Fprintln(fs.Output(), "the mix, pg-statements.json with its WAL fsyncs of each minute, the Postgres pod's postgres.log,")
		_, _ = fmt.Fprintln(fs.Output(), "the restarts, the disturbed pods and the probe lines) into judge-input.json, the one file")
		_, _ = fmt.Fprintln(fs.Output(), "loadgen judge reads; runs in the run's Job.")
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
	if *noStatementText {
		for i := range j.Statements {
			j.Statements[i].Query = statementTextLeftOut
		}
	}
	j.Notes = notes
	dst := filepath.Join(*out, judgeInputFile)
	if err := writeIndentedJSON(dst, j); err != nil {
		return err
	}
	if err := writeProcessesWindow(*step, *out, j.Run.Window); err != nil {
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
	window := sampleWindow(ws, we, procs, judgeScrapeInterval)

	mixPath, err := findMixFile(step, mixFlag)
	if err != nil {
		return judgeInputJSON{}, err
	}
	mixDoc, _, err := readMixDocument(mixPath)
	if err != nil {
		return judgeInputJSON{}, err
	}
	sum, err := readStepSummary(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	families, routeDaily := plannedFamiliesAndRouteDaily(sum.Mix, mixDoc)

	unread := make(map[string]string)

	stmts, partial, lockWaits, windowMs, err := readStepStatements(step)
	if !keepOptionalJudgePart(unread, partPGStatements, &stmts, err) {
		partial, lockWaits, windowMs = false, nil, nil
	}
	restarts, err := readStepPodRestarts(step, ws, we)
	keepOptionalJudgePart(unread, partPodRestarts, &restarts, err)
	shorts, err := shortEntriesOf(sum.Mix)
	if err != nil {
		return judgeInputJSON{}, err
	}
	probe, err := readStepProbe(step)
	keepOptionalJudgePart(unread, partProbe, &probe, err)
	effects, err := readStepEffects(step)
	keepOptionalJudgePart(unread, partEffects, &effects, err)
	calls := callTallies{}
	requestLineP95, artifactsLargest, compactionSweep, sentBatches, issueListDBMs, treeFill, searchMs, err := readStepPodLogs(step, ws, we, calls)
	if err != nil {
		return judgeInputJSON{}, err
	}
	searches, err := readStepSearchCosts(step, searchMs)
	keepOptionalJudgePart(unread, partPGStatements, &searches, err)
	fleet, err := readStepFleet(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	githubFake, found, err := readStepFile[githubFakeWindow](filepath.Join(step, githubFakeFile), "GitHub fake's counts", "a GitHub fake counts file", true)
	found = keepOptionalJudgePart(unread, partGitHubFake, &githubFake, err) && found
	merges, mergesFound, err := readStepFile[mergesRecord](filepath.Join(step, mergesFile), "merges", "a merges record", true)
	mergesFound = keepOptionalJudgePart(unread, partMerges, &merges, err) && mergesFound
	copyFacts, err := readStepCopyFacts(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	var oneSourceSeed *copyOneSourceSeed
	if copyFacts != nil {
		oneSourceSeed = copyFacts.OneSourceSeed
	}
	layout, err := readStepLayout(step)
	keepOptionalJudgePart(unread, partLayout, &layout, err)
	bgStart, err := readBackgroundFile(step, backgroundStartFile)
	keepOptionalJudgePart(unread, partBackground, &bgStart, err)
	bgEnd, err := readBackgroundFile(step, backgroundEndFile)
	keepOptionalJudgePart(unread, partBackground, &bgEnd, err)
	if bgStart != nil && len(bgStart.Loops) == 0 {
		unread[partBackground] = backgroundStartFile + " holds no loop count"
	}
	if bgEnd != nil && len(bgEnd.Loops) == 0 {
		unread[partBackground] = backgroundEndFile + " holds no loop count"
	}
	prewindow, err := readStepPrewindow(step, procs, window, ws, we)
	keepOptionalJudgePart(unread, partPhase, &prewindow, err)
	windowWebhooks, err := readStepWebhooks(filepath.Join(step, webhooksFile))
	keepOptionalJudgePart(unread, partWebhooks, &windowWebhooks, err)
	if windowWebhooks != nil && (windowWebhooks.Started.IsZero() || windowWebhooks.Ended.IsZero()) {
		unread[partWebhooks] = webhooksFile + " holds no sender start or end"
	}
	rollout, err := readStepRollout(step)
	keepOptionalJudgePart(unread, partRollout, &rollout, err)
	standIns, err := readStepStandIns(step)
	keepOptionalJudgePart(unread, partStandIns, &standIns, err)
	hubStore, hubStoreFound, err := readStepFile[hubStoreRecord](filepath.Join(step, hubStoreFile), "hub store", "a hub store record", true)
	hubStoreFound = keepOptionalJudgePart(unread, partHubStore, &hubStore, err) && hubStoreFound
	subscribers, subscribersFound, err := readStepFile[prSubscribersRecord](filepath.Join(step, prSubscribersFile), "pull request subscribers", "loadgen pr-subscribers' record", true)
	subscribersFound = keepOptionalJudgePart(unread, partPRSubscribers, &subscribers, err) && subscribersFound
	busStream, err := readStepBusStream(step)
	keepOptionalJudgePart(unread, partBusStream, &busStream, err)
	ciLane, err := readStepCILane(step)
	keepOptionalJudgePart(unread, partCILane, &ciLane, err)
	outboxRun, err := readStepOutbox(step, procs, ws, we)
	keepOptionalJudgePart(unread, partOutbox, &outboxRun, err)
	attribution, attributionFound, err := readStepFile[attributionPassesRecord](filepath.Join(step, attributionPassesFile), "attribution passes", "an attribution passes record", true)
	attributionFound = keepOptionalJudgePart(unread, partAttribution, &attribution, err) && attributionFound
	podClocks, clocksFound, clockErr := readStepFile[podClockRecord](filepath.Join(step, podClocksFile), "pod clocks", "a pod clock record", true)
	if clockErr != nil {
		podClocks.Errors = append(podClocks.Errors, clockErr.Error())
		clocksFound = true
	}
	disturbed, err := readStepDisturbedPods(step, stepSpansBefore(meta, prewindow, bgStart, ws), ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	migrateJobs, _, err := readStepFile[migrateJobsRecord](filepath.Join(step, migrateJobsFile), "copy's migrate Jobs", "a migrate Jobs record", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	peak, peakFound, err := readStepFile[productionPeak](filepath.Join(step, productionPeakFile), "production's peak", "loadgen production-peak's file", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	vectors, err := readCopyVectors(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	treeFillWaited, treeFillWaitFound, err := readStepFile[treeFillWait](filepath.Join(step, treeFillWaitFile), "tree fill wait", "the wait's record", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	if treeFillWaitFound {
		treeFill.Wait = &treeFillWaited
	}
	load := loadFactsOf(meta, sum, ws, we)
	if load != nil && subscribersFound {
		load.Subscribers, load.SubscribersReason = prSubscribersHeld(subscribers, we)
	}
	counted := restarts
	if restarts != nil && restarts.Unread != "" {
		counted = nil
	}
	sizing, err := sizingReadingsOf(step, layout, procs, ws, we, counted)
	if err != nil {
		return judgeInputJSON{}, err
	}

	unsent := outboxOldestUnsentOf(procs, ws, we)
	j := judgeInputJSON{
		Run:                   runIdentity(step, meta, sum, copyFacts, ws, we),
		Window:                window,
		Families:              families,
		RouteDaily:            routeDaily,
		RouteChanged:          changedRoutes(sum.Mix),
		ShortEntries:          shorts,
		CPUMinutesExpected:    int(we.Sub(ws) / cloudsqlAlignment),
		Restarts:              restarts,
		Probe:                 probe,
		Statements:            stmts,
		Effects:               effects,
		StatementsPartial:     partial,
		StatementsWindowMs:    windowMs,
		OutboxOldestUnsentMax: unsent.Max,
		OutboxBeforeWindow:    unsent.BeforeWindow,
		OutboxBeforeWindowMax: unsent.BeforeWindowMax,
		LockWaits:             lockWaits,
		Entries:               replayEntries(sum),
		RequestLineP95:        requestLineP95,
		IssueListDBMs:         issueListDBMs,
		SearchCosts:           searches,
		ArtifactsLargestBytes: artifactsLargest,
		Fleet:                 fleet,
		Copy:                  copyFacts,
		Load:                  load,
		Layout:                layout,
		Background:            reportBackground{Start: bgStart, End: bgEnd, Prewindow: prewindow, Webhooks: windowWebhooks, CompactionSweep: compactionSweep, OneSourceSeed: oneSourceSeed},
		Rollout:               rollout,
		Minutes:               sum.Minutes,
		StandIns:              standIns,
		MixDay:                mixDayOf(mixDoc),
		Sizing:                sizing,
		DisturbedPods:         disturbed,
		FixturePreparation:    readStepFixturePreparation(step),
		CopyFill:              readStepCopyFill(step),
		RunnerMemory:          readStepRunnerMemory(step),
		NATSMemory:            readStepNATSMemory(step, ws, we),
		TreeFill:              treeFill,
	}
	if a := mixDoc.Agents; a != nil && a.afterJudgedHour() && prewindow == nil {
		j.Background.PrewindowNotPart = notPartOfThisStep + ": the phase before the window belongs to the step of the judged hour, from " + a.JudgedHour.UTC().Format(time.RFC3339)
	}
	j.ResultsMix = mixHolds(sum, keepResults)
	j.DeployMix = mixHolds(sum, keepDeploys)
	j.RouteCalls = calls.runRoutes()
	if r := sum.Resources; r != nil && r.PGConnsTotal.N > 0 {
		j.DBConnectionsMax = new(r.PGConnsTotal.Max)
	}
	if c, ok := readStepCopy(&meta); ok {
		j.CopyMaxConnections = c.Postgres.Settings.MaxConnections
	}
	j.DiskStalls = readStepDiskStalls(step, meta, ws, we)
	u := sum.UngrantedLocks
	j.DeployLock = &deployLockReading{Samples: u.Samples, Errors: u.Errors, LongestS: u.DeployLockLongestWaitS, IntervalS: u.IntervalS}
	if found {
		j.GitHubFake = &githubFake
		j.Run.GraphQLPricing, _ = graphQLPricingWindow(githubFake.From, githubFake.To)
	}
	if mergesFound {
		j.Merges = &merges
	}
	if hubStoreFound {
		j.HubStore = &hubStore
	}
	if peakFound {
		j.ProductionPeak = &peak
	}
	j.BusStream = busStream
	j.CILane = ciLane
	j.MigrateJobs = migrateJobs.Jobs
	j.Vectors = vectors
	j.Outbox = outboxRun
	if sum.Mix != nil {
		j.LiveClient = &sum.Mix.Frames.Client
		j.AnswerSizes = sum.Mix.AnswerSizes
	}
	if j.Closes, err = readStepCloses(step, sum); err != nil {
		return judgeInputJSON{}, err
	}
	if attributionFound {
		attribution.withSentBatches(sentBatches)
		j.AttributionPasses = &attribution
	}
	if clocksFound {
		j.PodClocks = &podClocks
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

func keepOptionalJudgePart[T any](unread map[string]string, part string, value *T, err error) bool {
	if err == nil {
		return true
	}
	unread[part] = err.Error()
	var zero T
	*value = zero
	return false
}

func mixDayOf(doc mixDocument) *reportWindow {
	if doc.Source.From.IsZero() || doc.Source.To.IsZero() {
		return nil
	}
	if a := doc.Agents; a != nil && a.afterJudgedHour() {
		day := a.JudgedHour.UTC().Truncate(mixDay)
		return &reportWindow{From: day, To: day.Add(mixDay)}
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
	withoutFinal := podsWithoutFinalMetricsLog(step)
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
			lf, oerr := openStepLog(logPath)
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
			p.Pod, p.NoFinalSetting = r.Pod, withoutFinal[r.Pod]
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

func readMixDocument(path string) (mixDocument, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return mixDocument{}, "", fmt.Errorf("the mix the run drove: %w", err)
	}
	var doc mixDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return mixDocument{}, "", fmt.Errorf("%s is not a mix document: %w", path, err)
	}
	return doc, sha256Hex(b), nil
}

func plannedFamiliesAndRouteDaily(rec *mixRecord, doc mixDocument) ([]routeClass, map[string]int64) {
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
			if e.PerSecond > 0 || e.RequestsPerDay > 0 {
				sent(e.Method, e.Route, e.Family, e.Kind, e.RequestsPerDay)
			}
		}
		for _, s := range rec.Sockets {
			if s.Sockets > 0 {
				sent(s.Method, s.Route, s.Family, s.Kind, s.RequestsPerDay)
			}
		}
	}
	if doc.Agents != nil {
		inFile := doc.routesPerDay()
		for route := range perDay {
			perDay[route] = inFile[route]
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

func changedRoutes(rec *mixRecord) []string {
	if rec == nil {
		return nil
	}
	changed := map[string]bool{}
	for _, c := range rec.Changes {
		if c.Op == "add" || c.Op == "move" {
			method, rest, _ := strings.Cut(c.Target, " ")
			route, _, _ := strings.Cut(rest, " ")
			route, _, _ = strings.Cut(route, "?")
			changed[method+" "+route] = true
		}
	}
	return sortedKeys(changed)
}

func oneProjectSent(rec *mixRecord) *mixOneProject {
	if slices.ContainsFunc(rec.Entries, func(e mixEntryRecord) bool { return e.Project != "" }) {
		return rec.OneProject
	}
	return nil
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
	facts := &copyFacts{CopyID: rec.CopyID, Multiple: rec.Multiple, MultipleRule: rec.MultipleRule.Rule, ReadyAt: rec.ReadyAt, OneSourceSeed: rec.OneSourceSeed,
		AcceptedDump: rec.Source.AcceptedDump, LiveSessions: rec.Census.LiveSessions, projectSpans: rec.ProjectSpans}
	if types := rec.Census.EventTypes; types.Clone.ByType != nil && types.Copy.ByType != nil {
		facts.EventTypes = &types
	}
	for _, k := range rec.Kinds {
		switch k.Kind {
		case copyKindIssues:
			facts.Issues = &k
		case copyKindEvents:
			facts.Events = &k
		}
	}
	if !rec.Source.SnapshotTime.IsZero() {
		snapshot := rec.Source.SnapshotTime
		facts.SourceKind, facts.SnapshotTime = rec.Source.Kind, &snapshot
	}
	if !rec.Clone.RecoveryPoint.IsZero() {
		recovery := rec.Clone.RecoveryPoint
		facts.RecoveryPoint = &recovery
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

func loadFactsOf(meta metaFile, sum summary, ws, we time.Time) *loadFacts {
	if sum.Mix == nil {
		return nil
	}
	f := &loadFacts{
		RunStart: meta.Start, WindowSeconds: we.Sub(ws).Seconds(), RateMultiple: sum.Mix.RateMultiple, Share: sum.Mix.Share,
		SessionMultiple: sum.Mix.SessionMultiple, MixSHA256: sum.Mix.MixSHA256, LeftOut: sum.Mix.LeftOut, BusiestHour: sum.Mix.Tenfold.Hour,
		MixHour: sum.Mix.MixHour, SessionsScheduled: sum.Mix.Sessions,
		SocketsMean: map[string]float64{accesslog.LiveSocketRoute: sum.Mix.LiveSockets.MeanOpen, mixDocSocketRoute: sum.Mix.DocSockets.MeanOpen},
	}
	for _, c := range sum.Mix.Changes {
		f.MixChanges = append(f.MixChanges, c.Text)
	}
	if one := oneProjectSent(sum.Mix); one != nil {
		f.OneProject = one.Project
	}
	switch s := sum.Sessions; {
	case s.ActiveAtWindowEnd != nil:
		f.SessionsHeld = s.ActiveAtWindowEnd
	case s.ActiveError != "":
		f.SessionsHeldReason = "the listener's live sessions were not read at the window's end: " + s.ActiveError
	default:
		f.SessionsHeldReason = "summary.json holds no reading of the listener's live sessions at the window's end"
	}
	if sum.Mix.Registered > 0 && sum.Mix.Registered < sum.Mix.Sessions {
		f.RegisteredScheduled, f.SessionsListed = sum.Mix.Registered, sum.Sessions.Listed
	}
	for _, e := range sum.Mix.Entries {
		f.Offered += e.Offered
		f.Sent += e.Sent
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

func readStepStatements(step string) ([]rankedStatement, bool, *int, *float64, error) {
	f, found, err := readStepFile[struct {
		Statements        *[]rankedStatement   `json:"statements"`
		StatementsPartial bool                 `json:"statements_partial"`
		StatementsStart   []pgStatementReading `json:"statements_start"`
		StatementsEnd     []pgStatementReading `json:"statements_end"`
		LockWaits         *[]pgLockWaitGroup   `json:"lock_waits"`
	}](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil || !found {
		return nil, false, nil, nil, err
	}
	if f.Statements == nil || f.LockWaits == nil {
		return nil, false, nil, nil, fmt.Errorf("%s lacks its statements or lock_waits array", pgStatementsFileName)
	}
	var windowMs *float64
	if f.StatementsStart != nil && f.StatementsEnd != nil {
		all, _ := topStatementsByIncrease(f.StatementsStart, f.StatementsEnd, false, 0)
		var total float64
		for _, s := range all {
			total += s.TotalExecTimeIncrease
		}
		windowMs = &total
	}
	return *f.Statements, f.StatementsPartial, new(len(*f.LockWaits)), windowMs, nil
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

func replayEntries(sum summary) []replayEntryCounts {
	if sum.Mix == nil {
		return nil
	}
	out := make([]replayEntryCounts, 0, len(sum.Mix.Entries))
	for _, e := range sum.Mix.Entries {
		counts := replayEntryCounts{Entry: e.Name, Method: e.Method, Route: e.Route, Offered: e.Offered, Sent: e.Sent, Answered: e.Answered, Dropped: e.Dropped, FiveXX: e.FiveXX}
		if (mountedRoute{Method: e.Method, Pattern: e.Route}) == rumForward {
			counts.RUMDisabled = int64(sum.Requests.Routes[e.Name].Codes[rumDisabled])
			counts.FiveXX -= counts.RUMDisabled
		}
		if e.Project != "" {
			counts.OneProject = &replayOneProject{Project: e.Project, LatencyMs: e.LatencyMs, Codes: sum.Requests.Routes[e.Name].Codes}
		}
		out = append(out, counts)
	}
	return out
}

func runIdentity(step string, meta metaFile, sum summary, facts *copyFacts, ws, we time.Time) reportRun {
	run := reportRun{
		RunID:           meta.Step,
		HarnessCommit:   meta.HarnessCommit,
		FamiliesVersion: familiesVersion,
		Window:          reportWindow{From: ws, To: we},
	}
	run.ServerCommit, run.ServerImageDigest, run.ServerCommitUnread = serverBuildOf(step, meta)
	run.PostgresVersion = meta.PostgresVersion
	if c, ok := readStepCopy(&meta); ok {
		run.DumpServerVersion, run.CopyServerVersion = c.Postgres.DumpServerVersion, c.Postgres.CopyServerVersion
	}
	if sum.Mix != nil {
		run.MixSHA256 = sum.Mix.MixSHA256
		run.MixMode = sum.Mix.MixMode
		run.CreateProject = sum.Mix.CreateProject
		run.CreatesByProject = sum.Mix.CreatesByProject
		run.CopyRecordSHA256 = sum.Mix.CopySHA256
		run.Schedule = sum.Mix.Schedule
		run.Callers = sum.Mix.Callers
		if u := sum.Mix.Uploads; u.Of != "" && u.DayFiles > 0 {
			run.Uploads = &u
		}
		run.WriteKinds = sum.Mix.WriteKinds
		run.Multiples = reportMultiples{
			Corpus:  sum.Mix.CorpusMultiple,
			Rate:    sum.Mix.RateMultiple,
			Share:   sum.Mix.Share,
			Session: sum.Mix.SessionMultiple,
		}
		for _, c := range sum.Mix.Changes {
			run.MixChanges = append(run.MixChanges, c.reportText())
		}
		run.OneProject = oneProjectSent(sum.Mix)
		if facts != nil {
			run.ListDraws = listDrawsOf(facts.projectSpans)
		}
	}
	return run
}

func listDrawsOf(spans []copyProjectSpan) *reportListDraws {
	d := &reportListDraws{Routes: projectListRoutes()}
	var drawn []copyProjectSpan
	total := 0
	for _, s := range spans {
		if s.Issues > 0 {
			drawn = append(drawn, s)
			total += s.Issues
		}
	}
	slices.SortFunc(drawn, func(a, b copyProjectSpan) int {
		return cmp.Or(cmp.Compare(b.Issues, a.Issues), cmp.Compare(a.Project, b.Project))
	})
	for _, s := range drawn[:min(3, len(drawn))] {
		d.Largest = append(d.Largest, reportProjectShare{Project: s.Project, Issues: s.Issues, Share: float64(s.Issues) / float64(total)})
	}
	return d
}
