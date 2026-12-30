package main

import (
	"cmp"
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
	entries    []loggingEntry
	maxPage    int
	fail       func(filter string, page int) bool
	failStatus int
	lost       func(at time.Time) bool
	counter    func(minute int64) int
	changes    func(minute int64) int

	mu            sync.Mutex
	requests      int
	timestampOnly int
}

var (
	fakeTimeTerm = regexp.MustCompile(`timestamp(>=|<)"([^"]+)"`)
	fakeTextTerm = regexp.MustCompile(`textPayload:`)
	fakeJSONTerm = regexp.MustCompile(`jsonPayload\.(\w+)=`)
)

func fakeFilterTerms(filter string, term *regexp.Regexp) (terms [][2]string, err error) {
	for _, loc := range term.FindAllStringSubmatchIndex(filter, -1) {
		quoted, err := strconv.QuotedPrefix(filter[loc[1]:])
		if err != nil {
			return nil, err
		}
		value, err := strconv.Unquote(quoted)
		if err != nil {
			return nil, err
		}
		key := ""
		if len(loc) > 2 {
			key = filter[loc[2]:loc[3]]
		}
		terms = append(terms, [2]string{key, value})
	}
	return terms, nil
}

func fakeFilterTakes(e loggingEntry, texts, members [][2]string) bool {
	if len(e.JSONPayload) == 0 {
		return len(texts) > 0 && !slices.ContainsFunc(texts, func(term [2]string) bool { return !strings.Contains(e.TextPayload, term[1]) })
	}
	var payload map[string]any
	if err := json.Unmarshal(e.JSONPayload, &payload); err != nil {
		return false
	}
	return len(members) > 0 && !slices.ContainsFunc(members, func(term [2]string) bool { return payload[term[0]] != any(term[1]) })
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
		http.Error(w, "backend error", cmp.Or(f.failStatus, http.StatusInternalServerError))
		return
	}
	var from, to time.Time
	for _, m := range fakeTimeTerm.FindAllStringSubmatch(req.Filter, -1) {
		at, err := time.Parse(time.RFC3339, m[2])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if m[1] == ">=" {
			from = at
		} else {
			to = at
		}
	}
	texts, err := fakeFilterTerms(req.Filter, fakeTextTerm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	members, err := fakeFilterTerms(req.Filter, fakeJSONTerm)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var matched []loggingEntry
	for _, e := range f.entries {
		if e.Timestamp.Before(from) || !e.Timestamp.Before(to) || f.lost != nil && f.lost(e.Timestamp) {
			continue
		}
		if fakeFilterTakes(e, texts, members) {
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

// countedLines is a log with one line in each second of the spans, beside a counter that rises by
// 60 in every minute.
func countedLines(t *testing.T, spans ...[2]time.Time) *fakeLogging {
	t.Helper()
	logging := &fakeLogging{counter: func(int64) int { return 60 }}
	line := mixFixture(t, "issue-read")
	for _, span := range spans {
		for at := span[0]; at.Before(span[1]); at = at.Add(time.Second) {
			line.Timestamp = at
			logging.entries = append(logging.entries, line)
		}
	}
	return logging
}

// countingMonitoring answers the request counter from the log's counter, else from the lines that
// the log was given, those that it lost among them, and every other query as fakeMonitoring does.
func countingMonitoring(logging *fakeLogging) http.Handler {
	lines := map[int64]int{}
	for _, e := range logging.entries {
		lines[e.Timestamp.Unix()/60]++
	}
	counter := logging.counter
	if counter == nil {
		counter = func(minute int64) int { return lines[minute] }
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		answer := counter
		switch {
		case q.Get("query") == serverChangesQuery(productionTestSelector) && q.Get("step") == "60s":
			if answer = logging.changes; answer == nil {
				answer = func(int64) int { return 0 }
			}
		case q.Get("query") != "sum(increase("+productionTestSelector+"[1m]))" || q.Get("step") != "60s":
			fakeMonitoring().ServeHTTP(w, r)
			return
		}
		start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		var values []string
		for at := start; at <= end; at += 60 {
			values = append(values, fmt.Sprintf(`[%d,"%d"]`, at, answer(at/60-1)))
		}
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[%s]}]}}`, strings.Join(values, ","))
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

func mixFetchOf(t *testing.T, dir string, logging *fakeLogging, extra ...string) error {
	t.Helper()
	logSrv := httptest.NewServer(logging)
	defer logSrv.Close()
	monSrv := httptest.NewServer(countingMonitoring(logging))
	defer monSrv.Close()
	args := append([]string{"-out", dir, "-view", mixTestView, "-requests-selector", productionTestSelector,
		"-logging-api", logSrv.URL, "-monitoring-api", monSrv.URL, "-prometheus-api", monSrv.URL + productionTestPromBase}, extra...)
	return mixFetchCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})
}

func runMixFetchAgainst(t *testing.T, logging *fakeLogging, extra ...string) mixFetchRun {
	t.Helper()
	return runMixFetchIn(t, t.TempDir(), logging, extra...)
}

func runMixFetchIn(t *testing.T, dir string, logging *fakeLogging, extra ...string) mixFetchRun {
	t.Helper()
	run := mixFetchRun{dir: dir, err: mixFetchOf(t, dir, logging, append([]string{
		"-from", mixTestFrom.Format(time.RFC3339), "-to", mixTestFrom.Add(24 * time.Hour).Format(time.RFC3339),
		"-project", "example-project", "-sessions-query", mixTestSessionsQuery}, extra...)...)}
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

func asJSONLine(t *testing.T, e loggingEntry) loggingEntry {
	t.Helper()
	fields, err := parseLineFields(e.TextPayload)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{}
	for _, field := range fields {
		switch field.Key {
		case "msg":
			payload["message"] = field.Value
		case "level":
			payload["severity"] = field.Value
		case "status", "elapsed_ms", "bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms":
			payload[field.Key] = json.Number(field.Value)
		default:
			payload[field.Key] = field.Value
		}
	}
	e.TextPayload = ""
	if e.JSONPayload, err = json.Marshal(payload); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestMixFetchParsesEveryLineShape: each shape of request line gives its fields, and the mix of a
// day of them. The day is the same byte for byte when production writes each line as JSON.
//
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
	inJSON := &fakeLogging{}
	for _, e := range logging.entries {
		inJSON.entries = append(inJSON.entries, asJSONLine(t, e))
	}
	if other := runMixFetchAgainst(t, inJSON); other.err != nil || other.json != run.json {
		t.Errorf("the same lines written as JSON give another mix (error %v):\n%s\nwant\n%s", other.err, other.json, run.json)
	}
	issue := run.route(t, "GET", "/api/v1/issues/{key}")
	if want := (mixDBMs{Lines: 3, TotalMs: 21 + 923 + 63}); issue.DBMs == nil || *issue.DBMs != want {
		t.Errorf("issue read's database time %+v, want %+v, that of all its lines of the day", issue.DBMs, want)
	}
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
	logging := &fakeLogging{counter: func(int64) int { return 0 }}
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
	if want := (mixDBMs{Lines: 1001, TotalMs: 1001 * 4}); r.RequestsPerDay != 1001 || r.Basis != mixBasisExact || r.DBMs == nil || *r.DBMs != want {
		t.Fatalf("GET /api/v1/issues/{key}/events: %g a day from %s, database time %+v; want 1001 from an exact count, and %+v from all its lines of the day", r.RequestsPerDay, r.Basis, r.DBMs, want)
	}
	if r.RequestsPerDay <= 1000 {
		t.Fatal("the route does not qualify for the judge's routes over 1,000 a day")
	}
}

// TestMixFetchWaitsOutAQuotaThatOthersUse: Cloud Logging's read quota is the project's, so other
// readers can use it up for minutes, and a capture that gave the window up would lose its whole day.
//
//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchWaitsOutAQuotaThatOthersUse(t *testing.T) {
	starts := mixSampleStarts(mixTestFrom)
	short := timeFilter(starts[5], starts[5].Add(mixSampleWindow))
	refused := 0
	run := runMixFetchAgainst(t, &fakeLogging{
		entries:    []loggingEntry{inSampleWindow(t, "key-hole", 5)},
		failStatus: http.StatusTooManyRequests,
		fail: func(filter string, _ int) bool {
			if !strings.HasSuffix(filter, short) || refused == 9 {
				return false
			}
			refused++
			return true
		},
	})
	if run.err != nil || !run.doc.Source.Complete || run.doc.Source.LinesRead == 0 {
		t.Errorf("after 9 refusals of one window mix-fetch returned %v with a mix marked complete %t of %d lines, want a whole mix", run.err, run.doc.Source.Complete, run.doc.Source.LinesRead)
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

// TestMixFetchRefusesLinesFarFromTheRequestCounter: over 96 sampled minutes of 26 December 2026 and
// as many of 28 December, a minute's lines were from 41% under to 42% over the counter's increase,
// and all of a day's lines at most 0.7% under it. So one minute 36 lines short of 60 is as on a good
// day; a minute with no line, as in half a day in a form that the reader does not take, makes the
// capture incomplete, and so does a loss that is small in each minute.
//
//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchRefusesLinesFarFromTheRequestCounter(t *testing.T) {
	var windows [][2]time.Time
	for _, start := range mixSampleStarts(mixTestFrom) {
		windows = append(windows, [2]time.Time{start, start.Add(mixSampleWindow)})
	}
	whole := runMixFetchAgainst(t, countedLines(t, windows...))
	if whole.err != nil {
		t.Fatal(whole.err)
	}
	if c := whole.doc.Source.Counter; c == nil || c.Minutes != 96 || c.WithoutCounter != 0 || c.Lines != 5760 || !within(c.Requests, 5760, 1e-6) {
		t.Errorf("the capture compared %+v, want the 5760 lines of 96 minutes with as many requests", c)
	}
	burst := countedLines(t, windows...)
	burst.lost = func(at time.Time) bool { return at.Before(windows[0][0].Add(36 * time.Second)) }
	if run := runMixFetchAgainst(t, burst); run.err != nil || !run.doc.Source.Complete {
		t.Errorf("with one minute 36 lines short of 60 got %v (complete %t), want a complete capture", run.err, run.doc.Source.Complete)
	}
	half := mixTestFrom.Add(12 * time.Hour)
	first := windows[48][0].Format(time.RFC3339)
	for name, tc := range map[string]struct {
		lost func(time.Time) bool
		want string
	}{
		"half a day":       {func(at time.Time) bool { return !at.Before(half) }, "48 of the 96 minutes read have lines far from those of the request counter: the minute from " + first + " has 0 lines, and the counter 60 requests"},
		"one line in four": {func(at time.Time) bool { return at.Second()%4 == 0 }, "the 96 minutes read have 4320 lines, more than 5% from the 5760 of the request counter"},
	} {
		logging := countedLines(t, windows...)
		logging.lost = tc.lost
		run := runMixFetchAgainst(t, logging)
		if run.err == nil || !strings.Contains(run.err.Error(), tc.want) || run.doc.Source.Complete {
			t.Errorf("%s lost: got %v (complete %t), want an incomplete capture and %q", name, run.err, run.doc.Source.Complete, tc.want)
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchTakesTooManyLinesOnlyWhereAServerStartedOrStopped(t *testing.T) {
	var windows [][2]time.Time
	for _, start := range mixSampleStarts(mixTestFrom) {
		windows = append(windows, [2]time.Time{start, start.Add(mixSampleWindow)})
	}
	first := windows[0][0].Unix() / 60
	last := windows[0][1].Add(-time.Second).Unix() / 60
	short := func(minute int64) int {
		if minute == first || minute == last {
			return 20
		}
		return 60
	}
	at := func(changed int64) func(int64) int {
		return func(minute int64) int {
			if minute == changed {
				return 2
			}
			return 0
		}
	}
	far := "1 of the 96 minutes read have lines far from those of the request counter: the minute from " + windows[0][0].Format(time.RFC3339)
	for name, tc := range map[string]struct {
		counter, changes func(int64) int
		lost             func(time.Time) bool
		want             string
		surplus          int
	}{
		"a server stopped at the end of the minute": {counter: short, changes: at(last + 1), surplus: 1},
		"a server started in the minute":            {counter: short, changes: at(first), surplus: 1},
		"no server changed":                         {counter: short, want: far + " has 60 lines, and the counter 20 requests"},
		"a server changed two minutes later":        {counter: short, changes: at(last + 2), want: far},
		"too few lines beside a changed server": {
			counter: func(int64) int { return 60 }, changes: at(first), want: far + " has 0 lines, and the counter 60 requests",
			lost: func(at time.Time) bool { return at.Before(windows[0][1]) },
		},
	} {
		logging := countedLines(t, windows...)
		logging.counter, logging.changes, logging.lost = tc.counter, tc.changes, tc.lost
		run := runMixFetchAgainst(t, logging)
		if (run.err == nil) != (tc.want == "") || run.err != nil && !strings.Contains(run.err.Error(), tc.want) || run.doc.Source.Complete != (tc.want == "") {
			t.Errorf("%s: got %v (complete %t), want %q", name, run.err, run.doc.Source.Complete, tc.want)
		}
		if c := run.doc.Source.Counter; c == nil || c.ServerChanged != tc.surplus {
			t.Errorf("%s: the capture compared %+v, want %d minutes with a surplus beside a changed server", name, c, tc.surplus)
		}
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
