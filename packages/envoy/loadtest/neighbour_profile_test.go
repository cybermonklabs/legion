package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// neighbourTestDay is the fake day; hour 16 is the replay's, hour 3 the busiest of both groups.
var neighbourTestDay = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

// insightsPoint is one hourly point of the fake: the hour it ends in and its value.
type insightsPoint struct {
	hour  int
	value float64
}

// insightsSeries is one series of the fake's answer: its database, its labels and its points.
type insightsSeries struct {
	database string
	labels   map[string]string
	points   []insightsPoint
}

// hourOf is a point at hour h of value v.
func hourOf(h int, v float64) insightsPoint { return insightsPoint{hour: h, value: v} }

// insightsAnswer is projects.timeSeries.list's answer for grouped series in the shape the API
// gives a REDUCE_SUM: the grouped labels alone, one point for each aligned hour, newest first.
func insightsAnswer(metric string, series ...insightsSeries) string {
	type point struct {
		Interval map[string]string `json:"interval"`
		Value    map[string]any    `json:"value"`
	}
	var out []map[string]any
	for _, s := range series {
		points := []point{}
		for _, p := range slices.Backward(s.points) {
			end := neighbourTestDay.Add(time.Duration(p.hour+1) * time.Hour)
			points = append(points, point{
				Interval: map[string]string{"startTime": end.Add(-time.Hour).Format(time.RFC3339), "endTime": end.Format(time.RFC3339)},
				Value:    map[string]any{"int64Value": fmt.Sprintf("%d", int64(p.value))},
			})
		}
		out = append(out, map[string]any{
			"metric":     map[string]any{"type": metric, "labels": s.labels},
			"resource":   map[string]any{"type": "cloudsql_instance_database", "labels": map[string]string{"database": s.database, "project_id": cloudsqlTestProject}},
			"metricKind": "DELTA", "valueType": "INT64", "points": points,
		})
	}
	b, _ := json.Marshal(map[string]any{"timeSeries": out})
	return string(b)
}

// insightsFake is a Monitoring server for one day of an instance. It records each read's query.
type insightsFake struct {
	mu     sync.Mutex
	reads  []url.Values
	series map[string][]insightsSeries
}

// neighbourTestSizes is the file of database sizes the profile test reads, as psql --csv prints
// INFRA's controller's read, with its one read_at to fill in: broker 12 GB, the daemons' databases
// 3 + 5 GB and legion_idle, which Query Insights does not name, 1 GB; Dispatch's and the system
// databases' sizes, which no group takes.
const neighbourTestSizes = `read_at,datname,bytes
%[1]s,broker,12000000000
%[1]s,cloudsqladmin,8000000
%[1]s,dispatch,100000000000
%[1]s,dispatch_stg,3000000000
%[1]s,legion_alpha,5000000000
%[1]s,legion_idle,1000000000
%[1]s,postgres,8000000
%[1]s,template0,7000000
%[1]s,template1,7000000
`

// neighbourPostgresTime is t as psql prints a timestamptz in UTC.
func neighbourPostgresTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000000-07")
}

// writeNeighbourSizes writes body as a sizes file and answers its path.
func writeNeighbourSizes(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "database-sizes.csv")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *insightsFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.reads = append(f.reads, q)
	f.mu.Unlock()
	metric := cloudsqlMetricOf(r)
	hourly := func(values map[int]float64) string {
		var points []cloudsqlPoint
		for h := 23; h >= 0; h-- {
			if v, ok := values[h]; ok {
				points = append(points, cloudsqlPoint{At: neighbourTestDay.Add(time.Duration(h)*time.Hour + 30*time.Minute), Value: v})
			}
		}
		return cloudsqlSeriesAnswer(metric, false, "", points...)
	}
	switch metric {
	case cloudsqlCPUMetric:
		fmt.Fprint(w, hourly(map[int]float64{3: 0.75, 16: 0.5}))
		return
	case neighbourReservedCoresMetric:
		fmt.Fprint(w, hourly(map[int]float64{3: 32, 16: 32}))
		return
	}
	if q.Get("aggregation.perSeriesAligner") != "ALIGN_DELTA" || q.Get("aggregation.alignmentPeriod") != "3600s" || q.Get("aggregation.crossSeriesReducer") != "REDUCE_SUM" {
		http.Error(w, "unexpected aggregation for "+metric, http.StatusBadRequest)
		return
	}
	series, ok := f.series[metric]
	if !ok {
		http.Error(w, "no such metric in the fake: "+metric, http.StatusBadRequest)
		return
	}
	start, _ := time.Parse(time.RFC3339, q.Get("interval.startTime"))
	end, _ := time.Parse(time.RFC3339, q.Get("interval.endTime"))
	var kept []insightsSeries
	for _, s := range series {
		in := insightsSeries{database: s.database, labels: s.labels}
		for _, p := range s.points {
			at := neighbourTestDay.Add(time.Duration(p.hour) * time.Hour)
			if !at.Before(start) && at.Before(end) {
				in.points = append(in.points, p)
			}
		}
		kept = append(kept, in)
	}
	fmt.Fprint(w, insightsAnswer(metric, kept...))
}

// newNeighbourInsightsFake is the day the profile test reads. In hour 16 the instance runs at 0.5
// of 32 cores (16 s/s) and its databases' execution − I/O − lock time is 2.7 s/s for dispatch,
// 0.8 for broker (1.0 less 0.2 of I/O), 0.4 for legion_alpha (0.5 less 0.1 of lock) and 0.1 for
// dispatch_stg: 4.0 s/s together, so the broker group's estimate is 0.8/4 × 16 = 3.2 CPU-s/s and
// the daemons group's (legion_alpha and dispatch_stg) 0.5/4 × 16 = 2.0. In hour 3 the instance runs
// at 0.75 of 32 cores (24 s/s) with dispatch 1.0, broker 0.5 and legion_alpha 1.5 (3.0 together):
// broker 4.0 and daemons 12.0, each group's busiest hour. In hour 16 broker read 10 blocks a second
// from disk and 1,000 from the buffer cache, and the daemons' databases 2 and 98 + 250. The fake
// holds no disk-use or live-row series: the sizes come from the file.
func newNeighbourInsightsFake() *insightsFake {
	const us = 3600 * 1e6 // one second a second over an hour, in microseconds
	db := func(name string, points ...insightsPoint) insightsSeries {
		return insightsSeries{database: name, labels: map[string]string{}, points: points}
	}
	labelled := func(name, key, value string, points ...insightsPoint) insightsSeries {
		return insightsSeries{database: name, labels: map[string]string{"database": name, key: value}, points: points}
	}
	return &insightsFake{series: map[string][]insightsSeries{
		insightsMetricPrefix + "aggregate/execution_time": {
			db("dispatch", hourOf(3, 1.0*us), hourOf(16, 2.7*us)),
			db("broker", hourOf(3, 0.5*us), hourOf(16, 1.0*us)),
			db("legion_alpha", hourOf(3, 1.5*us), hourOf(16, 0.5*us)),
			db("dispatch_stg", hourOf(16, 0.1*us)),
			db("postgres", hourOf(16, 0)),
		},
		insightsMetricPrefix + "aggregate/io_time":   {db("broker", hourOf(16, 0.2*us))},
		insightsMetricPrefix + "aggregate/lock_time": {db("legion_alpha", hourOf(16, 0.1*us))},
		neighbourBlocksReadMetric: {
			labelled("broker", "source", "disk", hourOf(16, 36000)),
			labelled("broker", "source", "buffer_cache", hourOf(16, 3600000)),
			labelled("legion_alpha", "source", "disk", hourOf(16, 7200)),
			labelled("legion_alpha", "source", "buffer_cache", hourOf(16, 352800)),
			labelled("dispatch_stg", "source", "buffer_cache", hourOf(16, 900000)),
			labelled("postgres", "source", "buffer_cache", hourOf(16, 100000)),
			labelled("dispatch", "source", "buffer_cache", hourOf(16, 5e7)),
		},
	}}
}

// runNeighbourProfileAgainst runs loadgen neighbour-profile against the fake with a static token,
// on neighbourTestSizes read an hour ago unless extra names another -database-sizes.
func runNeighbourProfileAgainst(t *testing.T, api string, extra ...string) (neighbourProfile, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "profile.json")
	sizes := writeNeighbourSizes(t, fmt.Sprintf(neighbourTestSizes, neighbourPostgresTime(time.Now().Add(-time.Hour))))
	args := append([]string{"-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-day", "2026-12-21", "-hour", "16",
		"-database-sizes", sizes, "-api", api, "-out", out}, extra...)
	err := neighbourProfileCommand(args, cloudsqlTestTokens)
	var p neighbourProfile
	if b, readErr := os.ReadFile(out); readErr == nil {
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("the profile is not JSON: %v", err)
		}
	}
	return p, err
}

// TestTheNeighbourProfileGivesEachGroupItsTargetsAndSize: from a fake day of Cloud Monitoring and a
// file of database sizes, the profile holds the broker group and the daemons group (every other
// database but Dispatch's and the system databases, legion_idle, which only the file names,
// included), each with its CPU estimate in the replay's hour and its busiest hour, each times the
// multiple; its blocks read by source in the replay's hour times the multiple; its size, the sum of
// its databases' bytes, each recorded beside it; and the read's time and source. The system
// databases are excluded with why.
func TestTheNeighbourProfileGivesEachGroupItsTargetsAndSize(t *testing.T) {
	fake := newNeighbourInsightsFake()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	p, err := runNeighbourProfileAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if p.Multiple != 10 || p.Hour != 16 || !p.From.Equal(neighbourTestDay.Add(16*time.Hour)) || !p.To.Equal(neighbourTestDay.Add(17*time.Hour)) {
		t.Errorf("the profile is of hour %d from %s to %s at multiple %g, want hour 16 of 2026-12-21 at 10", p.Hour, p.From, p.To, p.Multiple)
	}
	if got := p.Instance.CPUSecondsPerSecond[16]; got == nil || !near(*got, 16) {
		t.Errorf("the instance's CPU in hour 16 is %v, want 0.5 of 32 cores, 16 s/s", got)
	}
	if len(p.Groups) != 2 || p.Groups[0].Name != neighbourGroupBroker || p.Groups[1].Name != neighbourGroupDaemons {
		t.Fatalf("the profile's groups are %+v, want broker and daemons", p.Groups)
	}
	broker, daemons := p.Groups[0], p.Groups[1]
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"broker's estimate in hour 16", broker.Target.CPUSecondsPerSecond, 3.2},
		{"broker's CPU target", broker.Target.TargetCPUSPerS, 32},
		{"broker's busiest CPU target", broker.Busiest.TargetCPUSPerS, 40},
		{"daemons' estimate in hour 16", daemons.Target.CPUSecondsPerSecond, 2.0},
		{"daemons' CPU target", daemons.Target.TargetCPUSPerS, 20},
		{"daemons' busiest CPU target", daemons.Busiest.TargetCPUSPerS, 120},
		{"broker's share of the instance", broker.InstanceShare, 0.2},
		{"broker's execution ms/s", broker.ExecMsPerSecond, 1000},
		{"broker's I/O ms/s", broker.IOMsPerSecond, 200},
		{"daemons' execution ms/s", daemons.ExecMsPerSecond, 600},
		{"daemons' lock ms/s", daemons.LockMsPerSecond, 100},
		{"broker's disk block target", broker.Blocks.TargetDiskPerS, 100},
		{"broker's buffer cache block target", broker.Blocks.TargetBufferCachePerS, 10000},
		{"broker's block target", broker.Blocks.TargetTotalPerS, 10100},
		{"broker's block tolerance", broker.Blocks.Tolerance, 0.25},
		{"daemons' disk blocks/s", daemons.Blocks.DiskPerS, 2},
		{"daemons' buffer cache blocks/s", daemons.Blocks.BufferCachePerS, 348},
		{"daemons' block target", daemons.Blocks.TargetTotalPerS, 3500},
		{"broker's size", float64(broker.Bytes), 12e9},
		{"daemons' size", float64(daemons.Bytes), 9e9},
	} {
		if !near(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if broker.Target.Hour != 16 || broker.Busiest.Hour != 3 || daemons.Busiest.Hour != 3 {
		t.Errorf("hours: broker's target %d and busiest %d, daemons' busiest %d; want 16, 3, 3", broker.Target.Hour, broker.Busiest.Hour, daemons.Busiest.Hour)
	}
	if got := broker.CPUSecondsPerSecond[5]; got != nil {
		t.Errorf("broker's estimate in hour 5, which has no CPU, is %g, want null", *got)
	}
	var members []string
	var memberBytes []int64
	for _, m := range daemons.Databases {
		members = append(members, m.Name)
		memberBytes = append(memberBytes, m.Bytes)
	}
	if !slices.Equal(members, []string{"dispatch_stg", "legion_alpha", "legion_idle"}) || !slices.Equal(memberBytes, []int64{3e9, 5e9, 1e9}) {
		t.Errorf("daemons hold %v of %v bytes, want dispatch_stg, legion_alpha and legion_idle of 3, 5 and 1 GB", members, memberBytes)
	}
	if len(broker.Databases) != 1 || broker.Databases[0].Name != "broker" || broker.Databases[0].Bytes != 12e9 {
		t.Errorf("broker holds %+v, want broker alone, of 12 GB", broker.Databases)
	}
	var excluded []string
	for _, e := range p.Excluded {
		excluded = append(excluded, e.Name)
		if e.Reason == "" {
			t.Errorf("%s is excluded with no reason", e.Name)
		}
	}
	if !slices.Equal(excluded, []string{"cloudsqladmin", "postgres", "template0", "template1"}) {
		t.Errorf("excluded %v, want the system databases", excluded)
	}
	if age := time.Since(p.Size.ReadAt); age < 59*time.Minute || age > 61*time.Minute {
		t.Errorf("the size was read %s ago, want the file's read_at, an hour ago", age)
	}
	if p.Size.Rule == "" || !strings.Contains(p.Size.Source, "pg_database_size") || !strings.Contains(p.Size.Source, "database-sizes.csv") {
		t.Errorf("the size is %+v, want its rule and a source naming pg_database_size and the file", p.Size)
	}
	for _, want := range []struct {
		metric, filterPart string
		groupBy            []string
	}{
		{insightsMetricPrefix + "aggregate/execution_time", fmt.Sprintf("resource.labels.resource_id=%q", cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)), []string{"resource.label.database"}},
		{neighbourBlocksReadMetric, fmt.Sprintf("resource.labels.database_id=%q", cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)), []string{"metric.label.database", "metric.label.source"}},
	} {
		if !slices.ContainsFunc(fake.reads, func(q url.Values) bool {
			return strings.Contains(q.Get("filter"), want.metric) && strings.Contains(q.Get("filter"), want.filterPart) && slices.Equal(q["aggregation.groupByFields"], want.groupBy)
		}) {
			t.Errorf("no read of %s with %s grouped by %v", want.metric, want.filterPart, want.groupBy)
		}
	}
}

// TestTheNeighbourProfileRefusesWhatItCannotMeasure: an hour with no CPU point, a 403, bad flags and
// a sizes file it cannot take are each refused by name, and none writes a file.
func TestTheNeighbourProfileRefusesWhatItCannotMeasure(t *testing.T) {
	srv := httptest.NewServer(newNeighbourInsightsFake())
	t.Cleanup(srv.Close)
	if _, err := runNeighbourProfileAgainst(t, srv.URL, "-hour", "5"); err == nil || !strings.Contains(err.Error(), cloudsqlCPUMetric) {
		t.Errorf("an hour with no CPU point answered %v, want a refusal naming the CPU metric", err)
	}
	recent := neighbourPostgresTime(time.Now().Add(-time.Hour))
	for _, tc := range []struct {
		what, body, want string
	}{
		{"a file with no row", "read_at,datname,bytes\n", "no row"},
		{"another header", "time,db,size\n" + recent + ",broker,1\n", "header"},
		{"a row of two fields", fmt.Sprintf(neighbourTestSizes, recent) + recent + ",legion_beta\n", "line 11"},
		{"bytes that are not a number", strings.Replace(fmt.Sprintf(neighbourTestSizes, recent), "broker,12000000000", "broker,12 GB", 1), "line 2"},
		{"a read_at that is not a time", strings.Replace(fmt.Sprintf(neighbourTestSizes, recent), recent+",broker", "yesterday,broker", 1), "line 2"},
		{"a database twice", fmt.Sprintf(neighbourTestSizes, recent) + recent + ",broker,1\n", "broker twice"},
		{"two read_at values", strings.Replace(fmt.Sprintf(neighbourTestSizes, recent), recent+",broker", neighbourPostgresTime(time.Now().Add(-2*time.Hour))+",broker", 1), "two read_at"},
		{"a database Query Insights names that the file lacks", strings.Replace(fmt.Sprintf(neighbourTestSizes, recent), recent+",legion_alpha,5000000000\n", "", 1), "legion_alpha"},
		{"a read 8 days old", fmt.Sprintf(neighbourTestSizes, neighbourPostgresTime(time.Now().Add(-8*24*time.Hour))), "more than 7 days"},
	} {
		if p, err := runNeighbourProfileAgainst(t, srv.URL, "-database-sizes", writeNeighbourSizes(t, tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) || len(p.Groups) > 0 {
			t.Errorf("%s answered %v, want a refusal naming %q and no file", tc.what, err, tc.want)
		}
	}
	rfc3339 := fmt.Sprintf(neighbourTestSizes, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if _, err := runNeighbourProfileAgainst(t, srv.URL, "-database-sizes", writeNeighbourSizes(t, rfc3339)); err != nil {
		t.Errorf("a read_at in RFC 3339 answered %v, want it taken", err)
	}
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":403}}`, http.StatusForbidden)
	}))
	t.Cleanup(forbidden.Close)
	if _, err := runNeighbourProfileAgainst(t, forbidden.URL); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a 403 answered %v, want it named", err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-hour", "24"}, "-hour"},
		{[]string{"-hour", ""}, "-hour is required"},
		{[]string{"-day", "21-12-2026"}, "-day"},
		{[]string{"-multiple", "0"}, "-multiple"},
		{[]string{"-project", ""}, "-project"},
		{[]string{"-instance", ""}, "-instance"},
		{[]string{"-database-sizes", ""}, "-database-sizes is required"},
	} {
		if p, err := runNeighbourProfileAgainst(t, srv.URL, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) || len(p.Groups) > 0 {
			t.Errorf("%v answered %v, want a refusal naming %s and no file", tc.args, err, tc.want)
		}
	}
}
