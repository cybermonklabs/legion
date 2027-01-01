package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const readyLogText = "database system is ready to accept connections"

type prewarmReport struct {
	Name                    string                 `json:"name"`
	Family                  routeFamily            `json:"family"`
	RestartRequestedAt      time.Time              `json:"restart_requested_at"`
	AcceptingAt             time.Time              `json:"accepting_at"`
	RestartToAcceptingS     float64                `json:"restart_to_accepting_s"`
	FirstAcceptingAt        *time.Time             `json:"first_accepting_at,omitempty"`
	DatabaseStarts          int                    `json:"database_starts,omitempty"`
	OutageCount5xx          int                    `json:"outage_count_5xx"`
	BetweenStartsCount5xx   int                    `json:"between_starts_count_5xx"`
	ReadyAt                 time.Time              `json:"ready_at"`
	ReadySource             string                 `json:"ready_source"`
	ReadyLog                *prewarmReadyLog       `json:"ready_log"`
	RestartToReadyS         float64                `json:"restart_to_ready_s"`
	StepEnd                 time.Time              `json:"step_end"`
	WindowS                 float64                `json:"window_s"`
	LimitS                  float64                `json:"limit_s"`
	HoldWindows             int                    `json:"hold_windows"`
	RecoverWithinS          float64                `json:"recover_within_s"`
	Rule                    string                 `json:"rule"`
	Windows                 []prewarmWindow        `json:"windows"`
	BackWithinLimitAt       *time.Time             `json:"back_within_limit_at"`
	ReadyToBackWithinLimitS *float64               `json:"ready_to_back_within_limit_s"`
	NotBackReason           *string                `json:"not_back_reason"`
	WalkableAt              *time.Time             `json:"walkable_at"`
	SecondsFromStart        *float64               `json:"seconds_from_start"`
	AcceptingToWalkableS    *float64               `json:"accepting_to_walkable_s"`
	GraphsByMinute          []prewarmMinute        `json:"graphs_by_minute"`
	GraphsStillCold         []walkableGraph        `json:"graphs_still_cold"`
	UntilWalkable           *untilWalkable         `json:"until_walkable,omitempty"`
	ToPrewarmEnd            *prewarmToEnd          `json:"to_prewarm_end,omitempty"`
	SearchCheck             prewarmSearchCheck     `json:"search_check"`
	SearchRead              *searchRead            `json:"search_read,omitempty"`
	SearchesByRead          *searchesByRead        `json:"searches_by_read,omitempty"`
	BaseBuild               bool                   `json:"base_build"`
	Offered                 []prewarmOfferedMinute `json:"offered"`
	Unmeasured              string                 `json:"unmeasured,omitempty"`
}

type prewarmMinute struct {
	Minute int `json:"minute"`
	walkableReading
	Carried bool `json:"carried"`
}

type prewarmOfferedMinute struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Scheduled int       `json:"scheduled"`
	Sent      int       `json:"sent"`
}

type untilWalkable struct {
	Start     time.Time             `json:"start"`
	End       time.Time             `json:"end"`
	EndSource string                `json:"end_source"`
	Family    prewarmLatency        `json:"family"`
	Routes    []prewarmRouteLatency `json:"routes"`
	ColdGraph prewarmColdShare      `json:"cold_graph"`
}

type prewarmLatency struct {
	Count           int            `json:"count"`
	Count5xx        int            `json:"count_5xx"`
	P95S            *float64       `json:"p95_s"`
	P99S            *float64       `json:"p99_s"`
	Degraded        map[string]int `json:"degraded"`
	DegradedByCause map[string]int `json:"degraded_by_cause,omitempty"`
	Unmeasured      string         `json:"unmeasured,omitempty"`
}

type prewarmRouteLatency struct {
	Method string `json:"method"`
	Route  string `json:"route"`
	prewarmLatency
}

type prewarmColdShare struct {
	Count      int      `json:"count"`
	Answers    int      `json:"answers"`
	Share      *float64 `json:"share"`
	Unmeasured string   `json:"unmeasured,omitempty"`
}

type graphWalkable struct {
	ServerStarted    *time.Time        `json:"server_started"`
	WalkableAt       *time.Time        `json:"walkable_at"`
	SecondsFromStart *float64          `json:"seconds_from_start"`
	Series           []walkableReading `json:"series"`
	Graphs           []walkableGraph   `json:"graphs"`
}

type walkableReading struct {
	ReadAt             time.Time `json:"read_at"`
	Large              int       `json:"large"`
	LargeResident      int       `json:"large_resident"`
	LargeResidentBytes int64     `json:"large_resident_bytes"`
}

type walkableGraph struct {
	Partition string        `json:"partition,omitempty"`
	Graph     string        `json:"graph"`
	Kind      string        `json:"kind,omitempty"`
	KindKey   string        `json:"kind_key,omitempty"`
	Bound     *meaningBound `json:"bound,omitempty"`
	Large     bool          `json:"large"`
	Walkable  bool          `json:"walkable"`
	Why       string        `json:"why"`
	Bytes     int64         `json:"bytes"`
}

type prewarmReadyLog struct {
	Project  string `json:"project"`
	Instance string `json:"instance"`
	Text     string `json:"text"`
}

type prewarmWindow struct {
	Start           time.Time      `json:"start"`
	End             time.Time      `json:"end"`
	Count           int            `json:"count"`
	Count5xx        int            `json:"count_5xx"`
	P95S            *float64       `json:"p95_s"`
	WithinLimit     bool           `json:"within_limit"`
	ColdGraph       int            `json:"cold_graph"`
	Degraded        map[string]int `json:"degraded"`
	DegradedByCause map[string]int `json:"degraded_by_cause,omitempty"`
}

var prewarmName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func runPrewarmReport(args []string) error {
	return prewarmReportCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

func prewarmReportCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	searchP95, _ := percentileLimitsFor(familySearch, kindRead)
	fs := newCommandFlagSet("prewarm-report", "", "")
	step := fs.String("step", "", "the replay step's directory, with its meta.json and its Dispatch pods' logs, final-metrics-<pod>.log (required)")
	name := fs.String("name", "", "the restart's name, letters, digits, '.', '_' and '-'; the report is prewarm-<name>.json (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/prewarm-<name>.json)")
	restartFlag := fs.String("restart-at", "", "when the restart was requested, RFC3339, inside the step's window (required)")
	acceptingFlag := fs.String("accepting-at", "", "when the instance accepted connections again after the restart, RFC3339, at or after -restart-at and before the step's end; every time, the windows, the 5xx count and until_walkable run from it (required)")
	firstAcceptingFlag := fs.String("first-accepting-at", "", "when the instance first accepted a connection after the restart, RFC3339, where its database then went down and came up again before -accepting-at (default: -accepting-at)")
	databaseStarts := fs.Int("database-starts", 0, "how many times the database came up from -restart-at to -accepting-at (default: not counted)")
	readyFlag := fs.String("ready-at", "", "when the instance was ready again, RFC3339 (this or -ready-from-log)")
	fromLog := fs.Bool("ready-from-log", false, "read the ready time from Cloud Logging: the instance's first Postgres log line \""+readyLogText+"\" from -restart-at to the step's end, read as this process's Google identity (with -project and -instance)")
	project := fs.String("project", "", "the instance's Google project (with -ready-from-log)")
	instance := fs.String("instance", "", "the Cloud SQL instance's name (with -ready-from-log)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	window := fs.Duration("window", time.Minute, "the length of each window the search family's p95 is read over")
	limit := fs.Duration("limit", time.Duration(searchP95*float64(time.Second)), "the search family's p95 limit a window is back within (the judge's)")
	hold := fs.Int("hold", 10, "how many whole windows in all, the first one back among them, must each hold: its p95 within the limit and no search answer without a warm meaning graph")
	recoverWithin := fs.Duration("recover-within", 60*time.Minute, "how long after -accepting-at the search may take to come back: a return whose first window starts later is no return, and the report says the prewarm did not recover in that time")
	walkableFlag := fs.String("walkable", "", "loadgen graph-walkable -wait's output, taken after the restart: when the restarted server had made every meaning graph walkable (required, but with -base-build)")
	baseBuild := fs.Bool("base-build", false, "the run's build is the base's control build: "+baseBuildNote+"; the return waits on no meaning graph, and -walkable and -prewarm-rate are refused")
	prewarmRateFlag := fs.String("prewarm-rate", "", "loadgen prewarm-rate's output for the step, whose last_pass_end, the prewarm's last pass line, ends to_prewarm_end (default: none, to_prewarm_end unmeasured)")
	searchReadLine := fs.String("search-read-line", "", "the message a server logs once it has read search_items into the database machine's memory after a start of the database; search_read gives its seconds from -walkable's server_started, or no read_at where the step's logs hold none since (default: no search_read)")
	searchReadBefore := fs.String("search-read-before", "", "replay-mix's record of that read before the step, whose relations and effective_cache_size the restart's read is judged by (required with -search-read-line)")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintln(w, "usage: loadgen prewarm-report -step <dir> -name <name> -restart-at <t> -accepting-at <t> [-first-accepting-at <t>] [-database-starts <n>] (-ready-at <t> | -ready-from-log -project <p> -instance <name>) (-walkable <graph-walkable.json> [-prewarm-rate <file>] | -base-build)")
		_, _ = fmt.Fprintln(w, `Reads the search family's request lines from the step's Dispatch pod logs, parsed and classified as
the judge reads them, and their p95 (nearest rank, every status) in consecutive whole windows from
-accepting-at, when the instance accepted connections again, to the end of meta.json's window; a
last window cut short by that end is left out. Every time the report posts runs from -accepting-at.
An instance can come up, go down and come up again within one restart: -accepting-at is then of the
last start, and what failed before it belongs to the outage.
A window holds when its p95 is at or under -limit and no search answer in it was answered without a
warm meaning graph, one marked `+searchDegradedField+"="+searchDegradedMeaningPartial+`
with `+searchMeaningPartialField+" "+strings.Join(searchColdGraphCauses, " or ")+`; a window with no search request
holds nothing. The server's own load of its meaning graphs is the prewarm: -walkable, loadgen
graph-walkable -wait's output, gives walkable_at, when the server had made every meaning graph
walkable, and the search is back within the limit at the start of the first window that starts at
or after walkable_at and from which -hold whole windows in all hold: by default ten windows of
60 s, ten minutes. A return whose first window starts more than -recover-within (60 minutes) after
-accepting-at is no return: the prewarm did not recover in that time, and the report says so.
With walkable_at null the graphs never became walkable and the search is not back. A -walkable
whose server_started is before -restart-at is another boot's, and refused.
With -base-build, the run's build is the base's control build:
`+baseBuildNote+`;
the search is back at the start of the first window from -accepting-at from which -hold windows
in all hold, and -walkable is refused. Where no window is back before the step ends, the time is
null and the report says why. The search's own check passes with no search answer 5xx from
-accepting-at to the step's end and, but for a base build, walkable_at at most `+strconv.Itoa(prewarmSearchMaxS)+` s after
-accepting-at.
The driver's arrivals.json must record offered requests from the step's first planned second to the end of the read recovery.
Its offered field records each minute's scheduled and sent counts, including offers dropped at the driver's in-flight cap.
Ten consecutive seconds without an offered request, or a missing record, make the result unmeasured.
An unmeasured result names the first missing time and records neither recovery nor a passing search check.

JSON fields:
  name, family, restart_requested_at, accepting_at, restart_to_accepting_s, first_accepting_at,
  database_starts (as given), outage_count_5xx (the search answers 5xx from -restart-at to
  -accepting-at), between_starts_count_5xx (those from -first-accepting-at on), ready_at, ready_source
  (flag or cloud_logging), ready_log (the log line's project, instance and text; null from the
  flag), restart_to_ready_s, step_end,
  window_s, limit_s, hold_windows (the windows in all), recover_within_s, rule (the rule with these
  settings), windows (each start, end, count, count_5xx, p95_s, which counts each 2xx answer marked
  degraded above every limit and is null with no request or where it falls on such an answer,
  within_limit, whether the p95 is, cold_graph, its search answers without a warm meaning graph,
  degraded, its degraded answers by class (`+strings.Join(searchClasses, ", ")+`), and
  degraded_by_cause, those marked `+searchDegradedMeaningPartial+` by cause),
  back_within_limit_at (the start of the first window of the return) and
  ready_to_back_within_limit_s (from -accepting-at; null when not back), not_back_reason (null when
  back), walkable_at and seconds_from_start (graph-walkable's, from the server's start),
  accepting_to_walkable_s (from -accepting-at to walkable_at), each null where the graphs never became walkable or with
  -base-build, graphs_by_minute (for each whole minute from
  -restart-at to the step's end, from the first that holds a reading of -walkable's series: minute,
  read_at, large, large_resident and large_resident_bytes, the graphs above their kinds' bounds,
  those of them recorded warm and their bytes, of the minute's newest reading, and carried, true
  where the minute holds none and its previous minute's stands), graphs_still_cold (the last
  reading's graphs above their kinds' bounds not walkable: partition, graph, kind, kind_key,
  bound, large, walkable, why and bytes),
  until_walkable (absent with -base-build: the search from -accepting-at until walkable_at, or the
  step's end where it is null: start, end, end_source (walkable_at or step_end), family and routes,
  each search route the step's lines hold by the judge's classification, each method and route,
  count, count_5xx (those that answered 5xx), p95_s and p99_s by nearest rank, every status, each 2xx answer marked degraded
  counted above every limit and a percentile that falls on one null, degraded and degraded_by_cause (as a window's), and cold_graph, the answers marked
  `+searchDegradedField+"="+searchDegradedMeaningPartial+" with "+searchMeaningPartialField+" "+strings.Join(searchColdGraphCauses, " or ")+`: count, answers and share; a
  latency or share over no search answer is null and unmeasured, never 0), to_prewarm_end (absent
  with -base-build: the search from -accepting-at until the prewarm ended, -prewarm-rate's
  last_pass_end, or until the step was cut sooner by the step's `+prewarmEndFile+` record (yield:
  a run waited for this run's place; instance_life: the instance's life ran short; hub_store: the
  hub's store watch reached 80%; fix_room: a named fix of the recall check would no longer fit
  after step 5): search (as
  until_walkable, its end_source last_pass_end or the cut's cause), length_s, lower_bound (true for
  a cut step, whose length_s is then the length so far, never the last pass line's), cut_by (the
  cut's cause), and the record's bytes_read, bytes_left and projected_end, null for a prewarm that
  ended; unmeasured, saying why,
  where the prewarm's end is not known), search_check (the search's own check: count_5xx from
  -accepting-at, limit_s, passed and why), search_read (with -search-read-line: line,
  database_started_at, read_at, pod, said, the server's whole line, since_database_start_s, bytes,
  expected_bytes, left_out and, where that read does not count, refused), searches_by_read (the
  searches that ended from the database's start until that read and after it, and those over limit_s),
  and base_build (whether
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
	case *acceptingFlag == "":
		return errors.New("-accepting-at is required: when the instance accepted connections again after the restart")
	case *databaseStarts < 0:
		return fmt.Errorf("-database-starts must be at least 0, not %d", *databaseStarts)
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
	case *recoverWithin <= 0:
		return fmt.Errorf("-recover-within must be above 0, not %s", *recoverWithin)
	case *baseBuild && *prewarmRateFlag != "":
		return errors.New("-prewarm-rate goes with a build that prewarms its meaning graphs; -base-build's has none")
	case (*searchReadLine == "") != (*searchReadBefore == ""):
		return errors.New("-search-read-line and -search-read-before go together")
	case *baseBuild && *searchReadLine != "":
		return errors.New("-search-read-line goes with a build that reads search_items into memory; -base-build's is held to none")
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
	acceptingAt, err := time.Parse(time.RFC3339, *acceptingFlag)
	if err != nil {
		return fmt.Errorf("-accepting-at: %w", err)
	}
	if acceptingAt.Before(restartAt) || !acceptingAt.Before(we) {
		return fmt.Errorf("-accepting-at %s is not between -restart-at %s and the step's end %s", *acceptingFlag, *restartFlag, we.Format(time.RFC3339))
	}
	firstAcceptingAt, err := time.Parse(time.RFC3339, cmp.Or(*firstAcceptingFlag, *acceptingFlag))
	if err != nil {
		return fmt.Errorf("-first-accepting-at: %w", err)
	}
	if firstAcceptingAt.Before(restartAt) || firstAcceptingAt.After(acceptingAt) {
		return fmt.Errorf("-first-accepting-at %s is not between -restart-at %s and -accepting-at %s", *firstAcceptingFlag, *restartFlag, *acceptingFlag)
	}
	report := prewarmReport{
		Name: *name, Family: familySearch, RestartRequestedAt: restartAt, AcceptingAt: acceptingAt, FirstAcceptingAt: &firstAcceptingAt, DatabaseStarts: *databaseStarts,
		RestartToAcceptingS: acceptingAt.Sub(restartAt).Seconds(), StepEnd: we,
		WindowS: window.Seconds(), LimitS: limit.Seconds(), HoldWindows: *hold, RecoverWithinS: recoverWithin.Seconds(),
		Rule:      prewarmRule(*window, limit.Seconds(), *hold, *recoverWithin, *baseBuild),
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
		if walkable.WalkableAt != nil {
			report.AcceptingToWalkableS = new(walkable.WalkableAt.Sub(acceptingAt).Seconds())
		}
		report.GraphsByMinute = graphsByMinute(walkable.Series, restartAt, we)
		report.GraphsStillCold = []walkableGraph{}
		for _, g := range walkable.Graphs {
			if g.Large && !g.Walkable {
				report.GraphsStillCold = append(report.GraphsStillCold, g)
			}
		}
		if *searchReadLine != "" {
			before, _, err := readStepFile[searchRead](*searchReadBefore, "servers' read of search_items", "replay-mix's record of it", false)
			if err != nil {
				return err
			}
			if report.SearchRead, err = searchReadInStep(*step, *searchReadLine, walkable.ServerStarted); err != nil {
				return err
			}
			if report.SearchRead.ReadAt != nil {
				report.SearchRead.Relations, report.SearchRead.CacheBytes = before.Relations, before.CacheBytes
				report.SearchRead.judge()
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

	lines, err := readStepFamilyLines(*step, familySearch, reportWindow{From: acceptingAt, To: we})
	if err != nil {
		return err
	}
	report.OutageCount5xx, report.BetweenStartsCount5xx = count5xx(lines, restartAt, acceptingAt), count5xx(lines, firstAcceptingAt, acceptingAt)
	if report.SearchRead != nil {
		report.SearchesByRead = report.SearchRead.searches(lines, we)
	}
	report.Windows = prewarmWindows(lines, acceptingAt, we, *window, report.LimitS)
	if !*baseBuild {
		end, source := we, "step_end"
		if report.WalkableAt != nil {
			end, source = *report.WalkableAt, "walkable_at"
		}
		report.UntilWalkable = untilWalkableOf(lines, acceptingAt, end, source)
		if report.ToPrewarmEnd, err = prewarmToEndOf(lines, *step, *name, *prewarmRateFlag, acceptingAt, report.WalkableAt); err != nil {
			return err
		}
	}
	earliest := report.WalkableAt
	if *baseBuild {
		earliest = &acceptingAt
	}
	k, reason := backWithinLimit(report.Windows, *hold, report.LimitS, earliest)
	if k >= 0 && report.Windows[k].Start.Sub(acceptingAt) > *recoverWithin {
		k, reason = -1, fmt.Sprintf("the prewarm did not recover in %s: the search came back only from %s, %s after the instance accepted connections",
			*recoverWithin, report.Windows[k].Start.UTC().Format(time.RFC3339), report.Windows[k].Start.Sub(acceptingAt))
	}
	if k >= 0 {
		back := report.Windows[k].Start
		seconds := back.Sub(acceptingAt).Seconds()
		report.BackWithinLimitAt, report.ReadyToBackWithinLimitS = &back, &seconds
	} else {
		report.NotBackReason = &reason
	}
	report.SearchCheck = prewarmSearchCheckOf(lines, acceptingAt, we, report.AcceptingToWalkableS, *baseBuild)
	report.Offered, report.Unmeasured = prewarmOfferedLoad(*step, ws, we)
	if report.Unmeasured != "" {
		report.BackWithinLimitAt, report.ReadyToBackWithinLimitS = nil, nil
		report.NotBackReason = &report.Unmeasured
		report.SearchCheck.Passed, report.SearchCheck.Why = false, report.Unmeasured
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
		verdict = fmt.Sprintf("back within %g s %.0f s after the instance accepted connections", report.LimitS, *report.ReadyToBackWithinLimitS)
	}
	newLogger("prewarm-report").Printf("wrote %s: accepting %.0f s after the restart; the search p95 was %s; the search's check %s", *out, report.RestartToAcceptingS, verdict, report.SearchCheck.Why)
	return nil
}

func prewarmOfferedLoad(step string, ws, end time.Time) ([]prewarmOfferedMinute, string) {
	file := filepath.Join(step, "arrivals.json")
	f, found, err := readStepFile[arrivalsFile](file, "offered requests", "a driver arrivals record", true)
	if err != nil {
		return nil, err.Error()
	}
	if !found {
		return nil, "arrivals.json is missing: no record shows requests offered through the restart and recovery"
	}
	counts := make(map[int]arrivalSecond, len(f.Window))
	for _, s := range f.Window {
		counts[s.Second] = s
	}
	var minutes []prewarmOfferedMinute
	var silentAt *time.Time
	for from := ws; from.Before(end); from = from.Add(time.Minute) {
		to := minTime(from.Add(time.Minute), end)
		m := prewarmOfferedMinute{Start: from, End: to}
		for s := int(from.Sub(ws) / time.Second); ws.Add(time.Duration(s) * time.Second).Before(to); s++ {
			row, ok := counts[s]
			if !ok {
				return minutes, fmt.Sprintf("arrivals.json has no offered-request reading from %s through %s", stampUTC(ws.Add(time.Duration(s)*time.Second)), stampUTC(to))
			}
			m.Scheduled += row.RequestsScheduled
			m.Sent += row.RequestsSent
			at := ws.Add(time.Duration(s) * time.Second)
			if row.RequestsScheduled > 0 {
				silentAt = nil
			} else {
				if silentAt == nil {
					silentAt = &at
				}
				if at.Add(time.Second).Sub(*silentAt) >= 10*time.Second {
					return minutes, fmt.Sprintf("no requests offered from %s through %s in arrivals.json", stampUTC(*silentAt), stampUTC(at.Add(time.Second)))
				}
			}
		}
		minutes = append(minutes, m)
	}
	return minutes, ""
}

const prewarmEndFile = "prewarm-end-<name>.json"

type prewarmEndRecord struct {
	Ended        string     `json:"ended"`
	At           time.Time  `json:"at"`
	BytesRead    *int64     `json:"bytes_read"`
	BytesLeft    *int64     `json:"bytes_left"`
	ProjectedEnd *time.Time `json:"projected_end"`
}

const prewarmEndedPrewarm = "prewarm_end"

var prewarmEndedSooner = []string{"yield", "instance_life", "hub_store", "fix_room"}

type prewarmToEnd struct {
	Search       *untilWalkable `json:"search,omitempty"`
	LengthS      *float64       `json:"length_s"`
	LowerBound   bool           `json:"lower_bound"`
	CutBy        string         `json:"cut_by,omitempty"`
	BytesRead    *int64         `json:"bytes_read"`
	BytesLeft    *int64         `json:"bytes_left"`
	ProjectedEnd *time.Time     `json:"projected_end"`
	Unmeasured   string         `json:"unmeasured,omitempty"`
}

func prewarmToEndOf(lines []requestLine, step, name, rateFile string, acceptingAt time.Time, walkableAt *time.Time) (*prewarmToEnd, error) {
	file := strings.Replace(prewarmEndFile, "<name>", name, 1)
	record, found, err := readStepFile[prewarmEndRecord](filepath.Join(step, file), "prewarm end", "a prewarm-end record", true)
	if err != nil {
		return nil, err
	}
	var end time.Time
	source := "last_pass_end"
	switch {
	case found && slices.Contains(prewarmEndedSooner, record.Ended):
		end, source = record.At, record.Ended
	case found && record.Ended != prewarmEndedPrewarm:
		return nil, fmt.Errorf("%s ended %q, none of %s and %s", file, record.Ended, prewarmEndedPrewarm, strings.Join(prewarmEndedSooner, ", "))
	case !found && walkableAt == nil:
		return &prewarmToEnd{Unmeasured: "the meaning graphs never became walkable within the step, so the prewarm had not ended"}, nil
	case rateFile == "":
		return &prewarmToEnd{Unmeasured: "-prewarm-rate was not given, so the prewarm's end is not known"}, nil
	default:
		var rate struct {
			LastPassEnd time.Time `json:"last_pass_end"`
			WaitLimitS  float64   `json:"wait_limit_s"`
			NoLineFrom  []string  `json:"no_line_from"`
		}
		if err := readJSONFile(rateFile, &rate); err != nil {
			return nil, err
		}
		if len(rate.NoLineFrom) > 0 {
			return &prewarmToEnd{Unmeasured: fmt.Sprintf("no line within %.0f s of the reads of %s after the database's last start, so the prewarm's end is not known", rate.WaitLimitS, strings.Join(rate.NoLineFrom, ", "))}, nil
		}
		if rate.LastPassEnd.IsZero() {
			return &prewarmToEnd{Unmeasured: rateFile + " holds no pass line, so the prewarm's end is not known"}, nil
		}
		end = rate.LastPassEnd
	}
	if end.Before(acceptingAt) {
		return &prewarmToEnd{Unmeasured: fmt.Sprintf("the prewarm's end by %s, %s, is before the instance accepted connections", source, end.UTC().Format(time.RFC3339))}, nil
	}
	t := &prewarmToEnd{Search: untilWalkableOf(lines, acceptingAt, end, source), LengthS: new(end.Sub(acceptingAt).Seconds())}
	if found && record.Ended != prewarmEndedPrewarm {
		t.LowerBound, t.CutBy, t.BytesRead, t.BytesLeft, t.ProjectedEnd = true, record.Ended, record.BytesRead, record.BytesLeft, record.ProjectedEnd
	}
	return t, nil
}

const prewarmSearchMaxS = 3600

type prewarmSearchCheck struct {
	Count5xx int     `json:"count_5xx"`
	LimitS   float64 `json:"limit_s"`
	Passed   bool    `json:"passed"`
	Why      string  `json:"why"`
}

func count5xx(lines []requestLine, from, to time.Time) int {
	n := 0
	for _, line := range lines {
		if inWindow(line.At, from, to) && line.Status >= 500 {
			n++
		}
	}
	return n
}

func prewarmSearchCheckOf(lines []requestLine, acceptingAt, end time.Time, acceptingToWalkableS *float64, baseBuild bool) prewarmSearchCheck {
	c := prewarmSearchCheck{LimitS: prewarmSearchMaxS, Count5xx: count5xx(lines, acceptingAt, end)}
	var fails []string
	if !slices.ContainsFunc(lines, func(line requestLine) bool { return inWindow(line.At, acceptingAt, end) }) {
		fails = append(fails, "no search answer after the instance accepted connections")
	}
	if c.Count5xx > 0 {
		fails = append(fails, fmt.Sprintf("%d search answers 5xx after the instance accepted connections", c.Count5xx))
	}
	switch {
	case baseBuild:
	case acceptingToWalkableS == nil:
		fails = append(fails, "the meaning graphs never became walkable")
	case *acceptingToWalkableS > prewarmSearchMaxS:
		fails = append(fails, fmt.Sprintf("the prewarm ended %.0f s after the instance accepted connections, over %d s", *acceptingToWalkableS, prewarmSearchMaxS))
	}
	c.Passed = len(fails) == 0
	c.Why = "passed: no search answer 5xx after the instance accepted connections"
	if !baseBuild {
		c.Why += fmt.Sprintf(" and the prewarm ended within %d s of it", prewarmSearchMaxS)
	}
	if !c.Passed {
		c.Why = "failed: " + strings.Join(fails, "; ")
	}
	return c
}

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

func cloudSQLReadyFilter(project, instance string) string {
	return fmt.Sprintf(`resource.type="cloudsql_database" resource.labels.database_id=%s logName=%s textPayload:%s`,
		strconv.Quote(project+":"+instance), strconv.Quote("projects/"+project+"/logs/cloudsql.googleapis.com%2Fpostgres.log"), strconv.Quote(readyLogText))
}

func eachStepLogLine(step string, each func(path, line string)) ([]string, error) {
	logs, err := filepath.Glob(filepath.Join(step, finalLogPrefix+"*"+finalLogSuffix))
	if err != nil {
		return nil, err
	}
	if len(logs) == 0 {
		return nil, fmt.Errorf("the step %s holds no Dispatch pod log, %s<pod>%s", step, finalLogPrefix, finalLogSuffix)
	}
	for _, path := range logs {
		f, err := openStepLog(path)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		for sc.Scan() {
			each(path, strings.TrimSpace(sc.Text()))
		}
		err = sc.Err()
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return logs, nil
}

func readStepFamilyLines(step string, family routeFamily, window reportWindow) ([]requestLine, error) {
	var out []requestLine
	held := false
	logs, err := eachStepLogLine(step, func(_, text string) {
		line, ok := parseRequestLine(time.Time{}, text)
		if !ok {
			return
		}
		held = held || inWindow(line.At, window.From, window.To)
		if classifyRoute(line.Method, line.Route).Family == family {
			out = append(out, line)
		}
	})
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, errors.New(noRequestLine(logs, window))
	}
	return out, nil
}

func prewarmRule(window time.Duration, limitS float64, hold int, recoverWithin time.Duration, baseBuild bool) string {
	start := "that starts at or after the meaning graphs became walkable (graph-walkable's walkable_at; never where it is null)"
	if baseBuild {
		start = "(" + baseBuildNote + "; the return waits on no meaning graph)"
	}
	return fmt.Sprintf("back at the start of the first whole window of %g s from the instance's accepting connections (-accepting-at) %s, at most %s after that moment, and from which %d whole windows in all each hold: "+
		"the search family's p95 (nearest rank, every status, each 2xx answer marked degraded counted above every limit) at or under %g s and no search answer marked %s=%s with %s %s, "+
		"one answered without a warm meaning graph; a window with no search request holds nothing",
		window.Seconds(), start, recoverWithin, hold, limitS, searchDegradedField, searchDegradedMeaningPartial, searchMeaningPartialField, strings.Join(searchColdGraphCauses, " or "))
}

func untilWalkableOf(lines []requestLine, start, end time.Time, endSource string) *untilWalkable {
	var all []requestLine
	byRoute := map[string][]requestLine{}
	cold := 0
	for _, line := range lines {
		key := line.Method + " " + line.Route
		if line.At.Before(start) || !line.At.Before(end) {
			if _, ok := byRoute[key]; !ok {
				byRoute[key] = nil
			}
			continue
		}
		all = append(all, line)
		byRoute[key] = append(byRoute[key], line)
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

const noSearchAnswer = "no search answer in the window"

func latencyOf(lines []requestLine) prewarmLatency {
	l := prewarmLatency{Count: len(lines), Degraded: newDegradedByClass()}
	elapsed := make([]int64, 0, len(lines))
	for _, line := range lines {
		elapsed = append(elapsed, noteDegraded(line, l.Degraded, &l.DegradedByCause))
		if line.Status >= 500 {
			l.Count5xx++
		}
	}
	if len(elapsed) == 0 {
		l.Unmeasured = noSearchAnswer
		return l
	}
	l.P95S, l.P99S = percentileBelowEveryLimit(elapsed, 0.95), percentileBelowEveryLimit(elapsed, 0.99)
	return l
}

const degradedAboveEveryLimitMS = math.MaxInt64

func newDegradedByClass() map[string]int {
	m := make(map[string]int, len(searchClasses))
	for _, class := range searchClasses {
		m[class] = 0
	}
	return m
}

func noteDegraded(line requestLine, byClass map[string]int, byCause *map[string]int) int64 {
	class := line.degradedClass()
	if class == "" {
		return line.ElapsedMS
	}
	byClass[class]++
	if line.SearchDegraded == searchDegradedMeaningPartial && line.SearchMeaningPartial != "" {
		if *byCause == nil {
			*byCause = map[string]int{}
		}
		(*byCause)[line.SearchMeaningPartial]++
	}
	return degradedAboveEveryLimitMS
}

func percentileBelowEveryLimit(elapsed []int64, quantile float64) *float64 {
	if s, _ := requestLineP95Seconds(elapsed, quantile); s < float64(degradedAboveEveryLimitMS)/1000 {
		return &s
	}
	return nil
}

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

func prewarmWindows(lines []requestLine, ready, end time.Time, window time.Duration, limitS float64) []prewarmWindow {
	n := max(0, int(end.Sub(ready)/window))
	windows := make([]prewarmWindow, n)
	elapsed := make([][]int64, n)
	for k := range windows {
		windows[k].Start = ready.Add(time.Duration(k) * window)
		windows[k].End = windows[k].Start.Add(window)
		windows[k].Degraded = newDegradedByClass()
	}
	for _, line := range lines {
		if line.At.Before(ready) {
			continue
		}
		k := int(line.At.Sub(ready) / window)
		if k >= n {
			continue
		}
		w := &windows[k]
		elapsed[k] = append(elapsed[k], noteDegraded(line, w.Degraded, &w.DegradedByCause))
		w.Count++
		if line.Status >= 500 {
			w.Count5xx++
		}
		if line.coldGraph() {
			w.ColdGraph++
		}
	}
	for k := range windows {
		if len(elapsed[k]) == 0 {
			continue
		}
		if p95 := percentileBelowEveryLimit(elapsed[k], 0.95); p95 != nil {
			windows[k].P95S = p95
			windows[k].WithinLimit = *p95 <= limitS
		}
	}
	return windows
}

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
		return -1, "no whole window fits between the instance's accepting connections and the step's end"
	case from == len(windows):
		return -1, fmt.Sprintf("no whole window starts at or after %s, when the meaning graphs became walkable", walkableAt.UTC().Format(time.RFC3339))
	case anyHeld:
		return -1, fmt.Sprintf("the p95 came within %g s with a warm meaning graph, and each time a window within the %d of the hold went over it, had no request or answered without a warm meaning graph", limitS, hold)
	}
	return -1, fmt.Sprintf("in each of the %d windows from %s the p95 was over %g s, the family had no request or a search answered without a warm meaning graph",
		len(windows)-from, windows[from].Start.UTC().Format(time.RFC3339), limitS)
}
