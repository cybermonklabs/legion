package main

import (
	"testing"
	"time"
)

// TestNeighbourJSONComparesTheWindowsIncreaseWithTheTargets: over a 100 s window between two
// readings of pg_stat_statements, each group's achieved CPU is its database's execution less I/O
// time a second and its block accesses its shared blocks read (disk) and hit (buffer cache) a
// second, each beside its target; each script's achieved rate is its own rows' increase; a
// statement new in the window counts from zero and one evicted is left out; the shares are of
// every database of the instance, Dispatch's included; and a rise of the eviction count marks the
// file partial.
func TestNeighbourJSONComparesTheWindowsIncreaseWithTheTargets(t *testing.T) {
	at := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	cpuText, readText := neighbourStoredText[neighbourScriptCPU], neighbourStoredText[neighbourScriptRead]
	start := neighbourReadings{At: at, Dealloc: 3, Rows: []neighbourStatReading{
		{Database: "dispatch", QueryID: 1, Calls: 1000, ExecMs: 5000, IOMs: 1000, Query: "select 1"},
		{Database: "loadtest_neighbour_broker", QueryID: 10, Calls: 100, ExecMs: 200, Query: cpuText},
		{Database: "loadtest_neighbour_broker", QueryID: 14, Calls: 9, ExecMs: 9, Query: "select evicted"},
	}}
	end := neighbourReadings{At: at.Add(100 * time.Second), Dealloc: 4, Rows: []neighbourStatReading{
		// dispatch: 94,000 ms of execution and 54,000 of I/O in the window: 940 and 400 ms/s.
		{Database: "dispatch", QueryID: 1, Calls: 21000, ExecMs: 99000, IOMs: 55000, Query: "select 1"},
		// broker's CPU script: 4,000 calls, 8,000 ms, 4,000 blocks hit.
		{Database: "loadtest_neighbour_broker", QueryID: 10, Calls: 4100, ExecMs: 8200, BlocksHit: 4000, Query: cpuText},
		// broker's read script, new in the window: 2,000 calls, 1,500 ms with 500 of I/O, 30,000 hit and 10,000 read.
		{Database: "loadtest_neighbour_broker", QueryID: 11, Calls: 2000, ExecMs: 1500, IOMs: 500, BlocksHit: 30000, BlocksRead: 10000, Query: readText},
		// daemons' read script: 100 calls, 100 ms, 2,000 hit.
		{Database: "loadtest_neighbour_daemons", QueryID: 11, Calls: 100, ExecMs: 100, BlocksHit: 2000, Query: readText},
	}}
	profile := neighbourProfile{Day: "2026-12-21", Hour: 16, Multiple: 10, Excluded: []neighbourExcluded{{Name: "postgres", Reason: "system"}}}
	broker := neighbourGroup{Name: neighbourGroupBroker, Bytes: 12e9,
		Target:  neighbourCPUTarget{Hour: 16, CPUSecondsPerSecond: 0.1, TargetCPUSPerS: 1},
		Busiest: neighbourCPUTarget{Hour: 3, CPUSecondsPerSecond: 0.2, TargetCPUSPerS: 2},
		Blocks:  neighbourBlockTarget{TargetDiskPerS: 100, TargetBufferCachePerS: 300, TargetTotalPerS: 400, Tolerance: 0.25}}
	daemons := neighbourGroup{Name: neighbourGroupDaemons, Bytes: 8e9,
		Target: neighbourCPUTarget{Hour: 16, TargetCPUSPerS: 2},
		Blocks: neighbourBlockTarget{TargetBufferCachePerS: 1000, TargetTotalPerS: 1000, Tolerance: 0.25}}
	drives := []neighbourGroupDrive{
		{Group: broker, SeededBytes: 11e9, HotRows: 25e6, HotBytes: 4 << 30, Lookups: 500, Calibration: []neighbourCalibration{neighbourTestCPU, neighbourTestRead},
			Scripts: []neighbourDriven{
				{Group: neighbourGroupBroker, Script: neighbourScriptCPU, Text: neighbourScriptText[neighbourScriptCPU], RatePerS: 40, Fired: 4010, Done: 4000, Dropped: 10},
				{Group: neighbourGroupBroker, Script: neighbourScriptRead, Text: neighbourScriptText[neighbourScriptRead], RatePerS: 20, Fired: 2002, Done: 2000, Errors: 2, FirstError: "boom"},
			}},
		{Group: daemons, SeededBytes: 7e9},
	}

	f := neighbourCompare(profile, drives, start, end, true)

	if f.WindowS != 100 || !f.Partial || !f.IOTiming || f.Multiple != 10 || len(f.Excluded) != 1 {
		t.Errorf("window %g s, partial %t, io timing %t, multiple %g, excluded %v; want 100 s, partial, timed, 10, postgres", f.WindowS, f.Partial, f.IOTiming, f.Multiple, f.Excluded)
	}
	// The instance: dispatch's 940 ms/s of execution, broker's 95 ((8,000 + 1,500) / 100) and
	// daemons' 1; dispatch's 400 of statement time, broker's 90, daemons' 1.
	if !near(f.Instance.ExecMsPerSecond, 940+95+1) || !near(f.Instance.StatementMsPerSecond, 400+90+1) {
		t.Errorf("the instance holds %g ms/s of execution and %g of statement time, want 1,036 and 491", f.Instance.ExecMsPerSecond, f.Instance.StatementMsPerSecond)
	}
	if len(f.Groups) != 2 {
		t.Fatalf("%d groups, want broker and daemons", len(f.Groups))
	}
	b, d := f.Groups[0], f.Groups[1]
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"broker's achieved CPU", b.CPU.AchievedCPUSPerS, 0.09},
		{"broker's CPU over its target", b.CPU.OfTarget, 0.09},
		{"broker's CPU over its busiest hour's", b.CPU.OfBusiest, 0.045},
		{"broker's disk blocks/s", b.Blocks.AchievedDiskPerS, 100},
		{"broker's buffer cache blocks/s", b.Blocks.AchievedBufferCachePerS, 340},
		{"broker's blocks over the target", b.Blocks.OfTarget, 440.0 / 400},
		{"broker's share of the instance's statement time", b.InstanceStatementShare, 90.0 / 491},
		{"broker's calls/s", b.Achieved.CallsPerSecond, 60},
		{"daemons' achieved CPU", d.CPU.AchievedCPUSPerS, 0.001},
		{"daemons' blocks over the target", d.Blocks.OfTarget, 0.02},
	} {
		if !near(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if !b.Blocks.Within || d.Blocks.Within {
		t.Errorf("within: broker %t, daemons %t; want broker within 25%% of its block target and daemons not", b.Blocks.Within, d.Blocks.Within)
	}
	if b.TargetBytes != 12e9 || b.SeededBytes != 11e9 || len(b.Calibration) != 2 || b.TestDatabase != "loadtest_neighbour_broker" ||
		b.HotRows != 25e6 || b.HotBytes != 4<<30 || b.Lookups != 500 {
		t.Errorf("broker's run is %+v, want its sizes, its hot range of 25 million rows in 4 GiB, its 500 lookups, its calibrations and its test database", b)
	}
	cpu, read := b.Scripts[0], b.Scripts[1]
	if !cpu.Matched || !near(cpu.AchievedCallsPerS, 40) || !near(cpu.AchievedCPUMsPerS, 80) || !near(cpu.AchievedBlocksPerS, 40) || cpu.RatePerS != 40 || cpu.Dropped != 10 {
		t.Errorf("broker's CPU script run is %+v, want 40 calls, 80 CPU ms and 40 blocks a second at its rate of 40, 10 dropped", cpu)
	}
	if !read.Matched || !near(read.AchievedCallsPerS, 20) || !near(read.AchievedCPUMsPerS, 10) || !near(read.AchievedBlocksPerS, 400) || read.Errors != 2 || read.FirstError != "boom" {
		t.Errorf("broker's read script run is %+v, want 20 calls, 10 CPU ms and 400 blocks a second, its 2 errors kept", read)
	}
}
