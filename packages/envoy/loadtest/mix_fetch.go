package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const mixDay = mixSampleWindows * mixSampleSlot

const mixTopKeys = 20

const mixSessionsStep = 60 * time.Second

func mixSampleStarts(from time.Time) []time.Time {
	rng := rand.New(rand.NewPCG(mixSampleSeed, 0))
	span := int((mixSampleSlot - mixSampleWindow) / time.Second)
	starts := make([]time.Time, mixSampleWindows)
	for i := range starts {
		offset := time.Duration(rng.IntN(span+1)) * time.Second
		starts[i] = from.Add(time.Duration(i)*mixSampleSlot + offset).UTC()
	}
	return starts
}

type mixKey struct{ method, route string }

type mixTally struct {
	requests float64
	callers  map[string]struct{}
}

func (t *mixTally) add(weight float64, caller string) {
	t.requests += weight
	t.callers[caller] = struct{}{}
}

func (t *mixTally) count() mixCount { return mixCount{Requests: t.requests, Callers: len(t.callers)} }

func tallyOf[K comparable](m map[K]*mixTally, k K) *mixTally {
	t := m[k]
	if t == nil {
		t = &mixTally{callers: map[string]struct{}{}}
		m[k] = t
	}
	return t
}

type mixHole struct {
	name   string
	counts map[string]float64
	total  float64
}

type mixRouteTally struct {
	basis           mixBasis
	requests        float64
	hours           mixHours
	statuses        map[string]float64
	notModified     float64
	callerKinds     map[string]*mixTally
	agents          map[userAgent]*mixTally
	credentials     map[string]*mixTally
	holes           []*mixHole
	bytes           []int64
	forms           map[string]*mixForm
	searchShapes    map[string]float64
	readForms       map[string]float64
	socketEnded     float64
	lifetimeSeconds float64
	lifetimesMS     []int64
	dbMs            mixDBMs
}

func newMixRouteTally(basis mixBasis) *mixRouteTally {
	return &mixRouteTally{
		basis:        basis,
		statuses:     map[string]float64{},
		callerKinds:  map[string]*mixTally{},
		agents:       map[userAgent]*mixTally{},
		credentials:  map[string]*mixTally{},
		forms:        map[string]*mixForm{},
		searchShapes: map[string]float64{},
		readForms:    map[string]float64{},
	}
}

type mixTallies struct {
	basis  mixBasis
	routes map[mixKey]*mixRouteTally
}

func newMixTallies(basis mixBasis) *mixTallies {
	return &mixTallies{basis: basis, routes: map[mixKey]*mixRouteTally{}}
}

var mixSocketRoutes = sync.OnceValue(func() []mixKey {
	var out []mixKey
	for _, route := range familyMounts(familyWebsockets) {
		out = append(out, mixKey{route.Method, route.Pattern})
	}
	return out
})

func (m *mixTallies) add(line requestLine, weight float64) {
	key := mixKey{line.Method, line.Route}
	t := m.routes[key]
	if t == nil {
		t = newMixRouteTally(m.basis)
		m.routes[key] = t
	}
	hour := line.At.UTC().Hour()
	t.requests += weight
	t.hours[hour] += weight
	t.statuses[fmt.Sprintf("%dxx", line.Status/100)] += weight
	if line.Status == http.StatusNotModified {
		t.notModified += weight
	}
	caller := line.CallerKind + "\x00" + line.Caller
	tallyOf(t.callerKinds, line.CallerKind).add(weight, caller)
	tallyOf(t.agents, parseUserAgent(line.UserAgent)).add(weight, caller)
	if line.Credential != "" {
		kind, _, _ := strings.Cut(line.Credential, ":")
		tallyOf(t.credentials, kind).add(weight, caller)
	}
	for i, hole := range pathHoles(line.Route, line.Path) {
		if i == len(t.holes) {
			t.holes = append(t.holes, &mixHole{name: hole.Key, counts: map[string]float64{}})
		}
		t.holes[i].counts[hole.Value] += weight
		t.holes[i].total += weight
	}
	t.bytes = append(t.bytes, line.Bytes)
	if forms := routeForms[line.Method+" "+line.Route]; forms != nil {
		name := formOf(forms, line.Bytes)
		f := t.forms[name]
		if f == nil {
			f = &mixForm{Form: name}
			t.forms[name] = f
		}
		f.PerDay += weight
		f.PerHour[hour] += weight
	}
	if line.SearchShape != "" {
		t.searchShapes[line.SearchShape] += weight
	}
	if line.ReadShape != "" {
		t.readForms[line.ReadShape] += weight
	}
	if line.HasDBMs {
		t.dbMs.Lines++
		t.dbMs.TotalMs += float64(line.DBMs)
	}
	if slices.Contains(mixSocketRoutes(), key) && line.Status == http.StatusSwitchingProtocols {
		t.socketEnded += weight
		t.lifetimeSeconds += weight * float64(line.ElapsedMS) / 1000
		t.lifetimesMS = append(t.lifetimesMS, line.ElapsedMS)
	}
}

func formOf(forms []routeForm, bytes int64) string {
	other := ""
	for _, form := range forms {
		switch {
		case form.BelowBytes == 0:
			other = form.Name
		case bytes < form.BelowBytes:
			return form.Name
		}
	}
	return other
}

func (m *mixTallies) estimate(method, pattern string) float64 {
	var sum float64
	for key, t := range m.routes {
		if key.route == pattern && (method == "" || key.method == method) {
			sum += t.requests
		}
	}
	return sum
}

// mixLine also gives the line's path as the log holds it, before the redactor.
func mixLine(red *redactor, entry loggingEntry) (line requestLine, path string, err error) {
	fields, err := parseLineFields(entry.line())
	if err != nil {
		return requestLine{}, "", err
	}
	if i := slices.IndexFunc(fields, func(field lineField) bool { return field.Key == "path" }); i >= 0 {
		path = fields[i].Value
	}
	line, err = requestLineOf(entry.Timestamp, red.fields(fields))
	return line, path, err
}

func (lr *loggingReader) readMixLines(ctx context.Context, red *redactor, filter string, unparsed *int64, each func(requestLine)) error {
	return lr.readMixPaths(ctx, red, filter, unparsed, func(line requestLine, _ string) { each(line) })
}

func (lr *loggingReader) readMixPaths(ctx context.Context, red *redactor, filter string, unparsed *int64, each func(line requestLine, path string)) error {
	return lr.read(ctx, filter, loggingPageSize, func(entries []loggingEntry) bool {
		for _, entry := range entries {
			line, path, err := mixLine(red, entry)
			if err != nil {
				*unparsed++
				continue
			}
			each(line, path)
		}
		return true
	})
}

func (m *mixTallies) mixRoutes() []mixRoute {
	routes := make([]mixRoute, 0, len(m.routes))
	for key, t := range m.routes {
		routes = append(routes, t.mixRoute(key))
	}
	slices.SortFunc(routes, func(a, b mixRoute) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	return routes
}

func (t *mixRouteTally) mixRoute(key mixKey) mixRoute {
	class := classifyRoute(key.method, key.route)
	route := mixRoute{
		Method:          key.method,
		Route:           key.route,
		Family:          class.Family,
		Kind:            class.Kind,
		RequestsPerDay:  t.requests,
		Basis:           t.basis,
		RequestsPerHour: t.hours,
		Statuses:        t.statuses,
		Conditional:     t.notModified > 0,
		CallerKinds:     map[string]float64{},
		Peers: mixPeers{
			CallerKinds: map[string]mixCount{},
			Credentials: map[string]mixCount{},
			RoomSchema:  mixUnavailable,
			Issuer:      mixUnavailable,
		},
		AnswerBytes: mixBytes{P50: quantileInt(t.bytes, 0.5), P95: quantileInt(t.bytes, 0.95)},
	}
	if t.requests > 0 {
		route.NotModifiedShare = t.notModified / t.requests
	}
	for kind, tally := range t.callerKinds {
		route.CallerKinds[kind] = tally.requests
		route.Peers.CallerKinds[kind] = tally.count()
	}
	for kind, tally := range t.credentials {
		route.Peers.Credentials[kind] = tally.count()
	}
	route.UserAgents = []mixAgent{}
	route.Peers.Agents = []mixAgent{}
	for ua, tally := range t.agents {
		agent := mixAgent{Product: ua.Product, Version: ua.Version, Requests: tally.requests, Callers: len(tally.callers)}
		route.UserAgents = append(route.UserAgents, agent)
		if !ua.Browser {
			route.Peers.Agents = append(route.Peers.Agents, agent)
		}
	}
	sortAgents(route.UserAgents)
	sortAgents(route.Peers.Agents)
	for _, hole := range t.holes {
		route.Keys = append(route.Keys, hole.spread())
	}
	for _, form := range routeForms[key.method+" "+key.route] {
		f := mixForm{Form: form.Name}
		if counted := t.forms[form.Name]; counted != nil {
			f = *counted
		}
		route.Forms = append(route.Forms, f)
	}
	if class.Kind == kindRead {
		route.Modeled = append(route.Modeled, mixModeledQuery)
	} else {
		route.Modeled = append(route.Modeled, mixModeledBody)
	}
	if class.Family == familySearch {
		route.Modeled = append(route.Modeled, mixModeledSearchText)
	}
	if len(t.searchShapes) > 0 {
		route.SearchShapes = t.searchShapes
	}
	if t.dbMs.Lines > 0 {
		counted := t.dbMs
		route.DBMs = &counted
	}
	return route
}

func sortAgents(agents []mixAgent) {
	slices.SortFunc(agents, func(a, b mixAgent) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Product, b.Product), cmp.Compare(a.Version, b.Version))
	})
}

func (h *mixHole) spread() mixKeySpread {
	keys := make([]string, 0, len(h.counts))
	for key := range h.counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(h.counts[b], h.counts[a]), cmp.Compare(a, b))
	})
	spread := mixKeySpread{Hole: h.name, Top: []mixKeyWeight{}, Distinct: len(keys)}
	rest := h.total
	for _, key := range keys[:min(len(keys), mixTopKeys)] {
		spread.Top = append(spread.Top, mixKeyWeight{Key: key, Weight: h.counts[key] / h.total})
		rest -= h.counts[key]
	}
	if rest > 0 {
		spread.RestWeight = rest / h.total
	}
	return spread
}

func quantileInt(values []int64, q float64) int64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return nearestRank(values, q)
}

func (m *mixTallies) mixSockets() []mixSocket {
	sockets := make([]mixSocket, 0, len(mixSocketRoutes()))
	for _, key := range mixSocketRoutes() {
		socket := mixSocket{Route: key.route}
		if t := m.routes[key]; t != nil {
			socket.EndedPerDay = t.socketEnded
			socket.MeanConcurrent = t.lifetimeSeconds / mixDay.Seconds()
			socket.LifetimeP50Seconds = float64(quantileInt(t.lifetimesMS, 0.5)) / 1000
			socket.LifetimeP95Seconds = float64(quantileInt(t.lifetimesMS, 0.95)) / 1000
		}
		sockets = append(sockets, socket)
	}
	return sockets
}

func mixSessionsOf(query string, points []promPoint, routes []mixRoute) mixSessions {
	s := mixSessions{Metric: query}
	var daySum float64
	var hourSum [24]float64
	var hourN [24]int
	for _, p := range points {
		hour := p.At.UTC().Hour()
		daySum += p.Value
		hourSum[hour] += p.Value
		hourN[hour]++
		s.Day.Peak = max(s.Day.Peak, p.Value)
		s.Hours[hour].Peak = max(s.Hours[hour].Peak, p.Value)
	}
	if len(points) > 0 {
		s.Day.Mean = daySum / float64(len(points))
	}
	var dayPolls float64
	var hourPolls [24]float64
	for _, route := range routes {
		if route.Family != familyAnswersPoll {
			continue
		}
		dayPolls += route.RequestsPerDay
		for hour, n := range route.RequestsPerHour {
			hourPolls[hour] += n
		}
	}
	s.Day.AnswersPollsPerSecond = dayPolls / mixDay.Seconds()
	for hour := range s.Hours {
		if hourN[hour] > 0 {
			s.Hours[hour].Mean = hourSum[hour] / float64(hourN[hour])
		}
		s.Hours[hour].AnswersPollsPerSecond = hourPolls[hour] / time.Hour.Seconds()
	}
	return s
}

func mixCanonicalSHA256(doc mixDocument) (string, error) {
	doc.Source.SHA256 = ""
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return sha256Hex(b), nil
}

const (
	mixMinuteApart = 0.6
	mixTotalApart  = 0.05
	mixLinesApart  = 10
)

type mixCounter struct {
	query   string
	minutes map[int64]float64
	changes map[int64]float64
}

type mixReadMinute struct {
	start time.Time
	lines int64
}

type mixCounterCheck struct {
	Query          string  `json:"query"`
	Minutes        int     `json:"minutes"`
	WithoutCounter int     `json:"without_counter"`
	ServerChanged  int     `json:"server_changed,omitempty"`
	Lines          int64   `json:"lines"`
	Requests       float64 `json:"requests"`
}

func readMixCounter(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, selector string, from, to time.Time) (*mixCounter, error) {
	c := &mixCounter{query: "sum(increase(" + selector + "[1m]))", minutes: map[int64]float64{}, changes: map[int64]float64{}}
	for _, read := range []struct {
		query string
		into  map[int64]float64
	}{{c.query, c.minutes}, {serverChangesQuery(selector), c.changes}} {
		points, err := readPromRange(ctx, client, base, tokens, read.query, from.Add(time.Minute), to.Add(2*time.Minute), time.Minute)
		if err != nil {
			return nil, err
		}
		for _, p := range points {
			read.into[p.At.Unix()/60-1] = p.Value
		}
	}
	return c, nil
}

// serverChangesQuery counts the servers that were scraped in a minute or in the one before it, and
// not in both.
func serverChangesQuery(selector string) string {
	now := "group by (instance) (last_over_time(" + selector + "[1m]))"
	before := "group by (instance) (last_over_time(" + selector + "[1m] offset 1m))"
	return "count((" + now + " unless " + before + ") or (" + before + " unless " + now + ")) or vector(0)"
}

// serverChanged says whether a server started or stopped in the minute from start. A stopping
// server logs the end of each open socket after its last scrape, and the first scrape of a new one
// is no increase, so the counter then lacks requests that the log has.
func (c *mixCounter) serverChanged(start time.Time) bool {
	first, last := start.Unix()/60, start.Add(time.Minute-time.Second).Unix()/60
	for minute := first; minute <= last+1; minute++ {
		if c.changes[minute] > 0 {
			return true
		}
	}
	return false
}

func (c *mixCounter) requests(start time.Time) (float64, bool) {
	minute, into := start.Unix()/60, float64(start.Unix()%60)/60
	first, ok := c.minutes[minute]
	if into == 0 {
		return first, ok
	}
	second, both := c.minutes[minute+1]
	return first*(1-into) + second*into, ok && both
}

func (c *mixCounter) compare(minutes []mixReadMinute, each bool) (*mixCounterCheck, error) {
	check := &mixCounterCheck{Query: c.query}
	far, first := 0, ""
	for _, m := range minutes {
		requests, ok := c.requests(m.start)
		if !ok {
			check.WithoutCounter++
			continue
		}
		check.Minutes++
		check.Lines += m.lines
		check.Requests += requests
		if !each || math.Abs(float64(m.lines)-requests) <= mixMinuteApart*requests+mixLinesApart {
			continue
		}
		if float64(m.lines) > requests && c.serverChanged(m.start) {
			check.ServerChanged++
			continue
		}
		if far++; far == 1 {
			first = fmt.Sprintf("the minute from %s has %d lines, and the counter %.0f requests", m.start.UTC().Format(time.RFC3339), m.lines, requests)
		}
	}
	switch {
	case check.Minutes == 0:
		return check, fmt.Errorf("the request counter %s has no value for any of the %d minutes read", c.query, len(minutes))
	case far > 0:
		return check, fmt.Errorf("%d of the %d minutes read have lines far from those of the request counter: %s", far, check.Minutes, first)
	case math.Abs(float64(check.Lines)-check.Requests) > mixTotalApart*check.Requests+mixLinesApart:
		return check, fmt.Errorf("the %d minutes read have %d lines, more than %g%% from the %.0f of the request counter", check.Minutes, check.Lines, 100*mixTotalApart, check.Requests)
	}
	return check, nil
}

func (c *mixCounter) short(_ context.Context, from time.Time, lines []int64) ([]mixWeekMinute, error) {
	var out []mixWeekMinute
	for i, n := range lines {
		if requests, ok := c.requests(from.Add(time.Duration(i) * time.Minute)); ok && float64(n) < requests-mixMinuteApart*requests-mixLinesApart {
			out = append(out, mixWeekMinute{Minute: i, Why: fmt.Sprintf("the log has %d lines and the counter %.0f", n, requests)})
		}
	}
	return out, nil
}

func writeMixSchedule(ctx context.Context, lr *loggingReader, view string, hour time.Time, week *mixWeek, counter *mixCounter, path string) (mixScheduleDocument, string, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return mixScheduleDocument{}, "", err
	}
	sched, err := captureMixSchedule(ctx, lr, view, hour, week, counter.short)
	if err != nil || sched.Total == 0 {
		return sched, "", err
	}
	b, err := json.MarshalIndent(sched, "", "  ")
	if err != nil {
		return sched, "", err
	}
	b = append(b, '\n')
	return sched, sha256Hex(b), os.WriteFile(path, b, 0o644)
}

func runMixFetch(args []string) error {
	return mixFetchCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

func mixFetchCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := newCommandFlagSet("mix-fetch", "", "")
	fromFlag := fs.String("from", "", "the day's start, RFC3339 at a whole UTC hour (required without -whole-hour)")
	toFlag := fs.String("to", "", fmt.Sprintf("the day's end, RFC3339, %s after -from (required without -whole-hour)", mixDay))
	out := fs.String("out", "", "the directory mix-<day>.json and MIX-<day>.md, or mix-hour-<day>T<HH>.json, are written to (required)")
	view := fs.String("view", "", "the request-log view's resource name, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	project := fs.String("project", "", "the Google project whose Cloud Monitoring holds the container's log_entry_count and the listener's live sessions (required without -whole-hour)")
	sessionsQuery := fs.String("sessions-query", "", "the PromQL query answering one series, the listener's live sessions ("+mixSessionsMetric+"), for example sum(envoy_active_sessions{job=\"<listener's job>\"}) (required without -whole-hour)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	prometheusAPI := fs.String("prometheus-api", "", "the Managed Prometheus query base, down to .../location/global/prometheus of the project, for the live sessions and the request counter (required)")
	selector := fs.String("requests-selector", "", "the series selector of Dispatch's request counter, "+productionRequestCounter+
		"{...}: each minute read from the log is compared with its increase, and lines far from it make the file incomplete, "+
		"except too many in a minute in which a server started or stopped (required)")
	scheduleHours := fs.String("schedule-hours", "", "complete request-minute counts for comma-separated UTC hours 0 to 23, or all; writes schedule-<day>T<HH>.json beside the mix (default: no schedule pass)")
	wholeHour := fs.String("whole-hour", "", "read this one hour whole, RFC3339, in place of a day: writes mix-hour-<day>T<HH>.json, each route's requests by client, the median and p95 of its db_calls and answer bytes, the caller that alone sent more than half of them and the forms (read_shape) of its reads by client, "+
		fmt.Sprintf("beside those of the whole UTC day for a read with fewer than %d agents' lines in the hour; takes no -from", mixFormsHourLines)+", -to or -schedule-hours. From the same lines it writes mix-items-<day>T<HH>.json, each route's items with their requests, the median size of their answers as sent and how many of the requests came from clients that take no gzip, for -"+mixItemsFlag+" of a replay: it holds the log's keys, slugs and ids, so its owner alone may read it")
	weekPath := fs.String("week", "", "with -whole-hour: the week's file of loadgen mix-week, whose peak_hour, most_writes_hour or most_searches_hour it is, and no other; also writes schedule-<day>T<HH>.json, which sends the minutes that the file leaves out of that hour at factor 1 (loadgen mix-agents takes the peak hour's alone: the two others are sent at their mean rate)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen mix-fetch -from <t> -to <t+span> -out <dir> -view <view> -project <project> -sessions-query <PromQL> -requests-selector <selector> -prometheus-api <url>")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen mix-fetch -whole-hour <t> [-week <file>] -out <dir> -view <view> -requests-selector <selector> -prometheus-api <url>")
		_, _ = fmt.Fprintf(fs.Output(), "Reads the day's request lines from the request-log view as this process's Google identity: %d windows\n", mixSampleWindows)
		_, _ = fmt.Fprintf(fs.Output(), "of %s, one in each %s slot, every page of each, and an exact count of each mounted workload\n", mixSampleWindow, mixSampleSlot)
		_, _ = fmt.Fprintf(fs.Output(), "route whose sampled estimate is under %d a day, at most %d Logging requests a minute; writes the mix\n", mixExactBelow, loggingPerMinute)
		_, _ = fmt.Fprintln(fs.Output(), "document and its markdown. A read it cannot make whole makes the document incomplete, and exits 1 naming it.")
		_, _ = fmt.Fprintln(fs.Output(), "-schedule-hours also counts every request timestamp of each selected hour, separately from the sample.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *wholeHour != "" && (*fromFlag != "" || *toFlag != "" || *scheduleHours != ""):
		return errors.New("-whole-hour reads one hour alone: leave out -from, -to and -schedule-hours")
	case *wholeHour == "" && *weekPath != "":
		return errors.New("-week is for -whole-hour: the week is made from the days' captures, which a second read of a day would change")
	case *wholeHour == "" && (*fromFlag == "" || *toFlag == ""):
		return errors.New("-from and -to are required: the day's bounds, RFC3339")
	case *out == "":
		return errors.New("-out is required: the directory the mix is written to")
	case *view == "":
		return errors.New("-view is required: the request-log view's resource name")
	case *wholeHour == "" && *project == "":
		return errors.New("-project is required: the Google project whose Cloud Monitoring holds the day's series")
	case *wholeHour == "" && *sessionsQuery == "":
		return errors.New("-sessions-query is required: the PromQL query of the listener's live sessions")
	case *prometheusAPI == "":
		return errors.New("-prometheus-api is required: the Managed Prometheus query base of the live sessions and the request counter")
	case *selector == "":
		return errors.New("-requests-selector is required: the series selector of " + productionRequestCounter + ", with which the log's lines are compared")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	lr := &loggingReader{client: client, base: *loggingAPI, views: []string{*view}, pacing: pacing}
	if *wholeHour != "" {
		hour, err := time.Parse(time.RFC3339, *wholeHour)
		if err != nil {
			return fmt.Errorf("-whole-hour: %w", err)
		}
		if hour = hour.UTC(); !hour.Equal(hour.Truncate(time.Hour)) {
			return fmt.Errorf("-whole-hour must be a whole UTC hour: %s", hour.Format(time.RFC3339))
		}
		var week *mixWeek
		if *weekPath != "" {
			read, _, err := readMixWeek(*weekPath)
			if err != nil {
				return err
			}
			if _, err := read.choiceOf(hour); err != nil {
				return fmt.Errorf("-whole-hour %s is no hour that -week chooses: %w", hour.Format(time.RFC3339), err)
			}
			week = &read
		}
		if lr.tokens, err = tokenSource(ctx); err != nil {
			return err
		}
		counter, err := readMixCounter(ctx, client, *prometheusAPI, lr.tokens, *selector, hour, hour.Add(time.Hour))
		if err != nil {
			return err
		}
		return writeMixHour(ctx, lr, *view, hour, week, counter, *out)
	}
	from, err := time.Parse(time.RFC3339, *fromFlag)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	to, err := time.Parse(time.RFC3339, *toFlag)
	if err != nil {
		return fmt.Errorf("-to: %w", err)
	}
	from, to = from.UTC(), to.UTC()
	switch {
	case to.Sub(from) != mixDay:
		return fmt.Errorf("-to must be %s after -from, the sample's %d slots of %s, not %s", mixDay, mixSampleWindows, mixSampleSlot, to.Sub(from))
	case !from.Equal(from.Truncate(time.Hour)):
		return fmt.Errorf("-from must be a whole UTC hour, so each hour holds the same windows: %s", from.Format(time.RFC3339))
	}
	hoursToCount, err := parseMixScheduleHours(*scheduleHours, from)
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
	lr.tokens = tokens
	logger := newLogger("mix-fetch")

	logEntries, err := readLogEntryCount(ctx, client, *monitoringAPI, tokens, *project, from, to)
	if err != nil {
		return err
	}
	sessionPoints, err := readPromRange(ctx, client, *prometheusAPI, tokens, *sessionsQuery, from, to, mixSessionsStep)
	if err != nil {
		return err
	}

	counter, err := readMixCounter(ctx, client, *prometheusAPI, tokens, *selector, from, to)
	if err != nil {
		return err
	}

	red := newRedactor(false)
	weight := mixDay.Seconds() / (mixSampleWindows * mixSampleWindow).Seconds()
	starts := mixSampleStarts(from)
	tallies := newMixTallies(mixBasisSample)
	var incomplete []string
	var sampleLines, unparsed int64
	var hours mixHours
	var minutes []mixReadMinute
	for i, start := range starts {
		minute := mixReadMinute{start: start}
		filter := requestFilter + " " + timeFilter(start, start.Add(mixSampleWindow))
		err := lr.readMixLines(ctx, red, filter, &unparsed, func(line requestLine) {
			tallies.add(line, weight)
			sampleLines++
			minute.lines++
			hours[line.At.UTC().Hour()] += weight
		})
		if err != nil {
			incomplete = append(incomplete, fmt.Sprintf("the window at %s: %v", start.Format(time.RFC3339), err))
			logger.Printf("the window at %s is not read whole: %v", start.Format(time.RFC3339), err)
		} else {
			minutes = append(minutes, minute)
		}
		if (i+1)%12 == 0 {
			logger.Printf("read %d of %d windows: %d lines in %d pages", i+1, len(starts), sampleLines, lr.pages)
		}
	}

	compared, err := counter.compare(minutes, true)
	if err != nil {
		incomplete = append(incomplete, err.Error())
		logger.Printf("the sample is far from the request counter: %v", err)
	}
	logger.Printf("compared the lines of %d windows with the request counter: %d lines, %.0f requests; %d windows without a value of the counter, "+
		"%d with far more lines because a server started or stopped", compared.Minutes, compared.Lines, compared.Requests, compared.WithoutCounter, compared.ServerChanged)

	exact := newMixTallies(mixBasisExact)
	counted := map[mixKey]bool{}
	for _, mount := range workloadMounts() {
		if tallies.estimate(mount.Method, mount.Pattern) >= mixExactBelow {
			continue
		}
		counted[mixKey{mount.Method, mount.Pattern}] = true
		filter := requestFilter + " " + routeFilter(mount.Method, mount.Pattern) + " " + timeFilter(from, to)
		err := lr.readMixLines(ctx, red, filter, &unparsed, func(line requestLine) {
			if mountMatches(mount.Method, mount.Pattern, line.Method, line.Route) {
				exact.add(line, 1)
			}
		})
		if err != nil {
			name := mountPattern(mount)
			incomplete = append(incomplete, fmt.Sprintf("the exact count of %s: %v", name, err))
			logger.Printf("the exact count of %s is not read whole: %v", name, err)
		}
	}
	for key := range tallies.routes {
		if counted[key] || counted[mixKey{"", key.route}] {
			delete(tallies.routes, key)
		}
	}
	for key, t := range exact.routes {
		tallies.routes[key] = t
	}
	if len(tallies.routes) == 0 {
		incomplete = append(incomplete, fmt.Sprintf("%s holds no request line from %s to %s", *view, from.Format(time.RFC3339), to.Format(time.RFC3339)))
	}
	logger.Printf("counted %d routes exactly; %d Logging requests, %d pages, %d lines, %d that are no request line",
		len(counted), lr.requests, lr.pages, lr.lines, unparsed)

	doc := mixDocument{
		Schema:          mixSchema,
		FamiliesVersion: familiesVersion,
		Source: mixSource{
			View:   *view,
			From:   from,
			To:     to,
			Filter: requestFilter,
			Sample: mixSample{
				Windows:       mixSampleWindows,
				WindowSeconds: int(mixSampleWindow.Seconds()),
				SlotSeconds:   int(mixSampleSlot.Seconds()),
				Seed:          mixSampleSeed,
				Starts:        starts,
				Weight:        weight,
			},
			PagesRead: lr.pages,
			LinesRead: lr.lines,
			Complete:  len(incomplete) == 0,
			Counter:   compared,
		},
		Totals: mixTotals{
			RequestLines:     float64(sampleLines) * weight,
			LogEntries:       logEntries,
			LogEntriesMetric: logEntryMetric,
		},
		Hours:   hours,
		Routes:  tallies.mixRoutes(),
		Sockets: tallies.mixSockets(),
	}
	doc.Sessions = mixSessionsOf(*sessionsQuery, sessionPoints, doc.Routes)
	if doc.Source.SHA256, err = mixCanonicalSHA256(doc); err != nil {
		return err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	day := from.Format(time.DateOnly)
	jsonName := "mix-" + day + ".json"
	if err := os.WriteFile(filepath.Join(*out, jsonName), b, 0o644); err != nil {
		return err
	}
	md := renderMixMarkdown(doc, jsonName, sha256Hex(b), unparsed)
	var unscheduled []string
	for _, hour := range hoursToCount {
		name := "schedule-" + hour.Format("2006-01-02T15") + ".json"
		sched, sum, err := writeMixSchedule(ctx, lr, *view, hour, nil, counter, filepath.Join(*out, name))
		if err != nil {
			unscheduled = append(unscheduled, fmt.Sprintf("hour %s: %v", hour.Format(time.RFC3339), err))
			logger.Printf("no schedule is written for hour %s: %v", hour.Format(time.RFC3339), err)
			continue
		}
		if sched.Total == 0 {
			logger.Printf("the schedule of hour %s has no request lines, so no file is written", hour.Format(time.RFC3339))
			continue
		}
		md += fmt.Sprintf("\n- Schedule `%s`: total %d; busiest minute %d, %d requests; SHA-256 `%s`.\n", name, sched.Total, sched.BusiestMinute, sched.Counts[sched.BusiestMinute], sum)
		logger.Printf("wrote %s: %d request lines, busiest minute %d", filepath.Join(*out, name), sched.Total, sched.BusiestMinute)
	}
	if len(md) > mixMarkdownMax {
		return fmt.Errorf("MIX-%s.md is %d bytes, over its bound of %d", day, len(md), mixMarkdownMax)
	}
	if err := os.WriteFile(filepath.Join(*out, "MIX-"+day+".md"), []byte(md), 0o644); err != nil {
		return err
	}
	logger.Printf("wrote %s and MIX-%s.md: %d routes, %.0f request lines a day, complete %t",
		filepath.Join(*out, jsonName), day, len(doc.Routes), doc.Totals.RequestLines, doc.Source.Complete)
	var failures []string
	if len(incomplete) > 0 {
		failures = append(failures, fmt.Sprintf("the mix is not complete, for %d reasons: %s", len(incomplete), strings.Join(incomplete, "; ")))
	}
	if len(unscheduled) > 0 {
		failures = append(failures, fmt.Sprintf("no schedule was written for %d hours: %s", len(unscheduled), strings.Join(unscheduled, "; ")))
	}
	if len(failures) > 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	return nil
}

func renderMixMarkdown(doc mixDocument, jsonName, fileSHA256 string, unparsed int64) string {
	var b strings.Builder
	src := doc.Source
	fmt.Fprintf(&b, "# The mix of %s to %s\n\n", src.From.Format(time.RFC3339), src.To.Format(time.RFC3339))
	fmt.Fprintf(&b, "Read by `loadgen mix-fetch` from the request-log view `%s`, filter `%s`.\n\n", src.View, src.Filter)
	fmt.Fprintf(&b, "- The JSON: `%s`, sha256 of the file `%s`; the document's own sha256 (its canonical JSON with `source.sha256` empty) `%s`.\n", jsonName, fileSHA256, src.SHA256)
	fmt.Fprintf(&b, "- Complete (every page of every read): **%t**. Pages read %d, lines read %d, lines that are no request line %d.\n", src.Complete, src.PagesRead, src.LinesRead, unparsed)
	fmt.Fprintf(&b, "- The sample: %d windows of %d s, one at a random offset in each %d-minute slot, seed %d; a sampled line stands for %g lines.\n",
		src.Sample.Windows, src.Sample.WindowSeconds, src.Sample.SlotSeconds/60, src.Sample.Seed, src.Sample.Weight)
	fmt.Fprintf(&b, "- Routes classed by the family table version %d. A route's basis is `exact` where its sampled estimate was under %d a day and every one of its lines of the day was counted.\n\n", doc.FamiliesVersion, mixExactBelow)

	b.WriteString("## Totals\n\n| request lines a day (sampled lines × weight) | the container's log entries a day (`" + doc.Totals.LogEntriesMetric + "`) |\n| ---: | ---: |\n")
	fmt.Fprintf(&b, "| %.0f | %d |\n\n", doc.Totals.RequestLines, doc.Totals.LogEntries)

	b.WriteString("## Requests by UTC hour (sampled)\n\n| hour | requests |\n| ---: | ---: |\n")
	for hour, n := range doc.Hours {
		fmt.Fprintf(&b, "| %02d | %.0f |\n", hour, n)
	}

	b.WriteString("\n## Routes\n\n| method | route | family | kind | requests a day | basis | 1xx | 2xx | 3xx | 4xx | 5xx | 304 share | bytes p50 | bytes p95 |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range doc.Routes {
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s | %.0f | %s | %.0f | %.0f | %.0f | %.0f | %.0f | %.3f | %d | %d |\n",
			r.Method, r.Route, r.Family, r.Kind, r.RequestsPerDay, r.Basis,
			r.Statuses["1xx"], r.Statuses["2xx"], r.Statuses["3xx"], r.Statuses["4xx"], r.Statuses["5xx"],
			r.NotModifiedShare, r.AnswerBytes.P50, r.AnswerBytes.P95)
	}

	b.WriteString("\n## Forms\n\n| route | form | requests a day |\n| --- | --- | ---: |\n")
	for _, r := range doc.Routes {
		for _, f := range r.Forms {
			fmt.Fprintf(&b, "| %s `%s` | %s | %.0f |\n", r.Method, r.Route, f.Form, f.PerDay)
		}
	}

	b.WriteString("\n## Search shapes\n\n| route | search_shape | requests a day |\n| --- | --- | ---: |\n")
	for _, r := range doc.Routes {
		for _, shape := range slices.Sorted(maps.Keys(r.SearchShapes)) {
			fmt.Fprintf(&b, "| %s `%s` | %s | %.0f |\n", r.Method, r.Route, shape, r.SearchShapes[shape])
		}
	}

	b.WriteString("\n## Peers\n\nBy user-agent product and version (browsers left out), and by credential kind. The room clients' schema and a credential's issuer are recorded by no source of the day (`unavailable`).\n\n")
	b.WriteString("| method | route | peer | requests a day | callers |\n| --- | --- | --- | ---: | ---: |\n")
	for _, r := range doc.Routes {
		for _, a := range r.Peers.Agents {
			fmt.Fprintf(&b, "| %s | `%s` | %s %s | %.0f | %d |\n", r.Method, r.Route, a.Product, a.Version, a.Requests, a.Callers)
		}
		for _, kind := range slices.Sorted(maps.Keys(r.Peers.Credentials)) {
			c := r.Peers.Credentials[kind]
			fmt.Fprintf(&b, "| %s | `%s` | credential %s | %.0f | %d |\n", r.Method, r.Route, kind, c.Requests, c.Callers)
		}
	}

	b.WriteString("\n## Sockets\n\n| route | connections ended a day | mean concurrent | lifetime p50 s | lifetime p95 s |\n| --- | ---: | ---: | ---: | ---: |\n")
	for _, s := range doc.Sockets {
		fmt.Fprintf(&b, "| `%s` | %.0f | %.1f | %.1f | %.1f |\n", s.Route, s.EndedPerDay, s.MeanConcurrent, s.LifetimeP50Seconds, s.LifetimeP95Seconds)
	}

	fmt.Fprintf(&b, "\n## Live sessions\n\nFrom `%s`; the answers polls a second from the answers-poll family's routes.\n\n| span | mean | peak | answers polls a second |\n| --- | ---: | ---: | ---: |\n", doc.Sessions.Metric)
	fmt.Fprintf(&b, "| day | %.0f | %.0f | %.2f |\n", doc.Sessions.Day.Mean, doc.Sessions.Day.Peak, doc.Sessions.Day.AnswersPollsPerSecond)
	for hour, s := range doc.Sessions.Hours {
		fmt.Fprintf(&b, "| %02dZ | %.0f | %.0f | %.2f |\n", hour, s.Mean, s.Peak, s.AnswersPollsPerSecond)
	}
	return b.String()
}
