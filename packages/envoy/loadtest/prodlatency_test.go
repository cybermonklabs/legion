package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProdLatencyReadsBothForms(t *testing.T) {
	from := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	at := func(e loggingEntry, minute int) loggingEntry {
		e.Timestamp = from.Add(time.Duration(minute) * time.Minute)
		return e
	}
	logging := &fakeLogging{entries: []loggingEntry{
		at(mixFixture(t, "issue-read"), 1), at(mixFixture(t, "host-tailnet"), 2),
		at(jsonFixture(t, "issue-read"), 3), at(jsonFixture(t, "host-service"), 4),
		at(mixFixture(t, "key-hole"), 5), at(jsonFixture(t, "key-hole"), 6),
		at(jsonFixture(t, "envelope-dispatch-rate-reading"), 7),
	}}
	srv := httptest.NewServer(logging)
	defer srv.Close()
	tokens, err := cloudsqlTestTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lr := &loggingReader{client: srv.Client(), base: srv.URL, tokens: tokens, views: []string{mixTestView}}
	elapsed, err := prodLatencyLineElapsed(context.Background(), lr, familyIssueRead, from, from.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(elapsed)
	if want := []int64{22, 64, 113, 291}; !slices.Equal(elapsed, want) {
		t.Errorf("the issue read's lines took %v ms, want %v, the two of each form", elapsed, want)
	}
}

var prodLatencySelectorRe = regexp.MustCompile(`rate\(` + regexp.QuoteMeta(httpDurationMetric) + `_bucket\{(.*?)\}\[`)

func TestProdLatencyQueryCoversTheFamilysRoutes(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	at := from.Add(time.Minute)
	type filterEntry struct {
		name    string
		entry   loggingEntry
		family  routeFamily
		elapsed int64
	}
	var entries []filterEntry
	add := func(name string, entry loggingEntry, family routeFamily, elapsed int64) {
		entries = append(entries, filterEntry{name, entry, family, elapsed})
	}
	addForms := func(method, pattern, message string, family routeFamily) {
		for _, form := range []string{"historical", "structured", "compact", "whitespace"} {
			elapsed := int64(len(entries) + 1)
			entry := loggingEntry{Timestamp: at}
			switch form {
			case "historical":
				entry.TextPayload = fmt.Sprintf(
					`time=%s level=INFO msg=%q method=%s route=%s status=200 elapsed_ms=%d`,
					at.Format(time.RFC3339), message, method, pattern, elapsed)
			case "structured", "compact":
				compact := fmt.Sprintf(`{"message":%q,"method":%q,"route":%q,"status":200,"elapsed_ms":%d}`,
					message, method, pattern, elapsed)
				if form == "structured" {
					entry.JSONPayload = json.RawMessage(compact)
				} else {
					entry.TextPayload = compact
				}
			case "whitespace":
				entry.TextPayload = fmt.Sprintf(" \n{\t\"elapsed_ms\" : %d,\r\n\"route\"\t:\t%q, \"message\" : %q,\n\"status\":200,\"method\" : %q\n}\t",
					elapsed, pattern, message, method)
			}
			add(method+" "+pattern+" "+message+" "+form, entry, family, elapsed)
		}
	}
	everyRoute := map[string]routeFamily{}
	for _, group := range familyTable {
		for i, route := range group.routes {
			everyRoute[route] = group.family
			method, pattern, named := strings.Cut(route, " ")
			if !named {
				method, pattern = http.MethodGet, route
			}
			addForms(method, pattern, "dispatch: request", group.family)
			if !named {
				addForms(http.MethodPost, pattern, "dispatch: request", group.family)
			} else if group.family != familyOther {
				addForms(http.MethodOptions, pattern, "dispatch: request", familyNone)
			}
			if i != 0 || group.family == familyOther {
				continue
			}
			addForms(method, pattern, "dispatch: request closed by its client", familyNone)
			addForms(method, pattern, "not dispatch: request", familyNone)
			tail := fmt.Sprintf(`"method":%q,"route":%q,"status":200,"elapsed_ms":1}`, method, pattern)
			compact := `{"message":"dispatch: request",` + tail
			for _, c := range []struct {
				name string
				text string
			}{
				{"missing message", `{` + tail},
				{"nested message", `{"details":{"message":"dispatch: request"},` + tail},
				{"quoted message", `{"details":"\"message\":\"dispatch: request\"",` + tail},
				{"prefixed object", "prefix " + compact},
				{"suffixed object", compact + " trailing"},
				{"nested route", fmt.Sprintf(`{"message":"dispatch: request","method":%q,"details":{"route":%q},"status":200}`, method, pattern)},
				{"quoted route", fmt.Sprintf(`{"message":"dispatch: request","method":%q,"details":%q,"status":200}`, method, `"route":`+strconv.Quote(pattern))},
				{"nested method", fmt.Sprintf(`{"message":"dispatch: request","route":%q,"details":{"method":%q},"status":200}`, pattern, method)},
				{"quoted method", fmt.Sprintf(`{"message":"dispatch: request","route":%q,"details":%q,"status":200}`, pattern, `"method":`+strconv.Quote(method))},
			} {
				add(route+" "+c.name, loggingEntry{Timestamp: at, TextPayload: c.text}, familyNone, 0)
			}
		}
	}
	outside := map[string]bool{}
	for _, group := range familyTable {
		if group.family == familyOther {
			continue
		}
		methods := map[string]bool{}
		for _, route := range group.routes {
			if method, _, named := strings.Cut(route, " "); named {
				methods[method] = true
			}
		}
		for _, route := range group.routes {
			_, pattern, named := strings.Cut(route, " ")
			if !named {
				continue
			}
			for method := range methods {
				pair := method + " " + pattern
				if _, mounted := everyRoute[pair]; mounted || outside[pair] {
					continue
				}
				outside[pair] = true
				addForms(method, pattern, "dispatch: request", familyNone)
			}
		}
	}
	addForms(http.MethodGet, "/not-a-family-route", "dispatch: request", familyNone)
	tokens, err := cloudsqlTestTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	read := 0
	for _, group := range familyTable {
		if group.family == familyOther {
			continue
		}
		read++
		t.Run(string(group.family), func(t *testing.T) {
			want := slices.Clone(group.routes)
			slices.Sort(want)
			query := prodLatencyQuery(group.family, 0.95, time.Hour)
			var got []string
			for _, m := range prodLatencySelectorRe.FindAllStringSubmatch(query, -1) {
				got = append(got, routeOfLabels(t, m[1]))
			}
			slices.Sort(got)
			for _, route := range got {
				if everyRoute[route] != group.family {
					t.Errorf("query names %q, a route of family %q", route, everyRoute[route])
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("query names\n %v\nwant exactly\n %v", got, want)
			}

			var wantElapsed []int64
			logging := &fakeLogging{entries: make([]loggingEntry, len(entries))}
			for i, c := range entries {
				logging.entries[i] = c.entry
				if c.family == group.family {
					wantElapsed = append(wantElapsed, c.elapsed)
				}
			}
			logging.maxPage = max(1, len(wantElapsed)/2)
			checkedFilter := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read Logging request: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				var req entriesListRequest
				if err := json.Unmarshal(raw, &req); err != nil {
					t.Errorf("decode Logging request: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				length := utf8.RuneCountInString(req.Filter)
				t.Logf("Cloud Logging filter: %d characters", length)
				if length > 20000 {
					t.Errorf("Cloud Logging filter has %d characters, limit 20000", length)
					http.Error(w, "filter exceeds 20000 characters", http.StatusBadRequest)
					return
				}
				if req.Filter != checkedFilter {
					match, err := parseFakeFilter(req.Filter)
					if err != nil {
						t.Errorf("parse outgoing Logging filter: %v", err)
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					for _, c := range entries {
						if selected, want := match(c.entry), c.family == group.family; selected != want {
							t.Errorf("Logging filter selects %s: %t, want %t", c.name, selected, want)
						}
					}
					checkedFilter = req.Filter
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				logging.ServeHTTP(w, r)
			}))
			defer srv.Close()
			lr := &loggingReader{client: srv.Client(), base: srv.URL, tokens: tokens, views: []string{mixTestView}}
			elapsed, err := prodLatencyLineElapsed(context.Background(), lr, group.family, from, to)
			if err != nil {
				t.Fatal(err)
			}
			if lr.pages < 2 {
				t.Errorf("read %d Logging pages, want pagination", lr.pages)
			}
			slices.Sort(elapsed)
			slices.Sort(wantElapsed)
			if !slices.Equal(elapsed, wantElapsed) {
				t.Errorf("request lines took %v ms, want %v", elapsed, wantElapsed)
			}
		})
	}
	if read == 0 {
		t.Fatal("no readable family was checked")
	}
}

func routeOfLabels(t *testing.T, labels string) string {
	t.Helper()
	method := labelValue(labels, "method")
	route := labelValue(labels, "route")
	if route == "" {
		t.Fatalf("a selector names no route: %q", labels)
	}
	if method == "" {
		return route
	}
	return method + " " + route
}

func labelValue(labels, name string) string {
	re := regexp.MustCompile(name + `="((?:[^"\\]|\\.)*)"`)
	m := re.FindStringSubmatch(labels)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestProdLatencyRouteSelectorNamesAPathOnlyRoute(t *testing.T) {
	t.Parallel()
	sel := prodLatencyRouteSelector("/api/v1/events", time.Hour)
	if !strings.Contains(sel, `route="/api/v1/events"`) {
		t.Errorf("selector = %q, want it to name the path route", sel)
	}
	if strings.Contains(sel, `route=""`) {
		t.Errorf("selector names an empty route: %q", sel)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's Prometheus read), whose idle connections another test's httptest.Server.Close closes.
func TestProdLatencyEvaluatesTheHistogramAtTheWindowEnd(t *testing.T) {
	from := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	var gotStart, gotEnd string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query_range":
			gotStart = r.URL.Query().Get("start")
			gotEnd = r.URL.Query().Get("end")
			_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"values":[[%d,"0.25"]]}]}}`, to.Unix())
		case "/v2/entries:list":
			_, _ = io.WriteString(w, `{"entries":[]}`)
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	err := prodLatencyCommand([]string{
		"-family", string(familyIssueRead), "-from", from.Format(time.RFC3339), "-to", to.Format(time.RFC3339),
		"-view", "projects/p/locations/global/buckets/b/views/v", "-prometheus-api", srv.URL, "-logging-api", srv.URL,
	}, cloudsqlTestTokens)
	if err != nil {
		t.Fatalf("prod-latency: %v", err)
	}
	want := strconv.FormatInt(to.Unix(), 10)
	if gotStart != want || gotEnd != want {
		t.Errorf("query_range start=%s end=%s, want both %s (evaluated at to)", gotStart, gotEnd, want)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's Prometheus read), whose idle connections another test's httptest.Server.Close closes.
func TestProdLatencyErrorsWhenPrometheusReturnsNoPoint(t *testing.T) {
	from := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query_range" {
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"matrix","result":[{"values":[]}]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"entries":[]}`)
	}))
	defer srv.Close()
	err := prodLatencyCommand([]string{
		"-family", string(familyIssueRead), "-from", from.Format(time.RFC3339), "-to", to.Format(time.RFC3339),
		"-view", "projects/p/locations/global/buckets/b/views/v", "-prometheus-api", srv.URL, "-logging-api", srv.URL,
	}, cloudsqlTestTokens)
	if err == nil {
		t.Fatal("prod-latency did not error when the histogram held no point")
	}
	if !strings.Contains(err.Error(), "no point") {
		t.Errorf("error = %v, want it to name the missing point", err)
	}
}
