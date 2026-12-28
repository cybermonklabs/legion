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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"golang.org/x/oauth2"
)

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
		if metric == cloudsqlSentBytesMetric {
			fmt.Fprint(w, cloudsqlLabeledAnswer(metric, "destination", map[string][]cloudsqlPoint{
				"inside": minutePoints(60e9, 120e9), "outside": minutePoints(6e9, 0, 3e9)}))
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
	if f.WriteOps.Total != 6000 || f.WriteOps.PerSP95 == nil || *f.WriteOps.PerSP95 != 40 || f.WriteOps.PerSMax1m == nil || *f.WriteOps.PerSMax1m != 40 {
		t.Errorf("write_ops is %+v (p95 %v), want 6000 over four minutes, p95 and highest 40 a second", f.WriteOps, shown(f.WriteOps.PerSP95))
	}
	if f.WriteBytes.Total != 180e6 || len(f.WriteBytes.Points) != 2 {
		t.Errorf("write_bytes is %+v, want 180 MB over two minutes", f.WriteBytes)
	}
	if f.SentBytes.Total != 189e9 || len(f.SentBytes.Points) != 3 || f.SentBytes.Points[0].Delta != 66e9 || f.SentBytes.PerSMax1m == nil || *f.SentBytes.PerSMax1m != 2e9 {
		t.Errorf("sent_bytes is %+v, want 66, 120 and 3 GB in the three minutes, both destinations together", f.SentBytes)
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

var (
	cloudsqlTestMemory = []cloudsqlPoint{
		{At: cgWinStart.Add(time.Minute), Value: 20 << 30},
		{At: cgWinStart.Add(2 * time.Minute), Value: 24 << 30},
	}
	cloudsqlTestQuota = []cloudsqlPoint{{At: cgWinStart.Add(time.Minute), Value: 60 << 30}}
)

func cloudsqlMemoryAnswer(r *http.Request) (string, bool) {
	switch cloudsqlMetricOf(r) {
	case cloudsqlMemoryMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", cloudsqlTestMemory...), true
	case cloudsqlMemoryQuotaMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryQuotaMetric, true, "", cloudsqlTestQuota...), true
	}
	return "", false
}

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

func TestCloudSQLCPURefusesAnIdentityWithNoToken(t *testing.T) {
	t.Parallel()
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

var cloudsqlIOTestCPU = cloudsqlCPUFile{MemoryBytesMax: 24 << 30, MemoryLimitBytes: new(float64(60 << 30))}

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

//nolint:paralleltest // it sends on http.DefaultTransport (shortClient in sample.go), whose idle connections another test's httptest.Server.Close closes.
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

func TestMonitoringIsReadAgainWhileItIsLateOrDown(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	forbidden := errors.New("403")
	for name, c := range map[string]struct {
		ended   time.Duration
		answers []error
		want    error
		reads   int
	}{
		"held in part, then whole":          {3 * time.Minute, []error{errMonitoringLate, errMonitoringLate, nil}, nil, 3},
		"no answer, then an answer":         {time.Hour, []error{errMonitoringDown, nil}, nil, 2},
		"a refusal":                         {3 * time.Minute, []error{forbidden}, forbidden, 1},
		"held in part an hour after":        {time.Hour, []error{errMonitoringLate}, errMonitoringLate, 1},
		"in part until 10 min past the end": {9 * time.Minute, []error{errMonitoringLate}, errMonitoringLate, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			fake.MoveAtEachArm(t)
			reads := 0
			err := readMonitoring(t.Context(), fake, start.Add(-c.ended), func() error {
				reads++
				return c.answers[min(reads, len(c.answers))-1]
			})
			if !errors.Is(err, c.want) || reads != c.reads {
				t.Errorf("%d reads ended with %v, want %d and %v", reads, err, c.reads, c.want)
			}
		})
	}
}

// Cloud Monitoring's 429 and 5xx, and a connection it drops, pass: only those are read again.
func TestEachReadOfMonitoringTellsAnOutageFromARefusal(t *testing.T) {
	t.Parallel()
	tokens, err := cloudsqlTestTokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for status, down := range map[int]bool{http.StatusServiceUnavailable: true, http.StatusTooManyRequests: true, 0: true, http.StatusBadRequest: false, http.StatusForbidden: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if status == 0 {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		_, instance := readCloudSQLSeries(t.Context(), shortClient, srv.URL, tokens, cloudsqlTestProject, cloudsqlCPUMetric, cloudsqlAlignMean, "example", at, at.Add(time.Hour))
		_, grouped := readGroupedSeries(t.Context(), shortClient, srv.URL, tokens, cloudsqlTestProject, cloudsqlCPUMetric, "", cloudsqlAlignMean, nil, time.Minute, at, at.Add(time.Hour))
		for name, err := range map[string]error{"readCloudSQLSeries": instance, "readGroupedSeries": grouped} {
			if err == nil || errors.Is(err, errMonitoringDown) != down {
				t.Errorf("%s given %d (0: a dropped connection) answers %v, want an outage: %t", name, status, err, down)
			}
		}
	}
}
