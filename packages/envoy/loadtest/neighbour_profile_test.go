package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fixture's stored window, three hours around its replayed hour of 22:00.
var (
	storedTestStart = time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	storedTestHour  = storedTestStart.Add(time.Hour)
)

// storedTestMinutes is a series' value in each minute of the stored window, from 21:00.
type storedTestMinutes [180]float64

func everyMinute(v float64) storedTestMinutes {
	var out storedTestMinutes
	for i := range out {
		out[i] = v
	}
	return out
}

// with is m with the minutes of the replayed hour at index (0 for 22:00) set to v.
func (m storedTestMinutes) with(v float64, hourMinutes ...int) storedTestMinutes {
	for _, i := range hourMinutes {
		m[60+i] = v
	}
	return m
}

// storedTestFixture writes a stored directory as Cloud Monitoring's raw pages give it: each file
// one page, its series' points newest first; a CUMULATIVE series' points 38 s past each minute,
// counting from a start days before; a DELTA's over each minute; a GAUGE's at each minute's end.
type storedTestFixture struct {
	dir   string
	files map[string][]map[string]any
}

func newStoredTestFixture(t *testing.T) *storedTestFixture {
	t.Helper()
	dir := t.TempDir()
	fetch := fmt.Sprintf(`{"project_placeholder":"<project>","instance_placeholder":"<instance>","start":%q,"end":%q}`,
		storedTestStart.Format(time.RFC3339), storedTestStart.Add(3*time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, neighbourSeriesFetch), []byte(fetch), 0o600); err != nil {
		t.Fatal(err)
	}
	return &storedTestFixture{dir: dir, files: map[string][]map[string]any{}}
}

func (f *storedTestFixture) add(file, kind string, labels, resource map[string]string, values storedTestMinutes) {
	var points []map[string]any
	var cum float64
	cumStart := storedTestStart.Add(-96 * time.Hour)
	type pt struct {
		start, end time.Time
		v          float64
	}
	var pts []pt
	for i, v := range values {
		minute := storedTestStart.Add(time.Duration(i) * time.Minute)
		switch kind {
		case "DELTA":
			pts = append(pts, pt{minute.Add(time.Millisecond), minute.Add(time.Minute), v})
		case "GAUGE":
			pts = append(pts, pt{minute, minute, v})
		case "CUMULATIVE", "DISTRIBUTION":
			if i == 0 {
				pts = append(pts, pt{cumStart, minute.Add(-22 * time.Second), cum})
			}
			cum += v
			pts = append(pts, pt{cumStart, minute.Add(38 * time.Second), cum})
		}
	}
	for _, p := range slices.Backward(pts) {
		value := map[string]any{"int64Value": fmt.Sprintf("%d", int64(math.Round(p.v)))}
		if kind == "DISTRIBUTION" {
			value = map[string]any{"distributionValue": map[string]any{"count": fmt.Sprintf("%d", int64(math.Round(p.v))), "mean": 1}}
		}
		points = append(points, map[string]any{"interval": map[string]string{"startTime": p.start.Format(time.RFC3339Nano), "endTime": p.end.Format(time.RFC3339Nano)}, "value": value})
	}
	metricKind := kind
	if kind == "DISTRIBUTION" {
		metricKind = "CUMULATIVE"
	}
	f.files[file] = append(f.files[file], map[string]any{"metric": map[string]any{"labels": labels}, "resource": map[string]any{"labels": resource},
		"metricKind": metricKind, "points": points})
}

// insights adds a Query Insights series of database.
func (f *storedTestFixture) insights(file, db string, labels map[string]string, values storedTestMinutes) {
	kind := "CUMULATIVE"
	if strings.HasSuffix(file, "latencies") {
		kind = "DISTRIBUTION"
	}
	f.add(file, kind, labels, map[string]string{"database": db, "resource_id": "example-project:dispatch-example"}, values)
}

// write writes every file, one page each.
func (f *storedTestFixture) write(t *testing.T) string {
	t.Helper()
	for name, series := range f.files {
		b, err := json.Marshal(map[string]any{"timeSeries": series})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, name+".jsonl"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f.dir
}

// neighbourTestStatements are the fixture's statements: the broker's one, two of legion_infra's,
// legion_bet_v2's one and one of Dispatch's.
var neighbourTestStatements = map[string]string{
	"b1": "select r.id from requests r where r.enrollment_id = $1",
	"s1": "select c.role, c.state from claims c where c.project = $1 and c.issue = $2 order by c.token",
	"s2": "select token, issue, state from claims where project = $1 and issue <> $2",
	"v1": "select token from claims where token = $1",
	"d1": "select key from issues where key = $1",
}

// writeNeighbourTestSeries writes the fixture's stored day. In the replayed hour, the instance runs
// 600 CPU-s a minute (10 s/s), 1,200 in minute 7, and its databases' work (execution less I/O and
// lock time) a minute is: dispatch 4 s; broker 1 s (1.2 s less 0.2 of I/O); legion_infra 2 s;
// legion_bet_v2 2 s; and legion_linux_k8s 1 s, which holds no statement of its own. So of 10 s a
// minute broker holds 0.1 and the daemons 0.5: at ten times, CPU targets of 10 and 50 s/s, 20 and
// 100 in minute 7, and own work targets of 1/6 and 5/6 s/s. The hour from 21:00 runs at 900 CPU-s
// a minute, the busiest of the window. The broker's one statement measured 50 calls and 0.6 s a
// minute, of its 1 s of work. legion_infra's two measured 200 calls and 1 s, and 100 calls and
// 0.5 s, every minute but minute 4, in which they measured nothing, and minute 6, in which they
// measured 2 calls of 0.02 s and 1 of 0.01 s, under a tenth of their mean work a minute, while
// legion_infra ran its 2 s in each.
// legion_bet_v2's one measured 10 calls and 0.1 s, a twentieth of its work. ledger has no Query
// Insights series and its own series show 30 transactions a minute, 40 reads, 10 inserts and 5
// utility statements, and 400 tuples fetched. legion_infra writes 30 INSERT statements of 6 tuples
// together a minute (none in minute 9, which processed 2 tuples), 4 UPDATEs of 12 tuples and 2
// DELETEs of 5; legion_linux_k8s 5 INSERTs of 5 tuples and 2 UPDATEs of 8. dispatch_stg,
// legion_vlx and postgres show no load; blocks_read_count gives broker 600 from disk and 6,000
// from the buffer cache a minute, the daemons' databases 120 and 1,200 together.
func writeNeighbourTestSeries(t *testing.T, mutate func(f *storedTestFixture)) string {
	t.Helper()
	f := newStoredTestFixture(t)
	f.add(neighbourSeriesCPUUsage, "DELTA", map[string]string{}, map[string]string{"database_id": "example-project:dispatch-example"},
		everyMinute(600).with(1200, 7))
	for i := range 60 {
		f.files[neighbourSeriesCPUUsage][0]["points"].([]map[string]any)[179-i]["value"] = map[string]any{"doubleValue": 900.0}
	}
	exec := map[string]float64{"dispatch": 4e6, "broker": 1.2e6, "legion_infra": 2e6, "legion_bet_v2": 2e6, "legion_linux_k8s": 1e6, "postgres": 0}
	for _, db := range slices.Sorted(maps.Keys(exec)) {
		user := map[string]string{"user": db}
		f.insights(neighbourSeriesAggExec, db, user, everyMinute(exec[db]))
		f.insights(neighbourSeriesAggLock, db, map[string]string{"user": db, "lock_type": "lw"}, everyMinute(0))
		f.insights(neighbourSeriesAggCalls, db, user, everyMinute(exec[db]/1e4))
		f.insights(neighbourSeriesAggBlocks, db, map[string]string{"user": db, "access_type": "hit"}, everyMinute(exec[db]/100))
		io := 0.0
		if db == "broker" {
			io = 0.2e6
		}
		f.insights(neighbourSeriesAggIO, db, map[string]string{"user": db, "io_type": "read"}, everyMinute(io))
	}
	query := func(db, hash string, calls, exec storedTestMinutes) {
		labels := map[string]string{"user": db, "query_hash": hash, "querystring": neighbourTestStatements[hash]}
		f.insights(neighbourSeriesQueryCalls, db, labels, calls)
		f.insights(neighbourSeriesQueryExec, db, labels, exec)
		f.insights(neighbourSeriesQueryIO, db, labels, everyMinute(0))
		f.insights(neighbourSeriesQueryLock, db, labels, everyMinute(0))
		f.insights(neighbourSeriesQueryBlocks, db, labels, everyMinute(0))
	}
	query("broker", "b1", everyMinute(50), everyMinute(0.6e6))
	query("legion_infra", "s1", everyMinute(200).with(0, 4).with(2, 6), everyMinute(1e6).with(0, 4).with(0.02e6, 6))
	query("legion_infra", "s2", everyMinute(100).with(0, 4).with(1, 6), everyMinute(0.5e6).with(0, 4).with(0.01e6, 6))
	query("legion_bet_v2", "v1", everyMinute(10), everyMinute(0.1e6))
	query("dispatch", "d1", everyMinute(1000), everyMinute(3e6))
	dbSeries := func(file, db string, labels map[string]string, v storedTestMinutes) {
		l := map[string]string{"database": db}
		maps.Copy(l, labels)
		f.add(file, "DELTA", l, map[string]string{"database_id": "example-project:dispatch-example"}, v)
	}
	for db, tx := range map[string]float64{"dispatch": 500, "broker": 40, "legion_infra": 90, "legion_bet_v2": 30, "legion_linux_k8s": 20, "ledger": 30, "postgres": 0} {
		dbSeries(neighbourSeriesTransactions, db, map[string]string{"transaction_type": "commit"}, everyMinute(tx))
	}
	for op, n := range map[string]float64{"SELECT": 40, "INSERT": 10, "UPDATE": 0, "DELETE": 0, "UTILITY": 5} {
		dbSeries(neighbourSeriesStatements, "ledger", map[string]string{"operation_type": op}, everyMinute(n))
	}
	for _, db := range []string{"broker", "legion_infra", "legion_bet_v2", "legion_linux_k8s", "dispatch"} {
		dbSeries(neighbourSeriesStatements, db, map[string]string{"operation_type": "SELECT"}, everyMinute(10))
	}
	for op, n := range map[string]storedTestMinutes{"INSERT": everyMinute(30).with(0, 9), "UPDATE": everyMinute(4), "DELETE": everyMinute(2)} {
		dbSeries(neighbourSeriesStatements, "legion_infra", map[string]string{"operation_type": op}, n)
	}
	for op, n := range map[string]storedTestMinutes{"insert": everyMinute(6).with(2, 9), "update": everyMinute(12), "delete": everyMinute(5)} {
		dbSeries(neighbourSeriesTuplesProcessed, "legion_infra", map[string]string{"operation_type": op}, n)
	}
	for op, n := range map[string]float64{"INSERT": 5, "UPDATE": 2} {
		dbSeries(neighbourSeriesStatements, "legion_linux_k8s", map[string]string{"operation_type": op}, everyMinute(n))
	}
	for op, n := range map[string]float64{"insert": 5, "update": 8} {
		dbSeries(neighbourSeriesTuplesProcessed, "legion_linux_k8s", map[string]string{"operation_type": op}, everyMinute(n))
	}
	dbSeries(neighbourSeriesTuplesFetched, "ledger", nil, everyMinute(400))
	for db, b := range map[string][2]float64{"broker": {600, 6000}, "legion_infra": {100, 1000}, "legion_linux_k8s": {20, 200}, "dispatch": {5000, 50000}} {
		dbSeries(neighbourSeriesBlocksRead, db, map[string]string{"source": "disk"}, everyMinute(b[0]))
		dbSeries(neighbourSeriesBlocksRead, db, map[string]string{"source": "buffer_cache"}, everyMinute(b[1]))
	}
	f.add(neighbourSeriesDataBytes, "GAUGE", map[string]string{"data_type": "data"}, map[string]string{"database_id": "example-project:dispatch-example"}, everyMinute(10e9))
	if mutate != nil {
		mutate(f)
	}
	return f.write(t)
}

// neighbourTestSizesCSV is the measured sizes: legion_infra's and dispatch's relations.
const neighbourTestSizesCSV = `database,relation,kind,bytes
legion_infra,claims,table,4000000
legion_infra,claims_pkey,index,1000000
dispatch,issues,table,6000000000
dispatch,issues_pkey,index,2000000000
`

// neighbourTestSeedSizesCSV is a dry run's seed sizes, legion_linux_k8s's.
const neighbourTestSeedSizesCSV = `database,relation,kind,bytes
legion_linux_k8s,claims,table,100000
`

// neighbourTestTableWritesCSV is the controller's two reads of legion_infra's and
// legion_linux_k8s's pg_stat_user_tables an hour apart: between them legion_infra's claims took 300
// inserts, 200 updates and 30 deletes, its deliveries 100 inserts and 10 deletes, and unread none;
// legion_linux_k8s's processed_events took 50 inserts and 20 deletes, and its claims 40 updates.
const neighbourTestTableWritesCSV = `datname,schemaname,relname,read1_at,read2_at,d_ins,d_upd,d_del,d_hot_upd,d_writes,read1_ins,read1_upd,read1_del,read2_ins,read2_upd,read2_del
legion_infra,public,claims,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,300,200,30,150,530,100,50,0,400,250,30
legion_infra,public,pending_task_deliveries,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,100,0,10,0,110,10,0,0,110,0,10
legion_infra,public,unread,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,0,0,0,0,0,0,0,0,0,0,0
legion_linux_k8s,public,processed_events,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,50,0,20,0,70,1000,0,500,1050,0,520
legion_linux_k8s,public,claims,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,0,40,0,40,40,5,100,0,5,140,0
`

// neighbourTestDatabasesFlag is every database the fixture's controller listing names.
const neighbourTestDatabasesFlag = "broker,dispatch,dispatch_stg,ledger,legion_bet_v2,legion_infra,legion_linux_k8s,legion_vlx,postgres"

func neighbourTestFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runNeighbourTestProfile runs loadgen neighbour-profile on dir for -hour with extra flags and
// reads what it wrote.
func runNeighbourTestProfile(t *testing.T, dir string, hour time.Time, extra ...string) (neighbourProfile, string, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "profile.json")
	args := append([]string{"-series", dir, "-hour", hour.Format(time.RFC3339), "-sizes", neighbourTestFile(t, "sizes.csv", neighbourTestSizesCSV),
		"-sizes-read-at", time.Now().Add(-time.Hour).Format(time.RFC3339), "-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV),
		"-databases", neighbourTestDatabasesFlag, "-out", out}, extra...)
	err := runNeighbourProfile(args)
	p, _, readErr := readNeighbourProfile(out)
	if err == nil && readErr != nil {
		t.Fatalf("the profile: %v", readErr)
	}
	return p, out, err
}

func profileDatabase(t *testing.T, p neighbourProfile, name string) neighbourDatabase {
	t.Helper()
	for _, d := range p.Databases {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("the profile holds no database %s", name)
	return neighbourDatabase{}
}

func profileStatement(t *testing.T, d neighbourDatabase, hash string) neighbourStatement {
	t.Helper()
	for _, s := range d.Statements {
		if s.Hash == hash {
			return s
		}
	}
	t.Fatalf("%s holds no statement %s", d.Name, hash)
	return neighbourStatement{}
}

func profileWriteOp(t *testing.T, d neighbourDatabase, op string) neighbourWriteOp {
	t.Helper()
	if d.Writes != nil {
		for _, o := range d.Writes.Operations {
			if o.Operation == op {
				return o
			}
		}
	}
	t.Fatalf("%s holds no %s writes: %+v", d.Name, op, d.Writes)
	return neighbourWriteOp{}
}

func nearRel(a, b float64) bool { return math.Abs(a-b) <= 1e-6*max(1, math.Abs(b)) }

// TestTheNeighbourProfileScalesEachMixToItsDatabasesWork: each group's CPU target in each minute
// is its databases' share of the instance's work times the instance's CPU seconds, at ten times,
// with its databases' own work beside it; its block targets are its databases' blocks a second by
// source at ten times; each database takes its source by the stand-in rule, its own targets at
// ten times, the share of its work its own statements hold and its sizes with their source; and
// each mix runs at ten times its statements' base calls in each minute times the database's work
// over the base calls' work: in a minute the mix measured its mean work in, its measured calls and
// work; in one it measured under a tenth of that (a handful of cheap calls, or none), each
// statement's mean calls a minute and the mix's mean work, so a sparse minute is not scaled on its
// own handful of calls; a borrowed mix by its lender's statements against the borrower's own work,
// and a fitted database reads at its own SELECT statements.
func TestTheNeighbourProfileScalesEachMixToItsDatabasesWork(t *testing.T) {
	p, _, err := runNeighbourTestProfile(t, writeNeighbourTestSeries(t, nil), storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if !p.Hour.Equal(storedTestHour) || p.Multiple != 10 || len(p.Groups) != 2 {
		t.Fatalf("the profile is of %s at %g with %d groups, want 22:00 at 10 with two", p.Hour, p.Multiple, len(p.Groups))
	}
	broker, daemons := p.Groups[0], p.Groups[1]
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"broker's CPU target in minute 0", broker.CPUTarget[0], 10},
		{"broker's CPU target in minute 7", broker.CPUTarget[7], 20},
		{"the daemons' CPU target in minute 0", daemons.CPUTarget[0], 50},
		{"the daemons' CPU target in minute 7", daemons.CPUTarget[7], 100},
		{"broker's own work target", broker.OwnWorkTarget[0], 10.0 / 60},
		{"the daemons' own work target", daemons.OwnWorkTarget[7], 50.0 / 60},
		{"broker's disk target", broker.DiskTarget[0], 100},
		{"broker's buffer cache target", broker.BufferCacheTarget[0], 1000},
		{"the daemons' disk target", daemons.DiskTarget[0], 20},
		{"the daemons' busiest stored hour's target", daemons.Busiest.TargetCPUSPerS, 75},
	} {
		if !nearRel(c.got, c.want) {
			t.Errorf("%s is %g, want %g", c.what, c.got, c.want)
		}
	}
	if !daemons.Busiest.Hour.Equal(storedTestStart) {
		t.Errorf("the daemons' busiest stored hour is %s, want 21:00", daemons.Busiest.Hour)
	}
	sources := map[string]string{}
	for _, d := range p.Databases {
		sources[d.Name] = d.Source
	}
	want := map[string]string{"broker": "own", "dispatch_stg": "idle", "ledger": "fitted", "legion_infra": "own", "legion_bet_v2": "borrowed:legion_infra",
		"legion_linux_k8s": "borrowed:legion_infra", "legion_vlx": "idle"}
	if !maps.Equal(sources, want) {
		t.Errorf("the profile carries %v, want %v alone: dispatch and postgres are excluded", sources, want)
	}

	b := profileDatabase(t, p, "broker")
	if !nearRel(b.OwnMixWorkShare, 0.6) || !nearRel(b.Target.ExecMs[3], 12000) || !nearRel(b.Target.Calls[3], 1200) || !nearRel(b.Target.Disk[3], 6000) {
		t.Errorf("broker's own statements hold %g of its work and its target is %g ms, %g calls and %g disk blocks in minute 3; want 0.6, 12,000, 1,200 and 6,000",
			b.OwnMixWorkShare, b.Target.ExecMs[3], b.Target.Calls[3], b.Target.Disk[3])
	}
	if b.Mix == nil || !nearRel(b.Mix.Factor[3], 1/0.6) || !nearRel(profileStatement(t, b, "b1").Calls[3], 50*10/0.6) {
		t.Errorf("broker's factor in minute 3 is %+v, want its 1 s of work over its mix's 0.6, 1/0.6, so b1 runs 10 x 50 x 1/0.6 calls", b.Mix)
	}
	infra := profileDatabase(t, p, "legion_infra")
	// The mix's work over the hour is 87.03 s, a mean of 1.4505 s a minute, over a tenth of which
	// minute 6's 0.03 s does not reach; s1's mean calls a minute are 11,602 / 60 and s2's 5,801 / 60.
	const mixMean, s1Mean, s2Mean = 87.03e6 / 60, 11602.0 / 60, 5801.0 / 60
	if !nearRel(infra.OwnMixWorkShare, 87.03/120) || !slices.Equal(infra.Mix.SparseMinutes, []int{4, 6}) || !nearRel(infra.Mix.BaseWorkUs[6], mixMean) ||
		!nearRel(profileStatement(t, infra, "s1").BaseCalls[6], math.Round(s1Mean*1000)/1000) {
		t.Errorf("legion_infra's own statements hold %g of its work, its base calls the hour's mean in minutes %v, of work %g in minute 6; want 87.03 s over 120, minutes 4 and 6, and the mix's mean work",
			infra.OwnMixWorkShare, infra.Mix.SparseMinutes, infra.Mix.BaseWorkUs[6])
	}
	for _, c := range []struct {
		db, hash string
		minute   int
		want     float64
	}{
		{"legion_infra", "s1", 3, 200 * 10 * 2 / 1.5},
		{"legion_infra", "s2", 3, 100 * 10 * 2 / 1.5},
		{"legion_infra", "s1", 4, 10 * s1Mean * 2e6 / mixMean},
		{"legion_infra", "s1", 6, 10 * s1Mean * 2e6 / mixMean},
		{"legion_linux_k8s", "s1", 3, 200 * 10 * 1 / 1.5},
		{"legion_linux_k8s", "s2", 4, 10 * s2Mean * 1e6 / mixMean},
		{"legion_linux_k8s", "s2", 6, 10 * s2Mean * 1e6 / mixMean},
		{"legion_bet_v2", "s1", 3, 200 * 10 * 2 / 1.5},
	} {
		if got := profileStatement(t, profileDatabase(t, p, c.db), c.hash).Calls[c.minute]; math.Abs(got-c.want) > 1e-3 {
			t.Errorf("%s runs %s %g times in minute %d, want %g", c.db, c.hash, got, c.minute, c.want)
		}
	}
	ledger := profileDatabase(t, p, "ledger")
	if ledger.Fitted == nil || !nearRel(ledger.Fitted.Selects[0], 400) || !nearRel(ledger.Fitted.TuplesPerRead, 10) || ledger.Fitted.Unfitted["UTILITY"] != 300 {
		t.Errorf("ledger is fitted to %+v, want 400 reads a minute (its 40 SELECTs at ten times), 10 tuples a read, 300 utility statements unfitted", ledger.Fitted)
	}
	for db, src := range map[string]string{"legion_infra": neighbourSizeMeasured, "legion_linux_k8s": neighbourSizeSeed, "dispatch_stg": neighbourSizeEstimate, "broker": neighbourSizeNone} {
		if d := profileDatabase(t, p, db); d.SizeSource != src || (src != neighbourSizeMeasured && len(d.Gaps) == 0) {
			t.Errorf("%s's sizes are %s with gaps %v, want %s, named", db, d.SizeSource, d.Gaps, src)
		}
	}
	// 10 GB of data less the file's 8,005,000,000 bytes, spread 3:1 as dispatch's relations.
	stg := profileDatabase(t, p, "dispatch_stg")
	if len(stg.Relations) != 2 || stg.Relations[0].Bytes != 1496250000 || stg.Relations[1].Bytes != 498750000 {
		t.Errorf("dispatch_stg's estimate is %+v, want issues at 1,496,250,000 bytes and issues_pkey at 498,750,000", stg.Relations)
	}
	shares := map[string]float64{}
	for _, s := range p.Sources {
		shares[s.Source] = s.WorkShare
	}
	if !nearRel(shares["own"], 0.5) || !nearRel(shares["borrowed"], 0.5) || shares["fitted"] != 0 || shares["idle"] != 0 {
		t.Errorf("the sources' shares are %v, want own 3 of 6 s of work a minute and borrowed 3", shares)
	}
	if p.WritesWork.File != "" || p.WritesWork.Note == "" || infra.Mix.WritesWorkAtMultipleUs.sum() != 0 {
		t.Errorf("a profile without -writes-work holds writes' work %+v and W10 %v, want none, said", p.WritesWork, infra.Mix.WritesWorkAtMultipleUs)
	}
}

// TestANeighbourMixUnderATenthOfItsWorkTakesTheNextSource: a legion database whose own statements
// hold under a tenth of its work borrows legion_infra's mix, and the broker, whose schema no other
// database runs, is fitted; each records the share and why.
func TestANeighbourMixUnderATenthOfItsWorkTakesTheNextSource(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.files[neighbourSeriesQueryExec] = slices.DeleteFunc(f.files[neighbourSeriesQueryExec], func(s map[string]any) bool {
			return s["resource"].(map[string]any)["labels"].(map[string]string)["database"] == "broker"
		})
		f.insights(neighbourSeriesQueryExec, "broker", map[string]string{"user": "broker", "query_hash": "b1", "querystring": neighbourTestStatements["b1"]}, everyMinute(0.05e6))
	})
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, c := range []struct {
		db, source string
		share      float64
	}{{"legion_bet_v2", "borrowed:legion_infra", 0.05}, {"broker", "fitted", 0.05}, {"legion_infra", "own", 87.03 / 120}} {
		d := profileDatabase(t, p, c.db)
		if d.Source != c.source || !nearRel(d.OwnMixWorkShare, c.share) || d.SourceWhy == "" {
			t.Errorf("%s takes %s (%q) with its own statements holding %g of its work, want %s at %g, said why", c.db, d.Source, d.SourceWhy, d.OwnMixWorkShare, c.source, c.share)
		}
	}
	if d := profileDatabase(t, p, "broker"); len(d.Statements) != 0 || d.Fitted == nil || d.Mix != nil {
		t.Errorf("the fitted broker holds %d statements, fitted %+v and a factor %+v; want its fitted reads alone", len(d.Statements), d.Fitted, d.Mix)
	}
}

// TestTheNeighbourWritesAreTheSeriesTotalsDividedByEachTablesShare: each operation's statements and
// tuples in each minute are the database's own series at ten times, whatever -table-writes counts;
// each table takes its share of its own database's operation between the two reads, the file's
// databases told apart by datname; tuples in a minute with no statement are named; a database with
// writes and no reads is named; and a file whose reads are under an hour apart, whose table is in
// one read alone, whose counter fell, whose increase is not its reads', whose database was read at
// two times, or that names a database the profile does not carry, is refused by name.
func TestTheNeighbourWritesAreTheSeriesTotalsDividedByEachTablesShare(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-table-writes", neighbourTestFile(t, "writes.csv", neighbourTestTableWritesCSV))
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	infra := profileDatabase(t, p, "legion_infra")
	if infra.Writes == nil || infra.Writes.File == "" || infra.Writes.SecondRead.Sub(infra.Writes.FirstRead) < time.Hour || p.WritesRule == "" {
		t.Fatalf("legion_infra's writes are %+v under rule %q, want the file's two reads an hour apart", infra.Writes, p.WritesRule)
	}
	shares := func(op neighbourWriteOp) map[string]float64 {
		out := map[string]float64{}
		for _, s := range op.Tables {
			out[s.Table] = s.Share
		}
		return out
	}
	for _, c := range []struct {
		db, op             string
		statements, tuples float64
		shares             map[string]float64
	}{
		{"legion_infra", "INSERT", 300, 60, map[string]float64{"claims": 0.75, "pending_task_deliveries": 0.25}},
		{"legion_infra", "UPDATE", 40, 120, map[string]float64{"claims": 1}},
		{"legion_infra", "DELETE", 20, 50, map[string]float64{"claims": 0.75, "pending_task_deliveries": 0.25}},
		{"legion_linux_k8s", "INSERT", 50, 50, map[string]float64{"processed_events": 1}},
		{"legion_linux_k8s", "UPDATE", 20, 80, map[string]float64{"claims": 1}},
	} {
		op := profileWriteOp(t, profileDatabase(t, p, c.db), c.op)
		if !nearRel(op.Statements[3], c.statements) || !nearRel(op.Tuples[3], c.tuples) || !maps.Equal(shares(op), c.shares) {
			t.Errorf("%s's %s writes are %g statements and %g tuples in minute 3 over %v, want %g and %g over %v",
				c.db, c.op, op.Statements[3], op.Tuples[3], shares(op), c.statements, c.tuples, c.shares)
		}
	}
	if op := profileWriteOp(t, infra, "INSERT"); op.Statements[9] != 0 || op.Tuples[9] != 20 {
		t.Errorf("minute 9's measured inserts are %g statements of %g tuples, want 0 and 20", op.Statements[9], op.Tuples[9])
	}
	data, err := json.Marshal(profileWriteOp(t, infra, "INSERT"))
	if err != nil {
		t.Fatal(err)
	}
	var tupleOnly struct {
		SyntheticStatements neighbourMinutes `json:"synthetic_statements"`
		Tables              []struct {
			Table               string           `json:"table"`
			SyntheticStatements neighbourMinutes `json:"synthetic_statements"`
		} `json:"tables"`
	}
	if err := json.Unmarshal(data, &tupleOnly); err != nil {
		t.Fatal(err)
	}
	if tupleOnly.SyntheticStatements[9] != 2 {
		t.Errorf("minute 9 plans %g synthetic INSERT statements, want one per table receiving its 20 tuples", tupleOnly.SyntheticStatements[9])
	}
	for _, table := range tupleOnly.Tables {
		if table.SyntheticStatements[9] != 1 {
			t.Errorf("minute 9 plans %g synthetic INSERT statements for %s, want one", table.SyntheticStatements[9], table.Table)
		}
	}
	ledger := profileDatabase(t, p, "ledger")
	if op := profileWriteOp(t, ledger, "INSERT"); !nearRel(op.Statements[0], 100) || len(op.Tables) != 0 ||
		!slices.ContainsFunc(ledger.Gaps, func(g string) bool { return strings.Contains(g, "-table-writes holds no read of it") }) {
		t.Errorf("ledger's inserts are %+v with gaps %v, want 100 statements a minute on no table, the missing reads named", op, ledger.Gaps)
	}
	if d := profileDatabase(t, p, "broker"); d.Writes != nil {
		t.Errorf("broker, whose series show no write, holds writes %+v", d.Writes)
	}
	const k8sEvents = "legion_linux_k8s,public,processed_events,2026-12-22 10:00:00.5+00,2026-12-22 11:00:01.25+00,50,"
	for _, c := range []struct{ what, body, want string }{
		{"reads ten minutes apart", strings.ReplaceAll(neighbourTestTableWritesCSV, "11:00:01.25", "10:10:00"), "apart"},
		{"a table in one read", strings.Replace(neighbourTestTableWritesCSV, "unread,2026-12-22 10:00:00.5+00,", "unread,,", 1), "one read alone"},
		{"a counter that fell", strings.Replace(neighbourTestTableWritesCSV, "300,200,30,150,530,100,50,0,400,250,30", "300,-10,30,150,320,100,50,0,400,40,30", 1), "fell"},
		{"an increase that is not its reads'", strings.Replace(neighbourTestTableWritesCSV, k8sEvents, strings.TrimSuffix(k8sEvents, "50,")+"49,", 1), "not its second read less its first"},
		{"a database read at two times", strings.Replace(neighbourTestTableWritesCSV, "k8s,public,claims,2026-12-22 10:00:00.5+00", "k8s,public,claims,2026-12-22 10:00:07+00", 1), "its other tables"},
		{"another header", strings.Replace(neighbourTestTableWritesCSV, "datname", "database", 1), "header"},
		{"a database the profile does not carry", strings.Replace(neighbourTestTableWritesCSV, k8sEvents, "nobody"+strings.TrimPrefix(k8sEvents, "legion_linux_k8s"), 1), "nobody"},
	} {
		if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-table-writes", neighbourTestFile(t, "w.csv", c.body)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
}

// neighbourTestWritesRun writes the neighbour.json of a run of legion_infra's writes alone, or of
// the whole load, of the fixture's hour at multiple, in neighbour-cpu's fake window.
func neighbourTestWritesRun(t *testing.T, writesOnly bool, hour time.Time, multiple float64) string {
	t.Helper()
	run := neighbourFile{ProfileSHA256: "sha", Hour: hour, Multiple: multiple, WritesOnly: writesOnly, WindowStart: neighbourCPUTestWindow, WindowEnd: neighbourCPUTestWindow.Add(time.Hour),
		Groups:    []neighbourGroup{{Name: neighbourGroupDaemons, Databases: []string{"legion_infra"}}},
		Databases: []neighbourDatabaseRun{{Name: "legion_infra", TestDatabase: neighbourTestDatabase("legion_infra")}}}
	path := filepath.Join(t.TempDir(), neighbourFileName)
	if err := writeCompactJSON(path, run); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheWritesAloneWorkFeedsTheFactorAtItsMultiple: the work a run of the writes alone measured
// (neighbour-cpu of a -writes-only run, 2 s a minute of legion_infra's at ten times) is W10, posted
// per minute, and legion_infra's factor takes W10 over ten from its 2 s of work: (2 - 0.2) / 1.5;
// the work of a run of the whole load, or of another hour or multiple, is refused by name.
func TestTheWritesAloneWorkFeedsTheFactorAtItsMultiple(t *testing.T) {
	srv := httptest.NewServer(neighbourCPUTestFake(true, 32))
	t.Cleanup(srv.Close)
	cpu := func(neighbour string) string {
		t.Helper()
		out := filepath.Join(t.TempDir(), neighbourCPUFileName)
		if err := neighbourCPUCommand([]string{"-neighbour", neighbour, "-project", cloudsqlTestProject, "-instance", "example-scratch-calibration", "-api", srv.URL, "-out", out}, cloudsqlTestTokens); err != nil {
			t.Fatalf("neighbour-cpu: %v", err)
		}
		return out
	}
	writes := cpu(neighbourTestWritesRun(t, true, storedTestHour, 10))
	dir := writeNeighbourTestSeries(t, nil)
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-writes-work", writes)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	infra := profileDatabase(t, p, "legion_infra")
	if p.WritesWork.File != writes || p.WritesWork.SHA256 == "" || !nearRel(infra.Mix.WritesWorkAtMultipleUs[3], 2e6) || !nearRel(infra.Mix.Factor[3], 1.8/1.5) ||
		!nearRel(profileStatement(t, infra, "s1").Calls[3], 200*10*1.8/1.5) {
		t.Errorf("with the writes' run's work, legion_infra posts W10 %g and factor %g in minute 3 and s1 runs %g, from %+v; want 2e6, 1.8/1.5 and 2,400",
			infra.Mix.WritesWorkAtMultipleUs[3], infra.Mix.Factor[3], profileStatement(t, infra, "s1").Calls[3], p.WritesWork)
	}
	if k8s := profileDatabase(t, p, "legion_linux_k8s"); !nearRel(k8s.Mix.Factor[3], 1/1.5) {
		t.Errorf("legion_linux_k8s, of whose writes the run measured nothing, takes factor %g, want 1/1.5", k8s.Mix.Factor[3])
	}
	for _, c := range []struct{ what, file, want string }{
		{"a run of the whole load", cpu(neighbourTestWritesRun(t, false, storedTestHour, 10)), "writes alone"},
		{"a run of another hour", cpu(neighbourTestWritesRun(t, true, storedTestStart, 10)), "hour"},
		{"a run at another multiple", cpu(neighbourTestWritesRun(t, true, storedTestHour, 1)), "multiple"},
	} {
		if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-writes-work", c.file); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("-writes-work of %s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
}

// TestTheNeighbourProfileCheckRecomputesItFromTheSeries: a profile recomputed from the series of
// its hour at ten times, with its -table-writes and the W10 it posts, holds; one stored at one
// times, one of another hour of the stored window, one whose borrowed mix runs at its lender's
// own calls, one whose own statements run unscaled, one whose factor takes W10 out unscaled or not
// at all, one that scales a sparse minute on its own handful of calls or holds no sparse minute,
// one that leaves legion_bet_v2 on its own statement, and one whose writes or table shares differ
// each fail, naming what differs; and -writes-work is refused beside -check.
func TestTheNeighbourProfileCheckRecomputesItFromTheSeries(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	tableWrites := neighbourTestFile(t, "infra.csv", neighbourTestTableWritesCSV)
	w10 := filepath.Join(t.TempDir(), neighbourCPUFileName)
	if err := writeIndentedJSON(w10, neighbourCPUFile{ProfileSHA256: "sha", Hour: storedTestHour, Multiple: 10, WritesOnly: true,
		Databases: []neighbourCPUDatabase{{Name: "legion_infra", TestDatabase: neighbourTestDatabase("legion_infra"), WorkUs: everyNeighbourMinute(5e6)}}}); err != nil {
		t.Fatal(err)
	}
	_, path, err := runNeighbourTestProfile(t, dir, storedTestHour, "-table-writes", tableWrites, "-writes-work", w10)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	check := func(path string, extra ...string) error {
		return runNeighbourProfile(append([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", path,
			"-databases", neighbourTestDatabasesFlag, "-table-writes", tableWrites}, extra...))
	}
	if err := check(path); err != nil {
		t.Fatalf("the profile's own check: %v", err)
	}
	if err := check(path, "-writes-work", w10); err == nil || !strings.Contains(err.Error(), "-writes-work") {
		t.Errorf("a check given -writes-work answered %v, want it refused", err)
	}
	stored, _, err := readNeighbourProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if infra := profileDatabase(t, stored, "legion_infra"); !nearRel(infra.Mix.Factor[3], 1) {
		t.Fatalf("legion_infra's factor with W10 of 5 s a minute is %g in minute 3, want (2 - 0.5) / 1.5 = 1", infra.Mix.Factor[3])
	}
	rewrite := func(edit func(p *neighbourProfile)) string {
		var p neighbourProfile
		b, _ := json.Marshal(stored)
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		edit(&p)
		out := filepath.Join(t.TempDir(), "profile.json")
		if err := writeCompactJSON(out, p); err != nil {
			t.Fatal(err)
		}
		return out
	}
	database := func(p *neighbourProfile, name string) *neighbourDatabase {
		i := slices.IndexFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == name })
		return &p.Databases[i]
	}
	_, atOnce, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1", "-table-writes", tableWrites)
	if err != nil {
		t.Fatal(err)
	}
	_, earlier, err := runNeighbourTestProfile(t, dir, storedTestStart, "-table-writes", tableWrites)
	if err != nil {
		t.Fatal(err)
	}
	factor := func(w10Scale float64) func(p *neighbourProfile) {
		return func(p *neighbourProfile) {
			mix := database(p, "legion_infra").Mix
			mix.Factor[3] = max(0, mix.WorkUs[3]-w10Scale*mix.WritesWorkAtMultipleUs[3]) / mix.MixWorkUs[3]
		}
	}
	for _, c := range []struct {
		what string
		edit func(p *neighbourProfile)
		want string
	}{
		{"a borrowed mix at its lender's own calls", func(p *neighbourProfile) {
			for j := range database(p, "legion_linux_k8s").Statements {
				s := &database(p, "legion_linux_k8s").Statements[j]
				s.Calls = profileStatement(t, profileDatabase(t, stored, "legion_infra"), s.Hash).MeasuredCalls.scaled(10)
			}
		}, "legion_linux_k8s's statement s1's calls"},
		{"own statements unscaled", func(p *neighbourProfile) {
			for j := range database(p, "legion_infra").Statements {
				s := &database(p, "legion_infra").Statements[j]
				s.Calls = s.MeasuredCalls.scaled(10)
			}
		}, "legion_infra's statement s1's calls"},
		{"a factor taking W10 out at ten times", factor(1), "legion_infra's factor"},
		{"a factor leaving W10 in", factor(0), "legion_infra's factor"},
		{"a sparse minute on its own handful of calls", func(p *neighbourProfile) {
			s := &database(p, "legion_infra").Statements[slices.IndexFunc(database(p, "legion_infra").Statements, func(s neighbourStatement) bool { return s.Hash == "s1" })]
			s.BaseCalls[6] = 2
		}, "legion_infra's statement s1's base calls"},
		{"no sparse minutes", func(p *neighbourProfile) { database(p, "legion_infra").Mix.SparseMinutes = nil }, "legion_infra's base calls are the hour's mean"},
		{"legion_bet_v2 left on its own statement", func(p *neighbourProfile) { database(p, "legion_bet_v2").Source = neighbourSourceOwn }, "legion_bet_v2's source"},
		{"another share of its work in its own statements", func(p *neighbourProfile) { database(p, "legion_bet_v2").OwnMixWorkShare = 0.2 }, "legion_bet_v2's own statements hold"},
		{"inserts at one times", func(p *neighbourProfile) { database(p, "legion_infra").Writes.Operations[0].Statements[3] = 30 }, "legion_infra's INSERT statements"},
		{"a tuple-only minute with no synthetic statement", func(p *neighbourProfile) {
			database(p, "legion_infra").Writes.Operations[0].SyntheticStatements[9] = 0
		}, "synthetic statements"},
		{"a receiving table with no tuple-only synthetic statement", func(p *neighbourProfile) {
			database(p, "legion_infra").Writes.Operations[0].Tables[0].SyntheticStatements[9] = 0
		}, "synthetic statements"},
		{"tables shared evenly", func(p *neighbourProfile) {
			for i := range database(p, "legion_infra").Writes.Operations[0].Tables {
				database(p, "legion_infra").Writes.Operations[0].Tables[i].Share = 0.5
			}
		}, "legion_infra's claims share of INSERT"},
	} {
		if err := check(rewrite(c.edit)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("the check of %s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
	for _, c := range []struct{ what, path, want string }{
		{"a profile at one times", atOnce, "multiple 1"},
		{"a profile of 21:00", earlier, "not the replayed hour"},
	} {
		if err := check(c.path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("the check of %s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
}

// TestTheNeighbourProfileCheckRecomputesTheTier: the tier a neighbour-cpu.json posts holds against
// the check where the profile's target and the CPU its tier runs measured give it, and is refused,
// named, where it is one step dearer or of another profile.
func TestTheNeighbourProfileCheckRecomputesTheTier(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	p, path, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1")
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	_, sum, err := readNeighbourProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The target is 6 s/s, 12 in minute 7: 32 vCPUs hold it. The load measured 25 s/s on 32 vCPUs,
	// over their 65%, and on 48, within theirs, so the tier is 48.
	runs := []neighbourTierRun{{VCPUs: 32, WindowStart: neighbourCPUTestWindow, MeasuredCPU: everyNeighbourMinute(25)},
		{VCPUs: 48, WindowStart: neighbourCPUTestWindow.Add(2 * time.Hour), MeasuredCPU: everyNeighbourMinute(25)}}
	cpu, own := neighbourGroupsTotal(p.Groups)
	tierFile := func(sha string, edit func(t *neighbourTier)) string {
		tier, ownTier := neighbourTierOf(cpu, runs), neighbourTierOf(own, runs)
		if edit != nil {
			edit(&tier)
		}
		f := neighbourCPUFile{ProfileSHA256: sha, Tier: &tier, OwnWorkTier: &ownTier}
		out := filepath.Join(t.TempDir(), neighbourCPUFileName)
		if err := writeIndentedJSON(out, f); err != nil {
			t.Fatal(err)
		}
		return out
	}
	check := func(tier string) error {
		return runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-multiple", "1", "-check", path,
			"-databases", neighbourTestDatabasesFlag, "-tier", tier})
	}
	if tier := neighbourTierOf(cpu, runs); tier.VCPUs != 48 || tier.TargetVCPUs != 32 {
		t.Fatalf("the fixture's tier is %+v, want 48 vCPUs from a target 32 hold", tier)
	}
	if err := check(tierFile(sum, nil)); err != nil {
		t.Errorf("the check of the tier the runs give: %v", err)
	}
	dearer := tierFile(sum, func(t *neighbourTier) {
		t.Tier, t.VCPUs, t.MemoryMiB = "db-custom-64-425984", 64, 425984
	})
	if err := check(dearer); err == nil || !strings.Contains(err.Error(), "db-custom-64-425984") || !strings.Contains(err.Error(), "db-custom-48-319488") {
		t.Errorf("the check of a tier one step dearer answered %v, want it refused naming both tiers", err)
	}
	if err := check(tierFile("another", nil)); err == nil || !strings.Contains(err.Error(), "another") {
		t.Errorf("the check of another profile's tier answered %v, want it refused", err)
	}
}

func everyNeighbourMinute(v float64) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = v
	}
	return out
}

// TestTheNeighboursTierIsTheCheapestThatHoldsThenOneStepAtATime: the tier is the cheapest of 32, 48,
// 64 and 96 vCPUs whose 65% holds the target's p95 and 85% its highest minute; where no run of the
// load alone measured that tier it names the run to make; a run that misses there moves it one
// step, to the next tier and no further while that one holds; a run on a cheaper tier than the
// target's counts for nothing; and a target past 96 vCPUs, or a load that misses on every tier,
// names no tier.
func TestTheNeighboursTierIsTheCheapestThatHoldsThenOneStepAtATime(t *testing.T) {
	target := everyNeighbourMinute(25)
	for m := range 3 {
		target[m] = 39
	}
	run := func(vcpus int, p95, peak float64, at int) neighbourTierRun {
		measured := everyNeighbourMinute(p95)
		measured[0] = peak
		return neighbourTierRun{VCPUs: vcpus, WindowStart: neighbourCPUTestWindow.Add(time.Duration(at) * time.Hour), MeasuredCPU: measured}
	}
	for _, c := range []struct {
		what      string
		target    neighbourMinutes
		runs      []neighbourTierRun
		tier      string
		vcpus     int
		memoryMiB int
		next      int
	}{
		{"no run yet", target, nil, "", 0, 0, 48},
		{"a run that holds on the target's tier", target, []neighbourTierRun{run(48, 30, 40, 0)}, "db-custom-48-319488", 48, 319488, 0},
		{"a run that misses there", target, []neighbourTierRun{run(48, 33, 40, 0)}, "", 0, 0, 64},
		{"a miss, then a run that holds on the next tier", target, []neighbourTierRun{run(48, 33, 40, 0), run(64, 33, 45, 1)}, "db-custom-64-425984", 64, 425984, 0},
		{"a miss and a run that holds on two tiers on", target, []neighbourTierRun{run(48, 33, 40, 0), run(96, 33, 45, 1)}, "", 0, 0, 64},
		{"a run on a cheaper tier than the target's", target, []neighbourTierRun{run(32, 10, 12, 0)}, "", 0, 0, 48},
		{"a later run on one tier over an earlier", target, []neighbourTierRun{run(48, 30, 40, 1), run(48, 33, 40, 0)}, "db-custom-48-319488", 48, 319488, 0},
		{"misses on every tier", target, []neighbourTierRun{run(48, 33, 40, 0), run(64, 45, 50, 1), run(96, 70, 90, 2)}, "", 0, 0, 0},
		{"a target past 96 vCPUs", everyNeighbourMinute(70), nil, "", 0, 0, 0},
	} {
		got := neighbourTierOf(c.target, c.runs)
		if got.Tier != c.tier || got.VCPUs != c.vcpus || got.MemoryMiB != c.memoryMiB || got.NextRunVCPUs != c.next || got.Why == "" {
			t.Errorf("%s: tier %q of %d vCPUs and %d MiB, next run on %d (%s); want %q, %d, %d and %d", c.what, got.Tier, got.VCPUs, got.MemoryMiB, got.NextRunVCPUs, got.Why,
				c.tier, c.vcpus, c.memoryMiB, c.next)
		}
	}
}

// TestTheNeighbourProfileRefusesSeriesThatDoNotCoverTheHour: an hour outside the stored window, a
// minute the instance's CPU lacks, and a sizes file it cannot take are each refused by name, and
// none writes a profile.
func TestTheNeighbourProfileRefusesSeriesThatDoNotCoverTheHour(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestStart.Add(3*time.Hour)); err == nil || !strings.Contains(err.Error(), "does not hold the hour") {
		t.Errorf("an hour past the stored window answered %v, want it refused", err)
	}
	gap := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		points := f.files[neighbourSeriesCPUUsage][0]["points"].([]map[string]any)
		f.files[neighbourSeriesCPUUsage][0]["points"] = append(slices.Clone(points[:110]), points[111:]...)
	})
	if _, _, err := runNeighbourTestProfile(t, gap, storedTestHour); err == nil || !strings.Contains(err.Error(), neighbourSeriesCPUUsage) || !strings.Contains(err.Error(), "[9]") {
		t.Errorf("a CPU series lacking minute 9 answered %v, want it refused naming the minute", err)
	}
	for _, tc := range []struct{ what, body, want string }{
		{"another header", "db,rel,kind,bytes\nbroker,a,table,1\n", "header"},
		{"a kind neither table nor index", "database,relation,kind,bytes\nbroker,a,view,1\n", "neither table nor index"},
		{"a relation twice", "database,relation,kind,bytes\nbroker,a,table,1\nbroker,a,index,2\n", "twice"},
		{"bytes that are not a number", "database,relation,kind,bytes\nbroker,a,table,1 GB\n", "not a count of bytes"},
	} {
		if _, err := readNeighbourSizes(neighbourTestFile(t, "sizes.csv", tc.body), time.Now(), time.Now()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", tc.what, err, tc.want)
		}
	}
	if _, err := readNeighbourSizes(neighbourTestFile(t, "sizes.csv", neighbourTestSizesCSV), time.Now().Add(-8*24*time.Hour), time.Now()); err == nil || !strings.Contains(err.Error(), "more than 7 days") {
		t.Errorf("a read 8 days old answered %v, want it refused", err)
	}
}
