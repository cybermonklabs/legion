package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const mixWeekSchema = 1

const (
	mixWeekCoveredPercent = 95
	mixWeekDayMinutes     = 24 * 60
	mixWeekDayDownMax     = 10
	mixWeekHourDownMax    = 3
	mixWeekDaysNeeded     = 3
)

const (
	mixWeekFromRoute  = "route"
	mixWeekFromFamily = "family"
)

type mixWeek struct {
	Schema           int               `json:"schema"`
	From             time.Time         `json:"from"`
	To               time.Time         `json:"to"`
	Queries          map[string]string `json:"queries"`
	CaptureSHA256    []string          `json:"capture_sha256"`
	Once             []string          `json:"once,omitempty"`
	Days             []mixWeekDay      `json:"days"`
	Hours            []mixWeekHour     `json:"hours"`
	PeakHour         time.Time         `json:"peak_hour"`
	PeakOut          []mixWeekMinute   `json:"peak_out"`
	MostRequestsHour time.Time         `json:"most_requests_hour"`
	MostWritesHour   time.Time         `json:"most_writes_hour,omitzero"`
	MostWritesOut    []mixWeekMinute   `json:"most_writes_out,omitzero"`
	MostSearchesHour time.Time         `json:"most_searches_hour,omitzero"`
	MostSearchesOut  []mixWeekMinute   `json:"most_searches_out,omitzero"`
	OwnBusiest       []mixWeekBusiest  `json:"own_busiest,omitzero"`
	Routes           []mixWeekRoute    `json:"routes"`
	LogUsed          []mixWeekLogUsed  `json:"log_used"`
	SearchErrors     mixErrorShare     `json:"search_errors"`
}

type mixWeekDay struct {
	Day              time.Time `json:"day"`
	Counted          bool      `json:"counted"`
	Why              []string  `json:"why,omitempty"`
	CounterMinutes   int       `json:"counter_minutes"`
	ConnectedMinutes int       `json:"connected_minutes"`
	DownMinutes      int       `json:"down_minutes"`
	Connected        float64   `json:"connected"`
	FewAgents        bool      `json:"few_agents"`
}

type mixWeekHour struct {
	Hour             time.Time `json:"hour"`
	Counted          bool      `json:"counted"`
	Why              []string  `json:"why,omitempty"`
	CounterMinutes   int       `json:"counter_minutes"`
	ConnectedMinutes int       `json:"connected_minutes"`
	DownMinutes      int       `json:"down_minutes"`
	Connected        float64   `json:"connected"`
	Requests         float64   `json:"requests"`
	DBMsPerAgent     float64   `json:"db_ms_per_agent"`
	WritesPerAgent   float64   `json:"writes_per_agent"`
	SearchesPerAgent float64   `json:"searches_per_agent"`
}

type mixWeekMinute struct {
	Minute int    `json:"minute"`
	Why    string `json:"why"`
}

type mixWeekBusiest struct {
	Name         string    `json:"name"`
	PeakPerAgent float64   `json:"peak_per_agent"`
	MostPerAgent float64   `json:"most_per_agent"`
	MostHour     time.Time `json:"most_hour,omitzero"`
	Ratio        *float64  `json:"ratio,omitempty"`
}

type mixWeekRoute struct {
	Method               string            `json:"method"`
	Route                string            `json:"route"`
	DBMs                 float64           `json:"db_ms"`
	DBMsFrom             string            `json:"db_ms_from"`
	PeakRequests         float64           `json:"peak_requests"`
	MostWritesRequests   float64           `json:"most_writes_requests"`
	MostSearchesRequests float64           `json:"most_searches_requests"`
	MeanDay              mixWeekMean       `json:"mean_day"`
	Days                 []mixWeekRouteDay `json:"days,omitempty"`
}

type mixWeekRouteDay struct {
	Day time.Time `json:"day"`
	mixWeekMean
}

type mixWeekMean struct {
	Requests           float64 `json:"requests"`
	AgentsPerConnected float64 `json:"agents_per_connected"`
	Browsers           float64 `json:"browsers"`
	Once               float64 `json:"once"`
}

type mixWeekLogUsed struct {
	Day     time.Time `json:"day"`
	Method  string    `json:"method"`
	Route   string    `json:"route"`
	Counter float64   `json:"counter"`
	Log     float64   `json:"log"`
}

var mixSearchRoutes = []mixKey{{http.MethodGet, "/api/v1/search"}, {http.MethodGet, "/api/v1/search/results"}}

type mixErrorShare struct {
	Requests float64 `json:"requests"`
	FiveXX   float64 `json:"5xx"`
	Share    float64 `json:"share"`
}

func (s *mixErrorShare) add(requests, fiveXX float64) {
	s.Requests, s.FiveXX = s.Requests+requests, s.FiveXX+fiveXX
	if s.Requests > 0 {
		s.Share = s.FiveXX / s.Requests
	}
}

const (
	mixChosenByDBTime   = "database time"
	mixChosenByWrites   = "writes"
	mixChosenBySearches = "searches"
)

type mixWeekChoice struct {
	by, name string
	hour     time.Time
	out      []mixWeekMinute
	requests func(mixWeekRoute) float64
}

func (c mixWeekChoice) String() string {
	return fmt.Sprintf("%s is %s", c.name, c.hour.UTC().Format(time.RFC3339))
}

func (w mixWeek) choices() []mixWeekChoice {
	choices := []mixWeekChoice{{mixChosenByDBTime, "the peak hour of -week", w.PeakHour, w.PeakOut, func(r mixWeekRoute) float64 { return r.PeakRequests }}}
	for _, step := range []mixWeekChoice{
		{mixChosenByWrites, "the hour in which its agents write most", w.MostWritesHour, w.MostWritesOut, func(r mixWeekRoute) float64 { return r.MostWritesRequests }},
		{mixChosenBySearches, "the hour in which they search most", w.MostSearchesHour, w.MostSearchesOut, func(r mixWeekRoute) float64 { return r.MostSearchesRequests }},
	} {
		if !step.hour.IsZero() {
			choices = append(choices, step)
		}
	}
	return choices
}

func (w mixWeek) choiceOf(hour time.Time) (mixWeekChoice, error) {
	var named []string
	for _, choice := range w.choices() {
		if choice.hour.Equal(hour) {
			return choice, nil
		}
		named = append(named, choice.String())
	}
	if w.MostWritesHour.IsZero() || w.MostSearchesHour.IsZero() {
		named = append(named, "it does not name both the hour in which the agents write most and the one in which they search most, so run loadgen mix-week again for those steps")
	}
	return mixWeekChoice{}, errors.New(strings.Join(named, "; "))
}

func readMixWeek(path string) (mixWeek, string, error) {
	var week mixWeek
	b, err := os.ReadFile(path)
	if err != nil {
		return week, "", fmt.Errorf("the week file: %w", err)
	}
	if err := json.Unmarshal(b, &week); err != nil {
		return week, "", fmt.Errorf("the week file %s: %w", path, err)
	}
	switch {
	case week.Schema != mixWeekSchema:
		return week, "", fmt.Errorf("the week file %s has schema %d; this loadgen reads schema %d", path, week.Schema, mixWeekSchema)
	case !slices.ContainsFunc(week.Hours, func(h mixWeekHour) bool { return h.Counted }):
		return week, "", fmt.Errorf("the week file %s holds no hour that counts", path)
	}
	for _, choice := range week.choices() {
		at := choice.hour.UTC().Format(time.RFC3339)
		if !slices.ContainsFunc(week.Hours, func(h mixWeekHour) bool { return h.Counted && h.Hour.Equal(choice.hour) }) {
			return week, "", fmt.Errorf("the week file %s gives the hour %s, chosen by %s, which is not among its hours that count", path, at, choice.by)
		}
		last := -1
		for _, minute := range choice.out {
			if minute.Minute <= last || minute.Minute > 59 {
				return week, "", fmt.Errorf("the week file %s leaves minute %d out of the hour %s, chosen by %s; such a list holds minutes from 0 to 59, each once and in order", path, minute.Minute, at, choice.by)
			}
			last = minute.Minute
		}
	}
	return week, sha256Hex(b), nil
}

type mixWeekShare map[string]float64

func (s mixWeekShare) agents() float64 {
	return s[mixGroupAgents] + s[mixGroupDaemon] + s[mixGroupUnknown]
}

type mixWeekReading struct {
	day       time.Time
	doc       mixDocument
	sha256    string
	leftOut   string
	shares    map[mixKey]mixWeekShare
	counter   map[int]bool
	agents    map[int]float64
	down      map[int][]string
	hours     [24]map[mixKey]float64
	total     map[mixKey]float64
	connected float64
}

func (r *mixWeekReading) share(key mixKey) mixWeekShare {
	if share := r.shares[key]; share != nil {
		return share
	}
	return mixWeekShare{mixGroupAgents: 1}
}

func (r *mixWeekReading) out(minute int) string {
	var why []string
	if !r.counter[minute] {
		why = append(why, "the counter has no value")
	}
	return strings.Join(append(why, r.down[minute]...), "; ")
}

func mixWeekSharesOf(doc mixDocument, once []string) map[mixKey]mixWeekShare {
	shares := map[mixKey]mixWeekShare{}
	for _, route := range doc.Routes {
		share, all := mixWeekShare{}, 0.0
		for _, agent := range route.UserAgents {
			share[mixClientGroup(agent, once)] += agent.Requests
			all += agent.Requests
		}
		if all == 0 {
			continue
		}
		for group := range share {
			share[group] /= all
		}
		shares[mixKey{route.Method, route.Route}] = share
	}
	return shares
}

func readMixWeekCaptures(paths, once []string, leftOut map[string]string) ([]*mixWeekReading, error) {
	var days []*mixWeekReading
	for _, path := range paths {
		doc, sum, err := readMixCapture("-capture", path)
		if err != nil {
			return nil, err
		}
		from := doc.Source.From.UTC()
		switch {
		case !from.Equal(from.Truncate(mixDay)) || doc.Source.To.Sub(from) != mixDay:
			return nil, fmt.Errorf("-capture %s holds %s to %s, which is no whole UTC day", path, from.Format(time.RFC3339), doc.Source.To.UTC().Format(time.RFC3339))
		case !slices.ContainsFunc(doc.Routes, func(r mixRoute) bool { return r.DBMs != nil }):
			return nil, fmt.Errorf("-capture %s holds no route's db_ms: fetch the day again with this loadgen's mix-fetch", path)
		}
		day := &mixWeekReading{
			day:     from,
			doc:     doc,
			sha256:  sum,
			leftOut: leftOut[from.Format(time.DateOnly)],
			shares:  mixWeekSharesOf(doc, once),
			counter: map[int]bool{},
			agents:  map[int]float64{},
			down:    map[int][]string{},
			total:   map[mixKey]float64{},
		}
		for hour := range day.hours {
			day.hours[hour] = map[mixKey]float64{}
		}
		days = append(days, day)
	}
	slices.SortFunc(days, func(a, b *mixWeekReading) int { return a.day.Compare(b.day) })
	for i, day := range days {
		if i == 0 {
			continue
		}
		switch next := days[i-1].day.Add(mixDay); {
		case day.day.Before(next):
			return nil, fmt.Errorf("two -capture files hold %s", day.day.Format(time.DateOnly))
		case day.day.After(next):
			return nil, fmt.Errorf("no -capture holds %s: give each day from %s to %s, since a day that is left out needs its reason", next.Format(time.DateOnly), days[0].day.Format(time.DateOnly), days[len(days)-1].day.Format(time.DateOnly))
		}
	}
	for _, name := range sortedKeys(leftOut) {
		if !slices.ContainsFunc(days, func(day *mixWeekReading) bool { return day.day.Format(time.DateOnly) == name }) {
			return nil, fmt.Errorf("-leave-out names %s, and no -capture holds that day", name)
		}
	}
	return days, nil
}

type mixWeekAnswer struct {
	promRangeAnswer
	IsPartial bool     `json:"isPartial"`
	Warnings  []string `json:"warnings"`
}

type mixWeekReader struct {
	client *http.Client
	base   string
	tokens oauth2.TokenSource
	days   []*mixWeekReading
}

// Each point stands at the end of its step, where a [1m] or [1h] range covers the step itself.
func (r mixWeekReader) read(ctx context.Context, query string, step time.Duration, each func(day *mixWeekReading, slot int, key mixKey, value float64) error) error {
	points := 0
	for _, day := range r.days {
		date := day.day.Format(time.DateOnly)
		q := url.Values{}
		q.Set("query", query)
		q.Set("start", strconv.FormatInt(day.day.Add(step).Unix(), 10))
		q.Set("end", strconv.FormatInt(day.day.Add(mixDay).Unix(), 10))
		q.Set("step", promDuration(step))
		b, err := monitoringGet(ctx, r.client, r.tokens, strings.TrimSuffix(r.base, "/")+"/api/v1/query_range", q, query)
		if err != nil {
			return err
		}
		var answer mixWeekAnswer
		if err := json.Unmarshal(b, &answer); err != nil {
			return fmt.Errorf("the read of %s on %s failed: Managed Prometheus's answer did not decode: %w: %s", query, date, err, trunc(b))
		}
		switch {
		case answer.Status != "success":
			return fmt.Errorf("the read of %s on %s failed: Managed Prometheus answered %q: %s", query, date, answer.Status, answer.Error)
		case answer.IsPartial:
			return fmt.Errorf("the read of %s on %s is refused: Managed Prometheus says that its answer is partial", query, date)
		case len(answer.Warnings) > 0:
			return fmt.Errorf("the read of %s on %s is refused: Managed Prometheus answered with a warning: %s", query, date, strings.Join(answer.Warnings, "; "))
		case answer.Data.ResultType != "matrix":
			return fmt.Errorf("the read of %s on %s failed: Managed Prometheus answered a %q, not a matrix", query, date, answer.Data.ResultType)
		}
		seen := map[mixKey]bool{}
		for _, series := range answer.Data.Result {
			key := mixKey{series.Metric["method"], series.Metric["route"]}
			if seen[key] {
				return fmt.Errorf("%s answered several series on %s that no method and route tell apart: let the query make one of them (for example max(...))", query, date)
			}
			seen[key] = true
			for i, v := range series.Values {
				at, okAt := v[0].(float64)
				text, okText := v[1].(string)
				value, err := strconv.ParseFloat(text, 64)
				slot := int(at-float64(day.day.Unix()))/int(step/time.Second) - 1
				if !okAt || !okText || err != nil || slot < 0 || slot >= int(mixDay/step) {
					return fmt.Errorf("sample %d of %s is no [time, \"value\"] pair of %s: %v", i, query, date, v)
				}
				if err := each(day, slot, key, value); err != nil {
					return err
				}
				points++
			}
		}
	}
	if points == 0 {
		return promNoSeriesError{query: query, from: r.days[0].day, to: r.days[len(r.days)-1].day.Add(mixDay)}
	}
	return nil
}

// A minute that a query of downtime does not answer can be a minute in which nothing was there to
// scrape, so the query must say what such a minute is.
func (r mixWeekReader) readDown(ctx context.Context, query, why string) error {
	answered := 0
	err := r.read(ctx, query, time.Minute, func(day *mixWeekReading, minute int, _ mixKey, value float64) error {
		if value != 0 && value != 1 {
			return fmt.Errorf("%s answered %g for minute %d of %s: let it answer 1 for a minute of downtime and 0 for any other", query, value, minute, day.day.Format(time.DateOnly))
		}
		if value == 1 {
			day.down[minute] = append(day.down[minute], why)
		}
		answered++
		return nil
	})
	if err != nil {
		return err
	}
	if want := len(r.days) * mixWeekDayMinutes; answered != want {
		return fmt.Errorf("%s answered %d of %d minutes: let it answer 1 or 0 for each minute, also where its series has no sample (for example with `or vector(0)` before the comparison)", query, answered, want)
	}
	return nil
}

func (r mixWeekReader) readAll(ctx context.Context, queries map[string]string) error {
	if err := r.read(ctx, queries["requests_minutes"], time.Minute, func(day *mixWeekReading, minute int, _ mixKey, _ float64) error {
		day.counter[minute] = true
		return nil
	}); err != nil {
		return err
	}
	if err := r.read(ctx, queries["connected"], time.Minute, func(day *mixWeekReading, minute int, _ mixKey, value float64) error {
		day.agents[minute] = value
		return nil
	}); err != nil {
		return err
	}
	if err := r.readDown(ctx, queries["dispatch_down"], "Dispatch had no available pod"); err != nil {
		return err
	}
	if err := r.readDown(ctx, queries["listener_down"], "no listener answered"); err != nil {
		return err
	}
	if err := r.read(ctx, queries["requests_hours"], time.Hour, func(day *mixWeekReading, hour int, key mixKey, value float64) error {
		if mixWeekAddress(key.route) {
			day.hours[hour][key] = value
		}
		return nil
	}); err != nil {
		return err
	}
	return r.read(ctx, queries["requests_days"], mixDay, func(day *mixWeekReading, _ int, key mixKey, value float64) error {
		if mixWeekAddress(key.route) {
			day.total[key] = value
		}
		return nil
	})
}

func mixWeekAddress(route string) bool {
	return route != mixUnmatchedRoute && route != accesslog.RefusedRoute
}

func mixWeekKeys(requests map[mixKey]float64) []mixKey {
	return slices.SortedFunc(maps.Keys(requests), func(a, b mixKey) int {
		return cmp.Or(cmp.Compare(a.route, b.route), cmp.Compare(a.method, b.method))
	})
}

// The order of a sum decides its last bits, and two equal hours must tie.
func mixWeekSum(requests map[mixKey]float64) float64 {
	var sum float64
	for _, key := range mixWeekKeys(requests) {
		sum += requests[key]
	}
	return sum
}

type mixWeekTimes struct {
	routes   map[mixKey]mixDBMs
	families map[routeFamily]mixDBMs
}

// The router serves HEAD on a GET mount, and the family table names the mount alone.
func mixWeekFamily(key mixKey) routeFamily {
	if key.method == http.MethodHead {
		key.method = http.MethodGet
	}
	return classifyRoute(key.method, key.route).Family
}

func mixWeekTimesOf(days []*mixWeekReading) mixWeekTimes {
	times := mixWeekTimes{routes: map[mixKey]mixDBMs{}, families: map[routeFamily]mixDBMs{}}
	for _, day := range days {
		for _, route := range day.doc.Routes {
			if route.DBMs == nil || !mixWeekAddress(route.Route) {
				continue
			}
			key := mixKey{route.Method, route.Route}
			own, family := times.routes[key], times.families[mixWeekFamily(key)]
			own.Lines, own.TotalMs = own.Lines+route.DBMs.Lines, own.TotalMs+route.DBMs.TotalMs
			family.Lines, family.TotalMs = family.Lines+route.DBMs.Lines, family.TotalMs+route.DBMs.TotalMs
			times.routes[key], times.families[mixWeekFamily(key)] = own, family
		}
	}
	return times
}

// A socket's line is written when the socket closes, so its db_ms belongs to no hour.
func (t mixWeekTimes) of(key mixKey) (ms float64, from string, ok bool) {
	family := mixWeekFamily(key)
	if family == familyWebsockets {
		return 0, "", true
	}
	if own := t.routes[key]; own.Lines > 0 {
		return own.TotalMs / float64(own.Lines), mixWeekFromRoute, true
	}
	if all := t.families[family]; all.Lines > 0 {
		return all.TotalMs / float64(all.Lines), mixWeekFromFamily, true
	}
	return 0, "", false
}

type mixWeekSpan struct {
	counter, connected, down int
	agents                   float64
}

func (r *mixWeekReading) span(from, to int) mixWeekSpan {
	var s mixWeekSpan
	for minute := from; minute < to; minute++ {
		if r.counter[minute] {
			s.counter++
		}
		if n, ok := r.agents[minute]; ok {
			s.connected++
			s.agents += n
		}
		if len(r.down[minute]) > 0 {
			s.down++
		}
	}
	if s.connected > 0 {
		s.agents /= float64(s.connected)
	}
	return s
}

func (s mixWeekSpan) perAgent(requests float64) float64 {
	if s.agents == 0 {
		return 0
	}
	return requests / s.agents
}

func (s mixWeekSpan) why(minutes, downMax int) []string {
	var why []string
	for _, reading := range []struct {
		name string
		n    int
	}{{"the request counter", s.counter}, {"the connected agents", s.connected}} {
		if reading.n*100 < minutes*mixWeekCoveredPercent {
			why = append(why, fmt.Sprintf("%s: %d of %d minutes, under %d%%", reading.name, reading.n, minutes, mixWeekCoveredPercent))
		}
	}
	if s.down > downMax {
		why = append(why, fmt.Sprintf("%d minutes of downtime, over %d", s.down, downMax))
	}
	if s.connected > 0 && s.agents == 0 {
		why = append(why, "no agent was connected")
	}
	return why
}

func (r *mixWeekReading) hour(hour int, dayCounts bool, times mixWeekTimes) mixWeekHour {
	span, requests := r.span(hour*60, (hour+1)*60), r.hours[hour]
	why := span.why(60, mixWeekHourDownMax)
	if !dayCounts {
		why = append(why, "its day does not count")
	}
	var dbMs, writes, searches float64
	var untimed []string
	for _, key := range mixWeekKeys(requests) {
		ms, _, ok := times.of(key)
		if !ok && requests[key] > 0 {
			untimed = append(untimed, key.method+" "+key.route)
		}
		dbMs += requests[key] * r.share(key).agents() * ms
		if key.method != http.MethodGet && key.method != http.MethodHead {
			writes += requests[key] * r.share(key).agents()
		}
		if slices.Contains(mixSearchRoutes, key) {
			searches += requests[key] * r.share(key).agents()
		}
	}
	switch {
	case len(untimed) > 0:
		why = append(why, plural(len(untimed), "route")+" with no database time")
		dbMs = 0
	case span.agents > 0:
		dbMs /= span.agents
	default:
		dbMs = 0
	}
	return mixWeekHour{
		Hour:             r.day.Add(time.Duration(hour) * time.Hour),
		Counted:          len(why) == 0,
		Why:              why,
		CounterMinutes:   span.counter,
		ConnectedMinutes: span.connected,
		DownMinutes:      span.down,
		Connected:        span.agents,
		Requests:         mixWeekSum(requests),
		DBMsPerAgent:     dbMs,
		WritesPerAgent:   span.perAgent(writes),
		SearchesPerAgent: span.perAgent(searches),
	}
}

func (r *mixWeekReading) takeLog() []mixWeekLogUsed {
	var used []mixWeekLogUsed
	for _, route := range r.doc.Routes {
		key := mixKey{route.Method, route.Route}
		counter := r.total[key]
		if route.Basis != mixBasisExact || slices.Contains(mixSocketRoutes(), key) || route.RequestsPerDay <= counter {
			continue
		}
		r.total[key] = route.RequestsPerDay
		used = append(used, mixWeekLogUsed{Day: r.day, Method: route.Method, Route: route.Route, Counter: counter, Log: route.RequestsPerDay})
	}
	return used
}

func judgeMixWeek(days []*mixWeekReading, fewAgentsUnder float64) (mixWeek, []string) {
	week := mixWeek{Schema: mixWeekSchema, From: days[0].day, To: days[len(days)-1].day.Add(mixDay), PeakOut: []mixWeekMinute{}, LogUsed: []mixWeekLogUsed{}}
	var failures []string
	var counted []*mixWeekReading
	for _, r := range days {
		span := r.span(0, mixWeekDayMinutes)
		why := span.why(mixWeekDayMinutes, mixWeekDayDownMax)
		if r.leftOut != "" {
			why = append(why, r.leftOut)
		}
		r.connected = span.agents
		if len(why) == 0 {
			counted = append(counted, r)
			if mixWeekSum(r.total) == 0 {
				failures = append(failures, fmt.Sprintf("the counter's increase names no request on %s, though the counter has %d of its minutes", r.day.Format(time.DateOnly), span.counter))
			}
			week.LogUsed = append(week.LogUsed, r.takeLog()...)
		}
		week.CaptureSHA256 = append(week.CaptureSHA256, r.sha256)
		week.Days = append(week.Days, mixWeekDay{
			Day:              r.day,
			Counted:          len(why) == 0,
			Why:              why,
			CounterMinutes:   span.counter,
			ConnectedMinutes: span.connected,
			DownMinutes:      span.down,
			Connected:        span.agents,
			FewAgents:        span.connected > 0 && span.agents < fewAgentsUnder,
		})
	}
	if len(days) > 1 && len(counted) < mixWeekDaysNeeded {
		failures = append(failures, fmt.Sprintf("%d of %d days count, and a week needs at least %d", len(counted), len(days), mixWeekDaysNeeded))
	}

	times := mixWeekTimesOf(counted)
	var peak, most, writes, searches *mixWeekHour
	for i, r := range days {
		for h := range r.hours {
			hour := r.hour(h, week.Days[i].Counted, times)
			week.Hours = append(week.Hours, hour)
			if !hour.Counted {
				continue
			}
			if hour.Requests == 0 {
				failures = append(failures, fmt.Sprintf("the counter's increase names no request in the hour from %s, though the counter has %d of its minutes", hour.Hour.Format(productionHourLayout), hour.CounterMinutes))
			}
			if peak == nil || hour.DBMsPerAgent > peak.DBMsPerAgent {
				peak = &hour
			}
			if most == nil || hour.Requests > most.Requests {
				most = &hour
			}
			if hour.WritesPerAgent > 0 && (writes == nil || hour.WritesPerAgent > writes.WritesPerAgent) {
				writes = &hour
			}
			if hour.SearchesPerAgent > 0 && (searches == nil || hour.SearchesPerAgent > searches.SearchesPerAgent) {
				searches = &hour
			}
		}
	}
	read := func(hour *mixWeekHour) (map[mixKey]float64, []mixWeekMinute) {
		day, out := days[int(hour.Hour.Sub(week.From)/mixDay)], []mixWeekMinute{}
		for minute := range 60 {
			if why := day.out(hour.Hour.Hour()*60 + minute); why != "" {
				out = append(out, mixWeekMinute{Minute: minute, Why: why})
			}
		}
		return day.hours[hour.Hour.Hour()], out
	}
	var atPeak, atWrites, atSearches map[mixKey]float64
	if peak == nil {
		failures = append(failures, fmt.Sprintf("no hour of %s counts", plural(len(days), "day")))
	} else {
		var out []mixWeekMinute
		week.PeakHour, week.MostRequestsHour = peak.Hour, most.Hour
		atPeak, out = read(peak)
		week.PeakOut = append(week.PeakOut, out...)
	}
	if writes != nil {
		week.MostWritesHour = writes.Hour
		atWrites, week.MostWritesOut = read(writes)
	}
	if searches != nil {
		week.MostSearchesHour = searches.Hour
		atSearches, week.MostSearchesOut = read(searches)
	}

	requests := map[mixKey]float64{}
	for _, r := range counted {
		for _, route := range r.doc.Routes {
			if slices.Contains(mixSearchRoutes, mixKey{route.Method, route.Route}) {
				week.SearchErrors.add(route.RequestsPerDay/float64(len(counted)), route.Statuses["5xx"]/float64(len(counted)))
			}
		}
		for _, readings := range append(r.hours[:], r.total) {
			for key, n := range readings {
				requests[key] += n
			}
		}
	}
	var untimed []string
	for _, key := range mixWeekKeys(requests) {
		if requests[key] == 0 {
			continue
		}
		ms, from, ok := times.of(key)
		if !ok {
			untimed = append(untimed, fmt.Sprintf("%s %s (family %s)", key.method, key.route, mixWeekFamily(key)))
		}
		ofDays := mixWeekRouteDays(key, counted)
		week.Routes = append(week.Routes, mixWeekRoute{
			Method:               key.method,
			Route:                key.route,
			DBMs:                 ms,
			DBMsFrom:             from,
			PeakRequests:         atPeak[key],
			MostWritesRequests:   atWrites[key],
			MostSearchesRequests: atSearches[key],
			MeanDay:              mixWeekMeanDay(ofDays),
			Days:                 ofDays[:1],
		})
	}
	week.OwnBusiest = mixWeekOwnBusiest(week, days)
	if len(untimed) > 0 {
		failures = append(failures, "no line of the captures of the days that count gives a database time to the route or to its family: "+strings.Join(untimed, ", "))
	}
	return week, failures
}

func mixWeekOwnBusiest(week mixWeek, days []*mixWeekReading) []mixWeekBusiest {
	row := func(name string, perAgent func(int, mixWeekHour) float64) mixWeekBusiest {
		busiest := mixWeekBusiest{Name: name}
		for i, h := range week.Hours {
			if !h.Counted {
				continue
			}
			n := perAgent(i, h)
			if n > busiest.MostPerAgent {
				busiest.MostPerAgent, busiest.MostHour = n, h.Hour
			}
			if h.Hour.Equal(week.PeakHour) {
				busiest.PeakPerAgent = n
			}
		}
		if busiest.PeakPerAgent > 0 {
			busiest.Ratio = new(busiest.MostPerAgent / busiest.PeakPerAgent)
		}
		return busiest
	}
	rows := []mixWeekBusiest{
		row(mixChosenByWrites, func(_ int, h mixWeekHour) float64 { return h.WritesPerAgent }),
		row(mixChosenBySearches, func(_ int, h mixWeekHour) float64 { return h.SearchesPerAgent }),
	}
	for _, route := range week.Routes {
		if key := (mixKey{route.Method, route.Route}); route.MeanDay.Requests > routeDailyJudged {
			rows = append(rows, row(key.method+" "+key.route, func(i int, h mixWeekHour) float64 {
				day := days[i/24]
				return day.hours[i%24][key] * day.share(key).agents() / h.Connected
			}))
		}
	}
	return rows
}

func mixWeekRouteDays(key mixKey, counted []*mixWeekReading) []mixWeekRouteDay {
	days := make([]mixWeekRouteDay, len(counted))
	for i, r := range counted {
		requests, share := r.total[key], r.share(key)
		days[i] = mixWeekRouteDay{Day: r.day, mixWeekMean: mixWeekMean{Requests: requests, AgentsPerConnected: requests * share.agents() / r.connected,
			Browsers: requests * share[mixGroupBrowsers], Once: requests * share[mixGroupOnce]}}
	}
	return days
}

func mixWeekMeanDay(days []mixWeekRouteDay) mixWeekMean {
	var mean mixWeekMean
	n := float64(len(days))
	for _, day := range days {
		mean.Requests += day.Requests / n
		mean.AgentsPerConnected += day.AgentsPerConnected / n
		mean.Browsers += day.Browsers / n
		mean.Once += day.Once / n
	}
	return mean
}

func mixWeekLeftOut(text string) (day, why string, err error) {
	day, rest, _ := strings.Cut(text, " ")
	link, reason, _ := strings.Cut(rest, " ")
	if _, err := time.Parse(time.DateOnly, day); err != nil || !strings.Contains(link, "://") || strings.TrimSpace(reason) == "" {
		return "", "", errors.New("it is not '<YYYY-MM-DD> <link to the record> <reason>'")
	}
	return day, fmt.Sprintf("left out by the operator: %s (%s)", strings.TrimSpace(reason), link), nil
}

func runMixWeek(args []string) error {
	return mixWeekCommand(context.Background(), args, googleTokenSource)
}

func mixWeekCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("mix-week", "", "")
	var captures, once []string
	leftOut := map[string]string{}
	fs.Func("capture", "a day's mix-<day>.json of loadgen mix-fetch, a whole UTC day; repeatable, one for each day from the first to the last (required)", func(v string) error {
		captures = append(captures, v)
		return nil
	})
	out := fs.String("out", "", "the directory that mix-week-<first day>-<last day>.json and MIX-WEEK-<first day>-<last day>.md are written to (required)")
	prometheusAPI := fs.String("prometheus-api", "", "the Managed Prometheus query base, down to .../location/global/prometheus of the project (required)")
	selector := fs.String("requests-selector", "", "the series selector of Dispatch's request counter, "+productionRequestCounter+", for example "+productionRequestCounter+"{namespace=\"<namespace>\"}; the command sums its increase by method and route (required)")
	connectedQuery := fs.String("connected-query", "", "the PromQL query answering one series, the highest number of connected agents that any one listener gives, for example max(max_over_time(envoy_active_sessions{job=\"<listener's job>\"}[1m])); without the range, a gap of up to five minutes keeps the last value and is not seen (required)")
	dispatchDown := fs.String("dispatch-down-query", "", "the PromQL query answering one series, 1 in each minute in which Dispatch had no available pod and 0 in each other minute, for example (max(max_over_time(kube_deployment_status_replicas_available{deployment=\"<deployment>\"}[1m])) or vector(0)) < bool 1 (required)")
	listenerDown := fs.String("listener-down-query", "", "the PromQL query answering one series, 1 in each minute in which no listener answered and 0 in each other minute, for example (max(max_over_time(up{job=\"<listener's job>\"}[1m])) or vector(0)) < bool 1 (required)")
	fewAgentsUnder := fs.Float64("few-agents-under", 0, "the mean number of connected agents under which a day is named as one with few agents; such a day still counts (required)")
	fs.Func("once", "a client whose requests count once and as no agent's, by the product of its user agent; repeatable", func(v string) error {
		once = append(once, v)
		return nil
	})
	fs.Func("leave-out", "a day that does not count because a pause, a stop or a spending limit took agents away: '<YYYY-MM-DD> <link to the record> <reason>'; repeatable", func(v string) error {
		day, why, err := mixWeekLeftOut(v)
		if err != nil {
			return err
		}
		if leftOut[day] != "" {
			return errors.New("its day is given twice")
		}
		leftOut[day] = why
		return nil
	})
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen mix-week -capture <mix-<day>.json>... -out <dir> -prometheus-api <url> -requests-selector <selector> -connected-query <PromQL> -dispatch-down-query <PromQL> -listener-down-query <PromQL> -few-agents-under <n> [-once <client>]... [-leave-out <day, link and reason>]...")
		_, _ = fmt.Fprintf(fs.Output(), "Decides which days and hours of a week count (at least %d%% of the minutes of the request counter and of the connected\n", mixWeekCoveredPercent)
		_, _ = fmt.Fprintf(fs.Output(), "agents; at most %d minutes of downtime in a day and %d in an hour) and which hour is the peak hour: the one in which\n", mixWeekDayDownMax, mixWeekHourDownMax)
		_, _ = fmt.Fprintln(fs.Output(), "the agents' requests have the most estimated database time for each connected agent. It writes a table of every hour,")
		_, _ = fmt.Fprintln(fs.Output(), "and the week's file with each route's peak hour, mean day and counted days. In a day, a route that the day's capture reads whole")
		_, _ = fmt.Fprintln(fs.Output(), "has the larger of the counter's increase and its log lines. The file also gives, from the same counter and shares, the hour")
		_, _ = fmt.Fprintln(fs.Output(), "in which the agents write most (most_writes_hour: each method but GET and HEAD) and the one in which they search most")
		_, _ = fmt.Fprintln(fs.Output(), "(most_searches_hour), each for each connected agent and among the hours that count, with its minutes to leave out and each")
		_, _ = fmt.Fprintln(fs.Output(), "route's requests, for the steps after the judged hour; and own_busiest, each judged route beside its own busiest hour.")
		_, _ = fmt.Fprintln(fs.Output(), "It takes one day alone too. When no peak hour can be")
		_, _ = fmt.Fprintf(fs.Output(), "given, as with fewer than %d counted days of several, it writes the table alone and exits 1.\n", mixWeekDaysNeeded)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case len(captures) == 0:
		return errors.New("-capture is required: the capture of each day")
	case *out == "":
		return errors.New("-out is required: the directory the week is written to")
	case *prometheusAPI == "":
		return errors.New("-prometheus-api is required: the Managed Prometheus query base")
	case *selector == "":
		return errors.New("-requests-selector is required: the series selector of " + productionRequestCounter)
	case *connectedQuery == "":
		return errors.New("-connected-query is required: the PromQL query of the connected agents")
	case *dispatchDown == "":
		return errors.New("-dispatch-down-query is required: the PromQL query of the minutes in which Dispatch had no available pod")
	case *listenerDown == "":
		return errors.New("-listener-down-query is required: the PromQL query of the minutes in which no listener answered")
	case *fewAgentsUnder <= 0:
		return errors.New("-few-agents-under is required: a number of connected agents above 0")
	}
	if err := checkMixOnce(once); err != nil {
		return err
	}
	slices.Sort(once)
	days, err := readMixWeekCaptures(captures, once, leftOut)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	queries := map[string]string{
		"requests_minutes": "count(count_over_time(" + *selector + "[1m]))",
		"requests_hours":   "sum by (method, route) (increase(" + *selector + "[1h]))",
		"requests_days":    "sum by (method, route) (increase(" + *selector + "[24h]))",
		"connected":        *connectedQuery,
		"dispatch_down":    *dispatchDown,
		"listener_down":    *listenerDown,
	}
	reader := mixWeekReader{client: &http.Client{Timeout: 2 * time.Minute}, base: *prometheusAPI, tokens: tokens, days: days}
	if err := reader.readAll(ctx, queries); err != nil {
		return err
	}
	week, failures := judgeMixWeek(days, *fewAgentsUnder)
	week.Queries, week.Once = queries, once

	name := days[0].day.Format(time.DateOnly) + "-" + days[len(days)-1].day.Format(time.DateOnly)
	path := filepath.Join(*out, "mix-week-"+name+".json")
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "MIX-WEEK-"+name+".md"), []byte(renderMixWeekMarkdown(week, days, failures)), 0o644); err != nil {
		return err
	}
	if len(failures) > 0 {
		return fmt.Errorf("MIX-WEEK-%s.md gives no peak hour, so no mix-week file was written: %s", name, strings.Join(failures, "; "))
	}
	if err := writeIndentedJSON(path, week); err != nil {
		return err
	}
	newLogger("mix-week").Printf("wrote %s and MIX-WEEK-%s.md: the peak hour is %s and the hour with the most requests %s; %s", path, name, week.PeakHour.Format(productionHourLayout), week.MostRequestsHour.Format(productionHourLayout), strings.Join(week.stepLines(), "; "))
	return nil
}

func (w mixWeek) stepLines() []string {
	var lines []string
	for _, step := range []struct {
		by, does string
		hour     time.Time
	}{{mixChosenByWrites, "write", w.MostWritesHour}, {mixChosenBySearches, "search", w.MostSearchesHour}} {
		line := fmt.Sprintf("the hour in which the agents %s most for each connected agent is %s", step.does, step.hour.Format(productionHourLayout))
		switch choice, err := w.choiceOf(step.hour); {
		case step.hour.IsZero():
			line = fmt.Sprintf("the agents %s in no hour that counts, so no step after the judged hour is for their %s", step.does, step.by)
		case err == nil && choice.by == mixChosenByDBTime:
			line += ", the peak hour itself, so no second step is needed for it"
		case err == nil && choice.by != step.by:
			line += fmt.Sprintf(", the one of the most %s too, so one step answers both", choice.by)
		}
		lines = append(lines, line)
	}
	return lines
}

func renderMixWeekMarkdown(week mixWeek, days []*mixWeekReading, failures []string) string {
	var b strings.Builder
	yes := map[bool]string{true: "yes", false: "no"}
	reasons := func(why []string) string { return strings.ReplaceAll(strings.Join(why, "; "), "|", "\\|") }
	fmt.Fprintf(&b, "# The hours of %s to %s\n\n", week.From.Format(time.DateOnly), days[len(days)-1].day.Format(time.DateOnly))
	b.WriteString("Written by `loadgen mix-week`. Every hour and day is in UTC. The requests are those of all clients, without `unmatched` and `refused`.\n\n")

	b.WriteString("## Hours\n\n| hour | counts | minutes of the counter | minutes of the agents | minutes down | connected agents | requests | database ms for each agent | writes for each agent | searches for each agent | why it does not count |\n")
	b.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, h := range week.Hours {
		dbMs := "-"
		if h.DBMsPerAgent > 0 {
			dbMs = fmt.Sprintf("%.2f", h.DBMsPerAgent)
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %.1f | %.0f | %s | %.4g | %.4g | %s |\n",
			h.Hour.Format(productionHourLayout), yes[h.Counted], h.CounterMinutes, h.ConnectedMinutes, h.DownMinutes, h.Connected, h.Requests, dbMs, h.WritesPerAgent, h.SearchesPerAgent, reasons(h.Why))
	}

	b.WriteString("\n## Days\n\nThe counter's increase is read once over the day and once over each hour. The two differ by what the read stretches to the ends of each range.\n")
	b.WriteString("On a day that counts, a route that its capture reads whole has the larger of the counter's increase and its log lines in the requests of the day, and so in its mean day.\n\n")
	b.WriteString("| day | counts | few agents | minutes of the counter | minutes of the agents | minutes down | connected agents | requests of the day | requests of its 24 hours | why it does not count |\n")
	b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for i, d := range week.Days {
		var hours float64
		for _, h := range week.Hours[i*24 : (i+1)*24] {
			hours += h.Requests
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %d | %.1f | %.0f | %.0f | %s |\n",
			d.Day.Format(time.DateOnly), yes[d.Counted], yes[d.FewAgents], d.CounterMinutes, d.ConnectedMinutes, d.DownMinutes, d.Connected, mixWeekSum(days[i].total), hours, reasons(d.Why))
	}

	if len(week.LogUsed) > 0 {
		b.WriteString("\n## Routes that take the log's number\n\n| day | route | requests by the counter | lines of the log |\n| --- | --- | ---: | ---: |\n")
		for _, used := range week.LogUsed {
			fmt.Fprintf(&b, "| %s | %s | %.1f | %.0f |\n", used.Day.Format(time.DateOnly), mdCell(used.Method+" "+used.Route), used.Counter, used.Log)
		}
	}

	groups := []string{mixGroupAgents, mixGroupDaemon, mixGroupUnknown, mixGroupBrowsers, mixGroupOnce}
	b.WriteString("\n## Clients\n\nThe share of each kind of client in the day's requests. `daemon` and `unknown` count as agents' requests.\n")
	fmt.Fprintf(&b, "A route's shares are those of its lines in the day's capture: the sampled minutes, or the whole day for a route with fewer than %d requests a day. A route with no line counts as the agents'.\n\n", mixExactBelow)
	b.WriteString("| day | " + strings.Join(groups, " | ") + " |\n| --- |" + strings.Repeat(" ---: |", len(groups)) + "\n")
	for _, day := range days {
		all := mixWeekSum(day.total)
		if all == 0 {
			continue
		}
		fmt.Fprintf(&b, "| %s |", day.day.Format(time.DateOnly))
		for _, group := range groups {
			var requests float64
			for _, key := range mixWeekKeys(day.total) {
				requests += day.total[key] * day.share(key)[group]
			}
			fmt.Fprintf(&b, " %.1f%% |", 100*requests/all)
		}
		b.WriteString("\n")
	}

	b.WriteString("\n## Peak hour\n\n")
	if len(failures) > 0 {
		b.WriteString("None is given:\n\n")
		for _, failure := range failures {
			fmt.Fprintf(&b, "- %s\n", failure)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "- The peak hour, with the most database time for each connected agent: **%s**.\n", week.PeakHour.Format(productionHourLayout))
	fmt.Fprintf(&b, "- The hour with the most requests of all clients: %s.\n", week.MostRequestsHour.Format(productionHourLayout))
	for _, line := range week.stepLines() {
		fmt.Fprintf(&b, "- %s.\n", strings.ToUpper(line[:1])+line[1:])
	}
	for _, choice := range week.choices() {
		for _, minute := range choice.out {
			fmt.Fprintf(&b, "- Minute %d of the hour %s, chosen by %s, is out: %s.\n", minute.Minute, choice.hour.Format(productionHourLayout), choice.by, minute.Why)
		}
	}
	fmt.Fprintf(&b, "\n## Each judged route beside its own busiest hour\n\nThe agents' requests for each connected agent, in the peak hour and in the hour that counts with the most of them: all their writes, all their searches, and each route of more than %d requests on the mean day, which is judged alone. A row with none in the peak hour has no ratio.\n\n", routeDailyJudged)
	b.WriteString("| route or kind | for each agent in the peak hour | for each agent in its own busiest hour | that hour | ratio |\n| --- | ---: | ---: | --- | ---: |\n")
	for _, row := range week.OwnBusiest {
		hour, ratio := "none", "none in the peak hour"
		if !row.MostHour.IsZero() {
			hour = row.MostHour.Format(productionHourLayout)
		}
		if row.Ratio != nil {
			ratio = fmt.Sprintf("%.2f", *row.Ratio)
		}
		fmt.Fprintf(&b, "| %s | %.4g | %.4g | %s | %s |\n", mdCell(row.Name), row.PeakPerAgent, row.MostPerAgent, hour, ratio)
	}
	return b.String()
}
