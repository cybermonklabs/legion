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

// neighbourCPUTestWindow is the measured hour of neighbour-cpu's fixture.
var neighbourCPUTestWindow = time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)

// minuteSeries is one grouped series of the fake: its labels and its value in each minute.
type minuteSeries struct {
	labels map[string]string
	values neighbourMinutes
}

// minuteAnswer is projects.timeSeries.list's answer of grouped series aligned to the minute.
func minuteAnswer(metric string, series ...minuteSeries) string {
	var out []map[string]any
	for _, s := range series {
		var points []map[string]any
		for m := 59; m >= 0; m-- {
			end := neighbourCPUTestWindow.Add(time.Duration(m+1) * time.Minute)
			points = append(points, map[string]any{"interval": map[string]string{"endTime": end.Format(time.RFC3339)},
				"value": map[string]any{"doubleValue": s.values[m]}})
		}
		out = append(out, map[string]any{"metric": map[string]any{"type": metric, "labels": s.labels}, "resource": map[string]any{"labels": map[string]string{}}, "points": points})
	}
	b, _ := json.Marshal(map[string]any{"timeSeries": out})
	return string(b)
}

// neighbourCPUTestFake answers the run's instance: 600 CPU-s a minute, 1,200 in minute 7, on vcpus
// reserved cores; statement time a minute of 1 s on broker's test database, 2 s and 1 s on the
// daemons' two and 6 s on dispatch, so shares of 0.1 and 0.3; and broker's test database reading
// 6,000 blocks a minute from disk and 60,000 from the buffer cache. insights false answers no
// Query Insights series.
func neighbourCPUTestFake(insights bool, vcpus float64) http.HandlerFunc {
	every := func(v float64) neighbourMinutes {
		var m neighbourMinutes
		for i := range m {
			m[i] = v
		}
		return m
	}
	db := func(name string, v float64) minuteSeries {
		return minuteSeries{labels: map[string]string{"database": name}, values: every(v)}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		metric := cloudsqlMetricOf(r)
		switch metric {
		case neighbourCPUUsageMetric, neighbourVCPUsMetric:
			var points []cloudsqlPoint
			for m := 59; m >= 0; m-- {
				v := 600.0
				switch {
				case metric == neighbourVCPUsMetric:
					v = vcpus
				case m == 7:
					v = 1200
				}
				points = append(points, cloudsqlPoint{At: neighbourCPUTestWindow.Add(time.Duration(m+1) * time.Minute), Value: v})
			}
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", points...))
		case insightsMetricPrefix + "aggregate/execution_time":
			if !insights {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, minuteAnswer(metric, db("loadtest_neighbour_broker", 1e6), db("loadtest_neighbour_legion_infra", 2e6),
				db("loadtest_neighbour_legion_linux_k8s", 1e6), db("dispatch", 6e6)))
		case insightsMetricPrefix + "aggregate/io_time", insightsMetricPrefix + "aggregate/lock_time":
			fmt.Fprint(w, `{}`)
		case neighbourBlocksReadMetric:
			fmt.Fprint(w, minuteAnswer(metric,
				minuteSeries{labels: map[string]string{"database": "loadtest_neighbour_broker", "source": "disk"}, values: every(6000)},
				minuteSeries{labels: map[string]string{"database": "loadtest_neighbour_broker", "source": "buffer_cache"}, values: every(60000)}))
		default:
			http.Error(w, "no such metric in the fake: "+metric, http.StatusBadRequest)
		}
	}
}

// neighbourCPUTestRun writes a run's neighbour.json, of the writes alone or not: broker's CPU
// target 1 s/s, 2 in minute 7, and its block target 100 from disk and 1,000 from the buffer cache
// a second; the daemons' CPU target 3 s/s, 4.5 in minute 7, and a block target of 20 from disk.
// Each of the daemons' statements ran 60 calls of 10 ms a minute by pg_stat_statements, and
// broker's 60 of 5 ms.
func neighbourCPUTestRun(t *testing.T, writesOnly bool) string {
	t.Helper()
	var brokerCPU, daemonsCPU, brokerDisk, brokerBuffer, daemonsDisk, calls, mean10, mean5 neighbourMinutes
	for m := range brokerCPU {
		brokerCPU[m], daemonsCPU[m], brokerDisk[m], brokerBuffer[m], daemonsDisk[m] = 1, 3, 100, 1000, 20
		calls[m], mean10[m], mean5[m] = 60, 10, 5
	}
	brokerCPU[7], daemonsCPU[7] = 2, 4.5
	run := neighbourFile{ProfileSHA256: "sha", Hour: storedTestHour, Multiple: 10, WritesOnly: writesOnly, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(time.Hour),
		Groups: []neighbourGroup{
			{Name: neighbourGroupBroker, Databases: []string{"broker"}, CPUTarget: brokerCPU, DiskTarget: brokerDisk, BufferCacheTarget: brokerBuffer},
			{Name: neighbourGroupDaemons, Databases: []string{"legion_infra", "legion_linux_k8s"}, CPUTarget: daemonsCPU, DiskTarget: daemonsDisk},
		}, Databases: []neighbourDatabaseRun{
			{Name: "broker", TestDatabase: "loadtest_neighbour_broker", Statements: []neighbourStatementRun{{ServerCalls: &calls, ServerMeanMs: &mean5}}},
			{Name: "legion_infra", TestDatabase: "loadtest_neighbour_legion_infra", Statements: []neighbourStatementRun{{ServerCalls: &calls, ServerMeanMs: &mean10}}},
		}}
	path := filepath.Join(t.TempDir(), neighbourFileName)
	if err := writeCompactJSON(path, run); err != nil {
		t.Fatal(err)
	}
	return path
}

// runNeighbourCPUAgainst runs loadgen neighbour-cpu with extra flags against a fake on a run, of
// the writes alone or not, and reads what it wrote.
func runNeighbourCPUAgainst(t *testing.T, api string, writesOnly bool, extra ...string) (neighbourCPUFile, error) {
	t.Helper()
	path := neighbourCPUTestRun(t, writesOnly)
	err := neighbourCPUCommand(append([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", api}, extra...), cloudsqlTestTokens)
	var f neighbourCPUFile
	if b, readErr := os.ReadFile(filepath.Join(filepath.Dir(path), neighbourCPUFileName)); readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s is not JSON: %v", neighbourCPUFileName, err)
		}
	}
	return f, err
}

// TestNeighbourCPUJudgesEachGroupByMinuteAgainstItsTargets: each group's CPU in each minute is its
// test databases' share of the instance's work times its CPU seconds a second; a group within 10%
// of its CPU target over the hour and in its highest minute and within 25% of its block target
// over the hour holds; the daemons, at 6 s/s in a highest minute whose target is 4.5 and with no
// block read against a target, miss both, each named; the command still ends 0; each database's
// work and the instance's vCPUs are written; and the groups' CPU together, 4 s/s and 8 in minute
// 7, holds on the 32 vCPUs the target of 4 and 6.5 asks for, which is the tier.
func TestNeighbourCPUJudgesEachGroupByMinuteAgainstItsTargets(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL, false)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.ShareSource != neighbourShareInsights || len(f.Groups) != 2 || !near(f.CPUSecondsPerSecond[7], 20) {
		t.Fatalf("the file is %+v, want shares from Query Insights, both groups and 20 CPU-s/s in minute 7", f)
	}
	broker, daemons := f.Groups[0], f.Groups[1]
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"broker's CPU in minute 0", broker.CPU[0], 1},
		{"broker's CPU in minute 7", broker.CPU[7], 2},
		{"the daemons' CPU in minute 7", daemons.CPU[7], 6},
		{"broker's CPU over the hour", broker.CPUHourOfTarget, 1},
		{"broker's blocks over the hour", broker.BlocksHourOfTarget, 1},
		{"the daemons' CPU at their highest minute", daemons.CPUPeakOfTarget, 6 / 4.5},
		{"every group's CPU in minute 7", f.MeasuredCPU[7], 8},
		{"broker's work in minute 3", f.Databases[0].WorkUs[3], 1e6},
		{"legion_infra's work in minute 3", f.Databases[1].WorkUs[3], 2e6},
	} {
		if !nearRel(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if !broker.CPUHourWithin || !broker.CPUPeakWithin || !broker.BlocksHourWithin || !daemons.CPUHourWithin || daemons.CPUPeakWithin || daemons.BlocksHourWithin {
		t.Errorf("verdicts: broker %t %t %t, daemons %t %t %t; want broker within all three and the daemons only over the hour's CPU",
			broker.CPUHourWithin, broker.CPUPeakWithin, broker.BlocksHourWithin, daemons.CPUHourWithin, daemons.CPUPeakWithin, daemons.BlocksHourWithin)
	}
	if f.Meets || len(f.Misses) != 2 || !strings.Contains(f.Misses[0], "highest minute") || !strings.Contains(f.Misses[1], "block accesses") {
		t.Errorf("meets %t with misses %q, want false with the daemons' highest minute and block accesses named", f.Meets, f.Misses)
	}
	if f.VCPUs != 32 || f.Tier == nil || f.Tier.Tier != "db-custom-32-212992" || f.Tier.MemoryMiB != 212992 || f.OwnWorkTier == nil || len(f.Tier.Runs) != 1 {
		t.Errorf("the run on %d vCPUs posts tier %+v and own work tier %+v, want db-custom-32-212992 from its one run", f.VCPUs, f.Tier, f.OwnWorkTier)
	}
}

// TestNeighbourCPUPostsTheTierFromEveryTierRun: a run on 48 vCPUs whose target asks for 32 posts no
// tier, naming the run on 32 to make; beside an earlier run on 32 that missed (25 s/s), it posts
// 48, where its own CPU holds; a tier run of the writes alone or of another profile is refused.
func TestNeighbourCPUPostsTheTierFromEveryTierRun(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 48))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL, false)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.Tier.Tier != "" || f.Tier.NextRunVCPUs != 32 {
		t.Errorf("a run on 48 vCPUs alone posts tier %+v, want none and the run on 32 named", f.Tier)
	}
	prior := func(sha string, writesOnly bool) string {
		path := filepath.Join(t.TempDir(), neighbourCPUFileName)
		if err := writeIndentedJSON(path, neighbourCPUFile{ProfileSHA256: sha, WritesOnly: writesOnly, VCPUs: 32, WindowStart: neighbourCPUTestWindow.Add(-3 * time.Hour),
			MeasuredCPU: everyNeighbourMinute(25)}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	f, err = runNeighbourCPUAgainst(t, srv.URL, false, "-tier-runs", prior("sha", false))
	if err != nil {
		t.Fatalf("neighbour-cpu -tier-runs: %v", err)
	}
	if f.Tier.Tier != "db-custom-48-319488" || f.Tier.VCPUs != 48 || len(f.Tier.Runs) != 2 || f.Tier.Runs[0].Holds || !f.Tier.Runs[1].Holds {
		t.Errorf("beside a run that missed on 32, the run on 48 posts tier %+v, want db-custom-48-319488", f.Tier)
	}
	for _, c := range []struct{ what, file, want string }{
		{"a run of the writes alone", prior("sha", true), "writes alone"},
		{"a run of another profile", prior("other", false), "other"},
	} {
		if _, err := runNeighbourCPUAgainst(t, srv.URL, false, "-tier-runs", c.file); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("-tier-runs of %s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
}

// TestNeighbourCPUJudgesARunOfTheWritesAloneAgainstNoTarget: a run of the writes alone writes each
// database's work, which the profile's factor takes, posts no tier and is judged against no target.
func TestNeighbourCPUJudgesARunOfTheWritesAloneAgainstNoTarget(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL, true)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if !f.WritesOnly || f.Meets || len(f.Misses) != 1 || !strings.Contains(f.Misses[0], "writes alone") || f.Tier != nil || f.OwnWorkTier != nil {
		t.Errorf("a run of the writes alone wrote %+v, want it judged against no target with no tier", f)
	}
	if len(f.Databases) != 2 || f.Databases[1].Name != "legion_infra" || !nearRel(f.Databases[1].WorkUs[0], 2e6) || !f.Hour.Equal(storedTestHour) || f.Multiple != 10 {
		t.Errorf("the writes' run holds work %+v of the hour %s at %g, want legion_infra's 2 s a minute of 22:00 at ten times", f.Databases, f.Hour, f.Multiple)
	}
}

// TestNeighbourCPUTakesTheNeighboursOwnStatementsWithoutQueryInsights: on a run's instance Query
// Insights holds no series of, each group's share is its databases' part of the neighbour
// databases' execution time in neighbour.json's minutes, and the file says so.
func TestNeighbourCPUTakesTheNeighboursOwnStatementsWithoutQueryInsights(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(false, 32))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL, false)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.ShareSource != neighbourShareStatements || !nearRel(f.Groups[0].CPU[0], 10.0/3) || !nearRel(f.Groups[1].CPU[0], 20.0/3) || !nearRel(f.Databases[0].WorkUs[0], 300e3) {
		t.Errorf("source %q, CPU %g and %g and broker's work %g in minute 0; want pg_stat_statements' thirds of 10 s/s and broker's 60 calls of 5 ms",
			f.ShareSource, f.Groups[0].CPU[0], f.Groups[1].CPU[0], f.Databases[0].WorkUs[0])
	}
}
