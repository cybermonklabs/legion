package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// neighbourCPUTestRun is a run's neighbour.json over ten minutes from 16:00: broker with CPU targets
// of 32 and 40 CPU-s/s and a block target of 100 disk and 10,000 buffer cache reads a second,
// daemons with 16 and 120 and 1,000; broker's share of the instance's statement time from
// pg_stat_statements is 0.05.
func neighbourCPUTestRun(t *testing.T) string {
	t.Helper()
	ws := neighbourTestDay.Add(16 * time.Hour)
	run := neighbourFile{WindowStart: ws, WindowEnd: ws.Add(10 * time.Minute), Groups: []neighbourGroupRun{
		{Name: neighbourGroupBroker, TestDatabase: "loadtest_neighbour_broker", InstanceStatementShare: 0.05,
			CPU:    neighbourCPURun{Target: neighbourCPUTarget{Hour: 16, TargetCPUSPerS: 32}, Busiest: neighbourCPUTarget{Hour: 3, TargetCPUSPerS: 40}},
			Blocks: neighbourBlocksRun{neighbourBlockTarget: neighbourBlockTarget{TargetDiskPerS: 100, TargetBufferCachePerS: 10000, TargetTotalPerS: 10100, Tolerance: 0.25}}},
		{Name: neighbourGroupDaemons, TestDatabase: "loadtest_neighbour_daemons",
			CPU:    neighbourCPURun{Target: neighbourCPUTarget{Hour: 16, TargetCPUSPerS: 16}, Busiest: neighbourCPUTarget{Hour: 3, TargetCPUSPerS: 120}},
			Blocks: neighbourBlocksRun{neighbourBlockTarget: neighbourBlockTarget{TargetBufferCachePerS: 1000, TargetTotalPerS: 1000, Tolerance: 0.25}}},
	}}
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), neighbourFileName)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// neighbourCPUFake answers the run's instance over the window: a mean utilization of 0.6 of 32
// cores (19.2 CPU-s/s); statement time of 480 s for broker's test database, 240 s for daemons' and
// 2,280 s for dispatch, so shares of 0.16 and 0.08 (insights false answers no Query Insights
// series); and broker's test database reading 60,000 blocks from disk and 5.4 million from the
// buffer cache (100 and 9,000 a second), daemons' 60,000 from the cache.
func neighbourCPUFake(insights bool) http.HandlerFunc {
	ws := neighbourTestDay.Add(16 * time.Hour)
	db := func(name string, v float64) insightsSeries {
		return insightsSeries{database: name, labels: map[string]string{}, points: []insightsPoint{hourOf(16, v)}}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		metric := cloudsqlMetricOf(r)
		switch metric {
		case cloudsqlCPUMetric:
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", cloudsqlPoint{At: ws.Add(2 * time.Minute), Value: 0.5}, cloudsqlPoint{At: ws.Add(time.Minute), Value: 0.7}))
		case neighbourReservedCoresMetric:
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", cloudsqlPoint{At: ws.Add(time.Minute), Value: 32}))
		case neighbourBlocksReadMetric:
			blocks := func(name, source string, v float64) insightsSeries {
				return insightsSeries{database: name, labels: map[string]string{"database": name, "source": source}, points: []insightsPoint{hourOf(16, v)}}
			}
			fmt.Fprint(w, insightsAnswer(metric, blocks("loadtest_neighbour_broker", "disk", 60000),
				blocks("loadtest_neighbour_broker", "buffer_cache", 5.4e6), blocks("loadtest_neighbour_daemons", "buffer_cache", 60000)))
		case insightsMetricPrefix + "aggregate/execution_time":
			if !insights {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, insightsAnswer(metric, db("loadtest_neighbour_broker", 600e6), db("loadtest_neighbour_daemons", 240e6), db("dispatch", 2880e6)))
		case insightsMetricPrefix + "aggregate/io_time":
			if !insights {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, insightsAnswer(metric, db("loadtest_neighbour_broker", 120e6), db("dispatch", 600e6)))
		case insightsMetricPrefix + "aggregate/lock_time":
			fmt.Fprint(w, `{}`)
		default:
			http.Error(w, "no such metric in the fake: "+metric, http.StatusBadRequest)
		}
	}
}

// runNeighbourCPUAgainst runs loadgen neighbour-cpu against the fake and reads what it wrote.
func runNeighbourCPUAgainst(t *testing.T, api string) (neighbourCPUFile, error) {
	t.Helper()
	path := neighbourCPUTestRun(t)
	err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "scratch-example", "-api", api}, cloudsqlTestTokens)
	var f neighbourCPUFile
	if b, readErr := os.ReadFile(filepath.Join(filepath.Dir(path), neighbourCPUFileName)); readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s is not JSON: %v", neighbourCPUFileName, err)
		}
	}
	return f, err
}

// TestNeighbourCPUGivesEachGroupsCPUAndBlocksBesideItsTargets: each group's CPU is its database's
// share of the run's instance's execution − I/O − lock time times the instance's CPU, beside both
// CPU targets; its block accesses by source are blocks_read_count's over the window, beside the
// block target and whether they lie within its 25%.
func TestNeighbourCPUGivesEachGroupsCPUAndBlocksBesideItsTargets(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUFake(true))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if !near(f.CPUSecondsPerSec, 19.2) || f.ShareSource != neighbourShareInsights || len(f.Groups) != 2 {
		t.Fatalf("the file is %+v, want 19.2 CPU-s/s, shares from Query Insights and both groups", f)
	}
	broker, daemons := f.Groups[0], f.Groups[1]
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"broker's share", broker.Share, 0.16},
		{"broker's CPU", broker.AchievedCPUSPerS, 0.16 * 19.2},
		{"broker's CPU over its target", broker.OfTarget, 0.16 * 19.2 / 32},
		{"broker's CPU over its busiest hour's", broker.OfBusiest, 0.16 * 19.2 / 40},
		{"daemons' CPU", daemons.AchievedCPUSPerS, 0.08 * 19.2},
		{"broker's disk blocks/s", broker.Blocks.AchievedDiskPerS, 100},
		{"broker's buffer cache blocks/s", broker.Blocks.AchievedBufferCachePerS, 9000},
		{"broker's blocks over the target", broker.Blocks.OfTarget, 9100.0 / 10100},
		{"daemons' blocks over the target", daemons.Blocks.OfTarget, 0.1},
	} {
		if !near(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if !broker.Blocks.Within || daemons.Blocks.Within {
		t.Errorf("within: broker %t, daemons %t; want broker within 25%% of its block target and daemons not", broker.Blocks.Within, daemons.Blocks.Within)
	}
}

// TestNeighbourCPUTakesNeighbourJSONsShareWithoutQueryInsights: on a run's instance Query Insights
// holds no series of, the share is neighbour.json's, from pg_stat_statements, and the file says so.
func TestNeighbourCPUTakesNeighbourJSONsShareWithoutQueryInsights(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUFake(false))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.ShareSource != neighbourShareStatements || !near(f.Groups[0].Share, 0.05) || !near(f.Groups[0].AchievedCPUSPerS, 0.05*19.2) {
		t.Errorf("source %q, broker's share %g and CPU %g; want pg_stat_statements' 0.05 of 19.2", f.ShareSource, f.Groups[0].Share, f.Groups[0].AchievedCPUSPerS)
	}
	if !strings.Contains(f.ShareSource, "pg_stat_statements") {
		t.Errorf("the source %q does not say the share is pg_stat_statements'", f.ShareSource)
	}
}
