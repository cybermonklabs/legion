package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLinkLoadCountsWhatItSentAndTook(t *testing.T) {
	t.Parallel()
	dsn := serverNetworkTestDSN(t, storetest.Open(t).Pool.Config().ConnString())
	for load, bytesPerCall := range map[string]int64{"large": 1_000_000, "small": 1000, "idle": 0} {
		var out bytes.Buffer
		if err := linkLoadCommand([]string{"-dsn-file", dsn, "-route", "direct", "-load", load, "-rate", "50", "-conns", "2", "-duration", "400ms"}, &out); err != nil {
			t.Fatal(err)
		}
		var got linkPhase
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Route != "direct" || got.Load != load || got.End.Sub(got.Start) < 400*time.Millisecond {
			t.Errorf("%s: the phase reads %s, want its route, its load and 0.4 s", load, out.String())
		}
		if load == "idle" {
			if got.Calls != 0 || got.Bytes != 0 {
				t.Errorf("idle sent %d calls and took %d bytes", got.Calls, got.Bytes)
			}
			continue
		}
		if got.Calls < 1 || got.Calls > 20 || got.Bytes < got.Calls*bytesPerCall || got.Bytes > got.Calls*bytesPerCall*3/2 {
			t.Errorf("%s: %d calls took %d bytes, want at most the 20 due in 0.4 s at 50 a second and about %d bytes each", load, got.Calls, got.Bytes, bytesPerCall)
		}
	}
}

// Phases of eight minutes, each with the CPU and the bytes below in every minute that the reader may
// count, and with ten times as much in the first and the last, which a phase holds only in part.
func TestLinkCostTakesTheProxyApartFromTheCallAndTheByte(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 29, 1, 0, 30, 0, time.UTC)
	load := []struct {
		route, load       string
		cpu, bytes, calls float64
	}{
		{"direct", "idle", 0.5, 0, 0},
		{"direct", "large", 2.5, 1e9, 1000}, {"direct", "small", 1.5, 2e7, 10000}, {"direct", "work", 8.5, 0, 8},
		{"proxy", "large", 8.6, 1e9, 1000}, {"proxy", "small", 2.6, 2e7, 10000}, {"proxy", "work", 8.5, 0, 8},
	}
	var files []string
	cpu, sent := map[time.Time]float64{}, map[time.Time]float64{}
	dir := t.TempDir()
	for i, l := range load {
		at := start.Add(time.Duration(i) * 10 * time.Minute)
		p := linkPhase{Route: l.route, Load: l.load, Start: at, End: at.Add(8 * time.Minute), Calls: int64(l.calls * 480), Bytes: int64(l.bytes * 480)}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, fmt.Sprintf("%d.json", i))
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
		for m := range 9 {
			end := at.Truncate(time.Minute).Add(time.Duration(m+1) * time.Minute)
			factor := 1.0
			if m == 0 || m == 8 {
				factor = 10
			}
			cpu[end], sent[end] = 60*l.cpu*factor, 60*l.bytes*factor
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metric := cloudsqlMetricOf(r)
		series := cpu
		if metric == cloudsqlSentBytesMetric {
			series = sent
		}
		from, _ := time.Parse(time.RFC3339, r.URL.Query().Get("interval.startTime"))
		to, _ := time.Parse(time.RFC3339, r.URL.Query().Get("interval.endTime"))
		var points []cloudsqlPoint
		for at := to; at.After(from); at = at.Add(-time.Minute) {
			if v, ok := series[at]; ok {
				points = append(points, cloudsqlPoint{At: at, Value: v})
			}
		}
		fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", points...))
	}))
	t.Cleanup(srv.Close)
	out := filepath.Join(dir, "link-cost.json")
	args := []string{"-phases", strings.Join(files, ","), "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", srv.URL, "-out", out}
	if err := linkCostCommand(args, cloudsqlTestTokens); err != nil {
		t.Fatal(err)
	}
	got, _, err := readStepFile[linkCostFile](out, "link cost", "link-cost's output", false)
	if err != nil {
		t.Fatal(err)
	}
	// 1,000 calls and 1 GB a second cost the proxy 6.1 CPU seconds more, 10,000 calls and 0.02 GB cost it
	// 1.1 more: so 6 a gigabyte and 0.098 a thousand calls, by the two equations worked by hand.
	near := func(what string, v *float64, want float64) {
		t.Helper()
		if v == nil || math.Abs(*v-want) > 0.01*want {
			t.Errorf("%s is %s, want %.3f", what, fmtFloatPtr(v), want)
		}
	}
	near("the proxy's CPU for a gigabyte", got.ProxyCPUPerGB, 6.0020)
	near("the proxy's CPU for a thousand calls", got.ProxyCPUPerThousandCalls, 0.0980)
	near("a second of work through the proxy over a direct one", got.WorkRatio, 1)
	if len(got.Phases) != len(load) || got.Phases[1].Minutes != 7 {
		t.Errorf("the file holds %d phases and %d minutes of the second, want %d and the 7 that lie inside it whole", len(got.Phases), got.Phases[1].Minutes, len(load))
	}
	missing := append([]string{"-phases", strings.Join(files[:4], ",")}, args[2:]...)
	if err := linkCostCommand(missing, cloudsqlTestTokens); err == nil || !strings.Contains(err.Error(), "proxy") {
		t.Errorf("phases of the direct route alone give the error %v, want one naming the route that is missing", err)
	}
}
