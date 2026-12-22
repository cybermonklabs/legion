package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// loadgen prewarm-report: how long a restarted Cloud SQL instance keeps the search family over its
// limit or answering without a warm meaning graph. The server's own load of its meaning graphs is
// the prewarm; loadgen graph-walkable -wait says when it had made every graph walkable.

// readyLogText is the line Postgres logs once a restarted server accepts connections.
const readyLogText = "database system is ready to accept connections"

// prewarmReport is prewarm-<name>.json.
type prewarmReport struct {
	Name                    string           `json:"name"`
	Family                  routeFamily      `json:"family"`
	RestartRequestedAt      time.Time        `json:"restart_requested_at"`
	ReadyAt                 time.Time        `json:"ready_at"`
	ReadySource             string           `json:"ready_source"`
	ReadyLog                *prewarmReadyLog `json:"ready_log"`
	RestartToReadyS         float64          `json:"restart_to_ready_s"`
	StepEnd                 time.Time        `json:"step_end"`
	WindowS                 float64          `json:"window_s"`
	LimitS                  float64          `json:"limit_s"`
	HoldWindows             int              `json:"hold_windows"`
	Rule                    string           `json:"rule"`
	Windows                 []prewarmWindow  `json:"windows"`
	BackWithinLimitAt       *time.Time       `json:"back_within_limit_at"`
	ReadyToBackWithinLimitS *float64         `json:"ready_to_back_within_limit_s"`
	NotBackReason           *string          `json:"not_back_reason"`
	WalkableAt              *time.Time       `json:"walkable_at"`
	SecondsFromStart        *float64         `json:"seconds_from_start"`
	GraphsByMinute          []prewarmMinute  `json:"graphs_by_minute"`
	GraphsStillCold         []walkableGraph  `json:"graphs_still_cold"`
	UntilWalkable           *untilWalkable   `json:"until_walkable,omitempty"`
	BaseBuild               bool             `json:"base_build"`
}

// prewarmMinute is one whole minute from the restart's request: the last reading of
// graph-walkable's series in it, or, carried, the minute before's where it holds none.
type prewarmMinute struct {
	Minute int `json:"minute"`
	walkableReading
	Carried bool `json:"carried"`
}

// untilWalkable is the search from the restart's request, Start, until End, the meaning graphs'
// walkable_at or, where they never were walkable, the step's end (EndSource): the family's and each
// search route's latency, and its answers without a warm meaning graph.
type untilWalkable struct {
	Start     time.Time             `json:"start"`
	End       time.Time             `json:"end"`
	EndSource string                `json:"end_source"`
	Family    prewarmLatency        `json:"family"`
	Routes    []prewarmRouteLatency `json:"routes"`
	ColdGraph prewarmColdShare      `json:"cold_graph"`
}

// prewarmLatency is answers' count and nearest-rank p95 and p99, unmeasured with none.
type prewarmLatency struct {
	Count      int      `json:"count"`
	P95S       *float64 `json:"p95_s"`
	P99S       *float64 `json:"p99_s"`
	Unmeasured string   `json:"unmeasured,omitempty"`
}

type prewarmRouteLatency struct {
	Method string `json:"method"`
	Route  string `json:"route"`
	prewarmLatency
}

// prewarmColdShare is the search answers answered without a warm meaning graph, of Answers, and
// their share, unmeasured with no answer.
type prewarmColdShare struct {
	Count      int      `json:"count"`
	Answers    int      `json:"answers"`
	Share      *float64 `json:"share"`
	Unmeasured string   `json:"unmeasured,omitempty"`
}

// graphWalkable is the part of loadgen graph-walkable -wait's output prewarm-report reads: when
// the restarted server started (pg_postmaster_start_time(), null where the last reading failed),
// when it had made every meaning graph walkable and how long after its start, both null where it
// never did, each reading's count and size of the graphs above the bound recorded warm, and the
// last reading's graphs.
type graphWalkable struct {
	ServerStarted    *time.Time        `json:"server_started"`
	WalkableAt       *time.Time        `json:"walkable_at"`
	SecondsFromStart *float64          `json:"seconds_from_start"`
	Series           []walkableReading `json:"series"`
	Graphs           []walkableGraph   `json:"graphs"`
}

// walkableReading is one reading of graph-walkable's series: the graphs above the bound, those of
// them recorded warm, and their bytes.
type walkableReading struct {
	ReadAt             time.Time `json:"read_at"`
	Large              int       `json:"large"`
	LargeResident      int       `json:"large_resident"`
	LargeResidentBytes int64     `json:"large_resident_bytes"`
}

// walkableGraph is one graph of graph-walkable's last reading, with why it is not walkable.
type walkableGraph struct {
	Graph    string `json:"graph"`
	Large    bool   `json:"large"`
	Walkable bool   `json:"walkable"`
	Why      string `json:"why"`
	Bytes    int64  `json:"bytes"`
}

// prewarmReadyLog is the Cloud SQL log line the ready time was read from.
type prewarmReadyLog struct {
	Project  string `json:"project"`
	Instance string `json:"instance"`
	Text     string `json:"text"`
}

type prewarmWindow struct {
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Count       int       `json:"count"`
	Count5xx    int       `json:"count_5xx"`
	P95S        *float64  `json:"p95_s"`
	WithinLimit bool      `json:"within_limit"`
	ColdGraph   int       `json:"cold_graph"`
}

// prewarmName is a restart's name, which goes into a file name.
var prewarmName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func runPrewarmReport(args []string) error {
	return prewarmReportCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

// prewarmReportCommand is loadgen prewarm-report with where its access tokens come from and how
// far apart its Logging reads go, as jobFilesFetchCommand takes them.
func prewarmReportCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	searchP95, _ := percentileLimitsFor(familySearch, kindRead)
	fs := newCommandFlagSet("prewarm-report", "", "")
	step := fs.String("step", "", "the replay step's directory, with its meta.json and its Dispatch pods' logs, final-metrics-<pod>.log (required)")
	name := fs.String("name", "", "the restart's name, letters, digits, '.', '_' and '-'; the report is prewarm-<name>.json (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/prewarm-<name>.json)")
	restartFlag := fs.String("restart-at", "", "when the restart was requested, RFC3339, inside the step's window (required)")
	readyFlag := fs.String("ready-at", "", "when the instance was ready again, RFC3339 (this or -ready-from-log)")
	fromLog := fs.Bool("ready-from-log", false, "read the ready time from Cloud Logging: the instance's first Postgres log line \""+readyLogText+"\" from -restart-at to the step's end, read as this process's Google identity (with -project and -instance)")
	project := fs.String("project", "", "the instance's Google project (with -ready-from-log)")
	instance := fs.String("instance", "", "the Cloud SQL instance's name (with -ready-from-log)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	window := fs.Duration("window", time.Minute, "the length of each window the search family's p95 is read over")
	limit := fs.Duration("limit", time.Duration(searchP95*float64(time.Second)), "the search family's p95 limit a window is back within (the judge's)")
	hold := fs.Int("hold", 10, "how many whole windows in all, the first one back among them, must each hold: its p95 within the limit and no search answer without a warm meaning graph")
	walkableFlag := fs.String("walkable", "", "loadgen graph-walkable -wait's output, taken after the restart: when the restarted server had made every meaning graph walkable (required, but with -base-build)")
	baseBuild := fs.Bool("base-build", false, "the run's build is the base's control build: "+baseBuildNote+"; the return waits on no meaning graph, and -walkable is refused")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintln(w, "usage: loadgen prewarm-report -step <dir> -name <name> -restart-at <t> (-ready-at <t> | -ready-from-log -project <p> -instance <name>) (-walkable <graph-walkable.json> | -base-build)")
		_, _ = fmt.Fprintln(w, `Reads the search family's request lines from the step's Dispatch pod logs, parsed and classified as
the judge reads them, and their p95 (nearest rank, every status) in consecutive whole windows from the
ready time to the end of meta.json's window; a last window cut short by that end is left out. A
window holds when its p95 is at or under -limit and no search answer in it was answered without a
warm meaning graph, one marked `+searchDegradedField+"="+searchDegradedMeaningPartial+`
with `+searchMeaningPartialField+" "+strings.Join(searchColdGraphCauses, " or ")+`; a window with no search request
holds nothing. The server's own load of its meaning graphs is the prewarm: -walkable, loadgen
graph-walkable -wait's output, gives walkable_at, when the server had made every meaning graph
walkable, and the search is back within the limit at the end of the first window that starts at
or after walkable_at and from which -hold whole windows in all hold: by default ten windows of
60 s, ten minutes. With walkable_at null the graphs never became walkable and the search is not
back. A -walkable whose server_started is before -restart-at is another boot's, and refused.
With -base-build, the run's build is the base's control build:
`+baseBuildNote+`;
the search is back at the end of the first window from the ready time from which -hold windows in
all hold, and -walkable is refused. Where no window is back before the step ends, the time is null
and the report says why.

JSON fields:
  name, family, restart_requested_at, ready_at, ready_source (flag or cloud_logging), ready_log
  (the log line's project, instance and text; null from the flag), restart_to_ready_s, step_end,
  window_s, limit_s, hold_windows (the windows in all), rule (the rule with these settings), windows
  (each start, end, count, count_5xx, p95_s, null with no request, within_limit, whether the p95 is,
  and cold_graph, its search answers without a warm meaning graph), back_within_limit_at and
  ready_to_back_within_limit_s (null when not back), not_back_reason (null when back), walkable_at
  and seconds_from_start (graph-walkable's, from the server's start, each null where the graphs
  never became walkable or with -base-build), graphs_by_minute (for each whole minute from
  -restart-at to the step's end, from the first that holds a reading of -walkable's series: minute,
  read_at, large, large_resident and large_resident_bytes, the graphs above the bound, those of them
  recorded warm and their bytes, of the minute's newest reading, and carried, true where the minute
  holds none and its previous minute's stands), graphs_still_cold (the last reading's graphs above
  the bound not walkable: graph, large, walkable, why and bytes), both null with -base-build,
  until_walkable (absent with -base-build: the search from -restart-at until walkable_at, or the
  step's end where it is null: start, end, end_source (walkable_at or step_end), family and routes,
  each search route the step's lines hold by the judge's classification, each method and route,
  count, p95_s and p99_s by nearest rank, every status, and cold_graph, the answers marked
  `+searchDegradedField+"="+searchDegradedMeaningPartial+" with "+searchMeaningPartialField+" "+strings.Join(searchColdGraphCauses, " or ")+`: count, answers and share; a
  latency or share over no search answer is null and unmeasured, never 0), and base_build (whether
  -base-build was given).`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the replay step's directory")
	case !prewarmName.MatchString(*name):
		return fmt.Errorf("-name %q is no restart name: letters, digits, '.', '_' and '-', starting with a letter or digit", *name)
	case *restartFlag == "":
		return errors.New("-restart-at is required: when the restart was requested")
	case (*readyFlag == "") == !*fromLog:
		return errors.New("give one of -ready-at and -ready-from-log: where the ready time comes from")
	case *fromLog && (*project == "" || *instance == ""):
		return errors.New("-ready-from-log needs -project and -instance: whose Postgres log to read")
	case !*fromLog && (*project != "" || *instance != ""):
		return errors.New("-project and -instance go with -ready-from-log")
	case *window <= 0:
		return fmt.Errorf("-window must be above 0, not %s", *window)
	case *limit <= 0:
		return fmt.Errorf("-limit must be above 0, not %s", *limit)
	case *hold < 1:
		return fmt.Errorf("-hold must be at least 1, not %d", *hold)
	case *baseBuild && *walkableFlag != "":
		return errors.New("-walkable goes with a build whose search reaches meaning graphs; -base-build's has none to wait on")
	case !*baseBuild && *walkableFlag == "":
		return errors.New("-walkable is required: loadgen graph-walkable -wait's output after the restart, when the server had made every meaning graph walkable")
	}
	restartAt, err := time.Parse(time.RFC3339, *restartFlag)
	if err != nil {
		return fmt.Errorf("-restart-at: %w", err)
	}
	meta, err := readStepMeta(*step)
	if err != nil {
		return err
	}
	ws, we, err := stepWindow(meta)
	if err != nil {
		return err
	}
	if restartAt.Before(ws) || !restartAt.Before(we) {
		return fmt.Errorf("-restart-at %s is outside the step's window, %s to %s", restartAt.Format(time.RFC3339), ws.Format(time.RFC3339), we.Format(time.RFC3339))
	}
	report := prewarmReport{
		Name: *name, Family: familySearch, RestartRequestedAt: restartAt, StepEnd: we,
		WindowS: window.Seconds(), LimitS: limit.Seconds(), HoldWindows: *hold, Rule: prewarmRule(*window, limit.Seconds(), *hold, *baseBuild),
		BaseBuild: *baseBuild,
	}
	if !*baseBuild {
		var walkable graphWalkable
		if err := readJSONFile(*walkableFlag, &walkable); err != nil {
			return err
		}
		if s := walkable.ServerStarted; s != nil && s.Before(restartAt) {
			return fmt.Errorf("-walkable %s is of a server started at %s, before the restart was requested at %s: it is another boot's",
				*walkableFlag, s.Format(time.RFC3339), *restartFlag)
		}
		report.WalkableAt, report.SecondsFromStart = walkable.WalkableAt, walkable.SecondsFromStart
		report.GraphsByMinute = graphsByMinute(walkable.Series, restartAt, we)
		report.GraphsStillCold = []walkableGraph{}
		for _, g := range walkable.Graphs {
			if g.Large && !g.Walkable {
				report.GraphsStillCold = append(report.GraphsStillCold, g)
			}
		}
	}
	if *fromLog {
		tokens, err := tokenSource(ctx)
		if err != nil {
			return err
		}
		entry, err := readCloudSQLReady(ctx, *loggingAPI, tokens, pacing, *project, *instance, restartAt, we)
		if err != nil {
			return err
		}
		report.ReadyAt, report.ReadySource = entry.Timestamp, "cloud_logging"
		report.ReadyLog = &prewarmReadyLog{Project: *project, Instance: *instance, Text: entry.TextPayload}
	} else {
		if report.ReadyAt, err = time.Parse(time.RFC3339, *readyFlag); err != nil {
			return fmt.Errorf("-ready-at: %w", err)
		}
		report.ReadySource = "flag"
		if report.ReadyAt.Before(restartAt) || !report.ReadyAt.Before(we) {
			return fmt.Errorf("-ready-at %s is not between -restart-at %s and the step's end %s", *readyFlag, *restartFlag, we.Format(time.RFC3339))
		}
	}
	report.RestartToReadyS = report.ReadyAt.Sub(restartAt).Seconds()

	lines, err := readStepFamilyLines(*step, familySearch)
	if err != nil {
		return err
	}
	report.Windows = prewarmWindows(lines, report.ReadyAt, we, *window, report.LimitS)
	if !*baseBuild {
		end, source := we, "step_end"
		if report.WalkableAt != nil {
			end, source = *report.WalkableAt, "walkable_at"
		}
		report.UntilWalkable = untilWalkableOf(lines, restartAt, end, source)
	}
	earliest := report.WalkableAt
	if *baseBuild {
		earliest = &report.ReadyAt
	}
	if k, reason := backWithinLimit(report.Windows, *hold, report.LimitS, earliest); k >= 0 {
		back := report.Windows[k].End
		seconds := back.Sub(report.ReadyAt).Seconds()
		report.BackWithinLimitAt, report.ReadyToBackWithinLimitS = &back, &seconds
	} else {
		report.NotBackReason = &reason
	}

	if *out == "" {
		*out = filepath.Join(*step, "prewarm-"+*name+".json")
	}
	if err := writeIndentedJSON(*out, report); err != nil {
		return err
	}
	verdict := "not back within the limit"
	if report.NotBackReason != nil {
		verdict += ": " + *report.NotBackReason
	} else {
		verdict = fmt.Sprintf("back within %g s %.0f s after the ready time", report.LimitS, *report.ReadyToBackWithinLimitS)
	}
	newLogger("prewarm-report").Printf("wrote %s: ready %.0f s after the restart (%s); the search p95 was %s", *out, report.RestartToReadyS, report.ReadySource, verdict)
	return nil
}

// readCloudSQLReady is the first entry of the instance's Postgres log in [from, to) whose text is
// the ready line, read through mix_logging.go's loggingReader.
func readCloudSQLReady(ctx context.Context, loggingAPI string, tokens oauth2.TokenSource, pacing loggingPacing, project, instance string, from, to time.Time) (loggingEntry, error) {
	lr := &loggingReader{client: &http.Client{Timeout: 2 * time.Minute}, base: loggingAPI, tokens: tokens, views: []string{"projects/" + project}, pacing: pacing}
	var found *loggingEntry
	err := lr.read(ctx, cloudSQLReadyFilter(project, instance)+" "+timeFilter(from, to), 10, func(entries []loggingEntry) bool {
		if len(entries) == 0 {
			return true
		}
		found = &entries[0]
		return false
	})
	if err != nil {
		return loggingEntry{}, err
	}
	if found == nil {
		return loggingEntry{}, fmt.Errorf("Cloud Logging holds no line %q of instance %s:%s from %s to %s",
			readyLogText, project, instance, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	return *found, nil
}

// cloudSQLReadyFilter selects the instance's Postgres log lines that say it accepts connections.
func cloudSQLReadyFilter(project, instance string) string {
	return fmt.Sprintf(`resource.type="cloudsql_database" resource.labels.database_id=%s logName=%s textPayload:%s`,
		strconv.Quote(project+":"+instance), strconv.Quote("projects/"+project+"/logs/cloudsql.googleapis.com%2Fpostgres.log"), strconv.Quote(readyLogText))
}

// readStepFamilyLines is the family's request lines in the step's Dispatch pod logs, each parsed
// and classified as requestLines.read reads it for the judge.
func readStepFamilyLines(step string, family routeFamily) ([]requestLine, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, err
	}
	if len(logs) == 0 {
		return nil, fmt.Errorf("the step %s holds no Dispatch pod log, %s<pod>%s", step, finalLogPrefix, finalLogSuffix)
	}
	var out []requestLine
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		for sc.Scan() {
			line, ok := parseRequestLine(time.Time{}, strings.TrimSpace(sc.Text()))
			if ok && classifyRoute(line.Method, line.Route).Family == family {
				out = append(out, line)
			}
		}
		err = sc.Err()
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return out, nil
}

// prewarmRule is the rule prewarm-report holds a restart's windows to, with its settings: from the
// first window at or after the meaning graphs became walkable, or, for a base build, from the ready
// time.
func prewarmRule(window time.Duration, limitS float64, hold int, baseBuild bool) string {
	start := "that starts at or after the meaning graphs became walkable (graph-walkable's walkable_at; never where it is null)"
	if baseBuild {
		start = "(" + baseBuildNote + "; the return waits on no meaning graph)"
	}
	return fmt.Sprintf("back at the end of the first whole window of %g s from the ready time %s and from which %d whole windows in all each hold: "+
		"the search family's p95 (nearest rank, every status) at or under %g s and no search answer marked %s=%s with %s %s, "+
		"one answered without a warm meaning graph; a window with no search request holds nothing",
		window.Seconds(), start, hold, limitS, searchDegradedField, searchDegradedMeaningPartial, searchMeaningPartialField, strings.Join(searchColdGraphCauses, " or "))
}

// untilWalkableOf is the search family's lines from start until end, each search route's among
// them, of every route lines hold, and those answered without a warm meaning graph.
func untilWalkableOf(lines []requestLine, start, end time.Time, endSource string) *untilWalkable {
	var all []int64
	byRoute := map[string][]int64{}
	cold := 0
	for _, line := range lines {
		key := line.Method + " " + line.Route
		if line.At.Before(start) || !line.At.Before(end) {
			if _, ok := byRoute[key]; !ok {
				byRoute[key] = nil
			}
			continue
		}
		all = append(all, line.ElapsedMS)
		byRoute[key] = append(byRoute[key], line.ElapsedMS)
		if line.coldGraph() {
			cold++
		}
	}
	u := &untilWalkable{Start: start, End: end, EndSource: endSource, Family: latencyOf(all), Routes: []prewarmRouteLatency{},
		ColdGraph: prewarmColdShare{Count: cold, Answers: len(all)}}
	for _, key := range sortedKeys(byRoute) {
		method, route, _ := strings.Cut(key, " ")
		u.Routes = append(u.Routes, prewarmRouteLatency{Method: method, Route: route, prewarmLatency: latencyOf(byRoute[key])})
	}
	if len(all) == 0 {
		u.ColdGraph.Unmeasured = noSearchAnswer
	} else {
		u.ColdGraph.Share = new(float64(cold) / float64(len(all)))
	}
	return u
}

// noSearchAnswer is why a reading over a window of no search answer is unmeasured.
const noSearchAnswer = "no search answer in the window"

// latencyOf is the count and nearest-rank p95 and p99 of elapsed, in milliseconds.
func latencyOf(elapsed []int64) prewarmLatency {
	l := prewarmLatency{Count: len(elapsed)}
	p95, ok := requestLineP95Seconds(elapsed, 0.95)
	if !ok {
		l.Unmeasured = noSearchAnswer
		return l
	}
	p99, _ := requestLineP95Seconds(elapsed, 0.99)
	l.P95S, l.P99S = &p95, &p99
	return l
}

// graphsByMinute is, for each whole minute from restart to end, the newest reading of series in
// it, or, carried, the minute before's where it holds none; the minutes before the first reading
// are left out, having nothing to carry.
func graphsByMinute(series []walkableReading, restart, end time.Time) []prewarmMinute {
	newest := make([]*walkableReading, max(0, int(end.Sub(restart)/time.Minute)))
	for i := range series {
		r := &series[i]
		if r.ReadAt.Before(restart) {
			continue
		}
		if m := int(r.ReadAt.Sub(restart) / time.Minute); m < len(newest) && (newest[m] == nil || !r.ReadAt.Before(newest[m].ReadAt)) {
			newest[m] = r
		}
	}
	out := []prewarmMinute{}
	var last *walkableReading
	for m, r := range newest {
		switch {
		case r != nil:
			out = append(out, prewarmMinute{Minute: m, walkableReading: *r})
			last = r
		case last != nil:
			out = append(out, prewarmMinute{Minute: m, walkableReading: *last, Carried: true})
		}
	}
	return out
}

// prewarmWindows are the whole windows from ready to end, each with its lines' count, 5xx count
// and p95, whether that p95 is within limitS, and its answers without a warm meaning graph. A
// window with no line has no p95 and is not within the limit.
func prewarmWindows(lines []requestLine, ready, end time.Time, window time.Duration, limitS float64) []prewarmWindow {
	n := max(0, int(end.Sub(ready)/window))
	windows := make([]prewarmWindow, n)
	elapsed := make([][]int64, n)
	for k := range windows {
		windows[k].Start = ready.Add(time.Duration(k) * window)
		windows[k].End = windows[k].Start.Add(window)
	}
	for _, line := range lines {
		if line.At.Before(ready) {
			continue
		}
		k := int(line.At.Sub(ready) / window)
		if k >= n {
			continue
		}
		elapsed[k] = append(elapsed[k], line.ElapsedMS)
		windows[k].Count++
		if line.Status >= 500 {
			windows[k].Count5xx++
		}
		if line.coldGraph() {
			windows[k].ColdGraph++
		}
	}
	for k := range windows {
		if p95, ok := requestLineP95Seconds(elapsed[k], 0.95); ok {
			windows[k].P95S = &p95
			windows[k].WithinLimit = p95 <= limitS
		}
	}
	return windows
}

// backWithinLimit is the index of the first window that starts at or after walkableAt, the ready
// time for a base build, and from which hold windows in all each hold, the p95 within the limit and
// no answer without a warm meaning graph, or -1 with the reason none is: always where walkableAt is
// nil, the meaning graphs never having become walkable.
func backWithinLimit(windows []prewarmWindow, hold int, limitS float64, walkableAt *time.Time) (int, string) {
	if walkableAt == nil {
		return -1, "the meaning graphs never became walkable: graph-walkable's walkable_at is null"
	}
	holds := func(w prewarmWindow) bool { return w.WithinLimit && w.ColdGraph == 0 }
	allHold := func(ws []prewarmWindow) bool {
		for _, w := range ws {
			if !holds(w) {
				return false
			}
		}
		return true
	}
	from := len(windows)
	for k, w := range windows {
		if !w.Start.Before(*walkableAt) {
			from = k
			break
		}
	}
	anyHeld := false
	for k := from; k < len(windows); k++ {
		w := windows[k]
		if !holds(w) {
			continue
		}
		anyHeld = true
		run := windows[k:]
		if len(run) >= hold {
			if allHold(run[:hold]) {
				return k, ""
			}
			continue
		}
		if allHold(run) {
			return -1, fmt.Sprintf("the p95 came within %g s with a warm meaning graph in the window ending %s and held to the step's end, %d of the %d windows the hold needs",
				limitS, w.End.UTC().Format(time.RFC3339), len(run), hold)
		}
	}
	switch {
	case len(windows) == 0:
		return -1, "no whole window fits between the ready time and the step's end"
	case from == len(windows):
		return -1, fmt.Sprintf("no whole window starts at or after %s, when the meaning graphs became walkable", walkableAt.UTC().Format(time.RFC3339))
	case anyHeld:
		return -1, fmt.Sprintf("the p95 came within %g s with a warm meaning graph, and each time a window within the %d of the hold went over it, had no request or answered without a warm meaning graph", limitS, hold)
	}
	return -1, fmt.Sprintf("in each of the %d windows from %s the p95 was over %g s, the family had no request or a search answered without a warm meaning graph",
		len(windows)-from, windows[from].Start.UTC().Format(time.RFC3339), limitS)
}
