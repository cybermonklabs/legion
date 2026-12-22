package main

import (
	"context"
	"io"
	"log"
	"math"
	mrand "math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// neighbourTestCPU and neighbourTestRead are calibrations: the CPU script at 2 ms and 1 block a
// call, the read script at 0.5 ms and 20 blocks (4 from disk, 16 from the buffer cache).
var (
	neighbourTestCPU  = neighbourCalibration{Script: neighbourScriptCPU, Calls: 100, CPUMsPerCall: 2, BufferCachePerCall: 1}
	neighbourTestRead = neighbourCalibration{Script: neighbourScriptRead, Calls: 100, CPUMsPerCall: 0.5, DiskPerCall: 4, BufferCachePerCall: 16}
)

// TestTheNeighbourRatesMeetBothTargets: at 1,000 calls a second of the CPU script and 500 of the
// read script the calibrations take 2.25 CPU-s/s and 11,000 blocks a second, so those targets
// solve to those rates; targets no pair of rates of 0 or more meets, and scripts that take CPU and
// blocks in one proportion, are refused, naming why.
func TestTheNeighbourRatesMeetBothTargets(t *testing.T) {
	rates, err := solveNeighbourRates(neighbourTestCPU, neighbourTestRead, 2.25, 11000)
	if err != nil {
		t.Fatalf("solve: %v", err)
	}
	if !near(rates[neighbourScriptCPU], 1000) || !near(rates[neighbourScriptRead], 500) {
		t.Errorf("rates %v, want 1,000 and 500 a second", rates)
	}
	for _, tc := range []struct {
		what       string
		cpu, read  neighbourCalibration
		cpuT, blkT float64
		want       string
	}{
		{"a CPU target below the read script's CPU at the block target", neighbourTestCPU, neighbourTestRead, 0.1, 11000, "read script alone"},
		{"a block target below the CPU script's blocks at the CPU target", neighbourTestCPU, neighbourTestRead, 2.25, 100, "CPU script alone"},
		{"scripts in one proportion", neighbourTestCPU, neighbourCalibration{CPUMsPerCall: 4, BufferCachePerCall: 2}, 2.25, 11000, "one proportion"},
	} {
		if _, err := solveNeighbourRates(tc.cpu, tc.read, tc.cpuT, tc.blkT); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", tc.what, err, tc.want)
		}
	}
}

// TestTheNeighbourRatesMeetProductionsTargets: production's neighbour targets on 2026-12-21's hour
// 16 at ten times (broker 1.125 CPU-s/s and 376,129 blocks a second, daemons 11.08 and 1,730,071)
// solve to rates of 0 or more with the scripts' costs as a calibration on PostgreSQL 18.7 measured
// them: the CPU script at 4 ms and no block a call, the read script's 500 lookups at 2.7 ms and
// 2,000 blocks, 1.35 µs a block. The broker allows at most 2.99 µs of CPU a block (1.125 /
// 376,129), so a read script at 3.1 µs a block is refused there and still solves for the daemons
// (6.40 µs).
func TestTheNeighbourRatesMeetProductionsTargets(t *testing.T) {
	cpu := neighbourCalibration{Script: neighbourScriptCPU, Calls: 100, CPUMsPerCall: 4}
	read := neighbourCalibration{Script: neighbourScriptRead, Calls: 100, CPUMsPerCall: 2.7, DiskPerCall: 10, BufferCachePerCall: 1990}
	for _, tc := range []struct {
		group             string
		cpuTarget, blocks float64
		wantCPU, wantRead float64
	}{
		{neighbourGroupBroker, 1.125, 376129, 154.3065, 188.0645},
		{neighbourGroupDaemons, 11.08, 1730071, 2186.1010, 865.0355},
	} {
		rates, err := solveNeighbourRates(cpu, read, tc.cpuTarget, tc.blocks)
		if err != nil {
			t.Errorf("%s: %v", tc.group, err)
			continue
		}
		if math.Abs(rates[neighbourScriptCPU]-tc.wantCPU) > 1e-3 || math.Abs(rates[neighbourScriptRead]-tc.wantRead) > 1e-3 {
			t.Errorf("%s solves to %v, want %.4f calls a second of the CPU script and %.4f of the read script", tc.group, rates, tc.wantCPU, tc.wantRead)
		}
	}
	costly := read
	costly.CPUMsPerCall = 6.2
	if _, err := solveNeighbourRates(cpu, costly, 1.125, 376129); err == nil || !strings.Contains(err.Error(), "read script alone") {
		t.Errorf("the broker's targets with a read script at 3.1 µs a block answered %v, want a refusal", err)
	}
	if _, err := solveNeighbourRates(cpu, costly, 11.08, 1730071); err != nil {
		t.Errorf("the daemons' targets with a read script at 3.1 µs a block answered %v, want rates", err)
	}
}

// neighbourStoredText is each script's text as pg_stat_statements stores it, read from PostgreSQL
// 18.7 after loadgen neighbour-drive sent it: every constant is a parameter numbered after the
// script's own.
var neighbourStoredText = map[string]string{
	neighbourScriptCPU:  "select count(*) from generate_series($2, $3) as g where (g * $4 + $1::int8) % $5 < $6",
	neighbourScriptRead: "select sum(abalance) from neighbour_accounts where aid = any (array(select $4 + ($1::int8 + g * $5) % $2::int8 from generate_series($6, $3::int8) as g))",
}

// TestTheNeighbourScriptsAreFoundInPgStatStatementsStoredText: each script's row is found by the
// text pg_stat_statements stores for it, and the seed's insert, beside it in the same database, is
// neither script.
func TestTheNeighbourScriptsAreFoundInPgStatStatementsStoredText(t *testing.T) {
	const database = "loadtest_neighbour_broker"
	delta := []neighbourStatReading{
		{Database: database, QueryID: 1, Calls: 7, Query: neighbourStoredText[neighbourScriptCPU]},
		{Database: database, QueryID: 2, Calls: 11, Query: neighbourStoredText[neighbourScriptRead]},
		{Database: database, QueryID: 3, Calls: 13, Query: "insert into neighbour_accounts (aid, bid, abalance, filler)\n\t\t\tselect g, (g - $3) / $4 + $5, $6, $7 from generate_series($1::int8, $2::int8) as g"},
	}
	for script, want := range map[string]int64{neighbourScriptCPU: 7, neighbourScriptRead: 11} {
		if got, found := neighbourStatementDelta(delta, database, neighbourScriptText[script]); !found || got.Calls != want {
			t.Errorf("the %s script found %t with %d calls, want its %d", script, found, got.Calls, want)
		}
	}
}

// TestTheNeighbourCalibrationIsEachCallsShareOfItsWindow: a calibration is the script's increase in
// pg_stat_statements between its two readings, per call: execution less I/O time, and shared blocks
// read and hit; a calibration that counted no call is refused.
func TestTheNeighbourCalibrationIsEachCallsShareOfItsWindow(t *testing.T) {
	at := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	text := neighbourStoredText[neighbourScriptCPU]
	start := neighbourReadings{At: at, Rows: []neighbourStatReading{{Database: "loadtest_neighbour_broker", QueryID: 1, Calls: 10, ExecMs: 100, Query: text}}}
	end := neighbourReadings{At: at.Add(15 * time.Second), Rows: []neighbourStatReading{
		{Database: "loadtest_neighbour_broker", QueryID: 1, Calls: 1010, ExecMs: 2100, IOMs: 100, BlocksHit: 1000, BlocksRead: 500, Query: text},
		{Database: "loadtest_neighbour_daemons", QueryID: 1, Calls: 99, ExecMs: 99, Query: text},
	}}
	c, err := neighbourCalibrationOf(neighbourScriptCPU, "loadtest_neighbour_broker", start, end, 4)
	if err != nil {
		t.Fatalf("calibration: %v", err)
	}
	if c.Calls != 1000 || !near(c.CPUMsPerCall, 1.9) || !near(c.BufferCachePerCall, 1) || !near(c.DiskPerCall, 0.5) || c.Seconds != 15 || c.Conns != 4 {
		t.Errorf("the calibration is %+v, want 1,000 calls at 1.9 ms, 1 block from the buffer cache and 0.5 from disk a call, over 15 s", c)
	}
	if _, err := neighbourCalibrationOf(neighbourScriptRead, "loadtest_neighbour_broker", start, end, 4); err == nil || !strings.Contains(err.Error(), "no call") {
		t.Errorf("a calibration of a script that ran no call answered %v, want a refusal", err)
	}
}

// neighbourNoReadings stands in for pg_stat_statements, which the test server does not load: each
// read is an empty reading at the moment it is taken.
func neighbourNoReadings(context.Context, *pgx.Conn) (neighbourReadings, error) {
	return neighbourReadings{At: time.Now()}, nil
}

// neighbourFixedCalibration stands in for the calibration, which pg_stat_statements' readings make.
func neighbourFixedCalibration(_ context.Context, _ neighbourDriveOptions, _ *pgx.Conn, _ *pgxpool.Pool, _ *neighbourGroupSetup, script string) (neighbourCalibration, error) {
	if script == neighbourScriptCPU {
		return neighbourTestCPU, nil
	}
	return neighbourTestRead, nil
}

// neighbourTestDriveOptions drives group, seeded on admin, with the given targets.
func neighbourTestDriveOptions(admin string, group neighbourGroup, cpuTarget, blocksTarget float64, duration time.Duration, conns int32, inFlight int64) neighbourDriveOptions {
	group.Target.TargetCPUSPerS, group.Blocks.TargetTotalPerS = cpuTarget, blocksTarget
	return neighbourDriveOptions{dsn: admin, duration: duration, conns: conns, inFlight: inFlight, seed: 7, calibrationConns: 1,
		lookups: 500, hotBytes: 4 << 30,
		profile:  neighbourProfile{Multiple: 10, Groups: []neighbourGroup{group}},
		logger:   log.New(io.Discard, "", 0),
		readings: neighbourNoReadings, calibrate: neighbourFixedCalibration}
}

// scriptRun is the run of script in f's one group.
func scriptRun(t *testing.T, f neighbourFile, script string) neighbourScriptRun {
	t.Helper()
	for _, s := range f.Groups[0].Scripts {
		if s.Script == script {
			return s
		}
	}
	t.Fatalf("the file holds no run of the %s script: %+v", script, f.Groups[0].Scripts)
	return neighbourScriptRun{}
}

// TestTheNeighbourDriverHoldsEachScriptToItsSolvedRate: on a seeded test database, targets of 0.09
// CPU-s/s and 440 blocks a second solve, by the calibrations, to 40 calls a second of the CPU script
// and 20 of the read script, and the driver sends each at its rate, open loop, every call returning.
func TestTheNeighbourDriverHoldsEachScriptToItsSolvedRate(t *testing.T) {
	seeded, admin, group := seedNeighbourTestGroup(t, 1)
	f, err := driveNeighbours(context.Background(), neighbourTestDriveOptions(admin, group, 0.09, 440, 3*time.Second, 4, 64))
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	if len(f.Groups) != 1 || len(f.Groups[0].Calibration) != 2 || f.Groups[0].SeededBytes < seeded.TableBytes {
		t.Fatalf("the file's groups are %+v, want the one group with both calibrations and its database's size", f.Groups)
	}
	for _, c := range []struct {
		script string
		rate   float64
	}{{neighbourScriptCPU, 40}, {neighbourScriptRead, 20}} {
		s := scriptRun(t, f, c.script)
		want := c.rate * 3
		if !near(s.RatePerS, c.rate) || float64(s.Fired) < 0.6*want || float64(s.Fired) > 1.4*want {
			t.Errorf("the %s script ran at %g a second and fired %d times in 3 s, want %g a second, %g give or take 40%%", c.script, s.RatePerS, s.Fired, c.rate, want)
		}
		if s.Errors != 0 || s.Fired != s.Done+s.Dropped {
			t.Errorf("the %s script fired %d, %d returned, %d failed (%s), %d dropped; want every call returned", c.script, s.Fired, s.Done, s.Errors, s.FirstError, s.Dropped)
		}
	}
}

// TestTheNeighbourDriverDropsAndCountsWhatItsInFlightBoundRefuses: at 2,000 calls a second of the
// CPU script on one connection with one call in flight, the schedule keeps firing and every arrival
// past the bound is dropped and counted, never sent late.
func TestTheNeighbourDriverDropsAndCountsWhatItsInFlightBoundRefuses(t *testing.T) {
	_, admin, group := seedNeighbourTestGroup(t, 1)
	f, err := driveNeighbours(context.Background(), neighbourTestDriveOptions(admin, group, 4.005, 2200, time.Second, 1, 1))
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	s := scriptRun(t, f, neighbourScriptCPU)
	if s.Dropped == 0 || s.Fired < 1500 || s.Fired != s.Done+s.Errors+s.Dropped {
		t.Errorf("fired %d, %d returned, %d dropped, %d failed; want about 2,000 fired and those past the bound dropped", s.Fired, s.Done, s.Dropped, s.Errors)
	}
}

// TestTheNeighbourDriverStopsWhenItsContextEnds: the command's SIGTERM ends the drive's context
// (signal.NotifyContext); the schedule then stops at once, the calls in flight return, and the
// window ends where it stopped, with neighbour.json still written of it.
func TestTheNeighbourDriverStopsWhenItsContextEnds(t *testing.T) {
	_, admin, group := seedNeighbourTestGroup(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(time.Second, cancel)
	began := time.Now()
	f, err := driveNeighbours(ctx, neighbourTestDriveOptions(admin, group, 0.09, 440, time.Minute, 4, 64))
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	if took := time.Since(began); took > 15*time.Second || f.WindowS > 15 {
		t.Errorf("the drive took %s and its window %g s after its context ended at 1 s of a minute", took, f.WindowS)
	}
	if s := scriptRun(t, f, neighbourScriptCPU); s.Fired == 0 || s.Fired > 200 {
		t.Errorf("the CPU script fired %d times, want about 40, the second it ran", s.Fired)
	}
}

// TestTheNeighbourDriverRefusesTargetsNoRatesMeet: a group whose targets no pair of rates meets is
// refused before the schedule starts, naming its database and why.
func TestTheNeighbourDriverRefusesTargetsNoRatesMeet(t *testing.T) {
	_, admin, group := seedNeighbourTestGroup(t, 1)
	_, err := driveNeighbours(context.Background(), neighbourTestDriveOptions(admin, group, 0.1, 11000, time.Minute, 4, 64))
	if err == nil || !strings.Contains(err.Error(), neighbourTestDatabase(group.Name)) || !strings.Contains(err.Error(), "read script alone") {
		t.Errorf("targets no rates meet answered %v, want a refusal naming the database and why", err)
	}
}

// TestTheNeighbourHotRangeIsTheTablesFirstRowsInItsBytes: the hot range is as many of the table's
// first rows as its share of the table's and index's bytes, and the whole table where that is
// smaller than the hot range.
func TestTheNeighbourHotRangeIsTheTablesFirstRowsInItsBytes(t *testing.T) {
	for _, tc := range []struct {
		rows, relationBytes, hotBytes, want int64
	}{
		{1_000_000, 160 << 20, 16 << 20, 100_000},
		{1_000_000, 160 << 20, 4 << 30, 1_000_000},
		{1_000_000, 160 << 20, 160 << 20, 1_000_000},
	} {
		if got := neighbourHotRows(tc.rows, tc.relationBytes, tc.hotBytes); got != tc.want {
			t.Errorf("%d rows in %d bytes with a hot range of %d bytes give %d hot rows, want %d", tc.rows, tc.relationBytes, tc.hotBytes, got, tc.want)
		}
	}
}

// TestTheNeighbourReadScriptLooksUpItsKeysInTheHotRangeAlone: on a seeded test database whose hot
// range is a tenth of its table, each row in the hot range holding a balance of 1 and each row past
// it 1,000,000, every call of the read script sums to its lookups: each key it looks up is a distinct
// row of the hot range, and none lies past it.
func TestTheNeighbourReadScriptLooksUpItsKeysInTheHotRangeAlone(t *testing.T) {
	_, admin, group := seedNeighbourTestGroup(t, 1)
	ctx := context.Background()
	opt := neighbourTestDriveOptions(admin, group, 0, 0, time.Second, 2, 8)
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(group.Name))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, "select pg_total_relation_size('neighbour_accounts') / 10").Scan(&opt.hotBytes); err != nil {
		t.Fatal(err)
	}
	opt.lookups = 500
	setup, err := openNeighbourGroup(ctx, opt, group)
	if err != nil {
		t.Fatalf("open the group: %v", err)
	}
	defer setup.pool.Close()
	if lo, hi := setup.rows/10-1, setup.rows/10+1; setup.hotRows < lo || setup.hotRows > hi {
		t.Fatalf("%d hot rows of %d, want a tenth", setup.hotRows, setup.rows)
	}
	if _, err := conn.Exec(ctx, "update neighbour_accounts set abalance = case when aid <= $1 then 1 else 1000000 end", setup.hotRows); err != nil {
		t.Fatal(err)
	}
	r := mrand.New(mrand.NewPCG(7, 1))
	for range 20 {
		params := neighbourParams(neighbourScriptRead, setup, opt.lookups, r)
		var sum int64
		if err := conn.QueryRow(ctx, neighbourScriptText[neighbourScriptRead], params...).Scan(&sum); err != nil {
			t.Fatalf("the read script with %v: %v", params, err)
		}
		if sum != opt.lookups {
			t.Errorf("the read script with %v summed %d, want its %d lookups, each a distinct row of the %d hot rows", params, sum, opt.lookups, setup.hotRows)
		}
	}
}
