package main

import (
	"bufio"
	"cmp"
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
	embedDelays := fs.String("embed-query-delays", "", "the stub embedder's -query-delays file, production's query-embedding answer times in whole microseconds, one a line, which void.embed.query.* hold the step's "+stubEmbedLogFile+" draws to (default: none, those lines unmeasured)")
	productionAnswers := fs.String("production-answers", "", "production's median answer by route, a JSON list of {route, median_bytes, median_db_ms, median_db_calls}, for "+routeAnswersFile+" (default: the mix's medians, and no database time)")
	mixItems := fs.String(mixItemsFlag, "", "the items file of production's hour that the run drew its items from; its sizes of each route's answers in that hour, without an item's name, go into judge-input.json, and the judge holds the run's answers to them (default: the sizes of the mix file)")
	productionTablesFlag := fs.String("production-tables", "", "the rows that production added, changed and deleted in each table, JSON {from, to, tables: {name: {inserted, updated, deleted}}}, for the report's work of each background loop (default: no production beside it)")
	baseBuild := fs.Bool("base-build", false, "the run's build is the base's control build: judge-input.json says so (base_build), and the judge writes "+measureRunBaseBuild+" in place of the search's void lines, since "+baseBuildNote)
	sqlProxy := fs.Bool("sql-proxy", false, "the run's servers and driver connect through the Cloud SQL Auth Proxy: sql_proxies then names the proxy of each Dispatch pod that envoy-processes.jsonl names, and the driver's, unmeasured where cgroup.jsonl holds no sample of it in the window")
	var notes reportNotes
	fs.Var(&notes, "report-note", "a note the run's report states as a line under REPORT.md's header and in report.json's notes, in the order given; repeatable, and it decides nothing")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge-input -step <step dir> [-mix <mix doc>] [-out <dir>] [-no-statement-text] [-report-note <text>]... [-embed-query-delays <file>] [-production-answers <file>] [-mix-items <file>] [-production-tables <file>] [-base-build] [-sql-proxy]")
		_, _ = fmt.Fprintln(fs.Output(), "Assembles the step's files (the per-process scrapes and final metrics logs, summary.json,")
		_, _ = fmt.Fprintln(fs.Output(), "the mix, pg-statements.json with its WAL fsyncs of each minute, the Postgres pod's postgres.log,")
		_, _ = fmt.Fprintln(fs.Output(), "the restarts, the disturbed pods and the probe lines) into")
		_, _ = fmt.Fprintln(fs.Output(), "judge-input.json, which loadgen judge reads; runs in the run's Job. Beside it, "+judgedMixFile+" is the mix")
		_, _ = fmt.Fprintln(fs.Output(), "without its routes' keys, for the judge to take the planned rates from. "+routeAnswersFile+" gives, for each route that the driver")
		_, _ = fmt.Fprintln(fs.Output(), "sent, the median bytes, database time and database calls of an answer beside production's, or why one is not known.")
		_, _ = fmt.Fprintln(fs.Output(), "Its void block holds what a run void for counts for nothing on: the query-embedding answer")
		_, _ = fmt.Fprintln(fs.Output(), "times the stub embedder drew in the window ("+stubEmbedLogFile+"'s lines ending \", query delay <n>us\")")
		_, _ = fmt.Fprintln(fs.Output(), "beside -embed-query-delays', each p50, p95 and p99 by nearest rank in microseconds; each Dispatch")
		_, _ = fmt.Fprintln(fs.Output(), "pod's p95 minute of CPU cores and its CPU limit, from cgroup.jsonl and the pods envoy-processes.jsonl")
		_, _ = fmt.Fprintln(fs.Output(), "names; and, from the pods' logs, the search family's request lines in the window (its search_degraded:")
		_, _ = fmt.Fprintln(fs.Output(), "answers, every status; its 2xx answers degraded, by the first class whose line matches ("+searchClassBusy+": "+searchClassMarks(searchClassBusy)+";")
		_, _ = fmt.Fprintln(fs.Output(), searchClassEmbedderUnavailable+": "+searchClassMarks(searchClassEmbedderUnavailable)+"; "+searchClassMeaningTimeout+": "+searchClassMarks(searchClassMeaningTimeout)+";")
		_, _ = fmt.Fprintln(fs.Output(), searchClassOther+": any other nonempty "+searchDegradedField+"); those marked "+searchDegradedMeaningPartial+", by the "+searchMeaningPartialField+" cause; and, by")
		_, _ = fmt.Fprintln(fs.Output(), "route, each degraded answer's time with the counts by class and cause). A reading it cannot take says why in its unmeasured field.")
		_, _ = fmt.Fprintln(fs.Output(), "Its request_lines holds, for each search route of the mix, the driver's requests of the window (written to a connection or answered)")
		_, _ = fmt.Fprintln(fs.Output(), "and the lines the pods' logs hold of them, which carry the User-Agent the driver sends with those requests alone.")
		_, _ = fmt.Fprintln(fs.Output(), "Its sql_proxies holds each "+cgroupSQLProxyContainer+" container of cgroup.jsonl, on a run whose servers and driver connect through the")
		_, _ = fmt.Fprintln(fs.Output(), "Auth Proxy: its role, pod and CPU limit, and each whole minute's cores used and seconds throttled, which the judge")
		_, _ = fmt.Fprintln(fs.Output(), "posts as sql_proxy.<pod>.cores.mean, .cores.p95_1m, .cores.max_1m, .cores.limit and .throttled_s, none of them gated,")
		_, _ = fmt.Fprintln(fs.Output(), "and holds to "+fmt.Sprintf(measureVoidSQLProxyCPUFormat, "<pod>")+": the p95 minute's share of the limit, below "+strconv.FormatFloat(voidPodCPU, 'f', 2, 64)+" or the run is void.")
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
	production, err := readProductionRouteAnswers(*productionAnswers)
	if err != nil {
		return err
	}
	productionWrites, err := readProductionTables(*productionTablesFlag)
	if err != nil {
		return err
	}
	j, err := assembleJudgeInput(*step, *mix, *embedDelays, *sqlProxy)
	if err != nil {
		return err
	}
	drove, err := findMixFile(*step, *mix)
	if err != nil {
		return err
	}
	doc, sha, err := readMixDocument(drove)
	if err != nil {
		return err
	}
	if j.HourAnswers, err = readHourAnswers(*mixItems, &doc); err != nil {
		return err
	}
	j.Background.Work = backgroundWorkOf(backgroundLoops, j.Background, j.Writes, j.StatementsWindowS, productionWrites)
	if *noStatementText {
		for i := range j.Statements {
			j.Statements[i].Query = statementTextLeftOut
		}
	}
	j.Notes = notes
	j.BaseBuild = *baseBuild
	dst := filepath.Join(*out, judgeInputFile)
	if err := writeIndentedJSON(dst, j); err != nil {
		return err
	}
	if err := writeProcessesWindow(*step, *out, j.Run.Window); err != nil {
		return err
	}
	if err := writeJudgedMix(*out, doc, sha); err != nil {
		return err
	}
	if err := writeRouteAnswers(*out, routeAnswersOf(j.Run.Window, j.calls, &doc, production)); err != nil {
		return err
	}
	newLogger("judge-input").Printf("wrote %s: %d families, %d routes over %d a day, %d replay entries, window %s to %s",
		dst, len(j.Families), len(j.RouteDaily), routeDailyJudged, len(j.Entries),
		j.Run.Window.From.UTC().Format(time.RFC3339), j.Run.Window.To.UTC().Format(time.RFC3339))
	return nil
}

func assembleJudgeInput(step, mixFlag, embedDelays string, sqlProxy bool) (judgeInputJSON, error) {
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

	stmts, err := readStepStatements(step)
	keepOptionalJudgePart(unread, partPGStatements, &stmts, err)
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
	logs, err := readStepPodLogs(step, reportWindow{From: ws, To: we}, mixWindowAgent(meta.MarkerNonce))
	if err != nil {
		return judgeInputJSON{}, err
	}
	lines := logs.requests
	searches, err := readStepSearchCosts(step, lines.searchMs)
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
	treeFillWaited, treeFillWaitFound, err := readStepFile[treeFillWait](filepath.Join(step, treeFillWaitFile), "tree fill wait", "the wait's record", true)
	if err != nil {
		return judgeInputJSON{}, err
	}
	if treeFillWaitFound {
		logs.treeFill.Wait = &treeFillWaited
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

	run := runIdentity(step, meta, sum, ws, we)
	if sum.Mix != nil && copyFacts != nil {
		run.ListDraws = listDrawsOf(copyFacts.projectSpans)
	}

	unsent := outboxOldestUnsentOf(procs, ws, we)
	j := judgeInputJSON{
		Run:                   run,
		Window:                window,
		Families:              families,
		RouteDaily:            routeDaily,
		PlannedRoutes:         plannedRoutes(sum.Mix),
		RouteChanged:          changedRoutes(sum.Mix),
		ShortEntries:          shorts,
		CPUMinutesExpected:    int(we.Sub(ws) / cloudsqlAlignment),
		Restarts:              restarts,
		Probe:                 probe,
		Effects:               effects,
		OutboxOldestUnsentMax: unsent.Max,
		OutboxBeforeWindow:    unsent.BeforeWindow,
		OutboxBeforeWindowMax: unsent.BeforeWindowMax,
		Entries:               replayEntries(sum),
		EntryCodes:            entryCodes(sum),
		RequestLineP95:        requestLineP95OfFamilies(lines.byFamily),
		IssueListDBMs:         logs.dbMs,
		SearchCosts:           searches,
		ArtifactsLargestBytes: lines.artifactsLargest,
		Fleet:                 fleet,
		Copy:                  copyFacts,
		Load:                  load,
		Layout:                layout,
		Background:            reportBackground{Start: bgStart, End: bgEnd, Prewindow: prewindow, Webhooks: windowWebhooks, CompactionSweep: logs.sweep, UpkeepRecount: logs.recounts, OneSourceSeed: oneSourceSeed},
		Rollout:               rollout,
		Minutes:               sum.Minutes,
		StandIns:              standIns,
		MixDay:                mixDayOf(mixDoc),
		Sizing:                sizing,
		SearchMinutes:         lines.searchMinutes(),
		RequestLines:          lines.counts(sum.Mix),
		RequestLinesUnread:    lines.unread,
		SearchFound:           searchFoundOf(sum.Mix),
		LiveDeliveries:        liveDeliveriesOf(sum.Live),
		DisturbedPods:         disturbed,
		Functions:             readStepFunctions(step),
		FixturePreparation:    readStepFixturePreparation(step),
		CopyFill:              readStepCopyFill(step),
		RunnerMemory:          readStepRunnerMemory(step),
		NATSMemory:            readStepNATSMemory(step, ws, we),
		TreeFill:              logs.treeFill,
		NoAddress:             logs.noAddress,
		SendingSessions:       logs.sessions,
	}
	if stmts != nil {
		j.Statements, j.StatementsPartial, j.LockWaits = stmts.Statements, stmts.StatementsPartial, new(len(stmts.LockWaits))
		j.StatementsWindowMs, j.StatementsWindowS = stmts.windowMs(), stmts.WindowS
		j.IO, j.HotSet, j.MeaningGraphs = stmts.IO, stmts.HotSet, stmts.MeaningGraphs
		j.DatabaseBytes, j.SharedBuffersBytes, j.Extensions = stmts.DatabaseBytes, stmts.SharedBuffersBytes, stmts.Extensions
		j.Activity, j.SearchStatements, j.QueueCountStatements = stmts.Activity.oneAMinute(), stmts.SearchStatements, stmts.QueueCountStatements
		j.RecountStatements, j.Writes = stmts.RecountStatements, stmts.Writes
	}
	j.SearchSlots = searchSlotsOf(step, stmts, layout, ws, we)
	j.QueueCount = queueCountOf(stmts, unread[partPGStatements])
	if j.MeaningGraphs == nil {
		note, found, err := readStepFile[stepMeaningGraphsNote](filepath.Join(step, meaningGraphsNoteFile), "meaning graphs", "a meaning-graphs record", true)
		if err != nil {
			return judgeInputJSON{}, err
		}
		if found {
			j.MeaningGraphsUnmeasured = note.Unmeasured
		}
	}
	if a := mixDoc.Agents; a != nil && a.afterJudgedHour() && prewindow == nil {
		j.Background.PrewindowNotPart = notPartOfThisStep + ": the phase before the window belongs to the step of the judged hour, from " + a.JudgedHour.UTC().Format(time.RFC3339)
	}
	j.ResultsMix = mixHolds(sum, keepResults)
	j.DeployMix = mixHolds(sum, keepDeploys)
	j.RouteCalls, j.calls = lines.calls.runRoutes(), lines.calls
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
	j.Outbox = outboxRun
	if sum.Mix != nil {
		j.LiveClient = &sum.Mix.Frames.Client
		j.AnswerSizes = sum.Mix.AnswerSizes
		j.SessionTraffic = sum.Mix.SessionTraffic
	}
	if j.Closes, err = readStepCloses(step, sum); err != nil {
		return judgeInputJSON{}, err
	}
	if attributionFound {
		attribution.withSentBatches(logs.batches)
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
	embed, err := readEmbedQueryReading(step, embedDelays, ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	podCPU, err := readDispatchPodCPU(step, procs, ws, we)
	if err != nil {
		return judgeInputJSON{}, err
	}
	if j.SQLProxies, err = readSQLProxies(step, procs, ws, we, sqlProxy); err != nil {
		return judgeInputJSON{}, err
	}
	if j.ListenerCPU, err = readListenerCPU(step, ws, we); err != nil {
		return judgeInputJSON{}, err
	}
	vectors, err := readCopyVectors(step)
	if err != nil {
		return judgeInputJSON{}, err
	}
	j.Void = &voidReadings{Vectors: vectors, EmbedQuery: embed, DispatchCPU: podCPU, SearchDegraded: lines.searchDegraded(), ServerMetrics: serverMetricsOf(procs, ws, we)}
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

type searchMinute struct {
	Minute    time.Time `json:"minute"`
	Answers   int       `json:"answers"`
	P95S      *float64  `json:"p95_s"`
	Degraded  int       `json:"degraded"`
	ColdGraph int       `json:"cold_graph"`
}

type searchFoundReading struct {
	Unmeasured string `json:"unmeasured,omitempty"`
	Answers    int64  `json:"answers"`
	Found      int64  `json:"found"`
	Unlisted   int64  `json:"unlisted"`
}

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

const stubEmbedLogFile = "stub-embed.log"

var stubEmbedDrawnRE = regexp.MustCompile(`, query delay (\d+)us$`)

type voidReadings struct {
	Vectors        copyVectorsReading     `json:"vectors"`
	EmbedQuery     embedQueryReading      `json:"embed_query"`
	DispatchCPU    []podCPUReading        `json:"dispatch_cpu"`
	SearchDegraded *searchDegradedReading `json:"search_degraded,omitempty"`
	MarksProven    bool                   `json:"-"`
	ServerMetrics  *serverMetricsReading  `json:"server_metrics,omitempty"`
}

type serverMetricsReading struct {
	Gaps []serverMetricsGap `json:"gaps"`
}

type serverMetricsGap struct {
	Pod     string    `json:"pod"`
	Address string    `json:"address"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

func serverMetricsOf(procs []dispatchProcess, ws, we time.Time) *serverMetricsReading {
	r := &serverMetricsReading{Gaps: []serverMetricsGap{}}
	for i := 0; i < len(procs); {
		first := i
		for i++; i < len(procs) && procs[i].Address == procs[first].Address && procs[i].Pod == procs[first].Pod; i++ {
		}
		p := procs[first]
		if p.StartTime.After(we) {
			continue
		}
		last := maxTime(ws, p.StartTime)
		gap := func(to time.Time) {
			from, to := maxTime(ws, last), minTime(to, we)
			if to.Sub(from) > 2*judgeScrapeInterval {
				r.Gaps = append(r.Gaps, serverMetricsGap{Pod: p.Pod, Address: p.Address, From: from, To: to})
			}
		}
		for _, part := range procs[first:i] {
			for _, s := range part.Scrapes {
				if s.Series == nil {
					continue
				}
				if s.At.After(ws) {
					gap(s.At)
				}
				last = s.At
			}
		}
		if !procs[i-1].Ended {
			gap(we)
		}
	}
	return r
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

type searchDegradedReading struct {
	Unmeasured            string                `json:"unmeasured,omitempty"`
	Answers               int                   `json:"answers"`
	Marked                int                   `json:"marked"`
	ByClass               map[string]int        `json:"by_class,omitempty"`
	MeaningPartialByCause map[string]int        `json:"meaning_partial_by_cause,omitempty"`
	Routes                []searchRouteDegraded `json:"routes,omitempty"`
}

type searchRouteDegraded struct {
	Method    string         `json:"method"`
	Route     string         `json:"route"`
	ElapsedMS []int64        `json:"elapsed_ms"`
	ByClass   map[string]int `json:"by_class"`
	ByCause   map[string]int `json:"by_cause,omitempty"`
}

type embedQueryReading struct {
	Unmeasured string          `json:"unmeasured,omitempty"`
	Production *delayQuantiles `json:"production,omitempty"`
	Drawn      *delayQuantiles `json:"drawn,omitempty"`
	Pairs      bool            `json:"pairs,omitempty"`
}

type delayQuantiles struct {
	Count int   `json:"count"`
	P50Us int64 `json:"p50_us"`
	P95Us int64 `json:"p95_us"`
	P99Us int64 `json:"p99_us"`
}

type podCPUReading struct {
	Pod        string   `json:"pod"`
	Minutes    int      `json:"minutes"`
	CoresP95   *float64 `json:"cores_p95_1m"`
	LimitCores *float64 `json:"limit_cores"`
	Unmeasured string   `json:"unmeasured,omitempty"`
}

func quantilesOf(values []int64) *delayQuantiles {
	slices.Sort(values)
	return &delayQuantiles{Count: len(values), P50Us: nearestRank(values, 0.5), P95Us: nearestRank(values, 0.95), P99Us: nearestRank(values, 0.99)}
}

func readEmbedQueryReading(step, delaysFile string, ws, we time.Time) (embedQueryReading, error) {
	if delaysFile == "" {
		return embedQueryReading{Unmeasured: "judge-input was given no -embed-query-delays, production's query answer times the stub embedder draws from"}, nil
	}
	production, pairs, err := readQueryDelays("-embed-query-delays", delaysFile)
	if err != nil {
		return embedQueryReading{}, err
	}
	if len(production) == 0 {
		return embedQueryReading{Unmeasured: fmt.Sprintf("-embed-query-delays %s holds no answer time", delaysFile)}, nil
	}
	r := embedQueryReading{Production: quantilesOf(production), Pairs: pairs}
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

func readListenerCPU(step string, ws, we time.Time) (map[string]cgroupRole, error) {
	roles, err := readCgroupSamplesBy(filepath.Join(step, "cgroup.jsonl"), ws, we, we, func(s *cgroupSample) string {
		if (s.Role == "listener" || s.Role == "dispatch-listener") && s.Container == "envoy-listener" {
			return s.Role
		}
		return ""
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	readings := make(map[string]cgroupRole, len(roles))
	for name, rs := range roles {
		if rs.seen {
			readings[name] = summarizeCgroupRole(rs, rs.window(ws, we), ws, we)
		}
	}
	return readings, nil
}

func listenerCPUMeasures(readings map[string]cgroupRole) []measure {
	var out []measure
	for _, name := range sortedKeys(readings) {
		r := readings[name]
		base := "listener." + name + "."
		for _, c := range []struct {
			stat  string
			value *float64
		}{{"cores.mean", r.CoresMean}, {"cores.limit", r.LimitCores}} {
			if c.value == nil {
				out = append(out, unmeasuredDiagnostic(base+c.stat, unitCores, "cgroup.jsonl has no complete reading of "+name))
			} else {
				out = append(out, diagnostic(base+c.stat, *c.value, unitCores))
			}
		}
		if share, ok := limitShare(&r); ok {
			out = append(out, diagnostic(base+"limit_share", share, unitRatio))
		} else {
			out = append(out, unmeasuredDiagnostic(base+"limit_share", unitRatio, "cgroup.jsonl has no mean CPU and positive CPU limit for "+name))
		}
	}
	return out
}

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
		for _, m := range cgroupMinutes(w.good, w.prev, ws, we) {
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
		if r.FinalLog != "" {
			logPath := filepath.Join(step, r.FinalLog)
			lf, oerr := openStepLog(logPath)
			if oerr != nil {
				return nil, fmt.Errorf("the final metrics log of the process at %s: %w", r.Address, oerr)
			}
			fm, rerr := readFinalMetricsLog(lf)
			_ = lf.Close()
			if rerr != nil {
				return nil, fmt.Errorf("%s: %w", logPath, rerr)
			}
			final = fm
		}
		for i := range segments {
			p := segments[i]
			p.Pod, p.NoFinalSetting = r.Pod, withoutFinal[r.Pod]
			if i == len(segments)-1 {
				p.StartTime = r.StartTime
				p.Ended = r.Ended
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
		judged := filepath.Join(step, judgedMixFile)
		if _, err := os.Stat(judged); err == nil {
			return judged, nil
		}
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
	inMix := map[string]map[string]float64{}
	sent := func(to sentMount, mixMount string, class routeClass, day float64) {
		if class.Family == familyNone {
			return
		}
		if !seen[class] {
			seen[class] = true
			families = append(families, class)
		}
		perDay[to.mount] += day * to.share
		if inMix[to.mount] == nil {
			inMix[to.mount] = map[string]float64{}
		}
		inMix[to.mount][mixMount] = to.share
	}
	if rec != nil {
		for _, e := range rec.Entries {
			if e.PerSecond <= 0 && e.RequestsPerDay <= 0 {
				continue
			}
			for _, to := range rec.sentAs(e) {
				class := routeClass{Family: e.Family, Kind: e.Kind}
				if e.MovedFrom != "" {
					at := mountOf(to.mount)
					if class = classifyRoute(at.Method, at.Pattern); class.Family == familyNone {
						class.Family = e.Family
					}
				}
				sent(to, mountPattern(e.inMix()), class, e.RequestsPerDay)
			}
		}
		for _, s := range rec.Sockets {
			if s.Sockets > 0 {
				mount := s.Method + " " + s.Route
				sent(sentMount{mount: mount, share: 1}, mount, routeClass{Family: s.Family, Kind: s.Kind}, s.RequestsPerDay)
			}
		}
	}
	if doc.Agents != nil {
		inFile := doc.routesPerDay()
		for route := range perDay {
			perDay[route] = 0
			for mount, share := range inMix[route] {
				perDay[route] += inFile[mount] * share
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

func plannedRoutes(rec *mixRecord) []string {
	if rec == nil {
		return nil
	}
	planned := map[string]bool{}
	for _, e := range rec.Entries {
		if e.PerSecond <= 0 {
			continue
		}
		for _, to := range rec.sentAs(e) {
			planned[to.mount] = true
		}
	}
	for _, s := range rec.Sockets {
		if s.Sockets > 0 {
			planned[s.Method+" "+s.Route] = true
		}
	}
	return sortedKeys(planned)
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
			for _, to := range sentAs(rec.Differences.movedAddresses(), method+" "+route) {
				changed[to.mount] = true
			}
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
		RunStart: meta.Start, WarmupS: sum.Config.WarmupS, WindowSeconds: we.Sub(ws).Seconds(), RateMultiple: sum.Mix.RateMultiple, Share: sum.Mix.Share,
		SessionMultiple: sum.Mix.SessionMultiple, MixSHA256: sum.Mix.MixSHA256, LeftOut: sum.Mix.LeftOut, BusiestHour: sum.Mix.Tenfold.Hour,
		MixHour: sum.Mix.MixHour, SessionsScheduled: sum.Mix.Sessions, NotServed: sum.Mix.NotServed, Addresses: sum.Mix.Differences.movedAddresses(),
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
		f.Offered += e.Offered - e.TopUpOffered
		f.Sent += e.Sent - e.TopUpSent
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

type stepStatements struct {
	pgStatementsOut
	MeaningGraphs *judgeMeaningGraphs `json:"meaning_graphs"`
	QueueCount    json.RawMessage     `json:"queue_count"`
}

func (s stepStatements) windowMs() *float64 {
	if s.StatementsStart == nil || s.StatementsEnd == nil {
		return nil
	}
	all, _ := topStatementsByIncrease(s.StatementsStart, s.StatementsEnd, false, 0)
	var total float64
	for _, one := range all {
		total += one.TotalExecTimeIncrease
	}
	return &total
}

func queueCountOf(stmts *stepStatements, unread string) *pgQueueCount {
	var why string
	switch {
	case stmts == nil && unread != "":
		why = unread
	case stmts == nil:
		why = "the step holds no " + pgStatementsFileName
	case len(stmts.QueueCount) == 0 || string(stmts.QueueCount) == "null":
		why = pgStatementsFileName + " holds no queue_count"
	default:
		var q pgQueueCount
		if err := json.Unmarshal(stmts.QueueCount, &q); err != nil {
			why = fmt.Sprintf("%s's queue_count is unreadable: %v", pgStatementsFileName, err)
			break
		}
		return &q
	}
	return &pgQueueCount{Table: queueCountTable, Lost: why}
}

const meaningGraphsNoteFile = "meaning-graphs.json"

type stepMeaningGraphsNote struct {
	Unmeasured string `json:"meaning_graphs_unmeasured"`
}

type judgeMeaningGraphs struct {
	Start *judgeMeaningGraphsReading `json:"start"`
	End   *judgeMeaningGraphsReading `json:"end"`
}

type judgeMeaningGraphsReading struct {
	Unmeasured string                  `json:"unmeasured,omitempty"`
	Bounds     map[string]meaningBound `json:"bounds"`
	Graphs     []judgeMeaningGraph     `json:"graphs"`
}

const (
	meaningGraphKindAll     = "all"
	meaningGraphKindUnknown = "unknown"
)

type judgeMeaningGraph struct {
	Partition  string           `json:"partition,omitempty"`
	Graph      string           `json:"graph"`
	Kind       string           `json:"kind,omitempty"`
	KindKey    string           `json:"kind_key,omitempty"`
	Bound      *meaningBound    `json:"bound,omitempty"`
	Column     string           `json:"column,omitempty"`
	Predicate  string           `json:"predicate,omitempty"`
	Copies     map[string]int64 `json:"copies"`
	Walkable   bool             `json:"walkable"`
	Unmeasured string           `json:"unmeasured,omitempty"`
}

func (r *judgeMeaningGraphsReading) coldLarge() (cold, unbounded, unknown []string) {
	for _, g := range r.Graphs {
		label := shapeColdGraphLabel(g.Partition, g.Graph, g.Kind)
		switch g.Kind {
		case meaningGraphKindUnknown:
			reason := g.Unmeasured
			if reason == "" {
				reason = "index kind matches no server kind"
			}
			unknown = append(unknown, label+" (unknown kind: "+reason+")")
		case "", meaningGraphKindAll:
			large := false
			for _, kind := range sortedKeys(g.Copies) {
				b, ok := r.Bounds[kind]
				switch {
				case !ok && g.Copies[kind] > 0:
					unbounded = append(unbounded, kind+" ("+label+")")
				case ok && b.large(g.Copies[kind]):
					large = true
				}
			}
			if large && !g.Walkable {
				cold = append(cold, label)
			}
		default:
			b, ok := r.Bounds[g.Kind]
			if g.Bound != nil {
				b, ok = *g.Bound, true
			}
			n := g.Copies[g.Kind]
			switch {
			case !ok && n > 0:
				unbounded = append(unbounded, g.Kind+" ("+label+")")
			case ok && b.large(n) && !g.Walkable:
				cold = append(cold, label)
			}
		}
	}
	return cold, unbounded, unknown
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
		counts := replayEntryCounts{Entry: e.Name, Method: e.Method, Route: e.Route, MovedFrom: e.MovedFrom, Offered: e.Offered, Sent: e.Sent, Answered: e.Answered, Dropped: e.Dropped, FiveXX: e.FiveXX}
		if e.inMix() == rumForward {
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

func runIdentity(step string, meta metaFile, sum summary, ws, we time.Time) reportRun {
	run := reportRun{
		RunID:           meta.Step,
		HarnessCommit:   meta.HarnessCommit,
		HarnessImageRef: meta.HarnessImageRef,
		ListsS:          meta.ListsS,
		FamiliesVersion: familiesVersion,
		Window:          reportWindow{From: ws, To: we},
		SetAside:        sum.SetAside,
	}
	var absent []string
	if run.HarnessCommit == "" {
		absent = append(absent, "the load-test image's source commit is absent")
	}
	if run.HarnessImageRef == "" {
		absent = append(absent, "the load-test image reference with its digest is absent")
	}
	run.HarnessIdentityUnread = strings.Join(absent, "; ")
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
		run.TopUp = sum.Mix.TopUp
		run.Search = sum.Mix.Search
		if u := sum.Mix.Uploads; u.Of != "" && u.DayFiles > 0 {
			run.Uploads = &u
		}
		run.WriteKinds, run.Differences = sum.Mix.WriteKinds, sum.Mix.Differences
		run.ItemsFile, run.ItemDraws, run.SizedReads = sum.Mix.ItemsFile, sum.Mix.ItemDraws, sum.Mix.SizedReads
		run.Multiples = reportMultiples{
			Corpus:  sum.Mix.CorpusMultiple,
			Rate:    sum.Mix.RateMultiple,
			Share:   sum.Mix.Share,
			Session: sum.Mix.SessionMultiple,
		}
		for _, c := range sum.Mix.Changes {
			run.MixChanges = append(run.MixChanges, c.reportText())
		}
		run.OneProject, run.SearchHeader = oneProjectSent(sum.Mix), sum.Mix.SearchHeader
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
