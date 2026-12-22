package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const (
	cloudsqlTestProject  = "example-project"
	cloudsqlTestInstance = "dispatch-example"
	cloudsqlTestToken    = "ya29.test-token"
)

// cloudsqlTestTokens is the command's token source in a test: a static token, as a Google identity
// gives one.
func cloudsqlTestTokens(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cloudsqlTestToken, TokenType: "Bearer"}), nil
}

// cloudsqlAnswer is Cloud Monitoring's answer to projects.timeSeries.list for the CPU in its
// recorded shape: one cloudsql_database series, its points newest first, with the alignment's
// unit. The CPU is a DOUBLE series, so each point carries doubleValue.
func cloudsqlAnswer(nextPageToken string, points ...cloudsqlCPUPoint) string {
	values := make([]cloudsqlPoint, 0, len(points))
	for _, p := range points {
		values = append(values, cloudsqlPoint{At: p.At, Value: p.Utilization})
	}
	return cloudsqlSeriesAnswer(cloudsqlCPUMetric, false, nextPageToken, values...)
}

// cloudsqlSeriesAnswer is that answer for any of the three series the command reads. An INT64
// series -- the memory's bytes and the instance's RAM -- carries int64Value, which protobuf's
// JSON writes as a string, and a DOUBLE series carries doubleValue.
func cloudsqlSeriesAnswer(metric string, int64Value bool, nextPageToken string, points ...cloudsqlPoint) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"timeSeries":[{"metric":{"type":%q,"labels":{}},`, metric)
	fmt.Fprintf(&b, `"resource":{"type":"cloudsql_database","labels":{"database_id":%q,"project_id":%q,"region":"us-central1"}},`,
		cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance), cloudsqlTestProject)
	kind := `"metricKind":"GAUGE","valueType":"DOUBLE","points":[`
	if int64Value {
		kind = `"metricKind":"GAUGE","valueType":"INT64","points":[`
	}
	b.WriteString(kind)
	for i, p := range points {
		if i > 0 {
			b.WriteString(",")
		}
		value := fmt.Sprintf(`{"doubleValue":%g}`, p.Value)
		if int64Value {
			value = fmt.Sprintf(`{"int64Value":"%d"}`, int64(p.Value))
		}
		fmt.Fprintf(&b, `{"interval":{"startTime":%q,"endTime":%q},"value":%s}`,
			p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), value)
	}
	b.WriteString(`]}],"unit":"10^2.%"`)
	if nextPageToken != "" {
		fmt.Fprintf(&b, `,"nextPageToken":%q`, nextPageToken)
	}
	b.WriteString("}")
	return b.String()
}

// cloudsqlLabeledAnswer is Cloud Monitoring's answer for a DOUBLE metric with a label: one series
// for each value of label, each of its points.
func cloudsqlLabeledAnswer(metric, label string, series map[string][]cloudsqlPoint) string {
	var b strings.Builder
	b.WriteString(`{"timeSeries":[`)
	for i, value := range slices.Sorted(maps.Keys(series)) {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"metric":{"type":%q,"labels":{%q:%q}},"resource":{"type":"cloudsql_database","labels":{"database_id":%q}},"metricKind":"GAUGE","valueType":"DOUBLE","points":[`,
			metric, label, value, cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance))
		for j, p := range series[value] {
			if j > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"interval":{"startTime":%q,"endTime":%q},"value":{"doubleValue":%g}}`,
				p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), p.Value)
		}
		b.WriteString("]}")
	}
	b.WriteString(`],"unit":"%"}`)
	return b.String()
}

// TestCloudSQLIOReadsTheWritesTheMemorysComponentsAndEachMinute: the IO read takes the disk's writes
// and bytes written, each with its minutes' p95 a second, the memory's components by their label,
// each with its mean and highest minute, and the data cache's use and hit ratio of each minute, a
// minute no read reached left out.
func TestCloudSQLIOReadsTheWritesTheMemorysComponentsAndEachMinute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metric := cloudsqlMetricOf(r)
		series := map[string][]cloudsqlPoint{
			cloudsqlDiskWriteOpsMetric:    minutePoints(600, 1200, 1800, 2400),
			cloudsqlDiskWriteBytesMetric:  minutePoints(60e6, 120e6),
			cloudsqlDataCacheQuotaMetric:  minutePoints(1500<<30, 1500<<30, 1500<<30),
			cloudsqlDataCacheUsedMetric:   minutePoints(100<<30, 200<<30, 300<<30),
			cloudsqlDataCacheHitsMetric:   minutePoints(90, 0, 30),
			cloudsqlDataCacheMissesMetric: minutePoints(10, 0, 70),
		}
		if metric == cloudsqlMemoryComponentsMetric {
			fmt.Fprint(w, cloudsqlLabeledAnswer(metric, cloudsqlMemoryComponentLabel, map[string][]cloudsqlPoint{
				"Usage": minutePoints(40, 60, 50), "Free": minutePoints(10, 10, 10)}))
			return
		}
		if points, ok := series[metric]; ok {
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, true, "", points...))
			return
		}
		fmt.Fprint(w, `{"unit":"1"}`)
	}))
	t.Cleanup(srv.Close)
	tokens, _ := cloudsqlTestTokens(context.Background())
	f, err := readCloudSQLIOForWindow(context.Background(), srv.URL, tokens, cloudsqlTestProject, cloudsqlTestInstance, cgWinStart, cgWinEnd, cloudsqlIOTestCPU)
	if err != nil {
		t.Fatalf("readCloudSQLIOForWindow: %v", err)
	}
	// 600 to 2,400 writes a minute are 10 to 40 a second; the p95 of four minutes is the fourth.
	if f.WriteOps.Total != 6000 || f.WriteOps.PerSP95 == nil || *f.WriteOps.PerSP95 != 40 || f.WriteOps.PerSMax1m == nil || *f.WriteOps.PerSMax1m != 40 {
		t.Errorf("write_ops is %+v (p95 %v), want 6000 over four minutes, p95 and highest 40 a second", f.WriteOps, shown(f.WriteOps.PerSP95))
	}
	if f.WriteBytes.Total != 180e6 || len(f.WriteBytes.Points) != 2 {
		t.Errorf("write_bytes is %+v, want 180 MB over two minutes", f.WriteBytes)
	}
	got := map[string][2]float64{}
	for _, c := range f.MemoryComponents.Components {
		got[c.Component] = [2]float64{c.MeanPct, c.MaxPct}
	}
	if want := map[string][2]float64{"Usage": {50, 60}, "Free": {10, 10}}; !maps.Equal(got, want) {
		t.Errorf("the memory's components are %v, want %v", got, want)
	}
	var ratios []float64
	for _, p := range f.DataCache.HitRatioPoints {
		ratios = append(ratios, p.Value)
	}
	if !slices.Equal(ratios, []float64{0.9, 0.3}) || len(f.DataCache.BytesUsedPoints) != 3 {
		t.Errorf("the data cache's minutes are hit ratios %v and %d use points, want 0.9 and 0.3 and three", ratios, len(f.DataCache.BytesUsedPoints))
	}
}

// The memory the test instance reports: two points of its total usage, and its RAM.
var (
	cloudsqlTestMemory = []cloudsqlPoint{
		{At: cgWinStart.Add(time.Minute), Value: 20 << 30},
		{At: cgWinStart.Add(2 * time.Minute), Value: 24 << 30},
	}
	cloudsqlTestQuota = []cloudsqlPoint{{At: cgWinStart.Add(time.Minute), Value: 60 << 30}}
)

// cloudsqlMetricOf is the metric a read's filter names.
func cloudsqlMetricOf(r *http.Request) string {
	_, rest, ok := strings.Cut(r.URL.Query().Get("filter"), `metric.type="`)
	if !ok {
		return ""
	}
	metric, _, _ := strings.Cut(rest, `"`)
	return metric
}

// cloudsqlMemoryAnswer answers the two memory reads of a test whose subject is the CPU, so each
// such test serves the whole command and not only the series it is about.
func cloudsqlMemoryAnswer(r *http.Request) (string, bool) {
	switch cloudsqlMetricOf(r) {
	case cloudsqlMemoryMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", cloudsqlTestMemory...), true
	case cloudsqlMemoryQuotaMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryQuotaMetric, true, "", cloudsqlTestQuota...), true
	}
	return "", false
}

// cloudsqlStepDir is a step directory whose meta.json holds the test window (cgroup_test.go).
func cloudsqlStepDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	meta, err := json.Marshal(metaFile{Step: "cloudsql", WindowStart: cgWinStart, WindowEnd: cgWinEnd})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runCloudSQLCPUAgainst runs the command against the test Monitoring server with the static token
// source and reads back what it wrote. It states a 16-vCPU instance, so the tests' core figures do
// not move with the default, which follows production's tier.
func runCloudSQLCPUAgainst(t *testing.T, api string, extra ...string) (string, cloudsqlCPUFile, error) {
	t.Helper()
	dir := cloudsqlStepDir(t)
	args := append([]string{
		"-step", dir, "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", api, "-vcpus", "16",
	}, extra...)
	err := cloudSQLCPUCommand(args, cloudsqlTestTokens)
	out := filepath.Join(dir, "cloudsql-cpu.json")
	var f cloudsqlCPUFile
	if b, readErr := os.ReadFile(out); readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("cloudsql-cpu.json is not JSON: %v: %s", err, b)
		}
	}
	return out, f, err
}

// TestCloudSQLCPUReadsTheWindow: against a recorded-shape answer, the request carries the
// filter, the interval and the 60 s alignment the step's window asks for, and the file holds the
// mean, the peak and every sample, as fractions and as cores of the stated vCPU count.
func TestCloudSQLCPUReadsTheWindow(t *testing.T) {
	points := []cloudsqlCPUPoint{
		{At: cgWinStart.Add(3 * time.Minute), Utilization: 0.30},
		{At: cgWinStart.Add(2 * time.Minute), Utilization: 0.50},
		{At: cgWinStart.Add(1 * time.Minute), Utilization: 0.25},
	}
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			fmt.Fprint(w, body)
			return
		}
		got = r
		fmt.Fprint(w, cloudsqlAnswer("", points...))
	}))
	t.Cleanup(srv.Close)

	out, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	if got == nil {
		t.Fatal("the command made no request to Cloud Monitoring")
	}
	if got.Method != http.MethodGet {
		t.Errorf("the read is a %s, want the GET of projects.timeSeries.list", got.Method)
	}
	if want := "/v3/projects/" + cloudsqlTestProject + "/timeSeries"; got.URL.Path != want {
		t.Errorf("the read asked for %s, want %s", got.URL.Path, want)
	}
	if auth := got.Header.Get("Authorization"); auth != "Bearer "+cloudsqlTestToken {
		t.Errorf("the read carries %q, want the token source's token", auth)
	}
	q := got.URL.Query()
	for key, want := range map[string]string{
		"filter": fmt.Sprintf("metric.type=%q AND resource.labels.database_id=%q", cloudsqlCPUMetric,
			cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)),
		"interval.startTime":           cgWinStart.Format(time.RFC3339),
		"interval.endTime":             cgWinEnd.Format(time.RFC3339),
		"aggregation.alignmentPeriod":  "60s",
		"aggregation.perSeriesAligner": "ALIGN_MEAN",
	} {
		if q.Get(key) != want {
			t.Errorf("the read's %s is %q, want %q", key, q.Get(key), want)
		}
	}

	if f.Samples != 3 {
		t.Fatalf("%s holds %d samples, want 3", out, f.Samples)
	}
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"utilization_mean", f.UtilizationMean, 0.35},
		{"utilization_max", f.UtilizationMax, 0.50},
		{"cores_mean", f.CoresMean, 5.6},
		{"cores_peak_60s", f.CoresPeak60s, 8.0},
		{"limit_cores", f.LimitCores, 16},
		{"window_s", f.WindowS, cgWinEnd.Sub(cgWinStart).Seconds()},
		{"alignment_period_s", f.AlignmentPeriodS, 60},
	} {
		if math.Abs(c.got-c.want) > 1e-9 {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if f.DatabaseID != cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance) || f.Metric != cloudsqlCPUMetric {
		t.Errorf("the file names %s of %s, want the instance's CPU utilization", f.Metric, f.DatabaseID)
	}
	// The answer's points are newest first; the file's are the window in order, each with the
	// cores its fraction works out to.
	for i, want := range []cloudsqlCPUPoint{points[2], points[1], points[0]} {
		p := f.Points[i]
		if !p.At.Equal(want.At) || p.Utilization != want.Utilization || math.Abs(p.Cores-want.Utilization*16) > 1e-9 {
			t.Errorf("point %d is %+v, want %s at %g (%g cores)", i, p, want.At.Format(time.RFC3339), want.Utilization, want.Utilization*16)
		}
	}
}

// TestCloudSQLCPUFollowsThePages: a window the API answers in two pages gives every point once.
func TestCloudSQLCPUFollowsThePages(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			fmt.Fprint(w, body)
			return
		}
		pages++
		if token := r.URL.Query().Get("pageToken"); token == "" {
			fmt.Fprint(w, cloudsqlAnswer("page-2", cloudsqlCPUPoint{At: cgWinStart.Add(2 * time.Minute), Utilization: 0.50}))
			return
		} else if token != "page-2" {
			t.Errorf("the second read carries the page token %q", token)
		}
		fmt.Fprint(w, cloudsqlAnswer("", cloudsqlCPUPoint{At: cgWinStart.Add(time.Minute), Utilization: 0.25}))
	}))
	t.Cleanup(srv.Close)
	_, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	if pages != 2 || f.Samples != 2 || math.Abs(f.UtilizationMean-0.375) > 1e-9 {
		t.Fatalf("read %d pages and %d samples, mean %g; want both pages' points once", pages, f.Samples, f.UtilizationMean)
	}
}

// TestCloudSQLCPUReadsMemoryBesideCPU: R6 asks for Postgres's memory beside its CPU, and the
// instance's memory is a series of its own. The file holds its mean and peak in bytes, from the
// INT64 points Cloud Monitoring answers with, and the share of the instance's RAM the quota
// series gives.
func TestCloudSQLCPUReadsMemoryBesideCPU(t *testing.T) {
	asked := map[string]url.Values{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked[cloudsqlMetricOf(r)] = r.URL.Query()
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, cloudsqlAnswer("", cloudsqlCPUPoint{At: cgWinStart.Add(time.Minute), Utilization: 0.25}))
	}))
	t.Cleanup(srv.Close)
	out, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	for _, metric := range []string{cloudsqlCPUMetric, cloudsqlMemoryMetric, cloudsqlMemoryQuotaMetric} {
		q, ok := asked[metric]
		if !ok {
			t.Fatalf("the command read %v, not %s", slices.Sorted(maps.Keys(asked)), metric)
		}
		if want := cloudsqlFilter(metric, cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)); q.Get("filter") != want {
			t.Errorf("the read of %s carries the filter %q, want %q", metric, q.Get("filter"), want)
		}
		if q.Get("interval.startTime") != cgWinStart.Format(time.RFC3339) || q.Get("aggregation.alignmentPeriod") != "60s" {
			t.Errorf("the read of %s asks for %s to %s at %s, want the step's window at the 60 s alignment",
				metric, q.Get("interval.startTime"), q.Get("interval.endTime"), q.Get("aggregation.alignmentPeriod"))
		}
	}
	if f.MemoryMetric != cloudsqlMemoryMetric || f.MemorySamples != 2 {
		t.Fatalf("%s names %s with %d samples, want the memory series' two points", out, f.MemoryMetric, f.MemorySamples)
	}
	if want := float64(22 << 30); f.MemoryBytesMean != want {
		t.Errorf("memory_bytes_mean is %g, want %g: the mean of the window's points", f.MemoryBytesMean, want)
	}
	if want := float64(24 << 30); f.MemoryBytesMax != want {
		t.Errorf("memory_bytes_max is %g, want %g", f.MemoryBytesMax, want)
	}
	if f.MemoryLimitBytes == nil || *f.MemoryLimitBytes != float64(60<<30) {
		t.Fatalf("memory_limit_bytes is %v, want the instance's RAM from the quota series", f.MemoryLimitBytes)
	}
	if f.MemoryUtilizationMean == nil || math.Abs(*f.MemoryUtilizationMean-22.0/60.0) > 1e-9 {
		t.Errorf("memory_utilization_mean is %v, want the mean memory as a share of the quota", f.MemoryUtilizationMean)
	}
	if len(f.MemoryPoints) != 2 || f.MemoryPoints[0].Bytes != float64(20<<30) || f.MemoryPoints[0].At.IsZero() {
		t.Errorf("the memory points are %+v, want the window's own, oldest first", f.MemoryPoints)
	}
	// The CPU is still what it was: the memory is read beside it, not instead of it.
	if f.Samples != 1 || f.CoresMean != 4 {
		t.Errorf("the file holds %d CPU samples and %g cores mean, want the CPU this read answered", f.Samples, f.CoresMean)
	}
}

// TestCloudSQLCPURefusesAWindowWithNoMemory: a window Cloud Monitoring holds no memory point for
// is refused by the memory series' name, and writes no file. Postgres at 0 bytes would pass a
// step that measured no memory at all.
func TestCloudSQLCPURefusesAWindowWithNoMemory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cloudsqlMetricOf(r) == cloudsqlMemoryMetric {
			fmt.Fprint(w, `{"unit":"By"}`)
			return
		}
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, cloudsqlAnswer("", cloudsqlCPUPoint{At: cgWinStart.Add(time.Minute), Utilization: 0.25}))
	}))
	t.Cleanup(srv.Close)
	out, _, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err == nil {
		t.Fatal("a window with no memory sample was not refused")
	}
	if !strings.Contains(err.Error(), cloudsqlMemoryMetric) || !strings.Contains(err.Error(), "holds no sample") {
		t.Errorf("the refusal %q does not name the memory series it found nothing of", err)
	}
	if _, statErr := os.Stat(out); statErr == nil {
		t.Errorf("a refused read wrote %s", out)
	}
}

// TestCloudSQLCPUWritesTheMemoryWithNoQuota: an instance whose quota series answered nothing
// still records its memory; the share of a quota nobody reported is null, never 0.
func TestCloudSQLCPUWritesTheMemoryWithNoQuota(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch cloudsqlMetricOf(r) {
		case cloudsqlMemoryQuotaMetric:
			fmt.Fprint(w, `{"unit":"By"}`)
		case cloudsqlMemoryMetric:
			fmt.Fprint(w, cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", cloudsqlTestMemory...))
		default:
			fmt.Fprint(w, cloudsqlAnswer("", cloudsqlCPUPoint{At: cgWinStart.Add(time.Minute), Utilization: 0.25}))
		}
	}))
	t.Cleanup(srv.Close)
	_, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	if f.MemoryBytesMean != float64(22<<30) {
		t.Errorf("memory_bytes_mean is %g without a quota, want the memory the instance reported", f.MemoryBytesMean)
	}
	if f.MemoryLimitBytes != nil || f.MemoryUtilizationMean != nil {
		t.Errorf("the file holds a limit of %v and a share of %v for a quota series that answered nothing",
			f.MemoryLimitBytes, f.MemoryUtilizationMean)
	}
}

// TestCloudSQLCPURefusesWhatItCannotMeasure: a 403, a 404, a window with no sample and a body
// that does not decode are each refused by name, and none of them writes a file: Cloud SQL at 0
// cores would pass the rule that an unread instance must not pass.
func TestCloudSQLCPURefusesWhatItCannotMeasure(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{name: "403", status: http.StatusForbidden, body: `{"error":{"message":"Permission monitoring.timeSeries.list denied"}}`, want: "answered 403"},
		{name: "404", status: http.StatusNotFound, body: `{"error":{"message":"Project not found"}}`, want: "answered 404"},
		{name: "empty window", status: http.StatusOK, body: `{"unit":"10^2.%"}`, want: "holds no sample"},
		{name: "undecodable body", status: http.StatusOK, body: "<html>no JSON here</html>", want: "did not decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			out, _, err := runCloudSQLCPUAgainst(t, srv.URL)
			if err == nil {
				t.Fatalf("a %s was not refused", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the refusal %q does not say %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance)) {
				t.Errorf("the refusal %q names no instance", err)
			}
			if _, statErr := os.Stat(out); statErr == nil {
				t.Errorf("a refused read wrote %s", out)
			}
		})
	}
}

// TestCloudSQLCPURefusesAnIdentityWithNoToken: a process whose Google identity gives no access
// token says so, rather than reading Cloud Monitoring without one.
func TestCloudSQLCPURefusesAnIdentityWithNoToken(t *testing.T) {
	var read atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { read.Store(true) }))
	t.Cleanup(srv.Close)
	for name, tokens := range map[string]oauth2.TokenSource{
		"a source that fails": failingTokenSource{errors.New("no service account")},
		"an empty token":      oauth2.StaticTokenSource(&oauth2.Token{}),
	} {
		err := cloudSQLCPUCommand([]string{
			"-step", cloudsqlStepDir(t), "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", srv.URL,
		}, func(context.Context) (oauth2.TokenSource, error) { return tokens, nil })
		if err == nil || !strings.Contains(err.Error(), "no access token") {
			t.Errorf("%s: want a refusal naming the missing access token, got %v", name, err)
		}
	}
	if read.Load() {
		t.Error("the command read Cloud Monitoring with no access token")
	}
}

// failingTokenSource is a Google identity that gives no token.
type failingTokenSource struct{ err error }

func (s failingTokenSource) Token() (*oauth2.Token, error) { return nil, s.err }

// TestCloudSQLCPURefusesBadFlags: the flags are checked before any connection.
func TestCloudSQLCPURefusesBadFlags(t *testing.T) {
	dir := cloudsqlStepDir(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance}, "-step is required"},
		{[]string{"-step", dir, "-instance", cloudsqlTestInstance}, "-project is required"},
		{[]string{"-step", dir, "-project", cloudsqlTestProject}, "-instance is required"},
		{[]string{"-step", dir, "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-vcpus", "0"}, "-vcpus must be above 0"},
	} {
		if err := runCloudSQLCPU(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("runCloudSQLCPU(%v): want an error naming %q, got %v", tc.args, tc.want, err)
		}
	}
}

// cloudsqlIOServer answers the IO read's series from series, by metric, each a DELTA count of
// INT64 points or a GAUGE of bytes as Cloud Monitoring writes them, and an empty window for any
// other; it records the aligner each read asked for.
func cloudsqlIOServer(t *testing.T, series map[string][]cloudsqlPoint) (*httptest.Server, map[string]string) {
	t.Helper()
	aligners := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metric := cloudsqlMetricOf(r)
		aligners[metric] = r.URL.Query().Get("aggregation.perSeriesAligner")
		points, ok := series[metric]
		if !ok {
			fmt.Fprint(w, `{"unit":"1"}`)
			return
		}
		fmt.Fprint(w, cloudsqlSeriesAnswer(metric, true, "", points...))
	}))
	t.Cleanup(srv.Close)
	return srv, aligners
}

// minutePoints are points at the window's first minutes, one value a minute.
func minutePoints(values ...float64) []cloudsqlPoint {
	points := make([]cloudsqlPoint, len(values))
	for i, v := range values {
		points[i] = cloudsqlPoint{At: cgWinStart.Add(time.Duration(i+1) * time.Minute), Value: v}
	}
	return points
}

// cloudsqlIOTestCPU is the CPU read of the same window, whose memory the IO file carries.
var cloudsqlIOTestCPU = cloudsqlCPUFile{MemoryBytesMax: 24 << 30, MemoryLimitBytes: new(float64(60 << 30))}

// TestCloudSQLIOReadsTheDiskAndTheDataCache: each minute's disk reads are its delta over 60 s, so
// the file holds their mean and highest minute as reads a second and the bytes read a second, the
// data cache's highest use and its quota, and the cache's hits over its hits and misses; the
// counts are summed in each minute (ALIGN_SUM) and the sizes averaged (ALIGN_MEAN).
func TestCloudSQLIOReadsTheDiskAndTheDataCache(t *testing.T) {
	srv, aligners := cloudsqlIOServer(t, map[string][]cloudsqlPoint{
		cloudsqlDiskReadOpsMetric:     minutePoints(6000, 12000, 3000),
		cloudsqlDiskReadBytesMetric:   minutePoints(60e6, 120e6, 30e6),
		cloudsqlDataCacheQuotaMetric:  minutePoints(1500<<30, 1500<<30),
		cloudsqlDataCacheUsedMetric:   minutePoints(100<<30, 300<<30, 200<<30),
		cloudsqlDataCacheHitsMetric:   minutePoints(900, 800),
		cloudsqlDataCacheMissesMetric: minutePoints(100, 200),
	})
	tokens, _ := cloudsqlTestTokens(context.Background())
	f, err := readCloudSQLIOForWindow(context.Background(), srv.URL, tokens, cloudsqlTestProject, cloudsqlTestInstance, cgWinStart, cgWinEnd, cloudsqlIOTestCPU)
	if err != nil {
		t.Fatalf("readCloudSQLIOForWindow: %v", err)
	}
	for metric, want := range map[string]string{
		cloudsqlDiskReadOpsMetric: "ALIGN_SUM", cloudsqlDiskReadBytesMetric: "ALIGN_SUM",
		cloudsqlDataCacheHitsMetric: "ALIGN_SUM", cloudsqlDataCacheMissesMetric: "ALIGN_SUM",
		cloudsqlDataCacheUsedMetric: "ALIGN_MEAN", cloudsqlDataCacheQuotaMetric: "ALIGN_MEAN",
	} {
		if aligners[metric] != want {
			t.Errorf("%s was read with %q, want %s", metric, aligners[metric], want)
		}
	}
	// 6,000, 12,000 and 3,000 reads in three minutes: 100, 200 and 50 a second.
	for _, c := range []struct {
		what string
		got  *float64
		want float64
	}{
		{"read_ops.per_s_mean", f.ReadOps.PerSMean, 350.0 / 3},
		{"read_ops.per_s_max_1m", f.ReadOps.PerSMax1m, 200},
		{"read_bytes.per_s_mean", f.ReadBytes.PerSMean, 210e6 / 180},
		{"memory.quota_bytes", f.Memory.QuotaBytes, 60 << 30},
		{"data_cache.bytes_used_max", f.DataCache.BytesUsedMax, 300 << 30},
		{"data_cache.quota_bytes", f.DataCache.QuotaBytes, 1500 << 30},
		{"data_cache.hit_ratio", f.DataCache.HitRatio, 0.85},
	} {
		if c.got == nil || math.Abs(*c.got-c.want) > 1e-9 {
			t.Errorf("%s is %v, want %g", c.what, shown(c.got), c.want)
		}
	}
	if f.ReadOps.Total != 21000 || f.ReadOps.Samples != 3 || len(f.ReadOps.Points) != 3 || f.ReadOps.Points[1].Delta != 12000 {
		t.Errorf("read_ops is %+v, want 21000 over three minutes with each minute's delta", f.ReadOps)
	}
	if f.Memory.TotalUsageMaxBytes != 24<<30 || f.DataCache.Absent != "" {
		t.Errorf("the file holds memory %+v and data cache %+v, want the CPU read's highest memory and a data cache", f.Memory, f.DataCache)
	}
	if f.DatabaseID != cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance) || !f.WindowStart.Equal(cgWinStart) {
		t.Errorf("the file names %s from %s, want the instance over the window", f.DatabaseID, f.WindowStart)
	}
}

// TestCloudSQLIOOfAnInstanceWithNoDataCacheHoldsNoCacheReading: an instance with no data cache
// writes no quota point of it, so the file says the cache is absent and holds null, never 0, for
// its use, its quota and its hit ratio; and a cache no read reached in the window has no hit ratio.
func TestCloudSQLIOOfAnInstanceWithNoDataCacheHoldsNoCacheReading(t *testing.T) {
	tokens, _ := cloudsqlTestTokens(context.Background())
	srv, _ := cloudsqlIOServer(t, map[string][]cloudsqlPoint{
		cloudsqlDiskReadOpsMetric:   minutePoints(600),
		cloudsqlDiskReadBytesMetric: minutePoints(6e6),
	})
	f, err := readCloudSQLIOForWindow(context.Background(), srv.URL, tokens, cloudsqlTestProject, cloudsqlTestInstance, cgWinStart, cgWinEnd, cloudsqlIOTestCPU)
	if err != nil {
		t.Fatalf("readCloudSQLIOForWindow: %v", err)
	}
	c := f.DataCache
	if c.Absent == "" || c.BytesUsedMax != nil || c.QuotaBytes != nil || c.HitRatio != nil {
		t.Errorf("an instance with no data cache gave %+v, want it absent with no reading", c)
	}
	if f.ReadOps.PerSMean == nil || *f.ReadOps.PerSMean != 10 {
		t.Errorf("the disk reads are %v a second, want 10 with no data cache", shown(f.ReadOps.PerSMean))
	}

	srv, _ = cloudsqlIOServer(t, map[string][]cloudsqlPoint{
		cloudsqlDataCacheQuotaMetric:  minutePoints(1500 << 30),
		cloudsqlDataCacheUsedMetric:   minutePoints(0),
		cloudsqlDataCacheHitsMetric:   minutePoints(0),
		cloudsqlDataCacheMissesMetric: minutePoints(0),
	})
	f, err = readCloudSQLIOForWindow(context.Background(), srv.URL, tokens, cloudsqlTestProject, cloudsqlTestInstance, cgWinStart, cgWinEnd, cloudsqlIOTestCPU)
	if err != nil {
		t.Fatalf("readCloudSQLIOForWindow: %v", err)
	}
	if f.DataCache.Absent != "" || f.DataCache.HitRatio != nil || f.DataCache.QuotaBytes == nil {
		t.Errorf("a data cache no read reached gave %+v, want its quota and no hit ratio", f.DataCache)
	}
	if f.ReadOps.PerSMean != nil || f.ReadOps.Samples != 0 {
		t.Errorf("a window with no disk read sample gave %v reads a second, want none", shown(f.ReadOps.PerSMean))
	}
}

// TestCloudSQLCPUGivesTheP95OfMinuteMeansAndTheHighestMinute: against the recorded 60 s ALIGN_MEAN
// read of production's instance (testdata/cloudsql-cpu-60s.json, project and instance redacted),
// the file's utilization_p95_1m is the p95 of the 60 minute means and utilization_max the highest
// minute. The expected values are computed from the fixture's own doubleValues, sorted by hand,
// never from the summary under test.
func TestCloudSQLCPUGivesTheP95OfMinuteMeansAndTheHighestMinute(t *testing.T) {
	raw, err := os.ReadFile("testdata/cloudsql-cpu-60s.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		TimeSeries []struct {
			Points []struct {
				Value struct {
					DoubleValue float64 `json:"doubleValue"`
				} `json:"value"`
			} `json:"points"`
		} `json:"timeSeries"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.TimeSeries) != 1 {
		t.Fatalf("the fixture holds %d series, want one instance's", len(fixture.TimeSeries))
	}
	var values []float64
	for _, p := range fixture.TimeSeries[0].Points {
		values = append(values, p.Value.DoubleValue)
	}
	if len(values) != 60 {
		t.Fatalf("the fixture holds %d points, want 60 minute means", len(values))
	}
	slices.Sort(values)
	wantMax := values[len(values)-1]
	// Nearest rank: p95 of 60 values is the value at rank ceil(0.95*60)=57, the 57th low to high.
	wantP95 := values[57-1]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			_, _ = fmt.Fprint(w, body)
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	_, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	if f.Samples != 60 {
		t.Fatalf("the file holds %d samples, want 60", f.Samples)
	}
	if math.Abs(f.UtilizationP95-wantP95) > 1e-12 {
		t.Errorf("utilization_p95_1m is %g, want %g (the 57th of the 60 sorted minute means)", f.UtilizationP95, wantP95)
	}
	if math.Abs(f.UtilizationMax-wantMax) > 1e-12 {
		t.Errorf("utilization_max is %g, want %g (the highest minute)", f.UtilizationMax, wantMax)
	}
}
