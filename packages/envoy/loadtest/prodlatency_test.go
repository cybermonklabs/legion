package main

import (
	"context"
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
)

// TestProdLatencyReadsBothForms: prod-latency's read of the request-log view takes the family's
// request lines in either form, the text form's textPayload and the JSON form's jsonPayload, and no
// line of another family or of another message.
func TestProdLatencyReadsBothForms(t *testing.T) {
	from := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	at := func(e loggingEntry, minute int) loggingEntry {
		e.Timestamp = from.Add(time.Duration(minute) * time.Minute)
		return e
	}
	logging := &fakeLogging{entries: []loggingEntry{
		at(mixFixture(t, "issue-read"), 1), at(mixFixture(t, "host-tailnet"), 2), // text: 22 and 64 ms
		at(jsonFixture(t, "issue-read"), 3), at(jsonFixture(t, "host-service"), 4), // JSON: 113 and 291 ms
		at(mixFixture(t, "key-hole"), 5), at(jsonFixture(t, "key-hole"), 6), // the events family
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

// prodLatencySelectorRoute reads the "<METHOD> <pattern>" a bucket-rate selector names from its
// method and route labels, or the pattern alone when it names no method (a path-only mount).
var prodLatencySelectorRe = regexp.MustCompile(`rate\(` + regexp.QuoteMeta(httpDurationMetric) + `_bucket\{(.*?)\}\[`)

// TestProdLatencyQueryCoversTheFamilysRoutes: for every readable family the PromQL the prod-latency
// read sends names exactly that family's routes (K2's (method, pattern) pairs), and no route of
// another family. The expected routes are read from familyTable here by hand, never from the query
// builder under test.
func TestProdLatencyQueryCoversTheFamilysRoutes(t *testing.T) {
	// everyRoute maps each "<METHOD> <pattern>" (or path-only pattern) to its one family, so a
	// family's query is checked to name none of another family's.
	everyRoute := map[string]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			everyRoute[route] = group.family
		}
	}

	read := 0
	for _, group := range familyTable {
		if group.family == familyOther {
			continue
		}
		read++
		want := slices.Clone(group.routes)
		slices.Sort(want)

		query := prodLatencyQuery(group.family, 0.95, time.Hour)
		if !strings.HasPrefix(query, "histogram_quantile(0.95, sum by (le) (") {
			t.Errorf("family %s: query is not a histogram_quantile sum by (le): %s", group.family, query)
			continue
		}
		var got []string
		for _, m := range prodLatencySelectorRe.FindAllStringSubmatch(query, -1) {
			got = append(got, routeOfLabels(t, m[1]))
		}
		slices.Sort(got)
		for _, route := range got {
			if everyRoute[route] != group.family {
				t.Errorf("family %s: query names %q, a route of family %q", group.family, route, everyRoute[route])
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("family %s: query names\n %v\nwant exactly\n %v", group.family, got, want)
		}
	}
	if read == 0 {
		t.Fatal("no readable family was checked")
	}
}

// routeOfLabels reconstructs "<METHOD> <pattern>" (or the pattern alone) from a selector's label
// text, method="GET",route="/a" or route="/a".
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

// labelValue reads the value of label name from a selector's label text, "" when absent.
func labelValue(labels, name string) string {
	re := regexp.MustCompile(name + `="((?:[^"\\]|\\.)*)"`)
	m := re.FindStringSubmatch(labels)
	if m == nil {
		return ""
	}
	return m[1]
}

// TestProdLatencyRouteSelectorNamesAPathOnlyRoute: a path-only mount (no method) names its route
// label, not route="". Seen failing first: head emitted route="".
func TestProdLatencyRouteSelectorNamesAPathOnlyRoute(t *testing.T) {
	sel := prodLatencyRouteSelector("/api/v1/events", time.Hour)
	if !strings.Contains(sel, `route="/api/v1/events"`) {
		t.Errorf("selector = %q, want it to name the path route", sel)
	}
	if strings.Contains(sel, `route=""`) {
		t.Errorf("selector names an empty route: %q", sel)
	}
}

// TestProdLatencyEvaluatesTheHistogramAtTheWindowEnd: the rate(...[window]) is evaluated at to, so
// query_range sends start == end == to. Seen failing first: head evaluated at from (start == from).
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

// TestProdLatencyErrorsWhenPrometheusReturnsNoPoint: a series with an empty values array is an error
// naming the missing point, not a panic. Seen failing first: head indexed points[len-1] and panicked.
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
