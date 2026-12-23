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
// broker's 60 of 5 ms. legion_infra stands beside production's figures: its own mix covering
// 0.737 of its work at a factor of 1.5, 2.25 in minute 7; its CPU target 2.5 s/s, 3.5 in minute
// 7, and a buffer cache target of 50 a second; its claims of 2 MiB measured and 3 MiB run; s1 at
// 600 calls of 8 ms a minute at the multiple, 900 in minute 7, of which it sent 590 and 880; and
// 100 inserts of 200 tuples a minute at the multiple, 120 of 240 in minute 7, of which it sent 98
// writing 196 and 118 writing 236. Own mixes hold 0.6 of every neighbour database's work.
func neighbourCPUTestRun(t *testing.T, writesOnly bool) string {
	t.Helper()
	var brokerCPU, daemonsCPU, brokerDisk, brokerBuffer, daemonsDisk, calls, mean10, mean5 neighbourMinutes
	var factor, infraCPU, infraBuffer, production, productionMean, inserts, insertTuples neighbourMinutes
	var sent, insertsSent, insertsWritten [60]int64
	for m := range brokerCPU {
		brokerCPU[m], daemonsCPU[m], brokerDisk[m], brokerBuffer[m], daemonsDisk[m] = 1, 3, 100, 1000, 20
		calls[m], mean10[m], mean5[m] = 60, 10, 5
		factor[m], infraCPU[m], infraBuffer[m], production[m], productionMean[m], sent[m] = 1.5, 2.5, 50, 600, 8, 590
		inserts[m], insertTuples[m], insertsSent[m], insertsWritten[m] = 100, 200, 98, 196
	}
	brokerCPU[7], daemonsCPU[7] = 2, 4.5
	factor[7], infraCPU[7], production[7], sent[7] = 2.25, 3.5, 900, 880
	inserts[7], insertTuples[7], insertsSent[7], insertsWritten[7] = 120, 240, 118, 236
	claimsRun := int64(3 << 20)
	run := neighbourFile{ProfileSHA256: "sha", Hour: storedTestHour, Multiple: 10, WritesOnly: writesOnly, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(time.Hour),
		ServerStatements: true,
		Groups: []neighbourGroup{
			{Name: neighbourGroupBroker, Databases: []string{"broker"}, CPUTarget: brokerCPU, DiskTarget: brokerDisk, BufferCacheTarget: brokerBuffer},
			{Name: neighbourGroupDaemons, Databases: []string{"legion_infra", "legion_linux_k8s"}, CPUTarget: daemonsCPU, DiskTarget: daemonsDisk},
		},
		Sources: []neighbourSourceShare{{Source: neighbourSourceOwn, WorkShare: 0.6, Databases: []string{"broker", "legion_infra"}},
			{Source: neighbourSourceBorrowed, WorkShare: 0.4, Databases: []string{"legion_linux_k8s"}}},
		Databases: []neighbourDatabaseRun{
			{Name: "broker", TestDatabase: "loadtest_neighbour_broker", Statements: []neighbourStatementRun{{ServerCalls: &calls, ServerMeanMs: &mean5}}},
			{Name: "legion_infra", TestDatabase: "loadtest_neighbour_legion_infra", Group: neighbourGroupDaemons, Source: neighbourSourceOwn,
				SourceWhy: "its own statements hold 0.737 of its work", OwnMixWorkShare: 0.737, Factor: &factor, CPUTarget: infraCPU, BufferCacheTarget: infraBuffer,
				ProductionBytes: 2 << 20, RunBytes: claimsRun, Relations: []neighbourRelationRun{{Name: "claims", Kind: "table", ProductionBytes: 2 << 20, RunBytes: &claimsRun}},
				Statements: []neighbourStatementRun{{Hash: "s1", Text: "select token from claims where project = $1", Origin: neighbourSourceOwn, Share: 1,
					ProductionCalls: production, ProductionMeanMs: productionMean, Sent: sent, ServerCalls: &calls, ServerMeanMs: &mean10}},
				Writes: []neighbourWriteRun{{Operation: "INSERT", ProductionStatements: inserts, ProductionTuples: insertTuples, Sent: insertsSent, TuplesWritten: insertsWritten}}},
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
// test databases' share of the instance's work times its CPU seconds a second; a group at its CPU
// target or up to 10% above it over the hour and in the minutes its target is at its p95 and at
// its highest, and within 25% of its block target over the hour holds; the daemons, at 6 s/s in
// their target's highest minute, whose target is 4.5, and with no block read against a target,
// miss both, each named; the command still ends 0; each database's work and the instance's vCPUs
// are written; and the groups' CPU together, 4 s/s and 8 in minute 7, holds on the 32 vCPUs the
// target of 4 and 6.5 asks for, which is the tier.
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

// TestNeighbourCPUCalibrationReachesItsTargetAndAtMostATenthAbove: a group's CPU holds where it
// reaches at least its target and at most 10% above it over the hour, in the minute its target is
// at its p95 and in the minute its target is highest, each beside the target in that minute, both
// minutes named by their starts; a load 5% short in the target's p95 minute, even where its own
// p95 minute meets the target's, short over the hour or in the target's highest minute alone, or
// 12% above, misses each line it misses, named; its block accesses keep a band of 25% either side.
func TestNeighbourCPUCalibrationReachesItsTargetAndAtMostATenthAbove(t *testing.T) {
	// The target's p95 minute, the 57th lowest of 60, is minute 56's 20, under 25, 25 and a highest
	// minute of 30 in minute 59.
	load := func(rest, p95, top, peak float64) neighbourMinutes {
		c := everyNeighbourMinute(rest)
		c[56], c[57], c[58], c[59] = p95, top, top, peak
		return c
	}
	target := load(10, 20, 25, 30)
	// 19 in the target's p95 minute and 20.5 in minute 10: the load's own p95 minute, the 57th
	// lowest of its 60, is that 20.5, which meets the target's 20.
	ownP95Met := load(10.2, 19, 25.5, 31)
	ownP95Met[10] = 20.5
	type verdict struct{ hour, p95, peak, blocks bool }
	for _, c := range []struct {
		name   string
		cpu    neighbourMinutes
		blocks float64
		want   verdict
	}{
		{"the target itself", target, 1, verdict{true, true, true, true}},
		{"5% above throughout", target.scaled(1.05), 1, verdict{true, true, true, true}},
		{"5% short in the target's p95 minute alone", load(10.2, 19, 25.5, 31), 1, verdict{true, false, true, true}},
		{"its own p95 minute met, 5% short in the target's", ownP95Met, 1, verdict{true, false, true, true}},
		{"5% short over the hour alone", load(9.5, 20, 25, 30), 1, verdict{false, true, true, true}},
		{"5% short in the target's highest minute alone", load(10.2, 20, 25.5, 28.5), 1, verdict{true, true, false, true}},
		{"12% above throughout", target.scaled(1.12), 1, verdict{false, false, false, true}},
		{"block accesses 20% short", target, 0.8, verdict{true, true, true, true}},
		{"block accesses 20% above", target, 1.2, verdict{true, true, true, true}},
		{"block accesses 30% short", target, 0.7, verdict{true, true, true, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := neighbourCPUGroup{Name: neighbourGroupDaemons, CPU: c.cpu, CPUTarget: target,
				Disk: everyNeighbourMinute(100 * c.blocks), DiskTarget: everyNeighbourMinute(100)}
			misses := judgeNeighbourCPUGroup(&g, neighbourCPUTestWindow, storedTestHour)
			if g.CPUP95Minute != 56 || !g.CPUP95MinuteAt.Equal(neighbourCPUTestWindow.Add(56*time.Minute)) || !g.CPUP95ReplayedAt.Equal(storedTestHour.Add(56*time.Minute)) ||
				g.CPUPeakMinute != 59 || !g.CPUPeakMinuteAt.Equal(neighbourCPUTestWindow.Add(59*time.Minute)) || !g.CPUPeakReplayedAt.Equal(storedTestHour.Add(59*time.Minute)) {
				t.Errorf("the judged minutes are %d at %s (replayed %s) and %d at %s (replayed %s), want the target's p95 minute 56 and its highest 59",
					g.CPUP95Minute, g.CPUP95MinuteAt, g.CPUP95ReplayedAt, g.CPUPeakMinute, g.CPUPeakMinuteAt, g.CPUPeakReplayedAt)
			}
			got := verdict{g.CPUHourWithin, g.CPUP95Within, g.CPUPeakWithin, g.BlocksHourWithin}
			if got != c.want {
				t.Errorf("hour, p95 minute, highest minute and blocks hold %+v (of target %.3f, %.3f, %.3f, %.3f), want %+v",
					got, g.CPUHourOfTarget, g.CPUP95OfTarget, g.CPUPeakOfTarget, g.BlocksHourOfTarget, c.want)
			}
			lines := 0
			for _, held := range []bool{c.want.hour, c.want.p95, c.want.peak, c.want.blocks} {
				if !held {
					lines++
				}
			}
			if len(misses) != lines {
				t.Errorf("misses %q, want one for each of the %d lines missed", misses, lines)
			}
		})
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

// neighbourPostSection is the section of the comparison's Markdown under the heading that starts
// with name, failing the test where it holds none.
func neighbourPostSection(t *testing.T, md, name string) string {
	t.Helper()
	for _, section := range strings.Split(md, "\n## ") {
		if strings.HasPrefix(section, name+" ") {
			return section
		}
	}
	t.Fatalf("the comparison holds no section of %s:\n%s", name, md)
	return ""
}

// TestNeighbourCPUPostsTheComparisonBesideProductionsFigures: beside neighbour-cpu.json the command
// writes the comparison to post, which carries for each database its relations' sizes beside their
// measured sizes, its mix's source and why and the share of its work its own statements cover,
// each statement's calls and mean time in each minute beside production's at the multiple, and in
// each minute its factor, its CPU and block accesses beside its targets and each write
// operation's statements and tuples beside production's at the multiple; and once, each source's
// share of every neighbour database's work. The JSON holds each database's CPU and blocks beside
// its targets and the sources' shares. An -out that is no .json is refused.
func TestNeighbourCPUPostsTheComparisonBesideProductionsFigures(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	path := neighbourCPUTestRun(t, false)
	if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL}, cloudsqlTestTokens); err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), neighbourCPUFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	broker, infra := f.Databases[0], f.Databases[1]
	if !nearRel(infra.CPU[7], 4) || !nearRel(infra.CPUTarget[7], 3.5) || !nearRel(infra.BufferCacheTarget[0], 50) || !nearRel(broker.Disk[0], 100) ||
		!nearRel(broker.BufferCache[0], 1000) || infra.Group != neighbourGroupDaemons || len(f.Sources) != 2 || !nearRel(f.Sources[0].WorkShare, 0.6) {
		t.Errorf("legion_infra's CPU %g beside %g in minute 7, broker's blocks %g and %g, sources %+v; want 4 beside 3.5, 100 and 1,000, and own at 0.6",
			infra.CPU[7], infra.CPUTarget[7], broker.Disk[0], broker.BufferCache[0], f.Sources)
	}
	if d := f.Groups[1]; d.CPUP95Minute != 0 || !d.CPUP95MinuteAt.Equal(neighbourCPUTestWindow) || d.CPUPeakMinute != 7 ||
		!d.CPUPeakMinuteAt.Equal(neighbourCPUTestWindow.Add(7*time.Minute)) || !d.CPUPeakReplayedAt.Equal(storedTestHour.Add(7*time.Minute)) {
		t.Errorf("the daemons' judged minutes are %d at %s and %d at %s (replayed %s), want their target's p95 minute 0 and its highest 7",
			d.CPUP95Minute, d.CPUP95MinuteAt, d.CPUPeakMinute, d.CPUPeakMinuteAt, d.CPUPeakReplayedAt)
	}
	b, err = os.ReadFile(filepath.Join(filepath.Dir(path), "neighbour-cpu.md"))
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	section := neighbourPostSection(t, md, "legion_infra")
	for _, c := range []struct{ what, in, want string }{
		{"each source's share of the work", md, "| own | 60.0% | broker, legion_infra |"},
		{"the daemons' judged minutes, their starts and their CPU there", md,
			"| daemons | 1.008 (holds) | 0: 2026-12-22T16:00:00Z (replayed 2026-11-30T22:00:00Z) | 1.000 (holds) | 7: 2026-12-22T16:07:00Z (replayed 2026-11-30T22:07:00Z) | 1.333 (misses) | 0.000 (misses) |"},
		{"the mix's source and why", section, "its own statements hold 0.737 of its work"},
		{"its own statements' cover of its work", section, "73.7%"},
		{"claims' size beside its measured size", section, "| claims | table | 2097152 | 3145728 |"},
		{"s1's calls and mean time in minute 7 beside production's", section, "| 7 | 900 | 880 | 8.000 | 10.000 |"},
	} {
		if !strings.Contains(c.in, c.want) {
			t.Errorf("the comparison lacks %s, %q:\n%s", c.what, c.want, c.in)
		}
	}
	found := false
	for _, row := range neighbourPostMinuteRows(section) {
		if row["Minute"] != "7" || row["Factor"] == "" {
			continue
		}
		found = true
		for column, want := range map[string]string{
			"Factor": "2.250", "CPU": "4.000", "CPU target": "3.500",
			"Disk": "0.0", "Disk target": "0.0", "Buffer cache": "0.0", "Buffer cache target": "50.0",
			"INSERT statements ×10": "120", "INSERT synthetic statements": "0",
			"INSERT sent": "118", "INSERT tuples ×10": "240", "INSERT tuples written": "236",
		} {
			if row[column] != want {
				t.Errorf("minute 7 reports %s = %q, want %q", column, row[column], want)
			}
		}
	}
	if !found {
		t.Error("the comparison has no database target row for minute 7")
	}
	err = neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL,
		"-out", filepath.Join(t.TempDir(), "neighbour-cpu.txt")}, cloudsqlTestTokens)
	if err == nil || !strings.Contains(err.Error(), ".json") {
		t.Errorf("an -out of neighbour-cpu.txt answered %v, want a refusal naming .json", err)
	}
}
