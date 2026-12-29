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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

var neighbourCPUTestWindow = time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)

type minuteSeries struct {
	labels map[string]string
	values neighbourMinutes
}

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
		case cloudsqlSentBytesMetric:
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, false, "", cloudsqlPoint{At: neighbourCPUTestWindow.Add(8 * time.Minute), Value: 60 * 2e9}))
		case insightsMetricPrefix + "aggregate/execution_time":
			if !insights {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, minuteAnswer(metric, db("loadtest_neighbour_broker", 1e6), db("loadtest_neighbour_legion_infra", 2e6),
				db("loadtest_neighbour_legion_linux_k8s", 1e6), db("loadtest_neighbour_legion_bet_v2", 2e6), db("dispatch", 4e6)))
		case insightsMetricPrefix + "aggregate/io_time", insightsMetricPrefix + "aggregate/lock_time":
			fmt.Fprint(w, `{}`)
		case neighbourBlocksReadMetric:
			fmt.Fprint(w, minuteAnswer(metric,
				minuteSeries{labels: map[string]string{"database": "loadtest_neighbour_legion_bet_v2", "source": "buffer_cache"}, values: every(60e6)},
				minuteSeries{labels: map[string]string{"database": "loadtest_neighbour_broker", "source": "disk"}, values: every(6000)},
				minuteSeries{labels: map[string]string{"database": "loadtest_neighbour_broker", "source": "buffer_cache"}, values: every(60000)}))
		default:
			http.Error(w, "no such metric in the fake: "+metric, http.StatusBadRequest)
		}
	}
}

func neighbourCPUTestRun(t *testing.T, edit func(run *neighbourFile)) string {
	t.Helper()
	var brokerCPU, daemonsCPU, brokerDisk, brokerBuffer, daemonsDisk, calls, mean10, mean5 neighbourMinutes
	var factor, infraCPU, infraBuffer, production, productionMean, inserts, insertTuples, s1Calls, insertCalls, mean3 neighbourMinutes
	var sent, insertsSent, insertsWritten, brokerSent [60]int64
	for m := range brokerCPU {
		brokerCPU[m], daemonsCPU[m], brokerDisk[m], brokerBuffer[m], daemonsDisk[m] = 1, 3, 100, 1000, 20
		calls[m], mean10[m], mean5[m], s1Calls[m], insertCalls[m], mean3[m], brokerSent[m] = 60, 10, 5, 45, 50, 3, 60
		factor[m], infraCPU[m], infraBuffer[m], production[m], productionMean[m], sent[m] = 1.5, 2.5, 50, 600, 8, 590
		inserts[m], insertTuples[m], insertsSent[m], insertsWritten[m] = 100, 200, 98, 196
	}
	brokerCPU[7], daemonsCPU[7] = 2, 4.5
	factor[7], infraCPU[7], production[7], sent[7] = 2.25, 3.5, 900, 880
	inserts[7], insertTuples[7], insertsSent[7], insertsWritten[7] = 120, 240, 118, 236
	claimsRun := int64(3 << 20)
	run := neighbourFile{ProfileSHA256: "sha", Hour: storedTestHour, Multiple: 10, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(time.Hour),
		ServerStatements: true,
		Groups: []neighbourGroup{
			{Name: neighbourGroupBroker, Databases: []string{"broker"}, CPUTarget: brokerCPU, DiskTarget: brokerDisk, BufferCacheTarget: brokerBuffer},
			{Name: neighbourGroupDaemons, Databases: []string{"legion_infra", "legion_linux_k8s"}, CPUTarget: daemonsCPU, DiskTarget: daemonsDisk},
		},
		Sources: []neighbourSourceShare{{Source: neighbourSourceOwn, WorkShare: 0.6, Databases: []string{"broker", "legion_infra"}},
			{Source: neighbourSourceBorrowed, WorkShare: 0.4, Databases: []string{"legion_linux_k8s"}}},
		Databases: []neighbourDatabaseRun{
			{Name: "broker", TestDatabase: "loadtest_neighbour_broker", Statements: []neighbourStatementRun{{Hash: "b1", Origin: neighbourSourceOwn, Share: 1,
				Scheduled: brokerSent, Sent: brokerSent, ServerCalls: &calls, ServerMeanMs: &mean5, ProductionBlocks: 100, ServerMeanBlocks: 110}}},
			{Name: "legion_infra", TestDatabase: "loadtest_neighbour_legion_infra", Group: neighbourGroupDaemons, Source: neighbourSourceOwn,
				SourceWhy: "its own statements hold 0.737 of its work", OwnMixWorkShare: 0.737, Factor: &factor, CPUTarget: infraCPU, BufferCacheTarget: infraBuffer,
				ProductionBytes: 2 << 20, RunBytes: claimsRun, Relations: []neighbourRelationRun{{Name: "claims", Kind: "table", ProductionBytes: 2 << 20, RunBytes: &claimsRun, Rows: 40, Churn: 12.5}},
				Statements: []neighbourStatementRun{{Hash: "s1", Text: "select token from claims where project = $1", Origin: neighbourSourceOwn, Share: 1,
					ProfileCalls: production, ProductionMeanMs: productionMean, Scheduled: sent, Sent: sent, ServerCalls: &s1Calls, ServerMeanMs: &mean10,
					ProductionBlocks: 100, ServerMeanBlocks: 130},
					{Hash: "INSERT claims", Origin: neighbourOriginWrites, Share: 1, Scheduled: insertsSent, Sent: insertsSent, Tuples: &insertsWritten, TuplesWritten: &insertsSent, ServerCalls: &insertCalls, ServerMeanMs: &mean3, ServerMeanBlocks: 4}},
				Writes: []neighbourWriteRun{{Operation: "INSERT", ProductionStatements: inserts, ProductionTuples: insertTuples, Sent: insertsSent, TuplesWritten: insertsWritten}}},
		}}
	if edit != nil {
		edit(&run)
	}
	run.ScheduleMinutes, run.ScheduleLowestMinuteShare, run.ScheduleSentShare = scheduleMinutes(run.Databases, run.StartMinute, run.Minutes)
	path := filepath.Join(t.TempDir(), neighbourFileName)
	if err := writeCompactJSON(path, run); err != nil {
		t.Fatal(err)
	}
	return path
}

func runNeighbourCPUAgainst(t *testing.T, api string, extra ...string) (neighbourCPUFile, error) {
	t.Helper()
	path := neighbourCPUTestRun(t, nil)
	err := neighbourCPUCommand(append([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", api}, extra...), cloudsqlTestTokens)
	var f neighbourCPUFile
	if b, readErr := os.ReadFile(filepath.Join(filepath.Dir(path), neighbourCPUFileName)); readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s is not JSON: %v", neighbourCPUFileName, err)
		}
	}
	return f, err
}

// TestNeighbourCPUJudgesTheSumByMinuteAgainstItsTarget: each group's CPU in each minute is its
// test databases' share of the instance's work times its CPU seconds a second, and the two together
// are judged: 8 s/s in their target's highest minute, whose target is 6.5, misses it, while broker
// and the daemons are posted alone and miss nothing of their own; legion_infra, whose reads touch 130 blocks a call beside production's 100, misses its
// own line, each named, while the blocks the daemons never read against a target miss nothing; the
// command still ends 0; each database's work, its reads' and its writes' server time and the
// instance's vCPUs are written; and the groups' CPU together, 4 s/s and 8 in minute 7, holds on the
// 32 vCPUs the target of 4 and 6.5 asks for, which is the tier.
func TestNeighbourCPUJudgesTheSumByMinuteAgainstItsTarget(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL)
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
		{"the CPU of both over the hour", f.Load.CPUHourOfTarget, 244.0 / 242.5},
		{"the CPU of both at their target's highest minute", f.Load.CPUPeakOfTarget, 8 / 6.5},
		{"the blocks of both over the hour", f.Load.BlocksHourOfTarget, 1100.0 / 1120},
		{"the calls of legion_infra's read in minute 3 by the server", f.Databases[1].Statements[0].Calls[3], 45},
		{"the time of one", f.Databases[1].Statements[0].MeanMs, 10},
		{"the time of its insert", f.Databases[1].Statements[1].MeanMs, 3},
	} {
		if !nearRel(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if !broker.CPUHourWithin || !broker.CPUPeakWithin || !daemons.CPUHourWithin || daemons.CPUPeakWithin || daemons.BlocksHourOfTarget != 0 {
		t.Errorf("verdicts: broker %t %t, daemons %t %t with blocks %g of their target; want broker within both, the daemons only over the hour, and their blocks at 0",
			broker.CPUHourWithin, broker.CPUPeakWithin, daemons.CPUHourWithin, daemons.CPUPeakWithin, daemons.BlocksHourOfTarget)
	}
	if reads, inserts := f.Databases[1].Statements[0], f.Databases[1].Statements[1]; reads.Writes || !inserts.Writes {
		t.Errorf("legion_infra's statements are writes %t and %t, want its insert alone", reads.Writes, inserts.Writes)
	}
	if f.Meets || len(f.Misses) != 2 || !strings.Contains(f.Misses[0], neighbourLoadName) || !strings.Contains(f.Misses[0], "highest minute") || !strings.Contains(f.Misses[1], "legion_infra") || !strings.Contains(f.Misses[1], "1.300") {
		t.Errorf("meets %t with misses %q, want false with the highest minute of both together and legion_infra's blocks for each call at 1.3 of production's named", f.Meets, f.Misses)
	}
	if f.VCPUs != 32 || f.Tier == nil || f.Tier.Tier != "db-custom-32-212992" || f.Tier.MemoryMiB != 212992 || f.OwnWorkTier == nil || len(f.Tier.Runs) != 1 {
		t.Errorf("the run on %d vCPUs posts tier %+v and own work tier %+v, want db-custom-32-212992 from its one run", f.VCPUs, f.Tier, f.OwnWorkTier)
	}
}

func TestNeighbourCPUJudgesAWindowRunInItsOwnMinutes(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	path := neighbourCPUTestRun(t, nil)
	run, _, err := readStepFile[neighbourFile](path, "neighbour file", "a "+neighbourFileName, false)
	if err != nil {
		t.Fatal(err)
	}
	run.StartMinute, run.Minutes, run.WindowEnd = 40, 15, neighbourCPUTestWindow.Add(15*time.Minute)
	if err := writeCompactJSON(path, run); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "window-cpu.json")
	if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-shape", "-api", srv.URL, "-out", out}, cloudsqlTestTokens); err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	f, _, err := readStepFile[neighbourCPUFile](out, "window run", "a "+neighbourCPUFileName, false)
	if err != nil {
		t.Fatal(err)
	}
	if !near(f.CPUSecondsPerSecond[40], 10) || !near(f.CPUSecondsPerSecond[47], 20) || f.CPUSecondsPerSecond[7] != 0 || f.CPUSecondsPerSecond[55] != 0 {
		t.Errorf("the instance's CPU is %v, want 10 s/s in minutes 40 to 54 and 20 in minute 47, the window's eighth, and none outside", f.CPUSecondsPerSecond)
	}
	broker := f.Groups[0]
	if broker.CPUP95Minute != 40 || broker.CPUPeakMinute != 40 || !nearRel(broker.CPUHourOfTarget, 16.0/15) || !broker.CPUHourWithin ||
		!broker.CPUP95MinuteAt.Equal(neighbourCPUTestWindow) || !broker.CPUPeakReplayedAt.Equal(storedTestHour.Add(40*time.Minute)) {
		t.Errorf("broker's p95 minute %d at %s, highest %d replayed at %s, CPU over the window %g of its target; want minute 40 for both, at the window's start, replayed at %s, and 16/15",
			broker.CPUP95Minute, broker.CPUP95MinuteAt, broker.CPUPeakMinute, broker.CPUPeakReplayedAt, broker.CPUHourOfTarget, storedTestHour.Add(40*time.Minute))
	}
	if f.StartMinute != 40 || f.Minutes != 15 || f.Tier != nil || f.OwnWorkTier != nil {
		t.Errorf("the window run's file holds minute %d for %d minutes, tier %+v and own work tier %+v; want minute 40 for 15 minutes and no tier", f.StartMinute, f.Minutes, f.Tier, f.OwnWorkTier)
	}
	md, err := os.ReadFile(strings.TrimSuffix(out, ".json") + ".md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "\n| 40 | ") || !strings.Contains(string(md), "\n| 54 | ") || strings.Contains(string(md), "\n| 39 | ") || strings.Contains(string(md), "\n| 55 | ") {
		t.Errorf("the comparison's minute rows are not minutes 40 to 54 alone:\n%s", md)
	}
	if _, err := runNeighbourCPUAgainst(t, srv.URL, "-tier-runs", out); err == nil || !strings.Contains(err.Error(), "40") || !strings.Contains(err.Error(), "54") {
		t.Errorf("a window run as a tier run: %v, want a refusal naming its minutes", err)
	}
}

// TestNeighbourCPUCalibrationReachesItsTargetAndAtMostATenthAbove: a group's CPU holds where it
// reaches at least its target and at most 10% above it over the hour, in the minute its target is
// at its p95 and in the minute its target is highest, each beside the target in that minute, both
// minutes named by their starts; a load 5% short in the target's p95 minute, even where its own
// p95 minute meets the target's, short over the hour or in the target's highest minute alone, or
// 12% above, misses each line it misses, named; its block accesses, half their target, miss nothing.
func TestNeighbourCPUCalibrationReachesItsTargetAndAtMostATenthAbove(t *testing.T) {
	load := func(rest, p95, top, peak float64) neighbourMinutes {
		c := everyNeighbourMinute(rest)
		c[56], c[57], c[58], c[59] = p95, top, top, peak
		return c
	}
	target := load(10, 20, 25, 30)
	ownP95Met := load(10.2, 19, 25.5, 31)
	ownP95Met[10] = 20.5
	type verdict struct{ hour, p95, peak bool }
	for _, c := range []struct {
		name string
		cpu  neighbourMinutes
		want verdict
	}{
		{"the target itself", target, verdict{true, true, true}},
		{"5% above throughout", target.scaled(1.05), verdict{true, true, true}},
		{"5% short in the target's p95 minute alone", load(10.2, 19, 25.5, 31), verdict{true, false, true}},
		{"its own p95 minute met, 5% short in the target's", ownP95Met, verdict{true, false, true}},
		{"5% short over the hour alone", load(9.5, 20, 25, 30), verdict{false, true, true}},
		{"5% short in the target's highest minute alone", load(10.2, 20, 25.5, 28.5), verdict{true, true, false}},
		{"12% above throughout", target.scaled(1.12), verdict{false, false, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := neighbourCPUGroup{Name: neighbourGroupDaemons, CPU: c.cpu, CPUTarget: target,
				Disk: everyNeighbourMinute(50), DiskTarget: everyNeighbourMinute(100)}
			misses := judgeNeighbourCPUGroup(&g, neighbourCPUTestWindow, storedTestHour, 0, 60)
			if g.CPUP95Minute != 56 || !g.CPUP95MinuteAt.Equal(neighbourCPUTestWindow.Add(56*time.Minute)) || !g.CPUP95ReplayedAt.Equal(storedTestHour.Add(56*time.Minute)) ||
				g.CPUPeakMinute != 59 || !g.CPUPeakMinuteAt.Equal(neighbourCPUTestWindow.Add(59*time.Minute)) || !g.CPUPeakReplayedAt.Equal(storedTestHour.Add(59*time.Minute)) {
				t.Errorf("the judged minutes are %d at %s (replayed %s) and %d at %s (replayed %s), want the target's p95 minute 56 and its highest 59",
					g.CPUP95Minute, g.CPUP95MinuteAt, g.CPUP95ReplayedAt, g.CPUPeakMinute, g.CPUPeakMinuteAt, g.CPUPeakReplayedAt)
			}
			got := verdict{g.CPUHourWithin, g.CPUP95Within, g.CPUPeakWithin}
			if got != c.want || g.BlocksHourOfTarget != 0.5 {
				t.Errorf("hour, p95 minute and highest minute hold %+v (of target %.3f, %.3f, %.3f) with blocks %.3f of theirs, want %+v and 0.5",
					got, g.CPUHourOfTarget, g.CPUP95OfTarget, g.CPUPeakOfTarget, g.BlocksHourOfTarget, c.want)
			}
			lines := 0
			for _, held := range []bool{c.want.hour, c.want.p95, c.want.peak} {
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

// TestNeighbourCPUJudgesADatabasesBlocksForEachCall: a database's blocks for each call are its read
// statements', ours and production's weighted by the calls the run sent of each, so 300 calls of 120
// blocks and 100 of 40 are 100 a call beside production's 80 for the same calls: 1.25, the band's
// edge. A statement whose blocks production's series or the run's server do not give stays out of
// both, a write too, and the share of the work it leaves out is said; a database whose every read
// that ran stays out does not hold, and one that schedules no read has nothing to judge.
func TestNeighbourCPUJudgesADatabasesBlocksForEachCall(t *testing.T) {
	served := &neighbourMinutes{3: 50}
	read := func(sent int64, share, ours, production float64, server *neighbourMinutes) neighbourStatementRun {
		return neighbourStatementRun{Origin: neighbourSourceOwn, Share: share, Scheduled: [60]int64{3: sent}, Sent: [60]int64{3: sent},
			ServerCalls: server, ServerMeanBlocks: ours, ProductionBlocks: production}
	}
	unknown := []neighbourStatementRun{read(500, 0.15, 9000, 0, served), read(500, 0.05, 0, 900, &neighbourMinutes{})}
	write := read(1000, 0.5, 4, 0, served)
	write.Origin = neighbourOriginWrites
	for _, c := range []struct {
		what           string
		ours1, ours2   float64
		ofProduction   float64
		within, misses bool
	}{
		{"at the band's upper edge", 120, 40, 1.25, true, false},
		{"just past it", 120, 40.4, 100.1 / 80, false, true},
		{"at its lower edge", 70, 30, 0.75, true, false},
		{"just under it", 70, 29.6, 59.9 / 80, false, true},
	} {
		statements := append([]neighbourStatementRun{read(300, 0.4, c.ours1, 100, served), read(100, 0.2, c.ours2, 20, served), write}, unknown...)
		b := neighbourCallBlocksOf(neighbourDatabaseRun{Statements: statements})
		if b == nil || b.Calls != 400 || !nearRel(b.Production, 80) || !nearRel(b.OfProduction, c.ofProduction) || b.Within != c.within || !nearRel(b.LeftOutWorkShare, 0.25) {
			t.Errorf("%s: %+v, want 400 calls at %g of production's 80 blocks, within %t, a quarter of the reads' work left out", c.what, b, c.ofProduction, c.within)
		}
	}
	var calls, blocks neighbourMinutes
	for m := range 60 {
		calls[m], blocks[m] = 10, 1000
		if m >= 45 {
			blocks[m] = 500
		}
	}
	drained := read(600, 1, 87.5, 100, &calls)
	drained.ServerBlocks = &blocks
	if b := neighbourCallBlocksOf(neighbourDatabaseRun{Statements: []neighbourStatementRun{drained}}); b == nil || !b.Within || b.Drift != 0.5 {
		t.Errorf("an hour whose calls touch half as much in its last 15 minutes as in its first gives %+v, want its mean within and that half said", b)
	}
	if b := neighbourCallBlocksOf(neighbourDatabaseRun{Statements: append(unknown, write)}); b == nil || b.Within || b.Calls != 0 || b.LeftOutWorkShare != 1 {
		t.Errorf("a database whose every read's blocks are unknown on a side gives %+v, want it not held, with all of the work left out", b)
	}
	if b := neighbourCallBlocksOf(neighbourDatabaseRun{Statements: []neighbourStatementRun{write}}); b != nil {
		t.Errorf("a database that schedules no read gives %+v, want nothing to judge", b)
	}
}

// TestADatabaseOfBorrowedStatementsIsNotJudgedByItsLendersBlocks: a database that runs another's
// statements at 1.3 of the lender's blocks a call is no miss while such databases hold at most 5% of
// the neighbours' work, and the post says so beside its total; above 5% it is judged as every other.
func TestADatabaseOfBorrowedStatementsIsNotJudgedByItsLendersBlocks(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		source string
		share  float64
		judged bool
	}{
		{neighbourSourceBorrowed + ":legion_bet_v2", neighbourBorrowedMost, false},
		{neighbourSourceBorrowed + ":legion_bet_v2", neighbourBorrowedMost + 0.001, true},
		{neighbourSourceOwn, neighbourBorrowedMost, true},
	} {
		path := neighbourCPUTestRun(t, func(run *neighbourFile) {
			run.Databases[1].Source, run.Sources[1].WorkShare = c.source, c.share
			run.Databases[1].StatBlocks = &neighbourStatBlocks{MeanBlocks: 82, ReadAt: storedTestHour, Source: "the read login"}
		})
		if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL}, cloudsqlTestTokens); err != nil {
			t.Fatalf("neighbour-cpu: %v", err)
		}
		f, _, err := readStepFile[neighbourCPUFile](filepath.Join(filepath.Dir(path), neighbourCPUFileName), "CPU file", "a "+neighbourCPUFileName, false)
		if err != nil {
			t.Fatal(err)
		}
		md, err := os.ReadFile(filepath.Join(filepath.Dir(path), "neighbour-cpu.md"))
		if err != nil {
			t.Fatal(err)
		}
		missed := slices.ContainsFunc(f.Misses, func(m string) bool { return strings.HasPrefix(m, "legion_infra: ") })
		if missed != c.judged || strings.Contains(string(md), "legion_infra is not judged: it runs legion_bet_v2's statements") == c.judged ||
			strings.Contains(string(md), "a call touched 63.7 blocks; production's 82.0 (pg_stat_statements at "+storedTestHour.Format(time.RFC3339)+", the read login)") == c.judged || !strings.Contains(string(md), "All its block accesses") {
			t.Errorf("%s with borrowers at %g of the work: misses %q, want legion_infra's blocks judged %t and the post to say the same", c.source, c.share, f.Misses, c.judged)
		}
	}
}

// TestALoadThatMeetsItsLimitsCanStillNeedARuling: over the hour, broker or a database of a tenth of the
// work is over a quarter from its own target, or a minute of all together is over a tenth short; each
// is named beside the verdict, and none is where each is at its edge or the database is small.
func TestALoadThatMeetsItsLimitsCanStillNeedARuling(t *testing.T) {
	database := func(name, group string, work, cpu float64) neighbourCPUDatabase {
		return neighbourCPUDatabase{Name: name, Group: group, WorkTarget: everyNeighbourMinute(work), CPUTarget: everyNeighbourMinute(work), CPU: everyNeighbourMinute(work * cpu)}
	}
	for _, c := range []struct {
		what   string
		broker float64
		large  float64
		small  float64
		minute float64
		want   []string
	}{
		{"each just within its edge", 1.249, 0.751, 3, 0.901, nil},
		{"broker, small as it is, a third short", 0.66, 1, 1, 1, []string{"broker's CPU over the hour is 0.660"}},
		{"a large database over a quarter above", 1, 1.26, 1, 1, []string{"legion_large's CPU over the hour is 1.260"}},
		{"a minute 11% short", 1, 1, 1, 0.89, []string{"minutes 12 (0.890)"}},
	} {
		f := neighbourCPUFile{Load: neighbourCPUGroup{CPU: everyNeighbourMinute(10), CPUTarget: everyNeighbourMinute(10)}, Databases: []neighbourCPUDatabase{
			database("broker", neighbourGroupBroker, 0.05, c.broker), database("legion_large", neighbourGroupDaemons, 0.9, c.large), database("legion_small", neighbourGroupDaemons, 0.05, c.small)}}
		f.Load.CPU[12] = 10 * c.minute
		got := f.forRuling()
		if len(got) != len(c.want) || len(got) > 0 && !strings.Contains(got[0], c.want[0]) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// TestATrialIsNeverCalledAPass: the first minutes of the load on a profile whose reads no trial
// set meet every line, and the file and its post still call them a trial and no pass; the same
// minutes on a profile whose reads trials set, as a shape's run does, are judged.
func TestATrialIsNeverCalledAPass(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		what    string
		setting *neighbourSetting
		meets   bool
	}{
		{"a profile whose reads no trial set", nil, false},
		{"one whose reads trials set", &neighbourSetting{}, true},
	} {
		path := neighbourCPUTestRun(t, func(run *neighbourFile) {
			run.Setting, run.Minutes, run.WindowEnd = c.setting, 5, run.WindowStart.Add(5*time.Minute)
			run.Databases[1].Statements[0].ServerMeanBlocks = 100
		})
		if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL}, cloudsqlTestTokens); err != nil {
			t.Fatalf("neighbour-cpu: %v", err)
		}
		f, _, err := readStepFile[neighbourCPUFile](filepath.Join(filepath.Dir(path), neighbourCPUFileName), "CPU file", "a "+neighbourCPUFileName, false)
		if err != nil {
			t.Fatal(err)
		}
		md, err := os.ReadFile(filepath.Join(filepath.Dir(path), "neighbour-cpu.md"))
		if err != nil {
			t.Fatal(err)
		}
		if f.Meets != c.meets || (len(f.Misses) == 0) != c.meets || strings.Contains(string(md), "Meets: yes") != c.meets || strings.Contains(string(md), "(holds)") != c.meets {
			t.Errorf("five minutes that hold every line, on %s: meets %t with misses %q, want %t, and the post says the same:\n%s", c.what, f.Meets, f.Misses, c.meets, md[:min(len(md), 3000)])
		}
		if !c.meets && !strings.Contains(strings.Join(f.Misses, " "), "trial") {
			t.Errorf("on %s the file says %q, want it named a trial", c.what, f.Misses)
		}
	}
}

// TestNeighbourCPUPostsTheTierFromEveryTierRun: a run on 48 vCPUs whose target asks for 32 posts no
// tier, naming the run on 32 to make; beside an earlier run on 32 that missed (25 s/s), it posts
// 48, where its own CPU holds; a tier run of another profile is refused.
func TestNeighbourCPUPostsTheTierFromEveryTierRun(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 48))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.Tier.Tier != "" || f.Tier.NextRunVCPUs != 32 {
		t.Errorf("a run on 48 vCPUs alone posts tier %+v, want none and the run on 32 named", f.Tier)
	}
	prior := func(sha string) string {
		path := filepath.Join(t.TempDir(), neighbourCPUFileName)
		if err := writeIndentedJSON(path, neighbourCPUFile{ProfileSHA256: sha, VCPUs: 32, WindowStart: neighbourCPUTestWindow.Add(-3 * time.Hour),
			MeasuredCPU: everyNeighbourMinute(25)}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	f, err = runNeighbourCPUAgainst(t, srv.URL, "-tier-runs", prior("sha"))
	if err != nil {
		t.Fatalf("neighbour-cpu -tier-runs: %v", err)
	}
	if f.Tier.Tier != "db-custom-48-319488" || f.Tier.VCPUs != 48 || len(f.Tier.Runs) != 2 || f.Tier.Runs[0].Holds || !f.Tier.Runs[1].Holds {
		t.Errorf("beside a run that missed on 32, the run on 48 posts tier %+v, want db-custom-48-319488", f.Tier)
	}
	if _, err := runNeighbourCPUAgainst(t, srv.URL, "-tier-runs", prior("other")); err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("-tier-runs of a run of another profile answered %v, want a refusal naming it", err)
	}
}

// TestNeighbourCPUReadsNoWindowThatMonitoringHoldsInPart: samples end past the full minute, so the
// window's last minute is whole only once one of the CPU and one of Query Insights end after it, and a
// minute that either lacks would count as a minute with no CPU. The read is refused, naming what lacks.
func TestNeighbourCPUReadsNoWindowThatMonitoringHoldsInPart(t *testing.T) {
	const work = insightsMetricPrefix + "aggregate/execution_time"
	end := neighbourCPUTestWindow.Add(time.Hour)
	for _, c := range []struct {
		what, metric string
		without      func(from, at time.Time) bool
		want         string
	}{
		{"no work past its end", work, func(from, _ time.Time) bool { return !from.Before(end) }, end.Format(time.RFC3339)},
		{"no CPU past its end", neighbourCPUUsageMetric, func(from, _ time.Time) bool { return !from.Before(end) }, end.Format(time.RFC3339)},
		{"no CPU in minute 12", neighbourCPUUsageMetric, func(_, at time.Time) bool { return at.Equal(neighbourCPUTestWindow.Add(13 * time.Minute)) }, "minute 12"},
		{"no work in minute 12", work, func(_, at time.Time) bool { return at.Equal(neighbourCPUTestWindow.Add(13 * time.Minute)) }, "minute 12"},
	} {
		t.Run(c.what, func(t *testing.T) {
			fake := neighbourCPUTestFake(true, 32)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if cloudsqlMetricOf(r) != c.metric {
					fake(w, r)
					return
				}
				whole := httptest.NewRecorder()
				fake(whole, r)
				var answer struct {
					TimeSeries []map[string]any `json:"timeSeries"`
				}
				if err := json.Unmarshal(whole.Body.Bytes(), &answer); err != nil {
					t.Error(err)
				}
				from, _ := time.Parse(time.RFC3339, r.URL.Query().Get("interval.startTime"))
				for _, s := range answer.TimeSeries {
					s["points"] = slices.DeleteFunc(s["points"].([]any), func(p any) bool {
						at, _ := time.Parse(time.RFC3339, p.(map[string]any)["interval"].(map[string]any)["endTime"].(string))
						return c.without(from, at)
					})
				}
				if err := json.NewEncoder(w).Encode(answer); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(srv.Close)
			if _, err := runNeighbourCPUAgainst(t, srv.URL); !errors.Is(err, errMonitoringLate) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), c.metric) {
				t.Errorf("a window with %s answered %v, want a refusal naming %s and %s", c.what, err, c.metric, c.want)
			}
		})
	}
}

// TestALoadThatWasNotSentIsNoPass: the CPU of an hour whose load was not sent whole shows nothing of
// the load, so a minute under the floor is a miss however near its target the CPU is.
func TestALoadThatWasNotSentIsNoPass(t *testing.T) {
	run := neighbourFile{Hour: storedTestHour, Multiple: 10, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(time.Hour),
		Databases: []neighbourDatabaseRun{{Name: "broker", TestDatabase: "loadtest_neighbour_broker"}}}
	for m := range 60 {
		run.ScheduleMinutes = append(run.ScheduleMinutes, neighbourScheduleMinute{Minute: m, SentShare: 1})
	}
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	tokens, err := cloudsqlTestTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	unjudged, err := readNeighbourCPU(context.Background(), srv.URL, tokens, cloudsqlTestProject, "example-scratch-calibration", run, nil)
	if err != nil {
		t.Fatal(err)
	}
	run.Groups = []neighbourGroup{{Name: neighbourGroupBroker, Databases: []string{"broker"}, CPUTarget: unjudged.Databases[0].CPU}}
	for share, misses := range map[float64]int{1: 0, 0.96: 0, 0.94: 1} {
		run.ScheduleMinutes[21].SentShare = share
		f, err := readNeighbourCPU(context.Background(), srv.URL, tokens, cloudsqlTestProject, "example-scratch-calibration", run, nil)
		if err != nil {
			t.Fatal(err)
		}
		if f.Meets != (misses == 0) || len(f.Misses) != misses || misses > 0 && !strings.Contains(f.Misses[0], "minute 21") {
			t.Errorf("an hour whose minute 21 sent %g of its calls meets %t with misses %q, want %d", share, f.Meets, f.Misses, misses)
		}
	}
}

// TestNeighbourCPUTakesTheNeighboursOwnStatementsWithoutQueryInsights: on a run's instance Query
// Insights holds no series of, each group's share is its databases' part of the neighbour
// databases' execution time in neighbour.json's minutes, and the file says so.
func TestNeighbourCPUTakesTheNeighboursOwnStatementsWithoutQueryInsights(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(false, 32))
	t.Cleanup(srv.Close)
	f, err := runNeighbourCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("neighbour-cpu: %v", err)
	}
	if f.ShareSource != neighbourShareStatements || !nearRel(f.Groups[0].CPU[0], 10.0/3) || !nearRel(f.Groups[1].CPU[0], 20.0/3) || !nearRel(f.Databases[0].WorkUs[0], 300e3) {
		t.Errorf("source %q, CPU %g and %g and broker's work %g in minute 0; want pg_stat_statements' thirds of 10 s/s and broker's 60 calls of 5 ms",
			f.ShareSource, f.Groups[0].CPU[0], f.Groups[1].CPU[0], f.Databases[0].WorkUs[0])
	}
}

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
// each statement's calls in each minute, those its profile schedules beside those sent, and its mean
// time beside production's, and in
// each minute its factor, its CPU and block accesses beside its targets and each write
// operation's statements and tuples beside production's at the multiple; and once, each source's
// share of every neighbour database's work, each database's blocks for each call beside production's,
// and how trials set the reads. The JSON holds each database's CPU and blocks beside
// its targets and the sources' shares. An -out that is no .json is refused.
func TestNeighbourCPUPostsTheComparisonBesideProductionsFigures(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	path := neighbourCPUTestRun(t, func(run *neighbourFile) {
		run.Setting = &neighbourSetting{Aim: 1.05, WorkOfProduction: 1.4, Beyond: []neighbourBeyond{{Text: "the work is above its limit", Ruling: "dispatch://EX-1/comment/7"}}, NoTrial: []string{"broker's b2"},
			Trials:    []neighbourTrial{{File: "trial-cpu.json", ProfileSHA256: "first", Readings: []neighbourTrialMinute{{Minute: 3, CPU: 20, Load: 10}, {Minute: 4, CPU: 22, Load: 11}}}},
			Databases: []neighbourSetDatabase{{Name: "broker", ReadsCost: 0.9124, ReadsCalls: 0.95, Minutes: everyNeighbourMinute(0.9)}, {Name: "legion_infra", ReadsCost: 1.7, ReadsCalls: 2.1, Minutes: everyNeighbourMinute(2)}}}
	})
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
			"| daemons | 1.008 | 0: 2026-12-22T16:00:00Z (replayed 2026-11-30T22:00:00Z) | 1.000 | 7: 2026-12-22T16:07:00Z (replayed 2026-11-30T22:07:00Z) | 1.333 | 0.000 |"},
		{"the verdict on both together", md, "| every neighbour database | 1.006 (holds) | 0: 2026-12-22T16:00:00Z (replayed 2026-11-30T22:00:00Z) | 1.000 (holds) | 7: 2026-12-22T16:07:00Z (replayed 2026-11-30T22:07:00Z) | 1.231 (misses) | 0.982 |"},
		{"legion_infra's blocks for each call", md, "| legion_infra | 130.0 | 100.0 | 1.300 (misses) | - | 0.0% |"},
		{"the trial that set the reads", md, "| trial-cpu.json (sha256 ) | first | minutes 3 to 4 | 21.00 | 10.50 | 2.000 |"},
		{"what legion_infra's reads cost and how often they run", md, "| legion_infra | 0.0% | 1.70 | 2.10 | 2.00 to 2.00 |"},
		{"the statement that no trial ran", md, "broker's b2"},
		{"the bytes of each minute", md, "by minute from minute 0: 0.0 0.0 0.0 0.0 0.0 0.0 0.0 16.0 0.0"},
		{"the ruling on a limit passed", md, "the work is above its limit, which dispatch://EX-1/comment/7 allows"},
		{"the mix's source and why", section, "its own statements hold 0.737 of its work"},
		{"its own statements' cover of its work", section, "73.7%"},
		{"claims' size beside its measured size", section, "| claims | table | 2097152 | 3145728 | 40 | 12.5 |"},
		{"the insert that wrote half the tuples it asked for", section, "| INSERT claims | 11800 | 5900 | 100.0% |"},
		{"s1's calls and mean time in minute 7 beside production's", section, "| 7 | 900 | 880 | 8.000 | 10.000 |"},
	} {
		if !strings.Contains(c.in, c.want) {
			t.Errorf("the comparison lacks %s, %q:\n%s", c.what, c.want, c.in)
		}
	}
	if strings.Contains(section, "S1 calls ×10") {
		t.Errorf("the comparison heads the calls its profile schedules, as trials set them, as ten times production's:\n%s", section)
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

func TestNeighbourCPUKeepsBoundaryWindowsAndFallbackWorkInHourMinutes(t *testing.T) {
	for _, c := range []struct {
		start, minutes, last int
		insights             bool
	}{
		{0, 2, 1, true},
		{45, 0, 59, true},
		{45, 15, 59, false},
	} {
		t.Run(fmt.Sprintf("start-%d-insights-%t", c.start, c.insights), func(t *testing.T) {
			srv := httptest.NewServer(neighbourCPUTestFake(c.insights, 32))
			t.Cleanup(srv.Close)
			path := neighbourCPUTestRun(t, nil)
			run, _, err := readStepFile[neighbourFile](path, "neighbour file", "a "+neighbourFileName, false)
			if err != nil {
				t.Fatal(err)
			}
			run.StartMinute, run.Minutes = c.start, c.minutes
			run.WindowEnd = run.WindowStart.Add(time.Duration(c.last-c.start+1) * time.Minute)
			if err := writeCompactJSON(path, run); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "cpu.json")
			if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-window", "-api", srv.URL, "-out", out}, cloudsqlTestTokens); err != nil {
				t.Fatal(err)
			}
			f, _, err := readStepFile[neighbourCPUFile](out, "CPU file", "a "+neighbourCPUFileName, false)
			if err != nil {
				t.Fatal(err)
			}
			if f.StartMinute != c.start || f.Minutes != c.last-c.start+1 || f.Tier != nil || f.OwnWorkTier != nil {
				t.Errorf("span %d for %d minutes, tier %+v, own tier %+v", f.StartMinute, f.Minutes, f.Tier, f.OwnWorkTier)
			}
			work := 1e6
			if !c.insights {
				work = 300e3
			}
			for m := range 60 {
				if m < c.start || m > c.last {
					if f.CPUSecondsPerSecond[m] != 0 || f.Databases[0].WorkUs[m] != 0 || f.Databases[0].Disk[m] != 0 || f.MeasuredCPU[m] != 0 {
						t.Errorf("minute %d outside the window holds CPU %g, work %g, disk %g, measured CPU %g", m, f.CPUSecondsPerSecond[m], f.Databases[0].WorkUs[m], f.Databases[0].Disk[m], f.MeasuredCPU[m])
					}
					continue
				}
				if !near(f.Databases[0].WorkUs[m], work) || !near(f.Databases[0].Disk[m], 100) || !near(f.Databases[0].BufferCache[m], 1000) {
					t.Errorf("minute %d holds work %g, disk %g, buffer %g; want %g, 100, 1000", m, f.Databases[0].WorkUs[m], f.Databases[0].Disk[m], f.Databases[0].BufferCache[m], work)
				}
			}
			md, err := os.ReadFile(strings.TrimSuffix(out, ".json") + ".md")
			if err != nil {
				t.Fatal(err)
			}
			section := neighbourPostSection(t, string(md), "legion_infra")
			for _, row := range neighbourPostMinuteRows(section) {
				if row["Factor"] == "" && row["S1 calls"] == "" {
					continue
				}
				minute, err := strconv.Atoi(row["Minute"])
				if err != nil || minute < c.start || minute > c.last {
					t.Errorf("comparison row outside the window: %v", row)
				}
			}
			if c.start == 45 && !strings.Contains(section, "| S1 | s1 | own | 100.0% | 9000 | 8850 |") {
				t.Errorf("statement totals do not cover minutes 45 to 59 alone:\n%s", section)
			}
		})
	}
}

func TestNeighbourCPURefusesInvalidWindowsBeforeReadingMonitoring(t *testing.T) {
	for _, c := range []struct {
		start, minutes int
	}{
		{-1, 0},
		{60, 0},
		{0, -1},
		{45, 16},
	} {
		t.Run(fmt.Sprintf("start-%d-minutes-%d", c.start, c.minutes), func(t *testing.T) {
			path := neighbourCPUTestRun(t, nil)
			run, _, err := readStepFile[neighbourFile](path, "neighbour file", "a "+neighbourFileName, false)
			if err != nil {
				t.Fatal(err)
			}
			run.StartMinute, run.Minutes = c.start, c.minutes
			if err := writeCompactJSON(path, run); err != nil {
				t.Fatal(err)
			}
			called := false
			err = neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-window"},
				func(context.Context) (oauth2.TokenSource, error) {
					called = true
					return nil, errors.New("unexpected credentials request")
				})
			if err == nil || called {
				t.Errorf("invalid window returned %v, credentials requested %t; want refusal before credentials or Monitoring", err, called)
			}
		})
	}
}

func TestNeighbourCPUJudgesOnlySelectedTargetPercentilesAndSums(t *testing.T) {
	g := neighbourCPUGroup{Name: "selected", CPU: everyNeighbourMinute(1000), CPUTarget: everyNeighbourMinute(2000),
		Disk: everyNeighbourMinute(3000), DiskTarget: everyNeighbourMinute(4000)}
	for m := 45; m < 60; m++ {
		g.CPU[m], g.CPUTarget[m], g.Disk[m], g.DiskTarget[m] = 10, 10, 100, 100
	}
	g.CPU[59], g.CPUTarget[59] = 20, 20
	misses := judgeNeighbourCPUGroup(&g, neighbourCPUTestWindow, storedTestHour, 45, 15)
	if len(misses) != 0 || g.CPUP95Minute != 59 || g.CPUPeakMinute != 59 ||
		!g.CPUP95MinuteAt.Equal(neighbourCPUTestWindow.Add(14*time.Minute)) ||
		!g.CPUP95ReplayedAt.Equal(storedTestHour.Add(59*time.Minute)) || g.CPUHourOfTarget != 1 || g.BlocksHourOfTarget != 1 {
		t.Errorf("selected window: %+v, misses %v; want minute 59 at window minute 14 and both sums at target", g, misses)
	}
}

// TestTheReadersOfARunCountItsAddedReads: a read of 100 plain calls of 4 ms and 90 blocks and 60 added ones
// of 9 ms and 130 blocks a minute, which touch 65 in the last 15 minutes, is 160
// calls to each reader of the run's own server figures. The same run with the added calls left out is the
// control: every reader then gives the plain calls' figures.
func TestTheReadersOfARunCountItsAddedReads(t *testing.T) {
	type figures struct {
		readsMs, writesMs, execUs, blocks, ofFirstQuarter, all float64
		post                                                   string
	}
	for _, c := range []struct {
		what  string
		added bool
		want  figures
	}{
		{"with its added calls", true, figures{readsMs: 940, writesMs: 80, execUs: 1.02e6, blocks: 98.90625, ofFirstQuarter: 0.80625 / 1.05, all: 79.925, post: "| 3 | 170 | 160 | 8.000 | 5.875 |"}},
		{"with them left out", false, figures{readsMs: 400, writesMs: 80, execUs: 480e3, blocks: 90, ofFirstQuarter: 1, all: (90*6000 + 4*2400) / 8400.0, post: "| 3 | 170 | 100 | 8.000 | 4.000 |"}},
	} {
		t.Run(c.what, func(t *testing.T) {
			plain, mean, blocks, writes, writesMean := everyNeighbourMinute(100), everyNeighbourMinute(4), everyNeighbourMinute(9000), everyNeighbourMinute(40), everyNeighbourMinute(2)
			read := neighbourStatementRun{Hash: "s1", Origin: neighbourSourceOwn, Share: 1, ProductionBlocks: 100, ProfileCalls: everyNeighbourMinute(170), ProductionMeanMs: everyNeighbourMinute(8),
				ServerCalls: &plain, ServerMeanMs: &mean, ServerBlocks: &blocks, ServerMeanBlocks: 90}
			sent := int64(100)
			if c.added {
				sent, read.AddedCalls, read.AddedMeanMs, read.AddedBlocks = 160, everyNeighbourMinute(60), everyNeighbourMinute(9), everyNeighbourMinute(7800)
				for m := 45; m < 60; m++ {
					read.AddedBlocks[m] = 3900
				}
			}
			write := neighbourStatementRun{Hash: "INSERT claims", Origin: neighbourOriginWrites, ServerCalls: &writes, ServerMeanMs: &writesMean, ServerMeanBlocks: 4}
			for m := range read.Sent {
				read.Scheduled[m], read.Sent[m], write.Scheduled[m], write.Sent[m] = sent, sent, 40, 40
			}
			run := neighbourFile{ServerStatements: true, Multiple: 10, Sources: []neighbourSourceShare{{Source: neighbourSourceBorrowed, WorkShare: 0.01}},
				Databases: []neighbourDatabaseRun{{Name: "legion_infra", TestDatabase: "loadtest_neighbour_legion_infra", Source: neighbourSourceBorrowed + ":legion_vlx", Statements: []neighbourStatementRun{read, write}}}}
			d := run.Databases[0]

			var got figures
			reads, writesMs := neighbourServerMs(d, 0, 60)
			exec, total := neighbourServerExec(run)
			got.readsMs, got.writesMs, got.execUs = reads[3], writesMs[3], exec[d.TestDatabase][3]
			if total[3] != got.execUs {
				t.Errorf("the databases together took %g µs in minute 3, want the one's %g", total[3], got.execUs)
			}
			f := neighbourCPUFile{Databases: []neighbourCPUDatabase{{Name: d.Name, CallBlocks: neighbourCallBlocksOf(d)}}}
			f.spareBorrowers(run)
			b := f.Databases[0].CallBlocks
			got.blocks, got.ofFirstQuarter, got.all = b.Run, b.Drift, b.AllPerCall
			for _, v := range []struct {
				what      string
				got, want float64
			}{{"its reads' server time", got.readsMs, c.want.readsMs}, {"its writes' server time", got.writesMs, c.want.writesMs}, {"its work without Query Insights", got.execUs, c.want.execUs},
				{"the blocks of a read", got.blocks, c.want.blocks}, {"the last quarter's blocks over the first's", got.ofFirstQuarter, c.want.ofFirstQuarter}, {"the blocks of any call", got.all, c.want.all}} {
				if !nearRel(v.got, v.want) {
					t.Errorf("%s: %g, want %g", v.what, v.got, v.want)
				}
			}
			if section := neighbourPostSection(t, renderNeighbourComparison(run, f), "legion_infra"); !strings.Contains(section, c.want.post) {
				t.Errorf("the post lacks minute 3's calls and mean time, %q:\n%s", c.want.post, section)
			}
		})
	}
	added := neighbourStatementRun{Origin: neighbourSourceOwn, Share: 1, Scheduled: [60]int64{3: 50}, Sent: [60]int64{3: 50}, ProductionBlocks: 100, ServerCalls: &neighbourMinutes{}, ServerMeanMs: &neighbourMinutes{},
		AddedCalls: neighbourMinutes{3: 50}, AddedBlocks: neighbourMinutes{3: 5500}}
	if b := neighbourCallBlocksOf(neighbourDatabaseRun{Statements: []neighbourStatementRun{added}}); b == nil || b.Calls != 50 || !nearRel(b.Run, 110) || b.LeftOutWorkShare != 0 {
		t.Errorf("a read whose every call was an added one gives %+v, want its 50 calls of 110 blocks", b)
	}
}

// TestTheAddedReadsCountOnceInADatabasesWork: Query Insights counts the read inside an explain, so a
// database's work from there takes nothing from the run's record; without its series, the work comes from the
// record, both forms of it.
func TestTheAddedReadsCountOnceInADatabasesWork(t *testing.T) {
	for _, c := range []struct {
		insights bool
		workUs   float64
	}{{true, 1e6}, {false, 300e3 + 200e3}} {
		srv := httptest.NewServer(neighbourCPUTestFake(c.insights, 32))
		t.Cleanup(srv.Close)
		path := neighbourCPUTestRun(t, func(run *neighbourFile) {
			b1 := &run.Databases[0].Statements[0]
			b1.AddedCalls, b1.AddedMeanMs, b1.AddedPlanMeanMs = everyNeighbourMinute(20), everyNeighbourMinute(10), everyNeighbourMinute(2)
		})
		if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL}, cloudsqlTestTokens); err != nil {
			t.Fatalf("neighbour-cpu: %v", err)
		}
		f, _, err := readStepFile[neighbourCPUFile](filepath.Join(filepath.Dir(path), neighbourCPUFileName), "CPU file", "a "+neighbourCPUFileName, false)
		if err != nil {
			t.Fatal(err)
		}
		got := f.Databases[0]
		if !nearRel(got.WorkUs[3], c.workUs) {
			t.Errorf("with Query Insights %t, broker's work in minute 3 is %g µs, want %g", c.insights, got.WorkUs[3], c.workUs)
		}
		if b1 := got.Statements[0]; b1.AddedCalls == nil || !nearRel(b1.AddedCalls[3], 20) || !nearRel(b1.AddedMeanMs, 12) || b1.MeanMs == b1.AddedMeanMs {
			t.Errorf("with Query Insights %t, b1's calls cost %+v, want its 20 added ones at 12 ms with their planning, apart from the others", c.insights, b1)
		}
	}
}

func TestCalibrationProxyCPUVoidsTheReadingAndItsTrial(t *testing.T) {
	for _, c := range []struct {
		name       string
		proxied    bool
		share      *float64
		wantVoid   bool
	}{
		{"below the limit", true, new(0.89), false},
		{"at the limit", true, new(0.90), true},
		{"above the limit", true, new(0.95), true},
		{"no sample", true, nil, true},
		{"direct", false, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := neighbourCPUTestRun(t, func(run *neighbourFile) {
				run.SQLProxy = c.proxied
			})
			if c.share != nil {
				var samples strings.Builder
				for seconds := -5; seconds <= 3605; seconds += 5 {
					fmt.Fprintf(&samples, `{"at":%q,"role":"runner-sql-proxy","pod":"runner-cal","container":"cloud-sql-proxy","usage_usec":%.0f,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1000,"inactive_file":0,"error":""}`+"\n",
						neighbourCPUTestWindow.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339Nano), float64(seconds+5)*16**c.share*1e6)
				}
				if err := os.WriteFile(strings.TrimSuffix(path, ".json")+"-cgroup.jsonl", []byte(samples.String()), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(neighbourCPUTestFake(true, 64))
			t.Cleanup(srv.Close)
			if err := neighbourCPUCommand([]string{"-neighbour", path, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL}, cloudsqlTestTokens); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(filepath.Dir(path), neighbourCPUFileName)
			f, _, err := readStepFile[neighbourCPUFile](out, "CPU file", "CPU file", false)
			if err != nil {
				t.Fatal(err)
			}
			if f.Void != c.wantVoid || f.Void && (f.Meets || f.Tier != nil || f.OwnWorkTier != nil) {
				t.Fatalf("void %t, meets %t, tier %+v; want void %t and no usable tier for a void run", f.Void, f.Meets, f.Tier, c.wantVoid)
			}
			if c.proxied && len(f.SQLProxies) != 1 {
				t.Fatalf("proxy readings = %+v, want the driver recorded even without a sample", f.SQLProxies)
			}
			if c.wantVoid {
				if len(f.VoidReasons) == 0 || !strings.Contains(f.VoidReasons[0], "void.sql_proxy.") {
					t.Fatalf("void reasons = %v, want the shared proxy judge's line", f.VoidReasons)
				}
				if _, err := readNeighbourTrial(out, neighbourProfile{Hour: f.Hour, Multiple: f.Multiple}); err == nil || !strings.Contains(err.Error(), "void") {
					t.Fatalf("void trial accepted: %v", err)
				}
			}
		})
	}
}
