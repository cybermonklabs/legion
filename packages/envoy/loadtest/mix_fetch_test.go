package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	mixTestView          = "projects/example-project/locations/global/buckets/example-bucket/views/example-view"
	mixTestSessionsQuery = `sum(envoy_active_sessions{job="example-listener"})`
	mixTestLogEntries    = 1000
	mixTestSessions      = 120
	mixTestPeak          = 1650
)

var (
	mixTestFrom   = time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	mixTestPeakAt = time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

var mixTestFixtures = []string{
	"key-hole", "issue-read", "question-map", "events-304", "answers-poll", "ws-live", "ws-doc",
	"status-5xx", "status-499", "write-post", "search", "unmatched", "priorities-summary",
	"priorities-full", "issue-create", "host-service", "host-tailnet",
}

type fakeLogging struct {
	entries []loggingEntry
	maxPage int
	fail    func(filter string, page int) bool

	mu            sync.Mutex
	requests      int
	timestampOnly int
}

type fakeFilter func(loggingEntry) bool

func parseFakeFilter(filter string) (fakeFilter, error) {
	p := &fakeFilterParser{s: filter}
	f, err := p.and()
	if err != nil {
		return nil, err
	}
	if p.i != len(p.s) {
		return nil, fmt.Errorf("the filter has %q past its end", p.s[p.i:])
	}
	return f, nil
}

type fakeFilterParser struct {
	s string
	i int
}

var fakeFieldOp = regexp.MustCompile(`^([A-Za-z_.]+)(=~|:|>=|<|=)`)

func (p *fakeFilterParser) space() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *fakeFilterParser) and() (fakeFilter, error) {
	var all []fakeFilter
	for p.space(); p.i < len(p.s) && p.s[p.i] != ')'; p.space() {
		if strings.HasPrefix(p.s[p.i:], "AND ") {
			p.i += len("AND ")
		}
		f, err := p.or()
		if err != nil {
			return nil, err
		}
		all = append(all, f)
	}
	return func(e loggingEntry) bool {
		return !slices.ContainsFunc(all, func(f fakeFilter) bool { return !f(e) })
	}, nil
}

func (p *fakeFilterParser) or() (fakeFilter, error) {
	f, err := p.primary()
	if err != nil {
		return nil, err
	}
	anyOf := []fakeFilter{f}
	for p.space(); strings.HasPrefix(p.s[p.i:], "OR "); p.space() {
		p.i += len("OR ")
		f, err := p.primary()
		if err != nil {
			return nil, err
		}
		anyOf = append(anyOf, f)
	}
	return func(e loggingEntry) bool {
		return slices.ContainsFunc(anyOf, func(f fakeFilter) bool { return f(e) })
	}, nil
}

func (p *fakeFilterParser) primary() (fakeFilter, error) {
	p.space()
	if strings.HasPrefix(p.s[p.i:], "(") {
		p.i++
		f, err := p.and()
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(p.s[p.i:], ")") {
			return nil, fmt.Errorf("the filter has an unclosed ( before %q", p.s[p.i:])
		}
		p.i++
		return f, nil
	}
	m := fakeFieldOp.FindStringSubmatch(p.s[p.i:])
	if m == nil {
		return nil, fmt.Errorf("the filter has no term at %q", p.s[p.i:])
	}
	p.i += len(m[0])
	quoted, err := strconv.QuotedPrefix(p.s[p.i:])
	if err != nil {
		return nil, fmt.Errorf("the term %s%s has no quoted value: %w", m[1], m[2], err)
	}
	p.i += len(quoted)
	value, _ := strconv.Unquote(quoted)
	return fakeTerm(m[1], m[2], value)
}

func fakeTerm(field, op, value string) (fakeFilter, error) {
	member, isMember := strings.CutPrefix(field, "jsonPayload.")
	switch {
	case strings.HasPrefix(field, "resource.") && op == "=":
		return func(loggingEntry) bool { return true }, nil
	case field == "timestamp" && (op == ">=" || op == "<"):
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			return nil, err
		}
		return func(e loggingEntry) bool { return e.Timestamp.Before(at) == (op == "<") }, nil
	case field == "textPayload" && op == ":":
		return func(e loggingEntry) bool { return e.TextPayload != "" && strings.Contains(e.TextPayload, value) }, nil
	case field == "textPayload" && op == "=~":
		pattern, err := regexp.Compile(value)
		if err != nil {
			return nil, err
		}
		return func(e loggingEntry) bool { return e.TextPayload != "" && pattern.MatchString(e.TextPayload) }, nil
	case isMember && op == "=":
		return func(e loggingEntry) bool {
			var members map[string]json.RawMessage
			if json.Unmarshal(e.JSONPayload, &members) != nil {
				return false
			}
			var s string
			if json.Unmarshal(members[member], &s) == nil {
				return s == value
			}
			return string(members[member]) == value
		}, nil
	}
	return nil, fmt.Errorf("the fake reads no term %s%s%q", field, op, value)
}

func (f *fakeLogging) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" {
		http.Error(w, "no such route", http.StatusNotFound)
		return
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+cloudsqlTestToken {
		http.Error(w, "no credential", http.StatusUnauthorized)
		return
	}
	var req entriesListRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()
	if len(req.ResourceNames) == 0 || !strings.HasPrefix(req.Filter, requestFilter+" ") || req.OrderBy != "timestamp asc" {
		http.Error(w, fmt.Sprintf("unexpected request %+v", req), http.StatusBadRequest)
		return
	}
	size := req.PageSize
	if size == 0 {
		size = 50
	}
	if f.maxPage > 0 {
		size = min(size, f.maxPage)
	}
	offset := 0
	if req.PageToken != "" {
		offset, _ = strconv.Atoi(req.PageToken)
	}
	if f.fail != nil && f.fail(req.Filter, offset/size+1) {
		http.Error(w, "backend error", http.StatusInternalServerError)
		return
	}
	match, err := parseFakeFilter(req.Filter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var matched []loggingEntry
	for _, e := range f.entries {
		if match(e) {
			matched = append(matched, e)
		}
	}
	slices.SortStableFunc(matched, func(a, b loggingEntry) int { return a.Timestamp.Compare(b.Timestamp) })
	end := min(offset+size, len(matched))
	page := entriesListPage{Entries: matched[min(offset, end):end]}
	if r.URL.Query().Get("fields") == loggingTimestampFields {
		f.mu.Lock()
		f.timestampOnly++
		f.mu.Unlock()
		stamps := make([]loggingEntry, len(page.Entries))
		for i, e := range page.Entries {
			stamps[i] = loggingEntry{Timestamp: e.Timestamp}
		}
		page.Entries = stamps
	}
	if end < len(matched) {
		page.NextPageToken = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(page)
}

func fakeMonitoring() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+cloudsqlTestToken {
			http.Error(w, "no credential", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v3/projects/example-project/timeSeries":
			if q.Get("filter") != logEntryFilter || q.Get("aggregation.crossSeriesReducer") != "REDUCE_SUM" {
				http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			var points []string
			for hour := range 24 {
				end := mixTestFrom.Add(time.Duration(hour+1) * time.Hour)
				points = append(points, fmt.Sprintf(`{"interval":{"startTime":%q,"endTime":%q},"value":{"int64Value":"%d"}}`,
					end.Add(-time.Hour).Format(time.RFC3339), end.Format(time.RFC3339), mixTestLogEntries))
			}
			_, _ = fmt.Fprintf(w, `{"timeSeries":[{"points":[%s]}]}`, strings.Join(points, ","))
		case "/v1/projects/example-project/location/global/prometheus/api/v1/query_range":
			start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
			end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
			if q.Get("query") != mixTestSessionsQuery || q.Get("step") != "60s" {
				http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			var values []string
			for at := start; at <= end; at += 60 {
				v := mixTestSessions
				if at == mixTestPeakAt.Unix() {
					v = mixTestPeak
				}
				values = append(values, fmt.Sprintf(`[%d,"%d"]`, at, v))
			}
			_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[%s]}]}}`, strings.Join(values, ","))
		default:
			http.Error(w, "no such route", http.StatusNotFound)
		}
	})
}

func mixFixture(t *testing.T, name string) loggingEntry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "requestlines", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var page []loggingEntry
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(page) != 1 {
		t.Fatalf("%s holds %d entries, not one", name, len(page))
	}
	return page[0]
}

func inSampleWindow(t *testing.T, name string, i int) loggingEntry {
	e := mixFixture(t, name)
	e.Timestamp = mixSampleStarts(mixTestFrom)[i].Add(10 * time.Second)
	return e
}

type mixFetchRun struct {
	doc  mixDocument
	json string
	md   string
	err  error
	dir  string
}

func runMixFetchAgainst(t *testing.T, logging *fakeLogging, extra ...string) mixFetchRun {
	t.Helper()
	return runMixFetchIn(t, t.TempDir(), logging, extra...)
}

func runMixFetchIn(t *testing.T, dir string, logging *fakeLogging, extra ...string) mixFetchRun {
	t.Helper()
	logSrv := httptest.NewServer(logging)
	defer logSrv.Close()
	monSrv := httptest.NewServer(fakeMonitoring())
	defer monSrv.Close()
	args := []string{
		"-from", mixTestFrom.Format(time.RFC3339), "-to", mixTestFrom.Add(24 * time.Hour).Format(time.RFC3339),
		"-out", dir, "-view", mixTestView, "-project", "example-project", "-sessions-query", mixTestSessionsQuery,
		"-logging-api", logSrv.URL, "-monitoring-api", monSrv.URL,
		"-prometheus-api", monSrv.URL + "/v1/projects/example-project/location/global/prometheus",
	}
	args = append(args, extra...)
	run := mixFetchRun{dir: dir, err: mixFetchCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})}
	b, err := os.ReadFile(filepath.Join(dir, "mix-2026-11-30.json"))
	if err != nil {
		t.Fatalf("mix-fetch wrote no mix-2026-11-30.json (its error: %v): %v", run.err, err)
	}
	run.json = string(b)
	if err := json.Unmarshal(b, &run.doc); err != nil {
		t.Fatalf("mix-2026-11-30.json is no mix document: %v", err)
	}
	md, err := os.ReadFile(filepath.Join(dir, "MIX-2026-11-30.md"))
	if err != nil {
		t.Fatal(err)
	}
	run.md = string(md)
	return run
}

func (run mixFetchRun) route(t *testing.T, method, route string) mixRoute {
	t.Helper()
	for _, r := range run.doc.Routes {
		if r.Method == method && r.Route == route {
			return r
		}
	}
	t.Fatalf("the mix holds no route %s %s", method, route)
	return mixRoute{}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchParsesEveryLineShape(t *testing.T) {
	type want struct {
		method, route, path, callerKind, host string
		status                                int
		elapsedMS, bytes                      int64
		product, version                      string
		credential, searchShape               string
	}
	const cli = "dispatch (@sjawhar/pi-envoy)"
	const service, tailnet = "dispatch.svc.example.internal:8766", "dispatch.example.internal"
	wants := map[string]want{
		"key-hole":           {"GET", "/api/v1/issues/{key}/events", "/api/v1/issues/FIXT-1/events", "shared-token", service, 200, 4, 3757, cli, "21.41.1", "", ""},
		"issue-read":         {"GET", "/api/v1/issues/{key}", "/api/v1/issues/FIXT-1", "shared-token", service, 200, 22, 10954, cli, "21.41.1", "", ""},
		"question-map":       {"GET", "/api/v1/references/questions", "/api/v1/references/questions", "user", tailnet, 200, 14, 588, "Chrome", "155", "", ""},
		"events-304":         {"GET", "/api/v1/issues/{key}/events", "/api/v1/issues/FIXT-1/events", "user", tailnet, 304, 7, 0, "Chrome", "158", "", ""},
		"answers-poll":       {"GET", "/api/v1/agents/{session_id}/answers", "/api/v1/agents/00000000-0000-4000-9000-000000000001/answers", "shared-token", service, 200, 3, 110, "pi-envoy", "21.41.1", "", ""},
		"ws-live":            {"GET", "/ws/live", "/ws/live", "user", tailnet, 101, 1454765, 0, "Chrome", "158", "", ""},
		"ws-doc":             {"GET", "/ws/doc/{room}", "/ws/doc/00000000-0000-4000-8000-000000000001", "user", tailnet, 101, 8927713, 0, "Chrome", "157", "", ""},
		"status-5xx":         {"GET", "/api/v1/issues/{key}/references", "/api/v1/issues/FIXT-1/references", "shared-token", service, 503, 2008, 135, cli, "21.41.1", "", ""},
		"status-499":         {"GET", "/api/v1/agents/{session_id}/answers", "/api/v1/agents/00000000-0000-4000-9000-000000000001/answers", "token", tailnet, 499, 81, 52, "Bun", "1.4.4", "", ""},
		"write-post":         {"POST", "/api/v1/issues/{key}/comments", "/api/v1/issues/FIXT-1/comments", "session", service, 201, 171, 2115, cli, "21.41.1", "shared-token", ""},
		"search":             {"GET", "/api/v1/search", "/api/v1/search", "shared-token", service, 200, 14287, 4284, cli, "21.41.1", "", "meaning-every"},
		"unmatched":          {"GET", "unmatched", "/api/v1/events", "anonymous", tailnet, 404, 0, 102, "Bun", "1.4.4", "", ""},
		"priorities-summary": {"GET", "/api/v1/priorities", "/api/v1/priorities", "user", tailnet, 200, 319, 151, "Chrome", "155", "", ""},
		"priorities-full":    {"GET", "/api/v1/priorities", "/api/v1/priorities", "user", tailnet, 200, 419, 20751, "Chrome", "158", "", ""},
		"issue-create":       {"POST", "/api/v1/issues", "/api/v1/issues", "session", service, 201, 6912, 812, cli, "21.41.1", "shared-token", ""},
		"host-service":       {"GET", "/api/v1/issues/{key}", "/api/v1/issues/FIXT-1", "shared-token", service, 200, 927, 21974, cli, "21.41.1", "", ""},
		"host-tailnet":       {"GET", "/api/v1/issues/{key}", "/api/v1/issues/FIXT-1", "token", tailnet, 200, 64, 7530, cli, "21.39.0", "", ""},
	}
	if len(wants) != len(mixTestFixtures) {
		t.Fatalf("the test reads %d fixtures and expects %d", len(mixTestFixtures), len(wants))
	}
	logging := &fakeLogging{}
	for i, name := range mixTestFixtures {
		e := mixFixture(t, name)
		fields, err := parseLineFields(e.TextPayload)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := renderLineFields(fields); got != e.TextPayload {
			t.Errorf("%s: the line does not render back as it was read:\n got %s\nwant %s", name, got, e.TextPayload)
		}
		line, err := requestLineOf(e.Timestamp, fields)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w := wants[name]
		ua := parseUserAgent(line.UserAgent)
		got := want{line.Method, line.Route, line.Path, line.CallerKind, line.Host, line.Status, line.ElapsedMS, line.Bytes,
			ua.Product, ua.Version, line.Credential, line.SearchShape}
		if got != w {
			t.Errorf("%s: parsed\n %+v\nwant\n %+v", name, got, w)
		}
		logging.entries = append(logging.entries, inSampleWindow(t, name, i*5))
	}

	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	doc := run.doc
	if !doc.Source.Complete || doc.Source.PagesRead == 0 || doc.Source.LinesRead < int64(len(mixTestFixtures)) {
		t.Errorf("source: complete %t, %d pages, %d lines", doc.Source.Complete, doc.Source.PagesRead, doc.Source.LinesRead)
	}
	if sum, _ := mixCanonicalSHA256(doc); sum != doc.Source.SHA256 {
		t.Errorf("the document's sha256 is %s, its canonical JSON's %s", doc.Source.SHA256, sum)
	}
	if doc.Source.Sample.Weight != 15 || doc.Totals.RequestLines != 17*15 {
		t.Errorf("weight %g, request lines %g; want 15 and 255", doc.Source.Sample.Weight, doc.Totals.RequestLines)
	}
	if doc.Totals.LogEntries != 24*mixTestLogEntries || doc.Totals.LogEntriesMetric != "logging.googleapis.com/log_entry_count" {
		t.Errorf("log entries %d of %q; want %d", doc.Totals.LogEntries, doc.Totals.LogEntriesMetric, 24*mixTestLogEntries)
	}
	var hours mixHours
	for i := range mixTestFixtures {
		hours[(4+5*i/4)%24] += 15
	}
	if doc.Hours != hours {
		t.Errorf("hours %v, want %v", doc.Hours, hours)
	}

	type routeWant struct {
		method, route string
		family        routeFamily
		perDay        float64
		basis         mixBasis
		statuses      map[string]float64
		notModified   float64
	}
	for _, w := range []routeWant{
		{"GET", "/api/v1/issues/{key}/events", familyEvents, 2, mixBasisExact, map[string]float64{"2xx": 1, "3xx": 1}, 0.5},
		{"GET", "/api/v1/issues/{key}", familyIssueRead, 3, mixBasisExact, map[string]float64{"2xx": 3}, 0},
		{"GET", "/api/v1/references/questions", familyQuestionMap, 1, mixBasisExact, map[string]float64{"2xx": 1}, 0},
		{"GET", "/api/v1/agents/{session_id}/answers", familyAnswersPoll, 2, mixBasisExact, map[string]float64{"2xx": 1, "4xx": 1}, 0},
		{"GET", "/ws/live", familyWebsockets, 1, mixBasisExact, map[string]float64{"1xx": 1}, 0},
		{"GET", "/ws/doc/{room}", familyWebsockets, 1, mixBasisExact, map[string]float64{"1xx": 1}, 0},
		{"GET", "/api/v1/issues/{key}/references", familyReferences, 1, mixBasisExact, map[string]float64{"5xx": 1}, 0},
		{"POST", "/api/v1/issues/{key}/comments", familyComments, 1, mixBasisExact, map[string]float64{"2xx": 1}, 0},
		{"GET", "/api/v1/search", familySearch, 1, mixBasisExact, map[string]float64{"2xx": 1}, 0},
		{"GET", "unmatched", familyNone, 15, mixBasisSample, map[string]float64{"4xx": 15}, 0},
		{"GET", "/api/v1/priorities", familyOther, 2, mixBasisExact, map[string]float64{"2xx": 2}, 0},
		{"POST", "/api/v1/issues", familyOther, 1, mixBasisExact, map[string]float64{"2xx": 1}, 0},
	} {
		r := run.route(t, w.method, w.route)
		if r.Family != w.family || r.RequestsPerDay != w.perDay || r.Basis != w.basis || !near(r.NotModifiedShare, w.notModified) || r.Conditional != (w.notModified > 0) {
			t.Errorf("%s %s: family %s, %g a day (%s), 304 share %g, conditional %t; want %s, %g (%s), %g",
				w.method, w.route, r.Family, r.RequestsPerDay, r.Basis, r.NotModifiedShare, r.Conditional, w.family, w.perDay, w.basis, w.notModified)
		}
		if fmt.Sprint(r.Statuses) != fmt.Sprint(w.statuses) {
			t.Errorf("%s %s: statuses %v, want %v", w.method, w.route, r.Statuses, w.statuses)
		}
	}
	if got := len(run.doc.Routes); got != 12 {
		t.Errorf("the mix holds %d routes, want the fixtures' 12", got)
	}
	issue := run.route(t, "GET", "/api/v1/issues/{key}")
	if want := (mixBytes{P50: 10954, P95: 21974}); issue.AnswerBytes != want {
		t.Errorf("issue read's answer bytes %+v, want %+v (of 7530, 10954, 21974)", issue.AnswerBytes, want)
	}
	if len(issue.Keys) != 1 || issue.Keys[0].Hole != "key" || issue.Keys[0].Distinct != 1 ||
		len(issue.Keys[0].Top) != 1 || issue.Keys[0].Top[0] != (mixKeyWeight{Key: "FIXT-1", Weight: 1}) {
		t.Errorf("issue read's key spread %+v, want FIXT-1 at weight 1 of 1 distinct", issue.Keys)
	}
	if got := run.route(t, "GET", "/api/v1/search").SearchShapes; fmt.Sprint(got) != "map[meaning-every:1]" {
		t.Errorf("search shapes %v, want meaning-every 1", got)
	}
	if strings.Contains(run.json, "search_key") || strings.Contains(run.json, "e73ee73b0cdbd55e") {
		t.Error("the mix keeps the search's search_key")
	}
	if got := run.route(t, "POST", "/api/v1/issues/{key}/comments").Modeled; fmt.Sprint(got) != "[body]" {
		t.Errorf("a write's modeled facts %v, want [body]", got)
	}
	if got := run.route(t, "GET", "/api/v1/search").Modeled; fmt.Sprint(got) != "[query search_text]" {
		t.Errorf("a search's modeled facts %v, want [query search_text]", got)
	}

	wantSockets := []mixSocket{
		{Route: "/ws/live", EndedPerDay: 1, MeanConcurrent: 1454.765 / 86400, LifetimeP50Seconds: 1454.765, LifetimeP95Seconds: 1454.765},
		{Route: "/ws/doc/{room}", EndedPerDay: 1, MeanConcurrent: 8927.713 / 86400, LifetimeP50Seconds: 8927.713, LifetimeP95Seconds: 8927.713},
	}
	if len(doc.Sockets) != len(wantSockets) {
		t.Errorf("the mix describes %d sockets, want %d: %+v", len(doc.Sockets), len(wantSockets), doc.Sockets)
	}
	for _, w := range wantSockets {
		i := slices.IndexFunc(doc.Sockets, func(s mixSocket) bool { return s.Route == w.Route })
		if i < 0 {
			t.Errorf("the mix describes no socket of %s: %+v", w.Route, doc.Sockets)
			continue
		}
		got := doc.Sockets[i]
		if got.EndedPerDay != w.EndedPerDay || !near(got.MeanConcurrent, w.MeanConcurrent) ||
			!near(got.LifetimeP50Seconds, w.LifetimeP50Seconds) || !near(got.LifetimeP95Seconds, w.LifetimeP95Seconds) {
			t.Errorf("socket %s: %+v, want %+v", w.Route, got, w)
		}
	}

	s := doc.Sessions
	if s.Metric != mixTestSessionsQuery || s.Day.Peak != mixTestPeak || !near(s.Day.Mean, (1439*120+1650)/1440.0) ||
		s.Hours[15].Peak != mixTestPeak || !near(s.Hours[15].Mean, (59*120+1650)/60.0) || s.Hours[3].Peak != mixTestSessions {
		t.Errorf("sessions %+v", s)
	}
	if !near(s.Day.AnswersPollsPerSecond, 2/86400.0) || !near(s.Hours[9].AnswersPollsPerSecond, 1/3600.0) || !near(s.Hours[14].AnswersPollsPerSecond, 1/3600.0) {
		t.Errorf("answers polls a second: day %g, 09Z %g, 14Z %g", s.Day.AnswersPollsPerSecond, s.Hours[9].AnswersPollsPerSecond, s.Hours[14].AnswersPollsPerSecond)
	}
	if !strings.Contains(run.md, doc.Source.SHA256) || !strings.Contains(run.md, "| GET | `/api/v1/issues/{key}` | issue-read | read | 3 | exact |") {
		t.Errorf("MIX-2026-11-30.md lacks the document's sha256 or the issue read's row:\n%s", run.md)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestARouteAbsentFromTheSampleWithMoreThan1000CallsQualifies(t *testing.T) {
	starts := mixSampleStarts(mixTestFrom)
	inSample := func(at time.Time) bool {
		return slices.ContainsFunc(starts, func(start time.Time) bool {
			return !at.Before(start) && at.Before(start.Add(mixSampleWindow))
		})
	}
	logging := &fakeLogging{}
	line := mixFixture(t, "key-hole")
	for at := mixTestFrom.Add(5 * time.Second); len(logging.entries) < 1001; at = at.Add(37 * time.Second) {
		if !inSample(at) {
			e := line
			e.Timestamp = at
			logging.entries = append(logging.entries, e)
		}
	}
	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	if run.doc.Totals.RequestLines != 0 {
		t.Fatalf("the sample read %g lines a day; the test put none in a window", run.doc.Totals.RequestLines)
	}
	r := run.route(t, "GET", "/api/v1/issues/{key}/events")
	if r.RequestsPerDay != 1001 || r.Basis != mixBasisExact {
		t.Fatalf("GET /api/v1/issues/{key}/events: %g a day from %s, want 1001 from an exact count", r.RequestsPerDay, r.Basis)
	}
	if r.RequestsPerDay <= 1000 {
		t.Fatal("the route does not qualify for the judge's routes over 1,000 a day")
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchMarksAMissingPageIncomplete(t *testing.T) {
	starts := mixSampleStarts(mixTestFrom)
	broken := timeFilter(starts[5], starts[5].Add(mixSampleWindow))
	logging := &fakeLogging{
		entries: []loggingEntry{inSampleWindow(t, "key-hole", 5), inSampleWindow(t, "issue-read", 5), inSampleWindow(t, "search", 9)},
		maxPage: 1,
		fail: func(filter string, page int) bool {
			return strings.HasSuffix(filter, broken) && page == 2
		},
	}
	run := runMixFetchAgainst(t, logging)
	window := starts[5].Format(time.RFC3339)
	if run.err == nil || !strings.Contains(run.err.Error(), "the window at "+window) {
		t.Fatalf("mix-fetch returned %v, want an error naming the window at %s", run.err, window)
	}
	if run.doc.Source.Complete {
		t.Fatal("the mix is marked complete though a page of the window at " + window + " was not read")
	}
	if !strings.Contains(run.md, "Complete (every page of every read): **false**") {
		t.Errorf("MIX-2026-11-30.md does not say the mix is incomplete:\n%s", run.md[:min(len(run.md), 800)])
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchKeepsNoCallerOrQueryText(t *testing.T) {
	logging := &fakeLogging{}
	var secrets []string
	for i, name := range mixTestFixtures {
		e := inSampleWindow(t, name, i*5)
		logging.entries = append(logging.entries, e)
		fields, err := parseLineFields(e.TextPayload)
		if err != nil {
			t.Fatal(err)
		}
		line, err := requestLineOf(e.Timestamp, fields)
		if err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, line.Caller, line.Host, line.Address, line.Peer, line.SearchKey, line.Credential)
		for _, hole := range pathHoles(line.Route, line.Path) {
			if hole.Key == "session_id" {
				secrets = append(secrets, hole.Value, line.Path)
			}
		}
	}
	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	checked := 0
	for _, secret := range secrets {
		if secret == "" || secret == "shared-token" {
			continue
		}
		checked++
		if strings.Contains(run.json, secret) || strings.Contains(run.md, secret) {
			t.Errorf("the mix holds %q, a caller, host, address, peer, session id or search key of a line", secret)
		}
	}
	if checked < 20 {
		t.Fatalf("the test checked %d values; the fixtures hold more", checked)
	}
	answers := run.route(t, "GET", "/api/v1/agents/{session_id}/answers")
	if len(answers.Keys) != 1 || answers.Keys[0].Hole != "session_id" || answers.Keys[0].Top[0].Key != "session-1" {
		t.Errorf("the answers poll's session spread %+v, want the placeholder session-1", answers.Keys)
	}
	for _, r := range run.doc.Routes {
		if strings.Contains(r.Route, "?") {
			t.Errorf("route %q holds a query", r.Route)
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchCountsPeersByAgentIssuerAndRoomBuild(t *testing.T) {
	logging := &fakeLogging{}
	for i, name := range []string{"answers-poll", "status-499", "write-post", "issue-create", "question-map", "ws-doc"} {
		logging.entries = append(logging.entries, inSampleWindow(t, name, i))
	}
	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	answers := run.route(t, "GET", "/api/v1/agents/{session_id}/answers")
	wantAgents := []mixAgent{{Product: "Bun", Version: "1.4.4", Requests: 1, Callers: 1}, {Product: "pi-envoy", Version: "21.41.1", Requests: 1, Callers: 1}}
	if !slices.Equal(answers.Peers.Agents, wantAgents) {
		t.Errorf("answers poll's peers %+v, want %+v", answers.Peers.Agents, wantAgents)
	}
	wantKinds := map[string]mixCount{"shared-token": {Requests: 1, Callers: 1}, "token": {Requests: 1, Callers: 1}}
	if fmt.Sprint(answers.Peers.CallerKinds) != fmt.Sprint(wantKinds) || len(answers.Peers.Credentials) != 0 {
		t.Errorf("answers poll's caller kinds %v and credentials %v, want %v and none", answers.Peers.CallerKinds, answers.Peers.Credentials, wantKinds)
	}
	for _, route := range []string{"/api/v1/issues/{key}/comments", "/api/v1/issues"} {
		r := run.route(t, "POST", route)
		if fmt.Sprint(r.Peers.Credentials) != fmt.Sprint(map[string]mixCount{"shared-token": {Requests: 1, Callers: 1}}) {
			t.Errorf("POST %s's credentials %v, want shared-token 1 by 1 caller", route, r.Peers.Credentials)
		}
		want := []mixAgent{{Product: "dispatch (@sjawhar/pi-envoy)", Version: "21.41.1", Requests: 1, Callers: 1}}
		if !slices.Equal(r.Peers.Agents, want) {
			t.Errorf("POST %s's peers %+v, want %+v", route, r.Peers.Agents, want)
		}
	}
	questions := run.route(t, "GET", "/api/v1/references/questions")
	if len(questions.Peers.Agents) != 0 || !slices.Equal(questions.UserAgents, []mixAgent{{Product: "Chrome", Version: "155", Requests: 1, Callers: 1}}) {
		t.Errorf("question map's peers %+v and user agents %+v, want none and Chrome 155", questions.Peers.Agents, questions.UserAgents)
	}
	for _, r := range run.doc.Routes {
		if r.Peers.RoomSchema != mixUnavailable || r.Peers.Issuer != mixUnavailable {
			t.Errorf("%s %s: room schema %q, issuer %q, want both %q", r.Method, r.Route, r.Peers.RoomSchema, r.Peers.Issuer, mixUnavailable)
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchCountsEachFormByItsAnswerBytes(t *testing.T) {
	logging := &fakeLogging{entries: []loggingEntry{inSampleWindow(t, "priorities-summary", 0), inSampleWindow(t, "priorities-full", 40)}}
	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	r := run.route(t, "GET", "/api/v1/priorities")
	var summaryHours, fullHours mixHours
	summaryHours[4], fullHours[14] = 1, 1
	want := []mixForm{{Form: "summary", PerDay: 1, PerHour: summaryHours}, {Form: "full", PerDay: 1, PerHour: fullHours}}
	if !slices.Equal(r.Forms, want) {
		t.Fatalf("forms %+v, want %+v", r.Forms, want)
	}
	if !strings.Contains(run.md, "| GET `/api/v1/priorities` | summary | 1 |") {
		t.Errorf("MIX-2026-11-30.md lacks the summary form's row")
	}
}

func jsonFixture(t *testing.T, name string) loggingEntry {
	t.Helper()
	return mixFixture(t, "json/"+name)
}

func jsonFixtureLine(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "requestlines", "json", name+".line.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(b), "\n")
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestRequestFilterTakesBothForms(t *testing.T) {
	jsonText := func(name string) loggingEntry {
		e := jsonFixture(t, name)
		e.TextPayload = jsonFixtureLine(t, name)
		e.JSONPayload = nil
		return e
	}
	issueText := jsonText("issue-read")
	spaced := issueText
	spaced.TextPayload = string(jsonFixture(t, "issue-read").JSONPayload)
	closed := loggingEntry{JSONPayload: json.RawMessage(`{"message":"dispatch: request closed by its client","method":"GET","route":"/api/v1/issues/{key}"}`)}
	warning := loggingEntry{TextPayload: `time=2026-12-18T17:42:11Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2 address=192.0.2.1 user_agent=x path=/api/v1/whoami`}
	wrongMessage := issueText
	wrongMessage.TextPayload = strings.Replace(issueText.TextPayload, `"message":"dispatch: request"`, `"message":"dispatch: request closed by its client"`, 1)
	missingMessage := issueText
	missingMessage.TextPayload = strings.Replace(issueText.TextPayload, `"message":"dispatch: request",`, "", 1)
	nestedMessage := issueText
	nestedMessage.TextPayload = strings.Replace(issueText.TextPayload, `"message":"dispatch: request"`, `"details":{"message":"dispatch: request"}`, 1)
	stringMessage := issueText
	stringMessage.TextPayload = strings.Replace(issueText.TextPayload, `"message":"dispatch: request"`, `"details":"\"message\":\"dispatch: request\""`, 1)
	prefixed := issueText
	prefixed.TextPayload = "prefix " + issueText.TextPayload
	suffixed := issueText
	suffixed.TextPayload = issueText.TextPayload + " trailing"
	wrongMethod := issueText
	wrongMethod.TextPayload = strings.Replace(issueText.TextPayload, `"method":"GET"`, `"method":"PATCH"`, 1)
	escapedRoute := `/api/v1/files/{key}.json?copy="a\b"`
	escaped := loggingEntry{TextPayload: `{"message":"dispatch: request","route":` + strconv.Quote(escapedRoute) + `,"method":"GET"}`}
	otherEscaped := escaped
	otherEscaped.TextPayload = strings.Replace(escaped.TextPayload, ".json", "Xjson", 1)
	for _, c := range []struct {
		filter, what string
		entry        loggingEntry
		want         bool
	}{
		{requestFilter, "the text form", mixFixture(t, "issue-read"), true},
		{requestFilter, "the JSON form", jsonFixture(t, "issue-read"), true},
		{requestFilter, "a JSON object held as textPayload", issueText, true},
		{requestFilter, "a spaced JSON object held as textPayload", spaced, true},
		{requestFilter, "the server's JSON line of another message", jsonFixture(t, "envelope-dispatch-rate-reading"), false},
		{requestFilter, "a text line whose message starts with the request line's", warning, false},
		{requestFilter, "a JSON line whose message starts with the request line's", closed, false},
		{requestFilter, "a JSON text line whose message starts with the request line's", wrongMessage, false},
		{requestFilter, "a JSON text line without a message", missingMessage, false},
		{requestFilter, "a JSON text line with only a nested request message", nestedMessage, false},
		{requestFilter, "a JSON text line quoting a request message inside another string", stringMessage, false},
		{requestFilter, "a JSON request object after unrelated text", prefixed, false},
		{requestFilter, "a JSON request object followed by unrelated text", suffixed, false},
		{routeFilter("GET", "/api/v1/issues/{key}"), "the issue read's text form", mixFixture(t, "issue-read"), true},
		{routeFilter("GET", "/api/v1/issues/{key}"), "the issue read's JSON form", jsonFixture(t, "issue-read"), true},
		{routeFilter("GET", "/api/v1/issues/{key}"), "the issue read's JSON text form", issueText, true},
		{routeFilter("GET", "/api/v1/issues/{key}"), "the issue read's spaced JSON text form", spaced, true},
		{routeFilter("GET", "/api/v1/issues/{key}"), "a key hole's text form", mixFixture(t, "key-hole"), false},
		{routeFilter("GET", "/api/v1/issues/{key}"), "a key hole's JSON form", jsonFixture(t, "key-hole"), false},
		{routeFilter("GET", "/api/v1/issues/{key}"), "a key hole's JSON text form", jsonText("key-hole"), false},
		{routeFilter("GET", "/api/v1/issues/{key}"), "another method on the issue read's route in JSON text", wrongMethod, false},
		{routeFilter("GET", "/api/v1/issues/{key}"), "an issue create's JSON form", jsonFixture(t, "issue-create"), false},
		{routeFilter("GET", escapedRoute), "a JSON text route with regex and JSON escapes in reordered members", escaped, true},
		{routeFilter("GET", escapedRoute), "a different JSON text route at a regex metacharacter", otherEscaped, false},
		{routeFilter("", "/ws/doc/{room}"), "a mount's text form", mixFixture(t, "ws-doc"), true},
		{routeFilter("", "/ws/doc/{room}"), "a mount's JSON form", jsonFixture(t, "ws-doc"), true},
		{routeFilter("", "/ws/doc/{room}"), "a mount's JSON text form", jsonText("ws-doc"), true},
		{routeFilter("", "/ws/doc/{room}"), "another mount's JSON form", jsonFixture(t, "ws-live"), false},
		{routeFilter("", "/ws/doc/{room}"), "another mount's JSON text form", jsonText("ws-live"), false},
	} {
		match, err := parseFakeFilter(requestFilter + " " + c.filter)
		if err != nil {
			t.Fatalf("%s: %v", c.filter, err)
		}
		if got := match(c.entry); got != c.want {
			t.Errorf("%s selects %s: %t, want %t", c.filter, c.what, got, c.want)
		}
	}
	t.Run("request and timestamp-only census", func(t *testing.T) {
		hour := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
		logging := &fakeLogging{maxPage: 2, entries: []loggingEntry{
			mixFixture(t, "issue-read"), jsonFixture(t, "issue-read"), spaced,
			jsonText("key-hole"), wrongMethod, wrongMessage, missingMessage, nestedMessage, stringMessage, prefixed, suffixed,
		}}
		for i := range logging.entries {
			logging.entries[i].Timestamp = hour.Add(7*time.Minute + time.Duration(i)*time.Second)
		}
		srv := httptest.NewServer(logging)
		defer srv.Close()
		tokens, err := cloudsqlTestTokens(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		reader := &loggingReader{client: srv.Client(), base: srv.URL, tokens: tokens, views: []string{mixTestView}}
		schedule, err := captureMixSchedule(context.Background(), reader, mixTestView, hour)
		if err != nil {
			t.Fatal(err)
		}
		if schedule.Total != 5 || schedule.Counts[7] != 5 || !schedule.Source.Complete {
			t.Errorf("timestamp-only census = total %d, minute 7 %d, complete %t; want 5, 5, true", schedule.Total, schedule.Counts[7], schedule.Source.Complete)
		}
		run := runMixFetchAgainst(t, logging)
		if run.err != nil {
			t.Fatal(run.err)
		}
		issue := run.route(t, "GET", "/api/v1/issues/{key}")
		if issue.RequestsPerDay != 3 || issue.Basis != mixBasisExact {
			t.Errorf("issue read census = %g (%s), want 3 (exact)", issue.RequestsPerDay, issue.Basis)
		}
		if got := run.route(t, "GET", "/api/v1/issues/{key}/events").RequestsPerDay; got != 1 {
			t.Errorf("events census = %g, want 1", got)
		}
		for _, secret := range []string{"host-1.example.internal", "192.0.2.1", "dispatch: request closed by its client"} {
			if strings.Contains(run.json, secret) || strings.Contains(run.md, secret) {
				t.Errorf("the mix retains private or non-request text %q", secret)
			}
		}
	})
}

// TestParseRequestLineReadsEachForm: each raw JSON capture parses to the values its README row
// records, its Cloud Logging form parses to exactly the same request line, and each text fixture
// keeps its own values. A text fixture and a JSON capture are two requests, so no field is compared
// between them.
func TestParseRequestLineReadsEachForm(t *testing.T) {
	type want struct {
		method, route, callerKind string
		status                    int
		elapsedMS, bytes          int64
		at                        string
	}
	jsonWants := map[string]want{
		"key-hole":           {"GET", "/api/v1/issues/{key}/events", "shared-token", 200, 7, 2622, "2026-12-18T17:42:12.414101966Z"},
		"issue-read":         {"GET", "/api/v1/issues/{key}", "shared-token", 200, 113, 2349, "2026-12-18T17:42:11.01618273Z"},
		"question-map":       {"GET", "/api/v1/references/questions", "user", 200, 82, 67, "2026-12-18T17:42:13.99335638Z"},
		"events-304":         {"GET", "/api/v1/issues/{key}/events", "user", 304, 2, 0, "2026-12-18T17:42:16.707977262Z"},
		"answers-poll":       {"GET", "/api/v1/agents/{session_id}/answers", "shared-token", 200, 183, 116, "2026-12-18T17:42:18.593168584Z"},
		"ws-live":            {"GET", "/ws/live", "user", 101, 2007, 0, "2026-12-18T17:43:35.709362457Z"},
		"ws-doc":             {"GET", "/ws/doc/{room}", "user", 101, 2078, 0, "2026-12-18T17:42:23.583981246Z"},
		"status-5xx":         {"GET", "/api/v1/issues/{key}/references", "shared-token", 503, 2024, 135, "2026-12-18T17:42:34.91879045Z"},
		"status-499":         {"GET", "/api/v1/issues/{key}", "shared-token", 499, 1544, 52, "2026-12-18T17:42:26.888537143Z"},
		"write-post":         {"POST", "/api/v1/issues/{key}/comments", "session", 201, 387, 651, "2026-12-18T17:42:40.80290986Z"},
		"search":             {"GET", "/api/v1/search", "shared-token", 200, 821, 2166, "2026-12-18T17:42:43.209243563Z"},
		"unmatched":          {"GET", "unmatched", "anonymous", 404, 0, 102, "2026-12-18T17:42:44.513529275Z"},
		"priorities-summary": {"GET", "/api/v1/priorities", "user", 200, 10, 147, "2026-12-18T17:42:45.900590986Z"},
		"priorities-full":    {"GET", "/api/v1/priorities", "user", 200, 92, 2137, "2026-12-18T17:42:47.586657851Z"},
		"issue-create":       {"POST", "/api/v1/issues", "session", 201, 2199, 1376, "2026-12-18T17:42:09.204284083Z"},
		"host-service":       {"GET", "/api/v1/issues/{key}", "shared-token", 200, 291, 1769, "2026-12-18T17:45:14.213648941Z"},
		"host-tailnet":       {"GET", "/api/v1/issues/{key}", "shared-token", 200, 104, 1769, "2026-12-18T17:45:16.209366144Z"},
	}
	textWants := map[string]want{
		"key-hole":           {"GET", "/api/v1/issues/{key}/events", "shared-token", 200, 4, 3757, "2026-11-30T12:00:04.743666309Z"},
		"issue-read":         {"GET", "/api/v1/issues/{key}", "shared-token", 200, 22, 10954, "2026-11-30T12:00:04.498232969Z"},
		"question-map":       {"GET", "/api/v1/references/questions", "user", 200, 14, 588, "2026-11-30T12:00:01.63265156Z"},
		"events-304":         {"GET", "/api/v1/issues/{key}/events", "user", 304, 7, 0, "2026-11-30T12:09:48.629259742Z"},
		"answers-poll":       {"GET", "/api/v1/agents/{session_id}/answers", "shared-token", 200, 3, 110, "2026-11-30T12:00:04.973860471Z"},
		"ws-live":            {"GET", "/ws/live", "user", 101, 1454765, 0, "2026-11-30T12:02:59.591456992Z"},
		"ws-doc":             {"GET", "/ws/doc/{room}", "user", 101, 8927713, 0, "2026-11-30T12:28:04.129195968Z"},
		"status-5xx":         {"GET", "/api/v1/issues/{key}/references", "shared-token", 503, 2008, 135, "2026-12-01T03:59:49.812568983Z"},
		"status-499":         {"GET", "/api/v1/agents/{session_id}/answers", "token", 499, 81, 52, "2026-12-01T03:59:53.508193075Z"},
		"write-post":         {"POST", "/api/v1/issues/{key}/comments", "session", 201, 171, 2115, "2026-11-30T12:09:59.327994645Z"},
		"search":             {"GET", "/api/v1/search", "shared-token", 200, 14287, 4284, "2026-11-30T12:29:57.679150418Z"},
		"unmatched":          {"GET", "unmatched", "anonymous", 404, 0, 102, "2026-12-01T03:59:58.508923013Z"},
		"priorities-summary": {"GET", "/api/v1/priorities", "user", 200, 319, 151, "2026-11-30T12:09:48.044137541Z"},
		"priorities-full":    {"GET", "/api/v1/priorities", "user", 200, 419, 20751, "2026-11-30T12:07:49.743314321Z"},
		"issue-create":       {"POST", "/api/v1/issues", "session", 201, 6912, 812, "2026-12-01T03:57:05.207682406Z"},
		"host-service":       {"GET", "/api/v1/issues/{key}", "shared-token", 200, 927, 21974, "2026-11-30T12:00:04.732920304Z"},
		"host-tailnet":       {"GET", "/api/v1/issues/{key}", "token", 200, 64, 7530, "2026-11-30T12:00:04.068097077Z"},
	}
	hosts := map[string]string{"host-service": "dispatch.svc.example.internal:8766", "host-tailnet": "dispatch.example.internal"}
	check := func(form, name string, line requestLine, w want) {
		t.Helper()
		at, err := time.Parse(time.RFC3339Nano, w.at)
		if err != nil {
			t.Fatal(err)
		}
		got := want{line.Method, line.Route, line.CallerKind, line.Status, line.ElapsedMS, line.Bytes, line.At.UTC().Format(time.RFC3339Nano)}
		if got != w || !line.At.Equal(at) {
			t.Errorf("%s %s: parsed\n %+v\nwant\n %+v", form, name, got, w)
		}
		if host, ok := hosts[name]; ok && line.Host != host {
			t.Errorf("%s %s: host %q, want %q", form, name, line.Host, host)
		}
	}
	if len(jsonWants) != len(mixTestFixtures) || len(textWants) != len(mixTestFixtures) {
		t.Fatalf("the test holds %d JSON and %d text rows for %d shapes", len(jsonWants), len(textWants), len(mixTestFixtures))
	}
	for _, name := range mixTestFixtures {
		raw := jsonFixtureLine(t, name)
		fields, err := parseLineFields(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := renderLineFields(fields); got != raw {
			t.Errorf("%s: the JSON line does not render back as it was read:\n got %s\nwant %s", name, got, raw)
		}
		line, ok := parseRequestLine(time.Time{}, raw)
		if !ok {
			t.Fatalf("%s: the raw JSON line is no request line: %s", name, raw)
		}
		check("the raw JSON line", name, line, jsonWants[name])

		entry := jsonFixture(t, name)
		fromEntry, ok := parseRequestLine(entry.Timestamp, entry.line())
		if !ok {
			t.Fatalf("%s: the Cloud Logging form is no request line", name)
		}
		a, b := line, fromEntry
		a.At, b.At = time.Time{}, time.Time{}
		if a != b || !line.At.Equal(fromEntry.At) {
			t.Errorf("%s: the Cloud Logging form parsed\n %+v\nthe raw line\n %+v", name, fromEntry, line)
		}

		text := mixFixture(t, name)
		textLine, ok := parseRequestLine(text.Timestamp, text.line())
		if !ok {
			t.Fatalf("%s: the text fixture is no request line", name)
		}
		check("the text fixture", name, textLine, textWants[name])
	}
}
