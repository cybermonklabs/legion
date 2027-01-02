package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	productionTestSelector = `envoy_dispatch_http_request_duration_seconds_count{namespace="dispatch"}`
	productionTestPromBase = "/v1/projects/example-project/location/global/prometheus"
)

var productionTestSnapshot = time.Date(2026, 12, 1, 4, 37, 12, 0, time.UTC)

type fakeProductionMonitoring struct {
	requests   [24]int64
	logEntries [24]int64
	gapHour    int
}

func (f *fakeProductionMonitoring) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+cloudsqlTestToken {
		http.Error(w, "no credential", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
	from := mixTestFrom.Unix()
	matrix := func(values []string) {
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[%s]}]}}`, strings.Join(values, ","))
	}
	switch {
	case r.URL.Path == "/v3/projects/example-project/timeSeries":
		if q.Get("filter") != logEntryFilter || q.Get("aggregation.alignmentPeriod") != "3600s" || q.Get("aggregation.crossSeriesReducer") != "REDUCE_SUM" {
			http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		var points []string
		for i, n := range f.logEntries {
			at := mixTestFrom.Add(time.Duration(i) * time.Hour)
			points = append(points, fmt.Sprintf(`{"interval":{"startTime":%q,"endTime":%q},"value":{"int64Value":"%d"}}`,
				at.Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339), n))
		}
		_, _ = fmt.Fprintf(w, `{"timeSeries":[{"points":[%s]}]}`, strings.Join(points, ","))
	case r.URL.Path == productionTestPromBase+"/api/v1/query_range" && q.Get("query") == "sum("+productionTestSelector+")":
		if q.Get("step") != "60s" {
			http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		var values []string
		for at := start; at <= end; at += 60 {
			if hour, minute := (at-from)/3600, (at-from)%3600/60; int(hour) == f.gapHour && minute >= 10 && minute < 30 {
				continue
			}
			values = append(values, fmt.Sprintf(`[%d,"%d"]`, at, at-from))
		}
		matrix(values)
	case r.URL.Path == productionTestPromBase+"/api/v1/query_range" && q.Get("query") == "sum(increase("+productionTestSelector+"[1h]))":
		if q.Get("step") != "3600s" {
			http.Error(w, "unexpected query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		var values []string
		for at := start; at <= end; at += 3600 {
			values = append(values, fmt.Sprintf(`[%d,"%d.4"]`, at, f.requests[(at-from)/3600-1]))
		}
		matrix(values)
	default:
		fakeMonitoring().ServeHTTP(w, r)
	}
}

func newFakeProductionMonitoring(gapHour int) *fakeProductionMonitoring {
	f := &fakeProductionMonitoring{gapHour: gapHour}
	for i := range f.requests {
		f.requests[i], f.logEntries[i] = 400_000, 1000
	}
	f.requests[11] = 1_036_800
	f.logEntries[9] = 5000
	return f
}

func productionPeakAgainst(t *testing.T, logging *fakeLogging, monitoring *fakeProductionMonitoring, extra ...string) (*productionPeak, error) {
	t.Helper()
	logSrv := httptest.NewServer(logging)
	defer logSrv.Close()
	monSrv := httptest.NewServer(monitoring)
	defer monSrv.Close()
	out := filepath.Join(t.TempDir(), productionPeakFile)
	args := append([]string{"-snapshot", productionTestSnapshot.Format(time.RFC3339), "-out", out,
		"-requests-selector", productionTestSelector, "-sessions-query", mixTestSessionsQuery,
		"-prometheus-api", monSrv.URL + productionTestPromBase, "-logging-api", logSrv.URL, "-monitoring-api", monSrv.URL}, extra...)
	err := productionPeakCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})
	b, readErr := os.ReadFile(out)
	if errors.Is(readErr, os.ErrNotExist) {
		return nil, err
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	var peak productionPeak
	if jsonErr := json.Unmarshal(b, &peak); jsonErr != nil {
		t.Fatalf("%s is no production-peak file: %v", out, jsonErr)
	}
	return &peak, err
}

func checkListenerSessions(t *testing.T, s productionListenerSessions) {
	t.Helper()
	if s.Query != mixTestSessionsQuery || s.Points != 1440 || s.Peak != 1650 || !s.PeakAt.Equal(mixTestPeakAt) || !near(s.Mean, 121.0625) || s.Definition != listenerSessionsDefinition {
		t.Errorf("the listener's sessions are %+v, want 1440 points of %s, the peak 1650 at %s and the mean 121.0625", s, mixTestSessionsQuery, mixTestPeakAt)
	}
}

// TestProductionPeakTakesTheBusiestHourFromTheCounterOnACoveredDay: with a snapshot at 04:37Z, the
// command reads the 24 hours from 04:00Z the day before to 04:00Z; a 1-minute read of the counter
// has a point in every minute, so each hour's requests are the counter's increase over it, read at
// the hour's end and rounded, and the busiest, 15:00Z with 1,036,800, is 288 requests a second.
// The listener's sessions peak at 1650 at 15:00Z over a mean of 121.0625.
//
//nolint:paralleltest // it sends on http.DefaultTransport (productionPeakCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestProductionPeakTakesTheBusiestHourFromTheCounterOnACoveredDay(t *testing.T) {
	peak, err := productionPeakAgainst(t, &fakeLogging{}, newFakeProductionMonitoring(-1))
	if err != nil {
		t.Fatalf("production-peak: %v", err)
	}
	if peak == nil {
		t.Fatal("production-peak wrote no file")
	}
	busiest := time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
	if b := peak.Busiest; peak.Source != productionSourcePrometheus || !b.Hour.Equal(busiest) || b.Requests != 1_036_800 || b.PerSecond != 288 || peak.Fallback != "" {
		t.Errorf("the file gives source %q, fallback %q and the busiest hour %+v; want prometheus, none, and %s with 1036800 requests, 288 a second", peak.Source, peak.Fallback, b, busiest)
	}
	if !peak.From.Equal(mixTestFrom) || !peak.To.Equal(mixTestFrom.Add(24*time.Hour)) || peak.CountQuery != "sum(increase("+productionTestSelector+"[1h]))" {
		t.Errorf("the file reads %s to %s with %q, want %s to the next day's 04:00Z with sum(increase(<selector>[1h]))", peak.From, peak.To, peak.CountQuery, mixTestFrom)
	}
	if len(peak.Hours) != 24 {
		t.Fatalf("the file holds %d hours, want 24", len(peak.Hours))
	}
	for i, h := range peak.Hours {
		want := int64(400_000)
		if i == 11 {
			want = 1_036_800
		}
		if !h.Hour.Equal(mixTestFrom.Add(time.Duration(i)*time.Hour)) || h.CoveredMinutes != 60 || h.Requests == nil || *h.Requests != want || h.LogEntries != nil {
			t.Errorf("hour %d is %+v, want %s covered in 60 minutes with %d requests", i, h, mixTestFrom.Add(time.Duration(i)*time.Hour), want)
		}
	}
	checkListenerSessions(t, peak.Sessions)
}

// TestProductionPeakCountsTheBusiestHourFromTheAccessLogWhereTheScrapeMissesAnHour: the scrape
// has no point in minutes 10 to 29 of 07:00Z, so the counter's hours are not trusted. With -view
// and -project the command takes the hour of the container's most log entries, 13:00Z, and counts
// its request lines exactly, 7, though 15:00Z holds more lines; the file names the missed hour, says
// the hour was picked by log entries and keeps each hour's log entries and covered minutes.
//
//nolint:paralleltest // it sends on http.DefaultTransport (productionPeakCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestProductionPeakCountsTheBusiestHourFromTheAccessLogWhereTheScrapeMissesAnHour(t *testing.T) {
	line := mixFixture(t, "issue-read")
	logging := &fakeLogging{}
	picked, crowded := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
	for i := range 7 {
		e := line
		e.Timestamp = picked.Add(time.Duration(i) * 7 * time.Minute)
		logging.entries = append(logging.entries, e)
	}
	for i := range 20 {
		e := line
		e.Timestamp = crowded.Add(time.Duration(i) * time.Minute)
		logging.entries = append(logging.entries, e)
	}
	peak, err := productionPeakAgainst(t, logging, newFakeProductionMonitoring(3), "-view", mixTestView, "-project", "example-project")
	if err != nil {
		t.Fatalf("production-peak: %v", err)
	}
	if peak == nil {
		t.Fatal("production-peak wrote no file")
	}
	if b := peak.Busiest; peak.Source != productionSourceAccessLog || !b.Hour.Equal(picked) || b.Requests != 7 || !near(b.PerSecond, 7.0/3600) || !strings.Contains(b.PickedBy, "log entries") {
		t.Errorf("the file gives source %q and the busiest hour %+v; want the access log's 13:00Z with 7 request lines, picked by the container's log entries", peak.Source, b)
	}
	if want := "2026-11-30T07:00Z (40 of 60 minutes)"; !strings.Contains(peak.Fallback, want) || strings.Contains(peak.Fallback, "08:00Z") {
		t.Errorf("the file's fallback reason is %q, want it to name %s alone", peak.Fallback, want)
	}
	if peak.View != mixTestView || peak.RequestFilter != requestFilter+" "+timeFilter(picked, picked.Add(time.Hour)) || peak.LogEntryFilter != logEntryFilter || peak.CountQuery != "" {
		t.Errorf("the file names the view %q, the request filter %q, the log entry filter %q and the count query %q; want the access log's and no count query", peak.View, peak.RequestFilter, peak.LogEntryFilter, peak.CountQuery)
	}
	for i, h := range peak.Hours {
		entries, covered := int64(1000), 60
		if i == 9 {
			entries = 5000
		}
		if i == 3 {
			covered = 40
		}
		if h.LogEntries == nil || *h.LogEntries != entries || h.CoveredMinutes != covered || h.Requests != nil {
			t.Errorf("hour %d is %+v, want %d log entries, %d covered minutes and no counter requests", i, h, entries, covered)
		}
	}
	checkListenerSessions(t, peak.Sessions)
}

// TestProductionPeakRefusesAMissedHourWithoutTheAccessLogsFlags: where the scrape misses minutes of
// 07:00Z and the command has no -view and -project, it refuses, naming the hour and the flags, and
// writes no file.
//
//nolint:paralleltest // it sends on http.DefaultTransport (productionPeakCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestProductionPeakRefusesAMissedHourWithoutTheAccessLogsFlags(t *testing.T) {
	peak, err := productionPeakAgainst(t, &fakeLogging{}, newFakeProductionMonitoring(3))
	if err == nil || !strings.Contains(err.Error(), "2026-11-30T07:00Z (40 of 60 minutes)") || !strings.Contains(err.Error(), "give -view and -project") {
		t.Errorf("production-peak with a missed hour and no -view answered %v, want a refusal naming 2026-11-30T07:00Z and -view and -project", err)
	}
	if peak != nil {
		t.Errorf("production-peak refused and wrote %+v", *peak)
	}
}
