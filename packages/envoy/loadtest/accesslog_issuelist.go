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

const (
	issueListV1Route      = "GET /api/v1/issues"
	issueListV2Route      = "GET /api/v2/issues"
	issueListProjectRoute = "GET /api/v2/projects/{key}/issues"
	issueListOnePriority  = "GET /api/v1/issues?advances={id}"
)

var issueListRoutes = []string{issueListV1Route, issueListV2Route, issueListProjectRoute}

var issueListPatterns = func() []string {
	patterns := make([]string, len(issueListRoutes))
	for i, route := range issueListRoutes {
		_, patterns[i], _ = strings.Cut(route, " ")
	}
	return patterns
}()

var issueListFilters = []string{"ancestor", "changed_after", "key"}

func filterRow(filter string) string { return filter + "=" }

var queryHoleKeys = map[string]string{"{il_keys_100}": "key"}

const (
	advancesNoneValue = "none"
	advancesAnyValue  = "any"
)

const (
	dispatchSharedPool            = 42
	dispatchIndexBuildConnections = 6
)

const unmeasured = "unmeasured: the log holds no line of it"

type answerClass struct {
	name  string
	below int64
	share int64
}

var answerClasses = []answerClass{
	{"below 2 KB", 2_000, 2960},
	{"2 KB to 100 KB", 100_000, 4510},
	{"100 KB to 1 MB", 1_000_000, 2220},
	{"1 MB to 5 MB", 5_000_000, 120},
	{"5 MB or more", 0, 190},
}

func classOf(n int64) int {
	for i, c := range answerClasses[:len(answerClasses)-1] {
		if n < c.below {
			return i
		}
	}
	return len(answerClasses) - 1
}

func (c answerClass) tolerance() int64 { return min(100, c.share/5) }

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

type listForm struct {
	route        string
	filters      []string
	onePriority  bool
	priorityPage bool
	priorityList bool
}

func onlyPriorityListKeys(keys []string) bool {
	return !slices.ContainsFunc(keys, func(key string) bool { return key != "advances" && key != "open" })
}

func (f *listForm) addFilter(key string) {
	if (f.route == issueListV2Route || f.route == issueListProjectRoute) && slices.Contains(issueListFilters, key) && !slices.Contains(f.filters, key) {
		f.filters = append(f.filters, key)
	}
}

func templateForm(template string) listForm {
	pattern, ok := dispatchRoute(template, issueListPatterns)
	if !ok {
		return listForm{}
	}
	f := listForm{route: "GET " + pattern}
	_, query, _ := strings.Cut(template, "?")
	var ids, keys []string
	keyword := false
	for _, pair := range strings.Split(query, "&") {
		key, value, _ := strings.Cut(pair, "=")
		keys = append(keys, key)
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
	f.priorityList = f.onePriority && onlyPriorityListKeys(keys)
	return f
}

func lineForm(l accessLine) listForm {
	f := listForm{route: l.routeKey()}
	if !slices.Contains(issueListRoutes, f.route) {
		return listForm{}
	}
	keys := strings.Split(l.QueryKeys, ",")
	for _, key := range keys {
		f.addFilter(key)
	}
	f.onePriority = f.route == issueListV1Route && l.AdvancesForm == accesslog.AdvancesFormOne
	f.priorityList = f.onePriority && onlyPriorityListKeys(keys)
	return f
}

func mixNamesAForm(mix *routeMix) bool {
	return mix != nil && slices.ContainsFunc(mix.Routes, func(rt route) bool { return rt.form != nil })
}

type percentiles struct {
	N             int
	P50, P95, P99 int64
}

func percentilesOf(values []int64) percentiles {
	if len(values) == 0 {
		return percentiles{}
	}
	slices.Sort(values)
	return percentiles{N: len(values), P50: nearestRank(values, 50), P95: nearestRank(values, 95), P99: nearestRank(values, 99)}
}

func (p percentiles) cell() string {
	if p.N == 0 {
		return "-"
	}
	return fmt.Sprintf("%d / %d / %d", p.P50, p.P95, p.P99)
}

type issueListRow struct {
	routeReport
	ToFirstByte     int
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

func issueListRowOf(name string, lines []accessLine, offered int) issueListRow {
	r := issueListRow{routeReport: reportRoute(name, lines, offered)}
	var firstByte []int64
	elapsed := make([]int64, len(lines))
	db := make([]int64, len(lines))
	for i, l := range lines {
		if l.FirstByte {
			firstByte = append(firstByte, l.FirstByteMs)
		}
		if l.toFirstByte() {
			r.ToFirstByte++
		}
		elapsed[i], db[i] = l.ElapsedMs, l.DBMs
		r.Streamed = r.Streamed || l.Streamed
	}
	r.FirstByteMs, r.ElapsedMs, r.DBMs = percentilesOf(firstByte), percentilesOf(elapsed), percentilesOf(db)
	return r
}

type streamHolds struct {
	Lines     int
	Most      int
	LongestMs int64
}

type lineSpan struct{ from, to time.Time }

func mostAtOnce(spans []lineSpan) int {
	slices.SortFunc(spans, func(a, b lineSpan) int { return a.from.Compare(b.from) })
	most := 0
	var open []time.Time
	for _, s := range spans {
		open = slices.DeleteFunc(open, func(end time.Time) bool { return !end.After(s.from) })
		open = append(open, s.to)
		most = max(most, len(open))
	}
	return most
}

func streamHoldsOf(lines []accessLine) streamHolds {
	var holds []lineSpan
	var s streamHolds
	for _, l := range lines {
		if !l.Held {
			continue
		}
		from := l.started().Add(time.Duration(l.StreamHoldStartMs) * time.Millisecond)
		holds = append(holds, lineSpan{from, from.Add(time.Duration(l.StreamHoldMs) * time.Millisecond)})
		s.LongestMs = max(s.LongestMs, l.StreamHoldMs)
	}
	s.Lines, s.Most = len(holds), mostAtOnce(holds)
	return s
}

const postgresProcess = "postgres"

type postgresCores struct {
	Samples       int
	Mean          float64
	Minutes       int
	HighestMinute float64
}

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
	SharedPool   int
	V2Forms      bool
	Last         *issueListReport
	LastFrom     time.Time
	LastTo       time.Time
	Visibility   []visibilityReading
	StartSkipped bool
	PagersKnown  bool
	ValuesRead   bool
	WholeSpan    string
	LastOf       string
	Groups       []issueListGroup
}

type issueListGroup struct {
	Span   groupSpan
	Report issueListReport
}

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
		name, tagged := issueListFormOf(l.UserAgent)
		parts := strings.Split(name, "/")
		name = parts[0]
		mf, isForm := forms[name]
		isForm = isForm && tagged
		if isForm {
			f.filters, f.onePriority, f.priorityPage, f.priorityList = mf.filters, mf.onePriority, mf.priorityPage, mf.priorityList
		}
		l.ToLastByte = f.priorityList
		if isForm {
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

func (rep *issueListReport) sharesOutside() []string {
	var out []string
	for k, c := range answerClasses {
		if c.outside(rep.ClassLines[k], rep.Requests) {
			out = append(out, c.name)
		}
	}
	return out
}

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

const lastSpan = 5 * time.Minute

func v2FormsReportOf(lines []accessLine, mix *routeMix, offered map[string]int, from, to time.Time, groupWarmup time.Duration) (issueListReport, error) {
	groups := 0
	if mix != nil {
		groups = mix.groupCount()
	}
	if groups == 0 {
		return v2SpanReportOf(lines, mix, offered, to, 0)
	}
	first, last := from, to
	for _, l := range lines {
		if from.IsZero() && (first.IsZero() || l.At.Before(first)) {
			first = l.At
		}
		if to.IsZero() && l.At.After(last) {
			last = l.At
		}
	}
	from, to = first, last
	if to.After(from) && groupJudged(groups, to.Sub(from), groupWarmup) <= 0 {
		return issueListReport{}, fmt.Errorf("the window %s to %s leaves no judged minutes to the %d groups of %s once the later groups' warm-ups of %s are out of it",
			from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), groups, mix.Source, groupWarmup)
	}
	spans := groupSpans(groups, from, to, groupWarmup)
	within := func(l accessLine, s groupSpan) bool { return !l.At.Before(s.From) && l.At.Before(s.To) }
	var judged []accessLine
	for _, l := range lines {
		if slices.ContainsFunc(spans, func(s groupSpan) bool { return within(l, s) }) {
			judged = append(judged, l)
		}
	}
	rep, err := v2SpanReportOf(judged, mix, offered, to, 0)
	if err != nil {
		return issueListReport{}, err
	}
	rep.WholeSpan = "the groups' judged minutes together"
	for _, s := range spans {
		var span []accessLine
		for _, l := range judged {
			if within(l, s) {
				span = append(span, l)
			}
		}
		g, err := v2SpanReportOf(span, mix, offered, s.To, s.Group)
		if err != nil {
			return issueListReport{}, err
		}
		g.Routes, g.Last.Routes = nil, nil
		g.WholeSpan = fmt.Sprintf("group %d's judged minutes, %s to %s", s.Group, s.From.UTC().Format(time.RFC3339Nano), s.To.UTC().Format(time.RFC3339Nano))
		g.LastOf = fmt.Sprintf("group %d's", s.Group)
		rep.Groups = append(rep.Groups, issueListGroup{Span: s, Report: g})
	}
	return rep, nil
}

func v2SpanReportOf(lines []accessLine, mix *routeMix, offered map[string]int, end time.Time, group int) (issueListReport, error) {
	rep, err := issueListReportOf(lines, mix, offered)
	if err != nil {
		return issueListReport{}, err
	}
	if err := rep.keepV2Forms(mix); err != nil {
		return issueListReport{}, err
	}
	if err := rep.withLastSpan(lines, mix, end); err != nil {
		return issueListReport{}, err
	}
	if mix.groupCount() > 0 {
		rep.keepGroup(mix, group)
		rep.Last.keepGroup(mix, group)
	}
	return rep, nil
}

func (rep *issueListReport) keepGroup(mix *routeMix, group int) {
	groupOf := make(map[string]int, len(mix.Routes))
	for _, rt := range mix.Routes {
		groupOf[rt.Caller] = rt.Group
	}
	other := func(r issueListRow) bool {
		form, _, _ := strings.Cut(r.Route, "/")
		return groupOf[form] != group
	}
	rep.Forms = slices.DeleteFunc(rep.Forms, other)
	rep.Values = slices.DeleteFunc(rep.Values, other)
}

func (rep *issueListReport) wholeWords() string {
	if rep.WholeSpan == "" {
		return "the whole window"
	}
	return rep.WholeSpan
}

func (rep *issueListReport) spanName() string {
	if rep.WholeSpan == "" {
		return "the window"
	}
	return rep.WholeSpan
}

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

func (rep *issueListReport) lastSpanWords() string {
	of := rep.LastOf
	if of == "" {
		of = "the window's"
	}
	return fmt.Sprintf("%s last %g minutes, %s to %s", of, lastSpan.Minutes(), rep.LastFrom.UTC().Format(time.RFC3339Nano), rep.LastTo.UTC().Format(time.RFC3339Nano))
}

type visibilityReading struct {
	Reading         string    `json:"reading"`
	At              time.Time `json:"at"`
	RelPages        int64     `json:"relpages"`
	RelAllVisible   int64     `json:"relallvisible"`
	AutovacuumCount int64     `json:"autovacuum_count"`
	Tries           int64     `json:"tries"`
	ListOrder       *struct {
		Scans   int64 `json:"idx_scan"`
		Read    int64 `json:"idx_tup_read"`
		Fetched int64 `json:"idx_tup_fetch"`
	} `json:"list_order"`
}

var visibilityMoments = []string{"after the updates", "window start", "window end"}

const visibilitySkipped = "start state skipped"

const (
	recoveryStartNotVisiblePercent = 50
	recoveryAutovacuums            = 1
	recoveryAllVisiblePercent      = 90
)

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
	rep.setPagers(byForm)
	for i := range rep.Groups {
		rep.Groups[i].Report.setPagers(byForm)
	}
}

func (rep *issueListReport) setPagers(byForm map[string]*cursorSummary) {
	for i := range rep.Forms {
		rep.Forms[i].Pager = byForm[rep.Forms[i].Route]
	}
	for i := range rep.Values {
		rep.Values[i].Pager = byForm[rep.Values[i].Route]
	}
	rep.PagersKnown = true
}

func (rep *issueListReport) judgePagers() []string {
	var unpaged []string
	in := "in " + rep.spanName()
	for i := range rep.Forms {
		r := &rep.Forms[i]
		switch {
		case r.Pager == nil:
			r.Failures = append(r.Failures, "its pager reached no last page "+in+": summary.json holds no cursor of it")
		case r.Pager.LastPages == 0:
			r.Failures = append(r.Failures, fmt.Sprintf("its pager reached no last page %s: %d pages and 0 last pages", in, r.Pager.Pages))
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
			r.Failures = append(r.Failures, "the original value did not read every ordered page "+in)
		case r.Pager == nil || r.Pager.LastPages == 0:
			r.Failures = append(r.Failures, "its value pager reached no last page "+in)
		case !r.FirstOffset || !r.EndOffset:
			r.Failures = append(r.Failures, "its value pages did not span first through last offset "+in)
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

func allVisibleShare(r visibilityReading) string {
	if r.RelPages <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f%%", 100*float64(r.RelAllVisible)/float64(r.RelPages))
}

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
	if start.ListOrder != nil && end.ListOrder != nil {
		read, fetched := end.ListOrder.Read-start.ListOrder.Read, end.ListOrder.Fetched-start.ListOrder.Fetched
		share := "-"
		if read > 0 {
			share = fmt.Sprintf("%.2f%%", 100*float64(fetched)/float64(read))
		}
		md.line("Reads of `issues_list_order` and `issues_status_list_order` together in the window, which the plain list and the Board's `q=`, `roots=` and `claim=` page through: %d scans, %d entries read, %d of them fetched from the heap (%s), where the visibility map did not hold the entry's page all-visible (`idx_scan`, `idx_tup_read` and `idx_tup_fetch` of `pg_stat_user_indexes`).",
			end.ListOrder.Scans-start.ListOrder.Scans, read, fetched, share)
	}
}

func notAllVisibleShare(r visibilityReading) string {
	if r.RelPages <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f%%", 100*float64(r.RelPages-r.RelAllVisible)/float64(r.RelPages))
}

func (rep *issueListReport) refuseVisibility(head bool) error {
	switch start := rep.Visibility[1]; {
	case start.Tries < 1:
		return fmt.Errorf("the reading %q gives no tries of its analyze of issues, so whether it waited for an autovacuum is not known", start.Reading)
	case start.Tries > 1:
		return fmt.Errorf("the reading %q took %d tries of its analyze of issues, an autovacuum holding issues at each but the last: it waited for an autovacuum, which may have ended in the window and would count as one before it", start.Reading, start.Tries)
	}
	if head && rep.StartSkipped {
		return fmt.Errorf("the start state's updates were skipped (the reading %q), and the head's run judges the recovery from them: run the head without ISSUE_LIST_V2_START_STATE=skip", visibilitySkipped)
	}
	return nil
}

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

func (rep *issueListReport) judgedRows() [][]issueListRow {
	if rep.ValuesRead {
		return [][]issueListRow{rep.Routes, rep.Classes, rep.Forms}
	}
	return [][]issueListRow{rep.Routes, rep.Classes, rep.Forms, rep.Values}
}

func (rep *issueListReport) rows() int {
	n := 0
	for _, rows := range rep.judgedRows() {
		n += len(rows)
	}
	return n
}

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
			fmt.Sprintf("%d / %d", r.ToFirstByte, r.Completed-r.ToFirstByte), strconv.Itoa(r.Slow), strconv.Itoa(r.Faults), strconv.Itoa(r.Refused), strconv.Itoa(r.Left)}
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

func (rep *issueListReport) writeStreams(md *markdown) {
	md.line("\n## The streams' cost\n")
	md.line("A streamed answer holds one connection of Dispatch's shared pool from its request's start (its line's time less `elapsed_ms`) plus `stream_hold_start_ms`, for `stream_hold_ms`; %d lines carry a hold. Postgres's cores are from the in-window samples of samples.json.\n", rep.Holds.Lines)
	md.header("measure", "the run", "budget")
	md.row("most streams held at one time", strconv.Itoa(rep.Holds.Most), "the shared pool's "+sharedPoolText(rep.SharedPool))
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

type v2FormTitles struct {
	forms, values, coverage, lastCoverage, subject string
}

func (g issueListGroup) spanWords() string {
	return g.Span.From.UTC().Format(time.RFC3339Nano) + " to " + g.Span.To.UTC().Format(time.RFC3339Nano)
}

func (rep *issueListReport) groupSpansWords() string {
	spans := make([]string, len(rep.Groups))
	for i, g := range rep.Groups {
		spans[i] = fmt.Sprintf("group %d, %s", g.Span.Group, g.spanWords())
	}
	return strings.Join(spans, "; ")
}

func (rep *issueListReport) lastColumnsWords() string {
	return fmt.Sprintf(" The columns of the last %g minutes are the row's lines over %s alone, judged on the same read limits but for the share of the offered requests served, which summary.json counts over %s alone; a row with no line there fails there as unmeasured.", lastSpan.Minutes(), rep.lastSpanWords(), rep.wholeWords())
}

func (rep *issueListReport) writeV2Forms(md *markdown, t v2FormTitles, judge bool) {
	var lastForms, lastValues []issueListRow
	span := ""
	if rep.Last != nil {
		lastForms, lastValues = rep.Last.Forms, rep.Last.Values
		span = rep.lastColumnsWords()
	}
	pagers := ""
	if rep.PagersKnown {
		pagers = fmt.Sprintf(" `pages`, `last pages` and `pager faults` are what the form's answers did to its pager over %s (summary.json's cursor of its line): the pages it read on from, the last pages, after each of which it read its answer from its first page again, and its faults; a form whose pager reached no last page in %s fails, and its faults are not judged here, since the 5xx limit judges them.", rep.wholeWords(), rep.spanName())
	}
	writeIssueListRows(md, t.forms, t.subject+", by the `User-Agent` loadgen-issue-list/<form> its requests carry, judged on the read limits as a route is: p95 at most 300 ms and p99 at most 1,000 ms of its judged time, at most one 5xx in 1,000, no 4xx, and at least 95% of what it was offered served."+pagers+span, rep.Forms, lastForms, judge, true, rep.PagersKnown)
	if len(rep.Values) == 0 {
		return
	}
	valueSpan := ""
	if rep.Last != nil {
		valueSpan = fmt.Sprintf(" A value set is judged over %s alone: its columns of the last %g minutes, %s, are a reading with no verdict, since it takes a share of its form's requests and its p95 there rests on its slowest two or three.", rep.wholeWords(), lastSpan.Minutes(), rep.lastSpanWords())
	}
	writeIssueListRows(md, t.values, "Each fixed-cycle value has its own count and read-limit verdict; no query values or priority IDs identify these rows."+valueSpan, rep.Values, lastValues, judge, false, rep.PagersKnown)
	md.line("\n### %s\n", t.coverage)
	md.header("value", "pages read", "last page offset read", "first quarter offset p95 ms", "last quarter offset p95 ms")
	for _, r := range rep.Values {
		md.row(r.Route, strconv.Itoa(r.PageCount), strconv.FormatInt(r.LastOffset, 10), percentileP95(r.FirstQuarterMs), percentileP95(r.LastQuarterMs))
	}
	if rep.Last == nil {
		return
	}
	md.line("\n### %s\n", t.lastCoverage)
	md.header("value", "pages read", "last page offset read", "first quarter offset p95 ms", "last quarter offset p95 ms")
	for _, r := range rep.Last.Values {
		md.row(r.Route, strconv.Itoa(r.PageCount), strconv.FormatInt(r.LastOffset, 10), percentileP95(r.FirstQuarterMs), percentileP95(r.LastQuarterMs))
	}
}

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
	groupFailed := make([][2]int, len(rep.Groups))
	var unpaged []string
	if judge {
		failed = rep.judgeRows(head)
		if rep.Last != nil {
			lastFailed = rep.Last.judgeRows(head)
		}
		for i := range rep.Groups {
			g := &rep.Groups[i].Report
			groupFailed[i] = [2]int{g.judgeRows(head), g.Last.judgeRows(head)}
		}
		if rep.V2Forms && rep.PagersKnown {
			unpaged = rep.judgePagers()
			for i := range rep.Groups {
				unpaged = append(unpaged, rep.Groups[i].Report.judgePagers()...)
			}
		}
	}
	subject := "the issue list"
	if rep.V2Forms {
		subject = "the /api/v2 issue list"
		var lastRoutes []issueListRow
		span := ""
		if rep.Last != nil {
			lastRoutes = rep.Last.Routes
			span = rep.lastColumnsWords()
		}
		groups := ""
		if len(rep.Groups) > 0 {
			groups = fmt.Sprintf(" Each route and filter, and each form that runs throughout, is judged over the groups' judged minutes together (%s), and each form of a group over its group's: no line of a group's warm-up counts on any row.", rep.groupSpansWords())
		}
		writeIssueListRows(&md, "The /api/v2 issue list's routes and filters", "Each /api/v2 route of the issue list, and each new filter of the /api/v2 issue list over its lines of both /api/v2 routes (a form by its template). A line is judged to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise; `≥ 1 s` counts the judged times of 1,000 ms or more, and `5xx` the lines of status 500 or more and those with `aborted=true`."+groups+span, rep.Routes, lastRoutes, judge, true, false)
		titles := v2FormTitles{forms: "The forms", values: "The value sets", coverage: "Value paging coverage", lastCoverage: "Last five minutes: value paging coverage", subject: "Each form of the mix"}
		if len(rep.Groups) > 0 {
			titles.forms, titles.values, titles.subject = "The forms that run throughout", "The value sets that run throughout", "Each form that runs throughout"
		}
		rep.writeV2Forms(&md, titles, judge)
		for _, g := range rep.Groups {
			n, words := g.Span.Group, g.spanWords()
			g.Report.writeV2Forms(&md, v2FormTitles{forms: fmt.Sprintf("Group %d's forms, %s", n, words), values: fmt.Sprintf("Group %d's value sets, %s", n, words),
				coverage: fmt.Sprintf("Group %d's value paging coverage", n), lastCoverage: fmt.Sprintf("Group %d's last five minutes: value paging coverage", n),
				subject: fmt.Sprintf("Each form of group %d", n)}, judge)
		}
	} else {
		writeIssueListRows(&md, "The issue list's routes and filters", "Each route of the issue list; the list of one priority, `GET /api/v1/issues` whose advances filter names one priority id (a form of the mix by its template, any other line by `advances_form=one`); and each new filter of the /api/v2 issue list over its lines of both /api/v2 routes (a form by its template, any other line by `query_keys`). A line is judged to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise, and the list of one priority, alone or with `open`, to its `elapsed_ms` though it streams; `≥ 1 s` counts the judged times of 1,000 ms or more, and `5xx` the lines of status 500 or more and those with `aborted=true`.", rep.Routes, nil, judge, false, false)
		writeIssueListRows(&md, "The size classes", "Each size class of `GET /api/v1/issues` by its lines' `bytes`, judged on the read limits as a route is, each line to its `first_byte_ms` where it carries one and to its `elapsed_ms` otherwise, so a class of streamed answers is judged to its first byte but for the lists of one priority in it; its offered count is each form's offered count spread over the classes of that form's lines.", rep.Classes, nil, judge, false, false)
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
		whole, both := "", ""
		if rep.Last != nil {
			whole = " over " + rep.wholeWords()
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
		rows, forms := rep.rows(), len(rep.Forms)
		for i, g := range rep.Groups {
			rows, forms = rows+g.Report.rows(), forms+len(g.Report.Forms)
			if groupFailed[i][0] > 0 {
				fails = append(fails, fmt.Sprintf("%d of %d rows of %s fail the read limits over %s", groupFailed[i][0], g.Report.rows(), subject, g.Report.wholeWords()))
			}
			if groupFailed[i][1] > 0 {
				fails = append(fails, fmt.Sprintf("%d of %d rows of %s fail the read limits over %s", groupFailed[i][1], g.Report.Last.rows(), subject, g.Report.lastSpanWords()))
			}
		}
		switch {
		case len(fails) > 0:
		case rep.V2Forms && len(rep.Groups) > 0:
			md.line("\nPASS: every one of %d rows of the /api/v2 issue list meets the read limits over the time each is judged and over that time's last 5 minutes, judged alone: each /api/v2 route, each filter and each form that runs throughout over %s and over %s, and each form of a group over its group's judged minutes and their last 5 minutes (%s), each value set over its form's judged minutes alone (a line judged to its first byte where it carries one)", rows, rep.wholeWords(), rep.lastSpanWords(), rep.groupSpansWords())
		case rep.V2Forms:
			md.line("\nPASS: every one of %d rows of the /api/v2 issue list meets the read limits%s (each /api/v2 route, each filter and each form of the mix, a line judged to its first byte where it carries one)", rep.rows(), both)
		default:
			md.line("\nPASS: every one of %d rows of the issue list meets the read limits (each route, the list of one priority, each filter and each size class within them, a line judged to its first byte where it carries one, and the list of one priority to its last; each form measured, and at the head a streamed form with no 499), and the run's shares of GET /api/v1/issues's size classes are within production's", rep.rows())
		}
		each, it := "in the window", "in the window"
		if len(rep.Groups) > 0 {
			each, it = "in the time each is judged", "in the time it is judged"
		}
		switch {
		case len(unpaged) > 0:
			said := fmt.Sprintf("%d forms of the /api/v2 issue list reached no last page of their answer %s: %s", len(unpaged), each, strings.Join(unpaged, ", "))
			md.line("\nFAIL: %s.", said)
			fails = append(fails, said)
		case rep.V2Forms && rep.PagersKnown:
			md.line("\nPASS: every one of %d forms of the /api/v2 issue list reached a last page of its answer %s, its pager having read its whole answer.", forms, it)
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
