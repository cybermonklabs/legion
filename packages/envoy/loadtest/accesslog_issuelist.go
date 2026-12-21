package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The issue list's report (dispatch://INFRA-7548, c-limits), which loadgen accesslog gives for a
// route mix that names the issue list's forms (routes-INFRA-7548.txt) and under -issue-list: the
// issue list's routes, the list of one priority, the /api/v2 issue list's new filters, each size
// class of GET /api/v1/issues with the run's share of its requests beside production's, each form
// of the mix, the most connections the streamed listings held at one time, and the stack's Postgres
// cores. Each row has the figures of a route's row (reportRoute: each line judged to first_byte_ms
// where it carries one, else to elapsed_ms, and a line with aborted=true a 5xx), and beside them
// the percentiles of its lines' first_byte_ms, elapsed_ms and db_ms. Under -v2-forms, for a mix of
// /api/v2 forms alone (routes-INFRA-7548-v2-tenfold.txt, c-v2-tenfold), the report holds the /api/v2
// routes, the filters and the forms, and judges each form on the read limits (keepV2Forms), over the
// whole window and over its last 5 minutes alone, beside it (withLastSpan); with a summary.json, what
// each form's pager did over the window, failing a form that reached no last page (withPagers); and
// with -visibility the all-visible share of issues after the start state's updates and at the
// window's start and end (withVisibility), judging the visibility recovery of issues as a verdict of
// its own (recovery).

// The issue list's routes as the report keys them (accessLine.routeKey), and the row of the list
// of one priority, GET /api/v1/issues?advances=<id>, which the spec names a route of its own.
const (
	issueListV1Route      = "GET /api/v1/issues"
	issueListV2Route      = "GET /api/v2/issues"
	issueListProjectRoute = "GET /api/v2/projects/{key}/issues"
	issueListOnePriority  = "GET /api/v1/issues?advances={id}"
)

// issueListRoutes are the issue list's routes, in the report's order.
var issueListRoutes = []string{issueListV1Route, issueListV2Route, issueListProjectRoute}

// issueListPatterns are those routes' patterns, each route less its method, which a template of
// the mix is matched against (dispatchRoute).
var issueListPatterns = func() []string {
	patterns := make([]string, len(issueListRoutes))
	for i, route := range issueListRoutes {
		_, patterns[i], _ = strings.Cut(route, " ")
	}
	return patterns
}()

// issueListFilters are the /api/v2 issue list's new filters, each a row over its lines of both
// /api/v2 routes, named as filterRow names it.
var issueListFilters = []string{"ancestor", "changed_after", "key"}

// filterRow is the name of the row of a filter of issueListFilters.
func filterRow(filter string) string { return filter + "=" }

// queryHoleKeys are the issue list's placeholders that stand for a run of a query's pairs rather
// than for one value: {il_keys_100} is written as the corpus's 100 key= pairs (issueListValues),
// so a template that holds it carries the key filter.
var queryHoleKeys = map[string]string{"{il_keys_100}": "key"}

// The advances values that name no priority (api's parseAdvancesFilter).
const (
	advancesNoneValue = "none"
	advancesAnyValue  = "any"
)

// dispatchSharedPool is how many connections Dispatch's shared pool holds, the pool every request
// reads through and a streamed listing holds one connection of while it streams (store's
// sharedPoolSize, internal/dispatch/store/pool.go): the budget the most streams held at one time
// are reported beside.
const dispatchSharedPool = 64

// unmeasured is the failure of a row the log holds no line of: a row with nothing to judge fails,
// and is never a pass.
const unmeasured = "unmeasured: the log holds no line of it"

// answerClass is one size class of GET /api/v1/issues's answers by the line's bytes (the wire
// bytes, after gzip), in bytes of 1,000: the answers of at least the previous class's below and
// fewer than its own, the last class having no bound. share is production's share of the route's
// requests in the class over the 24 hours from 2026-12-02T02:00Z (the spec's Problem, "The shares
// of answer sizes"), in hundredths of a percent, so that a run's share is held to it in integers.
// Production's shares were read over every line of the route, its ?advances= lines among them,
// since its log then could not tell them apart (the plan's "The rates of the load"). So a line
// that no form of the mix names, as each of production's is, enters its class whatever its
// advances_form; and of a run's lines, those of the web app's priority page (listForm.priorityPage),
// which the mix drives beside the classes' forms, enter no class, so the classes hold the forms
// the mix sets at production's shares.
type answerClass struct {
	name  string
	below int64
	share int64
}

// answerClasses are the size classes, smallest first.
var answerClasses = []answerClass{
	{"below 2 KB", 2_000, 2960},
	{"2 KB to 100 KB", 100_000, 4510},
	{"100 KB to 1 MB", 1_000_000, 2220},
	{"1 MB to 5 MB", 5_000_000, 120},
	{"5 MB or more", 0, 190},
}

// classOf is the index in answerClasses of an answer of n bytes.
func classOf(n int64) int {
	for i, c := range answerClasses[:len(answerClasses)-1] {
		if n < c.below {
			return i
		}
	}
	return len(answerClasses) - 1
}

// tolerance is how far a run's share of the class may lie from production's, in hundredths of a
// percent: the smaller of 1 point and a fifth of production's share (the architect's answer,
// dispatch://INFRA-7548/comment/bdf55183-dc98-4b22-b294-d225376e18a9), so ±1 point for the three
// large classes, ±0.24 for 1.2% and ±0.38 for 1.9%.
func (c answerClass) tolerance() int64 { return min(100, c.share/5) }

// outside says whether n of total requests are a share of the route's requests off production's by
// more than the class's tolerance: |10,000·n/total - share| > tolerance, multiplied out by total,
// so that a share at the bound passes exactly. A run of no request at all is outside every class.
func (c answerClass) outside(n, total int) bool {
	if total == 0 {
		return true
	}
	off := 10_000*int64(n) - c.share*int64(total)
	if off < 0 {
		off = -off
	}
	return off > c.tolerance()*int64(total)
}

// listForm is what a request of the issue list is to the report: the route it reads, the new
// filters it carries (on an /api/v2 route alone, where they are the filters of issueListFilters),
// whether it reads the list of one priority (GET /api/v1/issues whose advances filter names one
// priority id alone), and whether it is a form of the web app's priority page, which reads the
// list of the largest priority and stands beside the size classes' forms, so its lines count in
// the list of one priority and in no size class.
type listForm struct {
	route        string
	filters      []string
	onePriority  bool
	priorityPage bool
}

// addFilter adds key to the form's filters where it is one of issueListFilters on an /api/v2
// route, once.
func (f *listForm) addFilter(key string) {
	if (f.route == issueListV2Route || f.route == issueListProjectRoute) && slices.Contains(issueListFilters, key) && !slices.Contains(f.filters, key) {
		f.filters = append(f.filters, key)
	}
}

// templateForm is the listForm of a route-mix template: the issue list's route its path reads
// (dispatchRoute over issueListPatterns; a form with no route for another path), the filters its
// query names (a placeholder of queryHoleKeys read as its key), one priority where its advances
// values name exactly one priority id and neither none nor any, as accesslog.NoteAdvancesForm
// calls a filter one, and the priority page where that id is {il_largest_priority}, as the plan's
// "The forms of the load" sets the page beside the classes' forms (a form of one priority with
// another id, ?advances={il_open_priority}&open=true, is a form of its class). In the stack's runs
// this is how the report knows a line by its form, at the base, whose lines log no query_keys and
// no advances_form, and at the head alike.
func templateForm(template string) listForm {
	pattern, ok := dispatchRoute(template, issueListPatterns)
	if !ok {
		return listForm{}
	}
	f := listForm{route: "GET " + pattern}
	_, query, _ := strings.Cut(template, "?")
	var ids []string
	keyword := false
	for _, pair := range strings.Split(query, "&") {
		key, value, _ := strings.Cut(pair, "=")
		if hole, ok := queryHoleKeys[key]; ok {
			key = hole
		}
		f.addFilter(key)
		switch {
		case key != "advances":
		case value == advancesNoneValue || value == advancesAnyValue:
			keyword = true
		case !slices.Contains(ids, value):
			ids = append(ids, value)
		}
	}
	f.onePriority = f.route == issueListV1Route && len(ids) == 1 && !keyword
	f.priorityPage = f.onePriority && ids[0] == "{"+largestPriorityHole+"}"
	return f
}

// lineForm is the listForm of a line that no form of the mix names, as each of production's lines
// is, from what the line itself logs (dispatch://INFRA-7548, "The request line"): its route, its
// query_keys and its advances_form, advances_form=one alone naming the list of one priority, so a
// line of ?advances=any or ?advances=none never enters it. Such a line is never the priority
// page's: it enters its size class whatever its advances_form (answerClass). A build that logs
// neither field reads no filter and no list of one priority. A line of another route has no route.
func lineForm(l accessLine) listForm {
	f := listForm{route: l.routeKey()}
	if !slices.Contains(issueListRoutes, f.route) {
		return listForm{}
	}
	for _, key := range strings.Split(l.QueryKeys, ",") {
		f.addFilter(key)
	}
	f.onePriority = f.route == issueListV1Route && l.AdvancesForm == accesslog.AdvancesFormOne
	return f
}

// mixNamesAForm says whether the mix holds a form of the issue list's load (a line that names an
// encoding, routeForm), which makes the report the issue list's.
func mixNamesAForm(mix *routeMix) bool {
	return mix != nil && slices.ContainsFunc(mix.Routes, func(rt route) bool { return rt.form != nil })
}

// percentiles are p50, p95 and p99 of some values by nearest rank, and how many values there were.
type percentiles struct {
	N             int
	P50, P95, P99 int64
}

// percentilesOf sorts values and reads their percentiles, each 0 for no value.
func percentilesOf(values []int64) percentiles {
	if len(values) == 0 {
		return percentiles{}
	}
	slices.Sort(values)
	return percentiles{N: len(values), P50: nearestRank(values, 50), P95: nearestRank(values, 95), P99: nearestRank(values, 99)}
}

// cell writes the percentiles as one cell of the report, "-" for no value.
func (p percentiles) cell() string {
	if p.N == 0 {
		return "-"
	}
	return fmt.Sprintf("%d / %d / %d", p.P50, p.P95, p.P99)
}

// issueListRow is one row of the issue list's report: a route, the list of one priority, a filter,
// a size class or a form, with a route's figures of its lines (routeReport) and, beside them, the
// percentiles of the first_byte_ms its lines carry, whose count is the lines judged to their first
// byte, the others being judged to their last, of their elapsed_ms and of their db_ms. Streamed
// says some line of it is a streamed answer (stream_fetches). Pager is what a form's answers did to
// its pager over the window (withPagers), nil where not known or where summary.json holds none.
type issueListRow struct {
	routeReport
	FirstByteMs     percentiles
	ElapsedMs       percentiles
	DBMs            percentiles
	Streamed        bool
	Pager           *cursorSummary
	PageCount       int
	LastOffset      int64
	FirstOffset     bool
	EndOffset       bool
	FirstQuarterMs  percentiles
	LastQuarterMs   percentiles
	OffsetsRead     int
	RequiredOffsets int
}

// issueListRowOf is the row named name of its lines, offered what the generator offered it (-1
// when not known).
func issueListRowOf(name string, lines []accessLine, offered int) issueListRow {
	r := issueListRow{routeReport: reportRoute(name, lines, offered)}
	var firstByte []int64
	elapsed := make([]int64, len(lines))
	db := make([]int64, len(lines))
	for i, l := range lines {
		if l.FirstByte {
			firstByte = append(firstByte, l.FirstByteMs)
		}
		elapsed[i], db[i] = l.ElapsedMs, l.DBMs
		r.Streamed = r.Streamed || l.Streamed
	}
	r.FirstByteMs, r.ElapsedMs, r.DBMs = percentilesOf(firstByte), percentilesOf(elapsed), percentilesOf(db)
	return r
}

// streamHolds is what the streamed answers held of the shared pool: how many lines carry a hold,
// the most holds open at one time, each line's hold being its own interval (the request's start,
// which is the line's time less elapsed_ms, plus stream_hold_start_ms, for stream_hold_ms; never
// the line's end, which the last flush and a gzip trailer written after the release move), and the
// longest stream_hold_ms.
type streamHolds struct {
	Lines     int
	Most      int
	LongestMs int64
}

// streamHoldsOf reads the holds of the lines. A hold that ends at the moment another begins is not
// open beside it: the connection it gave back is the one the next can take.
func streamHoldsOf(lines []accessLine) streamHolds {
	type hold struct{ from, to time.Time }
	var holds []hold
	var s streamHolds
	for _, l := range lines {
		if !l.Held {
			continue
		}
		from := l.At.Add(time.Duration(l.StreamHoldStartMs-l.ElapsedMs) * time.Millisecond)
		holds = append(holds, hold{from, from.Add(time.Duration(l.StreamHoldMs) * time.Millisecond)})
		s.LongestMs = max(s.LongestMs, l.StreamHoldMs)
	}
	s.Lines = len(holds)
	slices.SortFunc(holds, func(a, b hold) int { return a.from.Compare(b.from) })
	var open []time.Time
	for _, h := range holds {
		open = slices.DeleteFunc(open, func(end time.Time) bool { return !end.After(h.from) })
		open = append(open, h.to)
		s.Most = max(s.Most, len(open))
	}
	return s
}

// postgresProcess is the name samples.json gives Postgres's CPU ticks (sampler, sample.CPUTicks):
// the postmaster's and its reaped children's.
const postgresProcess = "postgres"

// postgresCores is the stack's Postgres CPU over the window, in CPU-seconds a second, from the
// in-window samples of samples.json that carry Postgres's ticks: their mean from the first sample
// to the last, and the highest mean over a whole minute of the window, the minutes counted from
// the first sample, each read by the ticks interpolated at its two ends (cpuSecondsBetween).
// summary.json's resources hold the window's mean and a 5-second peak alone, and one 5-second
// sample's spike would make that peak; a minute's mean moves with a sustained load.
type postgresCores struct {
	Samples       int
	Mean          float64
	Minutes       int
	HighestMinute float64
}

// postgresCoresOf reads Postgres's cores from a step's samples.
func postgresCoresOf(ss []sample) (postgresCores, error) {
	var win []sample
	for _, s := range ss {
		if _, ok := s.CPUTicks[postgresProcess]; ok && s.InWindow {
			win = append(win, s)
		}
	}
	slices.SortFunc(win, func(a, b sample) int { return a.At.Compare(b.At) })
	if len(win) < 2 {
		return postgresCores{}, fmt.Errorf("samples.json holds %d in-window samples of Postgres's CPU ticks, and its cores need two", len(win))
	}
	first, last := win[0].At, win[len(win)-1].At
	span := last.Sub(first)
	cpuS, ok := cpuSecondsBetween(win, postgresProcess, first, last)
	if !ok || span <= 0 {
		return postgresCores{}, fmt.Errorf("samples.json's %d in-window samples of Postgres's CPU ticks span no time", len(win))
	}
	c := postgresCores{Samples: len(win), Mean: cpuS / span.Seconds(), Minutes: int(span / time.Minute)}
	for m := range c.Minutes {
		from := first.Add(time.Duration(m) * time.Minute)
		if s, ok := cpuSecondsBetween(win, postgresProcess, from, from.Add(time.Minute)); ok {
			c.HighestMinute = max(c.HighestMinute, s/time.Minute.Seconds())
		}
	}
	return c, nil
}

// readSamples reads a step's samples.json (buildSummary writes it).
func readSamples(path string) ([]sample, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ss []sample
	if err := json.Unmarshal(b, &ss); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return ss, nil
}

// issueListReport is the issue list's report of a log. ClassLines counts the lines of
// GET /api/v1/issues in each size class (answerClasses), and Requests the lines of every class, the
// route's lines less those of the priority page's forms (answerClass). Routes are the issue list's
// routes with the list of one priority after GET /api/v1/issues, then the filters; Classes the size
// classes; Forms the mix's forms in its order. Cores is nil when not known, and CoresWhy then says
// why. V2Forms says the report is of a mix of /api/v2 forms alone (keepV2Forms), which holds no
// size class and judges each form on the read limits. Last is the /api/v2 forms' report of the
// window's last lastSpan alone, from LastFrom to LastTo (withLastSpan), which the verdict judges
// and writes beside the whole window's; nil in every other report. Visibility is the all-visible
// share of issues right after the start state's updates, at the window's start and at its end
// (withVisibility), which the report gives; nil where no readings were given. StartSkipped says
// the first reading is where the start state skipped its updates (visibilitySkipped), whose
// recovery is not judged and which the head's run refuses (refuseVisibility). PagersKnown says
// each form's Pager was read from a summary.json (withPagers), which the /api/v2 forms' report then
// gives and judges.
type issueListReport struct {
	Requests     int
	ClassLines   []int
	Routes       []issueListRow
	Classes      []issueListRow
	Forms        []issueListRow
	Values       []issueListRow
	Holds        streamHolds
	Cores        *postgresCores
	CoresWhy     string
	V2Forms      bool
	Last         *issueListReport
	LastFrom     time.Time
	LastTo       time.Time
	Visibility   []visibilityReading
	StartSkipped bool
	PagersKnown  bool
	// ValuesRead is set on a last span's report (withLastSpan): its value sets are readings, not
	// judged, since a value set takes a share of its form's requests (one in eight for each added
	// priority set, about 37 in a ten-times run's last 5 minutes), so its p95 there rests on its
	// slowest two or three.
	ValuesRead bool
}

// issueListReportOf is the report of the lines of the issue list's routes, by the mix's forms where
// mix is given and by the lines' own fields otherwise (production's lines carry no form's
// User-Agent). A line whose User-Agent is loadgen-issue-list/<form> for a form of the mix is that
// form's, and its filters, its list of one priority and whether it is the priority page's are its
// template's (templateForm), at the base and at the head alike; every other line's are its own
// (lineForm). A line of GET /api/v1/issues enters the size class of its bytes unless it is the
// priority page's (answerClass).
//
// What the generator offered (offered, summary.json's counts by mix line) adds up on each row its
// lines read: a route, a filter, the list of one priority and a form take the offers of every mix
// line that is theirs, and a size class takes each form's offer spread over the classes of that
// form's lines in proportion, since a request's class is known only from its answer. With no mix or
// no summary no offer is known (-1). A mix line that reads no route of the issue list, and two
// forms of one name, which carry one User-Agent, are refused.
func issueListReportOf(lines []accessLine, mix *routeMix, offered map[string]int) (issueListReport, error) {
	forms := map[string]listForm{}
	var formOrder []string
	var valueOrder []string
	valueOffers := map[string]int{}
	offers, formOffers := map[string]float64{}, map[string]float64{}
	if mix != nil {
		for _, rt := range mix.Routes {
			f := templateForm(rt.Template)
			if f.route == "" {
				return issueListReport{}, fmt.Errorf("route mix %s: %s reads no route of the issue list, which the issue list's report alone judges: judge it with a mix of its own", mix.Source, rt.Name)
			}
			o := float64(offered[rt.Name])
			offers[f.route] += o
			if f.onePriority {
				offers[issueListOnePriority] += o
			}
			for _, filter := range f.filters {
				offers[filterRow(filter)] += o
			}
			if rt.form == nil {
				continue
			}
			if _, ok := forms[rt.Caller]; ok {
				return issueListReport{}, fmt.Errorf("route mix %s: two forms are named %s, whose requests carry one User-Agent and cannot be told apart in the log", mix.Source, rt.Caller)
			}
			forms[rt.Caller] = f
			formOrder = append(formOrder, rt.Caller)
			formOffers[rt.Caller] += o
			if rt.cycle != nil {
				for _, request := range rt.cycle.routes {
					name := rt.Caller + "/" + request.value
					valueOrder = append(valueOrder, name)
					valueOffers[name] = offered[rt.Name+"/"+request.value]
				}
			}
		}
	}
	byRow, byForm := map[string][]accessLine{}, map[string][]accessLine{}
	byValue := map[string][]accessLine{}
	byClass := make([][]accessLine, len(answerClasses))
	formClasses := map[string][]int{}
	for _, l := range lines {
		f := lineForm(l)
		if f.route == "" {
			continue
		}
		name, tagged := strings.CutPrefix(l.UserAgent, issueListUserAgent)
		parts := strings.Split(name, "/")
		name = parts[0]
		mf, isForm := forms[name]
		isForm = isForm && tagged
		if isForm {
			f.filters, f.onePriority, f.priorityPage = mf.filters, mf.onePriority, mf.priorityPage
			byForm[name] = append(byForm[name], l)
			if len(parts) >= 2 {
				valueName := name + "/" + parts[1]
				if slices.Contains(valueOrder, valueName) {
					if len(parts) == 5 {
						l.PageOffset, _ = strconv.ParseInt(parts[2], 10, 64)
						l.PageTotal, _ = strconv.ParseInt(parts[3], 10, 64)
						l.PageLimit, _ = strconv.ParseInt(parts[4], 10, 64)
						l.PageKnown = l.PageLimit > 0
					}
					byValue[valueName] = append(byValue[valueName], l)
				}
			}
		}
		byRow[f.route] = append(byRow[f.route], l)
		for _, filter := range f.filters {
			byRow[filterRow(filter)] = append(byRow[filterRow(filter)], l)
		}
		if f.route != issueListV1Route {
			continue
		}
		if f.onePriority {
			byRow[issueListOnePriority] = append(byRow[issueListOnePriority], l)
		}
		if f.priorityPage {
			continue
		}
		k := classOf(l.Bytes)
		byClass[k] = append(byClass[k], l)
		if isForm {
			if formClasses[name] == nil {
				formClasses[name] = make([]int, len(answerClasses))
			}
			formClasses[name][k]++
		}
	}
	classOffers := make([]float64, len(answerClasses))
	for name, counts := range formClasses {
		for k, n := range counts {
			classOffers[k] += formOffers[name] * float64(n) / float64(len(byForm[name]))
		}
	}
	known := mix != nil && offered != nil
	offer := func(n float64) int {
		if !known {
			return -1
		}
		return int(math.Round(n))
	}
	rep := issueListReport{ClassLines: make([]int, len(answerClasses)), Holds: streamHoldsOf(lines)}
	names := []string{issueListV1Route, issueListOnePriority, issueListV2Route, issueListProjectRoute}
	for _, filter := range issueListFilters {
		names = append(names, filterRow(filter))
	}
	for _, name := range names {
		rep.Routes = append(rep.Routes, issueListRowOf(name, byRow[name], offer(offers[name])))
	}
	for k, c := range answerClasses {
		rep.ClassLines[k] = len(byClass[k])
		rep.Requests += len(byClass[k])
		rep.Classes = append(rep.Classes, issueListRowOf(c.name, byClass[k], offer(classOffers[k])))
	}
	for _, name := range formOrder {
		rep.Forms = append(rep.Forms, issueListRowOf(name, byForm[name], offer(formOffers[name])))
	}
	for _, name := range valueOrder {
		row := issueListRowOf(name, byValue[name], offer(float64(valueOffers[name])))
		row.LastOffset = -1
		var first, last []int64
		offsets := map[int64]bool{}
		for _, line := range byValue[name] {
			if !line.PageKnown || line.Status != 200 || line.fault() {
				continue
			}
			row.PageCount++
			row.LastOffset = max(row.LastOffset, line.PageOffset)
			row.FirstOffset = row.FirstOffset || line.PageOffset == 0
			offsets[line.PageOffset] = true
			if line.PageTotal >= 0 {
				row.RequiredOffsets = max(row.RequiredOffsets, int(max(int64(1), (line.PageTotal+line.PageLimit-1)/line.PageLimit)))
			}
			end := max(int64(0), (line.PageTotal-1)/line.PageLimit*line.PageLimit)
			row.EndOffset = row.EndOffset || line.PageTotal >= 0 && line.PageOffset == end
			if line.PageTotal >= 0 {
				if line.PageOffset*4 <= end {
					first = append(first, line.judgedMs())
				}
				if line.PageOffset*4 >= end*3 {
					last = append(last, line.judgedMs())
				}
			}
		}
		row.FirstQuarterMs, row.LastQuarterMs = percentilesOf(first), percentilesOf(last)
		row.OffsetsRead = len(offsets)
		rep.Values = append(rep.Values, row)
	}
	return rep, nil
}

// coresFrom sets the report's Postgres cores from a step's samples, or why they are not known:
// given says whether -samples named a samples.json.
func (rep *issueListReport) coresFrom(ss []sample, given bool) {
	if !given {
		rep.CoresWhy = "no samples.json was given"
		return
	}
	c, err := postgresCoresOf(ss)
	if err != nil {
		rep.CoresWhy = err.Error()
		return
	}
	rep.Cores = &c
}

// sharesOutside names each size class whose share of GET /api/v1/issues's requests is off
// production's by more than its tolerance.
func (rep *issueListReport) sharesOutside() []string {
	var out []string
	for k, c := range answerClasses {
		if c.outside(rep.ClassLines[k], rep.Requests) {
			out = append(out, c.name)
		}
	}
	return out
}

// keepV2Forms makes the report the /api/v2 forms' (loadgen accesslog -v2-forms, c-v2-tenfold's run
// of routes-INFRA-7548-v2-tenfold.txt): the rows of the two /api/v2 routes and of the filters, and
// each form of the mix, which judgeRows then judges on the read limits as it judges a route, since
// R7 holds each form to them. It leaves out GET /api/v1/issues, the list of one priority and the
// size classes, which no line of such a mix reads, and refuses a mix that names no form and one
// with a line of GET /api/v1/issues, whose rows it would leave out.
func (rep *issueListReport) keepV2Forms(mix *routeMix) error {
	if !mixNamesAForm(mix) {
		return errors.New("-v2-forms judges each form of a -mix of the /api/v2 issue list's forms (routes-INFRA-7548-v2-tenfold.txt), and no -mix names a form")
	}
	for _, rt := range mix.Routes {
		if templateForm(rt.Template).route == issueListV1Route {
			return fmt.Errorf("route mix %s: %s reads %s, whose size classes and list of one priority -v2-forms leaves out: judge the mix without -v2-forms", mix.Source, rt.Name, issueListV1Route)
		}
	}
	rep.Routes = slices.DeleteFunc(rep.Routes, func(r issueListRow) bool {
		return r.Route == issueListV1Route || r.Route == issueListOnePriority
	})
	rep.Classes = nil
	rep.V2Forms = true
	return nil
}

// lastSpan is the end of the window that the /api/v2 forms' report judges alone beside the whole
// window: c-v2-tenfold holds each form to the read limits over its last 5 minutes too, when the
// window's writes have dirtied the pages of issues, and an average over the whole window would
// hide a form that slows as they do.
const lastSpan = 5 * time.Minute

// withLastSpan sets the /api/v2 forms' report's Last (keepV2Forms has made it theirs): the same
// report of the lines whose time is in the window's last lastSpan, from end less lastSpan to end,
// both included, as -from and -to bound the window by the lines' times. end is the window's end
// (-to), or the latest line's time where none is given. summary.json counts what the generator
// offered over the whole window alone, so no row of the span has an offer known (-1), and none is
// judged on it; every other limit is the whole window's, and a row with no line in the span is
// unmeasured there, but for the value sets, which are readings in the span (ValuesRead).
func (rep *issueListReport) withLastSpan(lines []accessLine, mix *routeMix, end time.Time) error {
	if end.IsZero() {
		for _, l := range lines {
			if l.At.After(end) {
				end = l.At
			}
		}
	}
	from := end.Add(-lastSpan)
	var span []accessLine
	for _, l := range lines {
		if !l.At.Before(from) {
			span = append(span, l)
		}
	}
	last, err := issueListReportOf(span, mix, nil)
	if err != nil {
		return err
	}
	if err := last.keepV2Forms(mix); err != nil {
		return err
	}
	last.ValuesRead = true
	rep.Last, rep.LastFrom, rep.LastTo = &last, from, end
	return nil
}

// lastSpanWords names the report's last span and its bounds, as its verdict and its tables say it.
func (rep *issueListReport) lastSpanWords() string {
	return fmt.Sprintf("the window's last %g minutes, %s to %s", lastSpan.Minutes(), rep.LastFrom.UTC().Format(time.RFC3339Nano), rep.LastTo.UTC().Format(time.RFC3339Nano))
}

// visibilityReading is one reading of the all-visible share of issues that job/issue-list-run.sh's
// v2_visibility_reading takes for c-v2-tenfold, just after an analyze of issues: the moment (one of
// visibilityMoments), the time, relpages and relallvisible of issues in pg_class, and its
// autovacuum_count in pg_stat_user_tables.
type visibilityReading struct {
	Reading         string    `json:"reading"`
	At              time.Time `json:"at"`
	RelPages        int64     `json:"relpages"`
	RelAllVisible   int64     `json:"relallvisible"`
	AutovacuumCount int64     `json:"autovacuum_count"`
}

// visibilityMoments are the moments whose readings the report gives, in its order: right after the
// start state's updates of issues, before the warm-up and before any autovacuum
// (job/issue-list-run.sh's v2-start-state mode), then the window's start and its end.
var visibilityMoments = []string{"after the updates", "window start", "window end"}

// visibilitySkipped is the first reading's moment where job/issue-list-run.sh's
// ISSUE_LIST_V2_START_STATE=skip skipped the start state's updates on the base side: taken where
// they would have been made, after the step's reset and before its probe and warm-up, in the place
// of the reading after the updates. No update dirtied the pages of issues then, so no recovery from
// it is judged, and the head's run, which judges that recovery, refuses it (refuseVisibility).
const visibilitySkipped = "start state skipped"

// The visibility recovery of issues that c-v2-tenfold holds its start state to: at the reading
// after the updates at least recoveryStartNotVisiblePercent percent of its heap pages are not
// all-visible, from that reading to the window's start at least recoveryAutovacuums autovacuums of
// issues complete, and at the window's start at least recoveryAllVisiblePercent percent of its
// heap pages are all-visible.
const (
	recoveryStartNotVisiblePercent = 50
	recoveryAutovacuums            = 1
	recoveryAllVisiblePercent      = 90
)

// visibilityStartLate is the latest after the window's start (-from) that the reading "window
// start" may be taken: job/issue-list-run.sh's v2_visibility_every_s, the reader's wait before it
// asks again for an analyze of issues that an autovacuum holds. The reader wakes at -from and reads
// one analyze later, so a reading past it waited for an autovacuum, which may have ended in the
// window and would count as one before it.
const visibilityStartLate = 2 * time.Second

// withPagers sets on each form of the /api/v2 forms' report what its line's answers did to its
// pager over the whole window (pagers, by the mix's route names: summaryOffered), nil for a form
// whose line summary.json holds no cursor of, and makes the pagers known: the report then gives
// each beside its form and judges it (judgePagers).
func (rep *issueListReport) withPagers(mix *routeMix, pagers map[string]*cursorSummary) {
	byForm := make(map[string]*cursorSummary, len(mix.Routes))
	for _, rt := range mix.Routes {
		if rt.form != nil {
			byForm[rt.Caller] = pagers[rt.Name]
			if rt.cycle != nil {
				for _, request := range rt.cycle.routes {
					byForm[rt.Caller+"/"+request.value] = pagers[rt.Name+"/"+request.value]
				}
			}
		}
	}
	for i := range rep.Forms {
		rep.Forms[i].Pager = byForm[rep.Forms[i].Route]
	}
	for i := range rep.Values {
		rep.Values[i].Pager = byForm[rep.Values[i].Route]
	}
	rep.PagersKnown = true
}

// judgePagers fails each form whose pager reached no last page in the window, its line holding no
// cursor or no last page, adding the failure to the form's row, and answers their names in the
// mix's order. summary.json counts the whole window alone, so no span of it is judged, and a
// pager's faults are not judged: the 5xx limit judges those.
func (rep *issueListReport) judgePagers() []string {
	var unpaged []string
	for i := range rep.Forms {
		r := &rep.Forms[i]
		switch {
		case r.Pager == nil:
			r.Failures = append(r.Failures, "its pager reached no last page in the window: summary.json holds no cursor of it")
		case r.Pager.LastPages == 0:
			r.Failures = append(r.Failures, fmt.Sprintf("its pager reached no last page in the window: %d pages and 0 last pages", r.Pager.Pages))
		default:
			continue
		}
		unpaged = append(unpaged, r.Route)
	}
	for i := range rep.Values {
		r := &rep.Values[i]
		own := strings.HasSuffix(r.Route, "/0") || strings.HasSuffix(r.Route, "/id")
		switch {
		case own && (r.RequiredOffsets == 0 || r.OffsetsRead < r.RequiredOffsets):
			r.Failures = append(r.Failures, "the original value did not read every ordered page in the window")
		case r.Pager == nil || r.Pager.LastPages == 0:
			r.Failures = append(r.Failures, "its value pager reached no last page in the window")
		case !r.FirstOffset || !r.EndOffset:
			r.Failures = append(r.Failures, "its value pages did not span first through last offset in the window")
		case r.FirstQuarterMs.N == 0 || r.LastQuarterMs.N == 0:
			r.Failures = append(r.Failures, "its first or last quarter of offsets was unmeasured")
		default:
			continue
		}
		if own {
			r.Failures = append(r.Failures, "the original value did not complete its ordered pass")
		}
		unpaged = append(unpaged, r.Route)
	}
	return unpaged
}

// withVisibility sets the report's Visibility from the readings of the file at path, one JSON line
// a reading, which must be one at each of visibilityMoments, or at visibilitySkipped in the place of
// the first, which sets StartSkipped, and none at another moment.
func (rep *issueListReport) withVisibility(path string) error {
	readings, err := jsonLines[visibilityReading](path)
	if err != nil {
		return err
	}
	at := map[string]visibilityReading{}
	for _, r := range readings {
		if !slices.Contains(visibilityMoments, r.Reading) && r.Reading != visibilitySkipped {
			return fmt.Errorf("%s: a reading %q, which is none of %q nor %q", path, r.Reading, visibilityMoments, visibilitySkipped)
		}
		at[r.Reading] = r
	}
	moments := visibilityMoments
	if _, skipped := at[visibilitySkipped]; skipped {
		if _, updated := at[visibilityMoments[0]]; updated {
			return fmt.Errorf("%s: a reading %q beside %q: the start state either made its updates or skipped them", path, visibilitySkipped, visibilityMoments[0])
		}
		moments = append([]string{visibilitySkipped}, visibilityMoments[1:]...)
		rep.StartSkipped = true
	}
	for _, m := range moments {
		r, ok := at[m]
		if !ok {
			return fmt.Errorf("%s: no reading %q", path, m)
		}
		rep.Visibility = append(rep.Visibility, r)
	}
	return nil
}

// allVisibleShare is the share of the heap pages of issues that the reading r holds all-visible, as
// a cell of the report, "-" for a reading of no page.
func allVisibleShare(r visibilityReading) string {
	if r.RelPages <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f%%", 100*float64(r.RelAllVisible)/float64(r.RelPages))
}

// writeVisibility writes the all-visible share of issues at each reading, and the autovacuum runs
// on issues from the first reading to the window's start and in the window.
func (rep *issueListReport) writeVisibility(md *markdown) {
	md.line("\n## The all-visible share of issues\n")
	first, where := "the reading after the updates", "after the updates"
	if rep.StartSkipped {
		first, where = "the reading where the start state was skipped", "where the start state was skipped"
		md.line("The start state's updates of `issues` were skipped (ISSUE_LIST_V2_START_STATE=skip), so the first reading is where they would have been made, after the step's reset and before its probe and warm-up. At it, at the window's start and at its end, the share of the heap pages of `issues` that the visibility map holds all-visible (`relallvisible` over `relpages` of `pg_class`, each read just after an analyze of `issues`), and the autovacuum runs on `issues` from the first reading to the window's start and in the window (`autovacuum_count` of `pg_stat_user_tables`).\n")
	} else {
		md.line("Right after the start state's updates of `issues` and before any autovacuum, at the window's start and at its end, the share of the heap pages of `issues` that the visibility map holds all-visible (`relallvisible` over `relpages` of `pg_class`, each read just after an analyze of `issues`), and the autovacuum runs on `issues` from the first reading to the window's start and in the window (`autovacuum_count` of `pg_stat_user_tables`).\n")
	}
	md.header("reading", "at", "all-visible pages", "heap pages", "share")
	for _, r := range rep.Visibility {
		md.row(r.Reading, r.At.UTC().Format(time.RFC3339Nano), strconv.FormatInt(r.RelAllVisible, 10), strconv.FormatInt(r.RelPages, 10), allVisibleShare(r))
	}
	updated, start, end := rep.Visibility[0], rep.Visibility[1], rep.Visibility[2]
	md.line("\nAutovacuum runs on `issues` from %s to the window's start: %d (its autovacuum_count %d %s and %d at the window's start).",
		first, start.AutovacuumCount-updated.AutovacuumCount, updated.AutovacuumCount, where, start.AutovacuumCount)
	md.line("Autovacuum runs on `issues` in the window: %d (its autovacuum_count %d at the window's start and %d at its end).",
		end.AutovacuumCount-start.AutovacuumCount, start.AutovacuumCount, end.AutovacuumCount)
}

// notAllVisibleShare is the share of the heap pages of issues that the reading r holds not
// all-visible, as the verdict gives it, "-" for a reading of no page.
func notAllVisibleShare(r visibilityReading) string {
	if r.RelPages <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f%%", 100*float64(r.RelPages-r.RelAllVisible)/float64(r.RelPages))
}

// refuseVisibility answers why the readings withVisibility set cannot be judged, nil where they
// can: no window's start (from, -from) to hold the reading "window start" to, that reading taken
// more than visibilityStartLate after from, or at the head (head) a start state whose updates were
// skipped, since the head's run judges the recovery from them.
func (rep *issueListReport) refuseVisibility(from time.Time, head bool) error {
	if from.IsZero() {
		return fmt.Errorf("no window's start (-from) to hold the reading %q to", visibilityMoments[1])
	}
	start := rep.Visibility[1]
	if late := start.At.Sub(from); late > visibilityStartLate {
		return fmt.Errorf("the reading %q was taken at %s, %s after the window's start %s (-from), past %s, the reader's wait before it asks again for an analyze of issues that an autovacuum holds: it reads no state of the window's start",
			start.Reading, start.At.UTC().Format(time.RFC3339Nano), late, from.UTC().Format(time.RFC3339Nano), visibilityStartLate)
	}
	if head && rep.StartSkipped {
		return fmt.Errorf("the start state's updates were skipped (the reading %q), and the head's run judges the recovery from them: run the head without ISSUE_LIST_V2_START_STATE=skip", visibilitySkipped)
	}
	return nil
}

// recovery judges the visibility recovery of issues on the readings after the updates and at the
// window's start (Visibility's first two) against recoveryStartNotVisiblePercent,
// recoveryAutovacuums and recoveryAllVisiblePercent, and answers whether it holds and the words that
// give both readings beside their bounds. A reading of no heap page holds no share, and fails.
func (rep *issueListReport) recovery() (bool, string) {
	updated, start := rep.Visibility[0], rep.Visibility[1]
	dirtied := updated.RelPages > 0 && 100*(updated.RelPages-updated.RelAllVisible) >= recoveryStartNotVisiblePercent*updated.RelPages
	runs := start.AutovacuumCount - updated.AutovacuumCount
	ran := runs >= recoveryAutovacuums
	visible := start.RelPages > 0 && 100*start.RelAllVisible >= recoveryAllVisiblePercent*start.RelPages
	bound := func(holds bool) string {
		if holds {
			return "at least"
		}
		return "under"
	}
	return dirtied && ran && visible, fmt.Sprintf("the share of the heap pages of issues not all-visible after the updates: %s (%d of %d), %s %d%%; autovacuum runs of issues from the reading after the updates to the window's start: %d (its autovacuum_count %d and then %d), %s %d; the share of its heap pages all-visible at the window's start: %s (%d of %d), %s %d%%",
		notAllVisibleShare(updated), updated.RelPages-updated.RelAllVisible, updated.RelPages, bound(dirtied), recoveryStartNotVisiblePercent,
		runs, updated.AutovacuumCount, start.AutovacuumCount, bound(ran), recoveryAutovacuums,
		allVisibleShare(start), start.RelAllVisible, start.RelPages, bound(visible), recoveryAllVisiblePercent)
}

// judgeRows sets each row's failures and answers how many rows failed. A route, the list of one
// priority, a filter and a size class are judged on the read limits (routeReport.judge), each line
// to its first_byte_ms where it carries one, so a class of streamed answers is judged to its first
// byte as its route is: the route's line is mostly small answers, so only a class's own line shows
// that the large answers, the streamed unpaged listing among them, meet the limits. A form is
// reported and fails only when unmeasured, but in the /api/v2 forms' report (V2Forms), which
// judges each form on the read limits as a route is; at the head, a form whose answers streamed
// fails on a 499, since no client of the run closes a request. A row with no line is unmeasured.
// A value set is judged too, but in a last span's report (ValuesRead), where it is a reading.
func (rep *issueListReport) judgeRows(head bool) int {
	failed := 0
	for _, rows := range [][]issueListRow{rep.Routes, rep.Classes} {
		for i := range rows {
			rows[i].judge()
		}
	}
	for i := range rep.Forms {
		r := &rep.Forms[i]
		r.Failures = nil
		if rep.V2Forms {
			r.judge()
		}
		if head && r.Streamed && r.Left > 0 {
			r.Failures = append(r.Failures, fmt.Sprintf("%d answers of a streamed form were 499 at the head, where no client of the run closes a request", r.Left))
		}
	}
	for i := range rep.Values {
		rep.Values[i].Failures = nil
		if rep.V2Forms && !rep.ValuesRead {
			rep.Values[i].judge()
		}
	}
	for _, rows := range rep.judgedRows() {
		for i := range rows {
			if rows[i].Completed == 0 {
				rows[i].Failures = []string{unmeasured}
			}
			if len(rows[i].Failures) > 0 {
				failed++
			}
		}
	}
	return failed
}

// judgedRows are the rows judgeRows judges: every row but a last span's value sets (ValuesRead).
func (rep *issueListReport) judgedRows() [][]issueListRow {
	if rep.ValuesRead {
		return [][]issueListRow{rep.Routes, rep.Classes, rep.Forms}
	}
	return [][]issueListRow{rep.Routes, rep.Classes, rep.Forms, rep.Values}
}

// rows counts the rows judgeRows judges.
func (rep *issueListReport) rows() int {
	n := 0
	for _, rows := range rep.judgedRows() {
		n += len(rows)
	}
	return n
}

// writeShares writes the table of the run's shares of the size classes' requests of
// GET /api/v1/issues in each size class, each beside production's share and its tolerance.
func (rep *issueListReport) writeShares(md *markdown) {
	md.line("## The size classes of GET /api/v1/issues\n")
	md.line("Each of the run's %d lines of `GET /api/v1/issues` in the size classes is in the class of its answer's `bytes` (in bytes of 1,000), beside production's share of the route's requests in the 24 hours from 2026-12-02T02:00Z. The classes hold every line of the route but those of the web app's priority page's forms (`?advances={il_largest_priority}`), which the mix drives beside them; a line of no form, as each of production's is, is in its class whatever its `advances_form`, since production's shares were read over every line of the route. A share is within production's when it is off it by at most the smaller of 1 point and a fifth of production's share.\n", rep.Requests)
	md.header("class", "requests", "share", "production's", "tolerance", "within")
	for k, c := range answerClasses {
		share := "-"
		if rep.Requests > 0 {
			share = fmt.Sprintf("%.2f%%", 100*float64(rep.ClassLines[k])/float64(rep.Requests))
		}
		within := "yes"
		if c.outside(rep.ClassLines[k], rep.Requests) {
			within = "NO"
		}
		md.row(c.name, strconv.Itoa(rep.ClassLines[k]), share, fmt.Sprintf("%.1f%%", float64(c.share)/100), fmt.Sprintf("±%.2f", float64(c.tolerance())/100), within)
	}
}

// writeIssueListRows writes one table of rows under its title and what it holds, with each row's
// verdict when judged. With pagers, each row's pages, last pages and pager faults (its Pager, "-"
// where summary.json holds none) come before its verdict. Where last holds the rows of the /api/v2
// forms' last span (withLastSpan makes them of the same mix, so the same rows in the same order),
// each row's figures over that span, and their verdict where lastJudged, follow its own on its
// line, so the two spans stand side by side.
func writeIssueListRows(md *markdown, title, about string, rows, last []issueListRow, judged, lastJudged, pagers bool) {
	md.line("\n## %s\n", title)
	md.line("%s\n", about)
	head := []string{"row", "offered", "completed", "judged ms p50 / p95 / p99", "first_byte_ms p50 / p95 / p99", "elapsed_ms p50 / p95 / p99", "db_ms p50 / p95 / p99", "to first byte / last byte", "≥ 1 s", "5xx", "4xx", "499"}
	if pagers {
		head = append(head, "pages", "last pages", "pager faults")
	}
	if judged {
		head = append(head, "verdict")
	}
	if last != nil {
		span := fmt.Sprintf("last %g minutes: ", lastSpan.Minutes())
		head = append(head, span+"completed", span+"judged ms p50 / p95 / p99", span+"db_ms p50 / p95 / p99", span+"5xx", span+"4xx")
		if judged && lastJudged {
			head = append(head, span+"verdict")
		}
	}
	md.header(head...)
	for i, r := range rows {
		judgedMs := percentiles{N: r.Completed, P50: r.P50Ms, P95: r.P95Ms, P99: r.P99Ms}
		cells := []string{"`" + r.Route + "`", r.offeredCell(), strconv.Itoa(r.Completed), judgedMs.cell(), r.FirstByteMs.cell(), r.ElapsedMs.cell(), r.DBMs.cell(),
			fmt.Sprintf("%d / %d", r.FirstByteMs.N, r.Completed-r.FirstByteMs.N), strconv.Itoa(r.Slow), strconv.Itoa(r.Faults), strconv.Itoa(r.Refused), strconv.Itoa(r.Left)}
		switch {
		case pagers && r.Pager != nil:
			cells = append(cells, strconv.Itoa(r.Pager.Pages), strconv.Itoa(r.Pager.LastPages), strconv.Itoa(r.Pager.Faults))
		case pagers:
			cells = append(cells, "-", "-", "-")
		}
		if judged {
			cells = append(cells, r.verdict())
		}
		if last != nil {
			s := last[i]
			spanMs := percentiles{N: s.Completed, P50: s.P50Ms, P95: s.P95Ms, P99: s.P99Ms}
			cells = append(cells, strconv.Itoa(s.Completed), spanMs.cell(), s.DBMs.cell(), strconv.Itoa(s.Faults), strconv.Itoa(s.Refused))
			if judged && lastJudged {
				cells = append(cells, s.verdict())
			}
		}
		md.row(cells...)
	}
}

// writeStreams writes what the streams held beside the shared pool, and the stack's Postgres cores.
func (rep *issueListReport) writeStreams(md *markdown) {
	md.line("\n## The streams' cost\n")
	md.line("A streamed answer holds one connection of Dispatch's shared pool from its request's start (its line's time less `elapsed_ms`) plus `stream_hold_start_ms`, for `stream_hold_ms`; %d lines carry a hold. Postgres's cores are from the in-window samples of samples.json.\n", rep.Holds.Lines)
	md.header("measure", "the run", "budget")
	md.row("most streams held at one time", strconv.Itoa(rep.Holds.Most), fmt.Sprintf("the shared pool's %d connections", dispatchSharedPool))
	md.row("longest `stream_hold_ms`", strconv.FormatInt(rep.Holds.LongestMs, 10), "-")
	mean, minute := "-", "-"
	if c := rep.Cores; c != nil {
		mean = fmt.Sprintf("%.2f over %d samples", c.Mean, c.Samples)
		if c.Minutes > 0 {
			minute = fmt.Sprintf("%.2f over %d whole minutes", c.HighestMinute, c.Minutes)
		}
	}
	md.row("Postgres cores, mean over the window", mean, "-")
	md.row("Postgres cores, highest 1-minute mean", minute, "-")
	if rep.CoresWhy != "" {
		md.line("\nPostgres's cores are not known: %s.", rep.CoresWhy)
	}
}

// issueListVerdict writes the issue list's report to w and, when judge is set, its verdict: a run
// whose share of a size class is off production's is refused on its shares alone, and its report
// gives the shares and no latency, since it measured another load than production's; otherwise
// each row is judged (judgeRows, head the run's build), and the error names how many rows failed.
// The /api/v2 forms' report (V2Forms) has no size class, so it gives no shares and refuses none;
// with its last span (Last, withLastSpan) each row but a value set is judged over that span too,
// its figures written beside the whole window's, and the error names each span in which rows
// failed; a value set's figures over the span are a reading (ValuesRead). Beside
// the read limits it judges, each as a verdict of its own with a PASS or FAIL line, each form's
// pager where known (judgePagers), and the visibility recovery of issues where readings were given
// and the start state made its updates (recovery); the error joins every verdict that failed.
// offersKnown says whether a summary.json was read.
func issueListVerdict(w io.Writer, rep *issueListReport, judge, head, offersKnown bool) error {
	var md markdown
	var verdict error
	if !rep.V2Forms {
		rep.writeShares(&md)
		if outside := rep.sharesOutside(); judge && len(outside) > 0 {
			md.line("\nFAIL: the run's share of GET /api/v1/issues's requests in %s is off production's by more than its tolerance, so its latency is neither reported nor judged: set the forms' weights so the shares fall within production's, and run it again.", strings.Join(outside, ", "))
			verdict = fmt.Errorf("the run's shares of GET /api/v1/issues's size classes are outside production's in %s: no latency is judged", strings.Join(outside, ", "))
			_, err := io.WriteString(w, md.String())
			return errors.Join(verdict, err)
		}
	}
	failed, lastFailed := 0, 0
	var unpaged []string
	if judge {
		failed = rep.judgeRows(head)
		if rep.Last != nil {
			lastFailed = rep.Last.judgeRows(head)
		}
		if rep.V2Forms && rep.PagersKnown {
			unpaged = rep.judgePagers()
		}
	}
	subject := "the issue list"
	if rep.V2Forms {
		subject = "the /api/v2 issue list"
		var lastRoutes, lastForms []issueListRow
		span := ""
		if rep.Last != nil {
			lastRoutes, lastForms = rep.Last.Routes, rep.Last.Forms
			span = fmt.Sprintf(" The columns of the last %g minutes are the row's lines over %s alone, judged on the same read limits but for the share of the offered requests served, which summary.json counts over the whole window alone; a row with no line there fails there as unmeasured.", lastSpan.Minutes(), rep.lastSpanWords())
		}
		writeIssueListRows(&md, "The /api/v2 issue list's routes and filters", "Each /api/v2 route of the issue list, and each new filter of the /api/v2 issue list over its lines of both /api/v2 routes (a form by its template). A line is judged to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise; `≥ 1 s` counts the judged times of 1,000 ms or more, and `5xx` the lines of status 500 or more and those with `aborted=true`."+span, rep.Routes, lastRoutes, judge, true, false)
		pagers := ""
		if rep.PagersKnown {
			pagers = " `pages`, `last pages` and `pager faults` are what the form's answers did to its pager over the whole window (summary.json's cursor of its line): the pages it read on from, the last pages, after each of which it read its answer from its first page again, and its faults; a form whose pager reached no last page in the window fails, and its faults are not judged here, since the 5xx limit judges them."
		}
		writeIssueListRows(&md, "The forms", "Each form of the mix, by the `User-Agent` loadgen-issue-list/<form> its requests carry, judged on the read limits as a route is: p95 at most 300 ms and p99 at most 1,000 ms of its judged time, at most one 5xx in 1,000, no 4xx, and at least 95% of what it was offered served."+pagers+span, rep.Forms, lastForms, judge, true, rep.PagersKnown)
		var lastValues []issueListRow
		if rep.Last != nil {
			lastValues = rep.Last.Values
		}
		if len(rep.Values) > 0 {
			valueSpan := ""
			if rep.Last != nil {
				valueSpan = fmt.Sprintf(" A value set is judged over the whole window alone: its columns of the last %g minutes, %s, are a reading with no verdict, since it takes a share of its form's requests and its p95 there rests on its slowest two or three.", lastSpan.Minutes(), rep.lastSpanWords())
			}
			writeIssueListRows(&md, "The value sets", "Each fixed-cycle value has its own count and read-limit verdict; no query values or priority IDs identify these rows."+valueSpan, rep.Values, lastValues, judge, false, rep.PagersKnown)
			md.line("\n### Value paging coverage\n")
			md.header("value", "pages read", "last page offset read", "first quarter offset p95 ms", "last quarter offset p95 ms")
			for _, r := range rep.Values {
				md.row(r.Route, strconv.Itoa(r.PageCount), strconv.FormatInt(r.LastOffset, 10), percentileP95(r.FirstQuarterMs), percentileP95(r.LastQuarterMs))
			}
		}
		if rep.Last != nil && len(rep.Values) > 0 {
			md.line("\n### Last five minutes: value paging coverage\n")
			md.header("value", "pages read", "last page offset read", "first quarter offset p95 ms", "last quarter offset p95 ms")
			for _, r := range rep.Last.Values {
				md.row(r.Route, strconv.Itoa(r.PageCount), strconv.FormatInt(r.LastOffset, 10), percentileP95(r.FirstQuarterMs), percentileP95(r.LastQuarterMs))
			}
		}
	} else {
		writeIssueListRows(&md, "The issue list's routes and filters", "Each route of the issue list; the list of one priority, `GET /api/v1/issues` whose advances filter names one priority id (a form of the mix by its template, any other line by `advances_form=one`); and each new filter of the /api/v2 issue list over its lines of both /api/v2 routes (a form by its template, any other line by `query_keys`). A line is judged to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise; `≥ 1 s` counts the judged times of 1,000 ms or more, and `5xx` the lines of status 500 or more and those with `aborted=true`.", rep.Routes, nil, judge, false, false)
		writeIssueListRows(&md, "The size classes", "Each size class of `GET /api/v1/issues` by its lines' `bytes`, judged on the read limits as a route is, each line to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise, so a class of streamed answers is judged to its first byte; its offered count is each form's offered count spread over the classes of that form's lines.", rep.Classes, nil, judge, false, false)
		if len(rep.Forms) > 0 {
			writeIssueListRows(&md, "The forms", "Each form of the mix, by the `User-Agent` loadgen-issue-list/<form> its requests carry, at the base and at the head alike. A form is reported and fails only when unmeasured or, at the head, on a `499` of a form whose answers streamed.", rep.Forms, nil, judge, false, false)
		}
	}
	rep.writeStreams(&md)
	if rep.Visibility != nil {
		rep.writeVisibility(&md)
	}
	if judge {
		if !offersKnown {
			md.line("\nNo summary.json was given, so no row's offered count is known and none is judged on it.")
		}
		// whole and both name the spans in the verdict of a report that judges its last span beside
		// its whole window, and are empty in any other.
		whole, both := "", ""
		if rep.Last != nil {
			whole = " over the whole window"
			both = " over the whole window, and over " + rep.lastSpanWords() + ", judged alone"
			if len(rep.Values) > 0 {
				both += ", each value set over the whole window alone"
			}
		}
		var fails []string
		if failed > 0 {
			fails = append(fails, fmt.Sprintf("%d of %d rows of %s fail the read limits%s", failed, rep.rows(), subject, whole))
		}
		if lastFailed > 0 {
			fails = append(fails, fmt.Sprintf("%d of %d rows of %s fail the read limits over %s", lastFailed, rep.Last.rows(), subject, rep.lastSpanWords()))
		}
		switch {
		case len(fails) > 0:
		case rep.V2Forms:
			md.line("\nPASS: every one of %d rows of the /api/v2 issue list meets the read limits%s (each /api/v2 route, each filter and each form of the mix, a line judged to its first byte where it carries one)", rep.rows(), both)
		default:
			md.line("\nPASS: every one of %d rows of the issue list meets the read limits (each route, the list of one priority, each filter and each size class within them, a line judged to its first byte where it carries one; each form measured, and at the head a streamed form with no 499), and the run's shares of GET /api/v1/issues's size classes are within production's", rep.rows())
		}
		switch {
		case len(unpaged) > 0:
			said := fmt.Sprintf("%d forms of the /api/v2 issue list reached no last page of their answer in the window: %s", len(unpaged), strings.Join(unpaged, ", "))
			md.line("\nFAIL: %s.", said)
			fails = append(fails, said)
		case rep.V2Forms && rep.PagersKnown:
			md.line("\nPASS: every one of %d forms of the /api/v2 issue list reached a last page of its answer in the window, its pager having read its whole answer.", len(rep.Forms))
		}
		switch {
		case !rep.V2Forms || rep.Visibility == nil:
		case rep.StartSkipped:
			md.line("\nVisibility recovery is not judged: the start state's updates were skipped, so no update dirtied the pages of `issues` before the window.")
		default:
			recovered, said := rep.recovery()
			if recovered {
				md.line("\nPASS: the visibility of issues recovered before the window: %s.", said)
			} else {
				md.line("\nFAIL: the visibility of issues did not recover before the window: %s.", said)
				fails = append(fails, "the visibility of issues did not recover before the window: "+said)
			}
		}
		if len(fails) > 0 {
			verdict = errors.New(strings.Join(fails, "; "))
		}
	}
	_, err := io.WriteString(w, md.String())
	return errors.Join(verdict, err)
}

func percentileP95(p percentiles) string {
	if p.N == 0 {
		return "-"
	}
	return strconv.FormatInt(p.P95, 10)
}
