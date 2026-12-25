package main

import (
	"crypto/sha256"
	"encoding/hex"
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

var (
	storedTestStart = time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	storedTestHour  = storedTestStart.Add(time.Hour)
)

type storedTestMinutes [180]float64

func everyMinute(v float64) storedTestMinutes {
	var out storedTestMinutes
	for i := range out {
		out[i] = v
	}
	return out
}

func (m storedTestMinutes) with(v float64, hourMinutes ...int) storedTestMinutes {
	for _, i := range hourMinutes {
		m[60+i] = v
	}
	return m
}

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

func (f *storedTestFixture) insights(file, db string, labels map[string]string, values storedTestMinutes) {
	kind := "CUMULATIVE"
	if strings.HasSuffix(file, "latencies") {
		kind = "DISTRIBUTION"
	}
	f.add(file, kind, labels, map[string]string{"database": db, "resource_id": "example-project:dispatch-example"}, values)
}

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

var neighbourTestStatements = map[string]string{
	"b1": "select r.id from requests r where r.enrollment_id = $1",
	"s1": "select c.role, c.state from claims c where c.project = $1 and c.issue = $2 order by c.token",
	"s2": "select token, issue, state from claims where project = $1 and issue <> $2",
	"v1": "select token from claims where token = $1",
	"d1": "select key from issues where key = $1",
}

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
	dbSeries := f.database
	for db, tx := range map[string]float64{"dispatch": 500, "broker": 40, "legion_infra": 90, "legion_bet_v2": 30, "legion_linux_k8s": 20, "ledger": 30, "postgres": 0} {
		dbSeries(neighbourSeriesTransactions, db, map[string]string{"transaction_type": "commit"}, everyMinute(tx))
	}
	for _, db := range []string{"postgres", "ledger"} {
		dbSeries(neighbourSeriesStatements, db, map[string]string{"operation_type": "SELECT"}, everyMinute(1))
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
	if mutate != nil {
		mutate(f)
	}
	return f.write(t)
}

func (f *storedTestFixture) database(file, db string, labels map[string]string, v storedTestMinutes) {
	l := map[string]string{"database": db}
	maps.Copy(l, labels)
	f.add(file, "DELTA", l, map[string]string{"database_id": "example-project:dispatch-example"}, v)
}

const neighbourTestSeedSizesCSV = `database,relation,kind,bytes
legion_bet_v2,claims,table,100000
`

func neighbourTestSnapshots(t *testing.T, edit func(older, newer *catalogSnapshot)) (string, time.Time, time.Time) {
	t.Helper()
	newerAt := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	olderAt := newerAt.Add(-time.Hour)
	withIndex := func(d catalogSnapshotDatabase, table, index string, bytes int64) catalogSnapshotDatabase {
		d.Indexes = append(d.Indexes, catalogSnapshotIndex{Schema: "public", Name: index, Table: table, Bytes: bytes,
			Definition: "CREATE UNIQUE INDEX " + index + " ON public." + table + " USING btree (id)"})
		return d
	}
	snapshot := func(at time.Time, infra, k8s catalogSnapshotDatabase) catalogSnapshot {
		return catalogTestSnapshot(at,
			withIndex(catalogTestRead("broker", catalogTestTable("public", "requests", 3000000, 0, 0, 0)), "requests", "requests_pkey", 1000000),
			catalogTestUnreadable("cloudsqladmin", "cloudsql_owned"),
			catalogTestRead("dispatch", catalogTestTable("public", "issues", 6000000000, 0, 0, 0)),
			withIndex(catalogTestRead("dispatch_stg", catalogTestTable("public", "issues", 2000000, 0, 0, 0)), "issues", "issues_pkey", 500000),
			catalogTestUnreadable("ledger", "no_connect"),
			catalogTestUnreadable("legion_bet_v2", "no_connect"),
			infra, k8s,
			catalogTestRead("legion_vlx"),
			catalogTestRead("postgres"),
			catalogTestRead("template0"))
	}
	newer := snapshot(newerAt,
		withIndex(catalogTestRead("legion_infra", catalogTestTable("public", "claims", 4000000, 400, 250, 30),
			catalogTestTable("public", "pending_task_deliveries", 0, 110, 0, 10), catalogTestTable("public", "unread", 0, 0, 0, 0)), "claims", "claims_pkey", 1000000),
		catalogTestRead("legion_linux_k8s", catalogTestTable("public", "processed_events", 500000, 1050, 0, 520), catalogTestTable("public", "claims", 200000, 5, 140, 0)))
	older := snapshot(olderAt,
		catalogTestRead("legion_infra", catalogTestTable("public", "claims", 3000000, 100, 50, 0), catalogTestTable("public", "pending_task_deliveries", 0, 10, 0, 0),
			catalogTestTable("public", "unread", 0, 0, 0, 0), catalogTestTable("public", "retired", 8192, 900, 0, 0)),
		catalogTestRead("legion_linux_k8s", catalogTestTable("public", "processed_events", 400000, 1000, 0, 500), catalogTestTable("public", "claims", 200000, 5, 100, 0)))
	if edit != nil {
		edit(&older, &newer)
	}
	return writeCatalogTestSnapshots(t, "", older, newer), olderAt, newerAt
}

func neighbourTestSnapshotDatabase(s *catalogSnapshot, name string) *catalogSnapshotDatabase {
	i := slices.IndexFunc(s.Databases, func(d catalogSnapshotDatabase) bool { return d.Name == name })
	return &s.Databases[i]
}

func neighbourTestFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runNeighbourTestProfile(t *testing.T, dir string, hour time.Time, extra ...string) (neighbourProfile, string, error) {
	t.Helper()
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	return runNeighbourTestProfileOf(t, append([]string{"-series", dir, "-hour", hour.Format(time.RFC3339), "-catalog-snapshots", snapshots,
		"-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV)}, extra...)...)
}

func runNeighbourTestProfileOf(t *testing.T, args ...string) (neighbourProfile, string, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "profile.json")
	err := runNeighbourProfile(append(args, "-out", out))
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
// source at ten times; each database of the newer catalog snapshot but dispatch and the system
// databases takes its source by the stand-in rule, its own targets at ten times, the share of its
// work its own statements hold and its sizes with their source: a database the snapshot reads
// takes its relations' sizes from it, one it cannot read that carries load the dry run's seed
// sizes, and one it cannot read that is idle none, built empty; and each mix runs at ten times its
// statements' base calls in each minute times the database's work over the base calls' work: in a
// minute the mix measured its mean work in, its measured calls and work; in one it measured under
// a tenth of that (a handful of cheap calls, or none), each statement's mean calls a minute and
// the mix's mean work, so a sparse minute is not scaled on its own handful of calls; and a
// borrowed mix by its lender's statements against the borrower's own work.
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
	want := map[string]string{"broker": "own", "dispatch_stg": "idle", "ledger": "idle", "legion_infra": "own", "legion_bet_v2": "borrowed:legion_infra",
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
	for db, src := range map[string]string{"legion_infra": neighbourSizeMeasured, "broker": neighbourSizeMeasured, "dispatch_stg": neighbourSizeMeasured,
		"legion_bet_v2": neighbourSizeSeed, "ledger": neighbourSizeEmpty} {
		if d := profileDatabase(t, p, db); d.SizeSource != src || (src != neighbourSizeMeasured && len(d.Gaps) == 0) {
			t.Errorf("%s's sizes are %s with gaps %v, want %s, named", db, d.SizeSource, d.Gaps, src)
		}
	}
	for db, want := range map[string][]neighbourRelation{
		"dispatch_stg":  {{Name: "issues", Kind: "table", Bytes: 2000000}, {Name: "issues_pkey", Kind: "index", Bytes: 500000}},
		"legion_bet_v2": {{Name: "claims", Kind: "table", Bytes: 100000}},
		"ledger":        nil,
	} {
		if got := profileDatabase(t, p, db).Relations; !slices.Equal(got, want) {
			t.Errorf("%s's relations are %+v, want %+v", db, got, want)
		}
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
// database runs and which is not idle, is fitted: it reads at ten times its own SELECT statements,
// each fetching its tuples fetched a read, and names its statements of no fitted kind; each
// records the share and why.
func TestANeighbourMixUnderATenthOfItsWorkTakesTheNextSource(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.files[neighbourSeriesQueryExec] = slices.DeleteFunc(f.files[neighbourSeriesQueryExec], func(s map[string]any) bool {
			return s["resource"].(map[string]any)["labels"].(map[string]string)["database"] == "broker"
		})
		f.insights(neighbourSeriesQueryExec, "broker", map[string]string{"user": "broker", "query_hash": "b1", "querystring": neighbourTestStatements["b1"]}, everyMinute(0.05e6))
		f.database(neighbourSeriesStatements, "broker", map[string]string{"operation_type": "UTILITY"}, everyMinute(3))
		f.database(neighbourSeriesTuplesFetched, "broker", nil, everyMinute(50))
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
	d := profileDatabase(t, p, "broker")
	if len(d.Statements) != 0 || d.Fitted == nil || d.Mix != nil {
		t.Fatalf("the fitted broker holds %d statements, fitted %+v and a factor %+v; want its fitted reads alone", len(d.Statements), d.Fitted, d.Mix)
	}
	if !nearRel(d.Fitted.Selects[0], 100) || !nearRel(d.Fitted.TuplesPerRead, 5) || d.Fitted.Unfitted["UTILITY"] != 180 {
		t.Errorf("broker is fitted to %+v, want 100 reads a minute (its 10 SELECTs at ten times), 5 tuples a read, 180 utility statements unfitted", d.Fitted)
	}
}

// TestTheNeighbourWritesAreTheSeriesTotalsDividedByEachTablesShare: each operation's statements and
// tuples in each minute are the database's own series at ten times, whatever the catalog snapshots
// count; each table takes its share of its own database's operation between the older snapshot and
// the newer, a table the older lacks counting from 0 and one the newer lacks carrying nothing;
// tuples in a minute with no statement are named; an idle database writes nothing; a database the
// older snapshot does not read has its writes named and divided across no table; and a counter
// that fell between the snapshots is refused, naming the database, the table and the counter.
func TestTheNeighbourWritesAreTheSeriesTotalsDividedByEachTablesShare(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, olderAt, newerAt := neighbourTestSnapshots(t, nil)
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	infra := profileDatabase(t, p, "legion_infra")
	if infra.Writes == nil || !infra.Writes.FirstRead.Equal(olderAt) || !infra.Writes.SecondRead.Equal(newerAt) || p.WritesRule == "" {
		t.Fatalf("legion_infra's writes are %+v under rule %q, want the counts between the snapshots of %s and %s", infra.Writes, p.WritesRule, olderAt, newerAt)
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
	for _, db := range []string{"broker", "ledger"} {
		if d := profileDatabase(t, p, db); d.Writes != nil {
			t.Errorf("%s, whose series show no write, holds writes %+v", db, d.Writes)
		}
	}

	added, _, _ := neighbourTestSnapshots(t, func(_, newer *catalogSnapshot) {
		k8s := neighbourTestSnapshotDatabase(newer, "legion_linux_k8s")
		k8s.Tables = append(k8s.Tables, catalogTestTable("public", "events", 8192, 25, 0, 0))
	})
	p, _, err = runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", added)
	if err != nil {
		t.Fatalf("neighbour-profile with a table the older snapshot lacks: %v", err)
	}
	if got := shares(profileWriteOp(t, profileDatabase(t, p, "legion_linux_k8s"), "INSERT")); !maps.Equal(got, map[string]float64{"processed_events": 50.0 / 75, "events": 25.0 / 75}) {
		t.Errorf("a table the older snapshot lacks gives legion_linux_k8s's inserts %v, want events' 25 counted from 0 beside processed_events' 50", got)
	}
	unread, _, _ := neighbourTestSnapshots(t, func(older, _ *catalogSnapshot) {
		*neighbourTestSnapshotDatabase(older, "legion_linux_k8s") = catalogTestUnreadable("legion_linux_k8s", "no_connect")
	})
	p, _, err = runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", unread)
	if err != nil {
		t.Fatalf("neighbour-profile with a database the older snapshot does not read: %v", err)
	}
	if k8s := profileDatabase(t, p, "legion_linux_k8s"); len(profileWriteOp(t, k8s, "INSERT").Tables) != 0 ||
		!slices.ContainsFunc(k8s.Gaps, func(g string) bool { return strings.Contains(g, "the older catalog snapshot does not read it") }) {
		t.Errorf("legion_linux_k8s, which the older snapshot does not read, writes %+v with gaps %v, want its inserts on no table, said why", k8s.Writes, k8s.Gaps)
	}
	fell, _, _ := neighbourTestSnapshots(t, func(_, newer *catalogSnapshot) {
		neighbourTestSnapshotDatabase(newer, "legion_infra").Tables[0].Updates = 40
	})
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", fell); err == nil || !strings.Contains(err.Error(), "legion_infra") ||
		!strings.Contains(err.Error(), "claims") || !strings.Contains(err.Error(), "n_tup_upd") {
		t.Errorf("claims' n_tup_upd falling from 50 to 40 answered %v, want it refused naming legion_infra, claims and n_tup_upd", err)
	}
}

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
// its hour at ten times, with its catalog snapshot pair, its seed sizes and the W10 it posts,
// holds; one stored at one times, one of another hour of the stored window, one whose borrowed mix
// runs at its lender's own calls, one whose own statements run unscaled, one whose factor takes
// W10 out unscaled or not at all, one that scales a sparse minute on its own handful of calls or
// holds no sparse minute, one that leaves legion_bet_v2 on its own statement, and one whose writes
// or table shares differ each fail, naming what differs; so does the check given another pair,
// naming both hashes, or no pair; and -writes-work is refused beside -check.
func TestTheNeighbourProfileCheckRecomputesItFromTheSeries(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, _, newerAt := neighbourTestSnapshots(t, nil)
	seed := neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV)
	w10 := filepath.Join(t.TempDir(), neighbourCPUFileName)
	if err := writeIndentedJSON(w10, neighbourCPUFile{ProfileSHA256: "sha", Hour: storedTestHour, Multiple: 10, WritesOnly: true,
		Databases: []neighbourCPUDatabase{{Name: "legion_infra", TestDatabase: neighbourTestDatabase("legion_infra"), WorkUs: everyNeighbourMinute(5e6)}}}); err != nil {
		t.Fatal(err)
	}
	_, path, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots, "-writes-work", w10)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	checkOf := func(path string, args ...string) error {
		return runNeighbourProfile(append([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", path, "-seed-sizes", seed}, args...))
	}
	check := func(path string, extra ...string) error {
		return checkOf(path, append([]string{"-catalog-snapshots", snapshots}, extra...)...)
	}
	if err := check(path); err != nil {
		t.Fatalf("the profile's own check: %v", err)
	}
	if err := check(path, "-writes-work", w10); err == nil || !strings.Contains(err.Error(), "-writes-work") {
		t.Errorf("a check given -writes-work answered %v, want it refused", err)
	}
	other, _, otherNewerAt := neighbourTestSnapshots(t, func(_, newer *catalogSnapshot) {
		neighbourTestSnapshotDatabase(newer, "broker").Tables[0].Bytes = 3100000
	})
	recorded, err := os.ReadFile(filepath.Join(snapshots, catalogTestFileName(newerAt)))
	if err != nil {
		t.Fatal(err)
	}
	given, err := os.ReadFile(filepath.Join(other, catalogTestFileName(otherNewerAt)))
	if err != nil {
		t.Fatal(err)
	}
	recordedSum, givenSum := sha256.Sum256(recorded), sha256.Sum256(given)
	if err := check(path, "-catalog-snapshots", other); err == nil || !strings.Contains(err.Error(), hex.EncodeToString(recordedSum[:])) ||
		!strings.Contains(err.Error(), hex.EncodeToString(givenSum[:])) {
		t.Errorf("the check given another pair answered %v, want it refused naming the newer snapshot's hash the profile records, %x, and the one given, %x", err, recordedSum, givenSum)
	}
	if err := checkOf(path); err == nil || !strings.Contains(err.Error(), "-catalog-snapshots") {
		t.Errorf("the check of a profile that records a pair, given none, answered %v, want it refused", err)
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
	_, atOnce, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1", "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatal(err)
	}
	_, earlier, err := runNeighbourTestProfile(t, dir, storedTestStart, "-catalog-snapshots", snapshots)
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
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	p, path, err := runNeighbourTestProfile(t, dir, storedTestHour, "-multiple", "1", "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	_, sum, err := readNeighbourProfile(path)
	if err != nil {
		t.Fatal(err)
	}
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
			"-catalog-snapshots", snapshots, "-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV), "-tier", tier})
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
// minute the instance's CPU lacks, and a seed sizes file it cannot take are each refused by name,
// and none writes a profile.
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
		if _, err := readNeighbourSeedSizes(neighbourTestFile(t, "seed.csv", tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", tc.what, err, tc.want)
		}
	}
}

// TestTheIdleRuleWeighsADatabasesWritesAndStatementsAgainstPostgres: a database is idle in the hour
// when its series count no tuple inserted, updated or deleted and its statements are at most 1.1
// times postgres's: 66 statements beside postgres's 60 are idle, 67 are not, and 66 with one tuple
// written are not; an idle database names its statements beside postgres's, one with no series in
// the hour says so, and each records whether its series exist in the hour; and series that hold no
// statement of postgres in the hour are refused, naming postgres.
func TestTheIdleRuleWeighsADatabasesWritesAndStatementsAgainstPostgres(t *testing.T) {
	sixtySix := everyMinute(1).with(2, 0, 1, 2, 3, 4, 5)
	for _, c := range []struct {
		what       string
		statements storedTestMinutes
		tuple      bool
		why        string
	}{
		{"66 statements, 1.1 times postgres's 60", sixtySix, false, "idle: no tuple written and 66 statements, at most 1.1 times postgres's 60"},
		{"67 statements", sixtySix.with(2, 6), false, ""},
		{"66 statements and one tuple written", sixtySix, true, ""},
	} {
		dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
			f.database(neighbourSeriesStatements, "legion_vlx", map[string]string{"operation_type": "SELECT"}, c.statements)
			if c.tuple {
				f.database(neighbourSeriesTuplesProcessed, "legion_vlx", map[string]string{"operation_type": "insert"}, everyMinute(0).with(1, 30))
			}
		})
		p, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
		if err != nil {
			t.Fatalf("%s: neighbour-profile: %v", c.what, err)
		}
		vlx := profileDatabase(t, p, "legion_vlx")
		switch {
		case c.why != "" && (vlx.Source != neighbourSourceIdle || vlx.SourceWhy != c.why || vlx.Load || !vlx.ReplayedSeries):
			t.Errorf("%s: legion_vlx takes %s (%q), load %t, series in the hour %t; want idle (%q), no load, its series there", c.what, vlx.Source, vlx.SourceWhy, vlx.Load, vlx.ReplayedSeries, c.why)
		case c.why == "" && (vlx.Source != neighbourSourceBorrowed+":legion_infra" || !vlx.Load):
			t.Errorf("%s: legion_vlx takes %s (%q), load %t; want legion_infra's mix, carrying load", c.what, vlx.Source, vlx.SourceWhy, vlx.Load)
		}
	}
	p, _, err := runNeighbourTestProfile(t, writeNeighbourTestSeries(t, nil), storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for db, want := range map[string]struct {
		why    string
		series bool
	}{
		"dispatch_stg": {"no series in the replayed hour, so it carries its data and no load", false},
		"ledger":       {"idle: no tuple written and 60 statements, at most 1.1 times postgres's 60", true},
	} {
		if d := profileDatabase(t, p, db); d.Source != neighbourSourceIdle || d.SourceWhy != want.why || d.ReplayedSeries != want.series {
			t.Errorf("%s takes %s (%q), series in the hour %t; want idle (%q), %t", db, d.Source, d.SourceWhy, d.ReplayedSeries, want.why, want.series)
		}
	}
	noPostgres := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.files[neighbourSeriesStatements] = slices.DeleteFunc(f.files[neighbourSeriesStatements], func(s map[string]any) bool {
			return s["metric"].(map[string]any)["labels"].(map[string]string)["database"] == "postgres"
		})
	})
	if _, _, err := runNeighbourTestProfile(t, noPostgres, storedTestHour); err == nil || !strings.Contains(err.Error(), "postgres") {
		t.Errorf("series with no statement of postgres answered %v, want them refused naming postgres", err)
	}
}

// TestAnIdleNeighbourCarriesNoLoadAndNoTarget: ledger, idle by the rule though Query Insights gives
// it work, a statement of its own and block reads, takes no mix, statements, fitted reads, writes,
// factor or target, posts its own series at one times beside it, and is left out of its group's
// databases, of each group target (CPU, own work, disk and buffer cache blocks) and of every
// source's share of the work.
func TestAnIdleNeighbourCarriesNoLoadAndNoTarget(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.insights(neighbourSeriesAggExec, "ledger", map[string]string{"user": "ledger"}, everyMinute(1e6))
		f.insights(neighbourSeriesAggCalls, "ledger", map[string]string{"user": "ledger"}, everyMinute(100))
		labels := map[string]string{"user": "ledger", "query_hash": "l1", "querystring": "select id from entries where id = $1"}
		f.insights(neighbourSeriesQueryCalls, "ledger", labels, everyMinute(100))
		f.insights(neighbourSeriesQueryExec, "ledger", labels, everyMinute(1e6))
		f.database(neighbourSeriesBlocksRead, "ledger", map[string]string{"source": "disk"}, everyMinute(300))
		f.database(neighbourSeriesBlocksRead, "ledger", map[string]string{"source": "buffer_cache"}, everyMinute(3000))
		f.database(neighbourSeriesTuplesProcessed, "ledger", map[string]string{"operation_type": "insert"}, everyMinute(0))
	})
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	ledger := profileDatabase(t, p, "ledger")
	target := ledger.Target
	if ledger.Source != neighbourSourceIdle || ledger.Mix != nil || len(ledger.Statements) != 0 || ledger.Fitted != nil || ledger.Writes != nil ||
		target.Calls.sum()+target.ExecMs.sum()+target.Disk.sum()+target.BufferCache.sum()+target.Transactions.sum() != 0 {
		t.Errorf("ledger takes %s with mix %+v, %d statements, fitted %+v, writes %+v and target %+v; want idle with none of them", ledger.Source, ledger.Mix,
			len(ledger.Statements), ledger.Fitted, ledger.Writes, target)
	}
	if s := ledger.IdleSeries; s == nil || s.Transactions[3] != 30 || s.Statements[3] != 1 || s.Disk[3] != 300 || s.BufferCache[3] != 3000 {
		t.Errorf("ledger posts idle series %+v, want its 30 transactions, 1 statement, 300 disk and 3,000 buffer cache blocks in minute 3", s)
	}
	if run := neighbourDatabaseRunOf(ledger, p.Instance); run.Factor != nil || run.CPUTarget.sum() != 0 || run.DiskTarget.sum() != 0 {
		t.Errorf("ledger's run starts with factor %v, CPU target %g and disk target %g, want none", run.Factor, run.CPUTarget.sum(), run.DiskTarget.sum())
	}
	daemons := p.Groups[1]
	if !slices.Equal(daemons.Databases, []string{"legion_bet_v2", "legion_infra", "legion_linux_k8s"}) {
		t.Errorf("the daemons group holds %v, want the databases that are not idle alone", daemons.Databases)
	}
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"the daemons' CPU target", daemons.CPUTarget[0], 5.0 / 11 * 10 * 10},
		{"the daemons' own work target", daemons.OwnWorkTarget[0], 50.0 / 60},
		{"the daemons' disk target", daemons.DiskTarget[0], 20},
		{"the daemons' buffer cache target", daemons.BufferCacheTarget[0], 200},
	} {
		if !nearRel(c.got, c.want) {
			t.Errorf("%s in minute 0 is %g, want %g: 5 of the instance's 11 s of work, with no part of ledger's", c.what, c.got, c.want)
		}
	}
	for _, s := range p.Sources {
		if (s.Source == neighbourSourceOwn && !nearRel(s.WorkShare, 0.5)) || (s.Source == neighbourSourceIdle && (s.WorkShare != 0 || !slices.Contains(s.Databases, "ledger"))) {
			t.Errorf("the %s source holds %g of the work over %v, want own 3 of 6 s, and idle none, ledger among its databases", s.Source, s.WorkShare, s.Databases)
		}
	}
}

// TestANeighbourTheCatalogSnapshotCannotReadIsBuiltEmptyWhenIdleAndRefusedWhenNot: with a pair, the
// profile records each snapshot's time and hash beside its rule; ledger, which the snapshot cannot
// read and which is idle, takes no relation and is named as built empty; legion_bet_v2, which it
// cannot read and which carries load, takes the dry run's seed sizes where they hold it and is
// refused, naming it and the snapshot's reason, where they do not; a database the series name and
// the snapshot does not hold is excluded as such, and -sources naming it is refused; with seed
// sizes alone the profile records no pair, says its sizes are the seed's and carries the databases
// of the series and the seed sizes; and with neither it is refused.
func TestANeighbourTheCatalogSnapshotCannotReadIsBuiltEmptyWhenIdleAndRefusedWhenNot(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.database(neighbourSeriesTransactions, "legion_retired", map[string]string{"transaction_type": "commit"}, everyMinute(5))
	})
	hour := storedTestHour.Format(time.RFC3339)
	snapshots, olderAt, newerAt := neighbourTestSnapshots(t, nil)
	seed := neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV)
	p, _, err := runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour, "-catalog-snapshots", snapshots, "-seed-sizes", seed)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, c := range []struct {
		role string
		ref  *neighbourSnapshotRef
		at   time.Time
	}{{"older", p.Sizes.Older, olderAt}, {"newer", p.Sizes.Newer, newerAt}} {
		b, err := os.ReadFile(filepath.Join(snapshots, catalogTestFileName(c.at)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if c.ref == nil || !c.ref.StartedAt.Equal(c.at) || c.ref.SHA256 != hex.EncodeToString(sum[:]) || p.Sizes.Rule == "" {
			t.Errorf("the profile records the %s snapshot as %+v under rule %q, want %s and %x", c.role, c.ref, p.Sizes.Rule, c.at, sum)
		}
	}
	gap := func(d neighbourDatabase, text string) bool {
		return slices.ContainsFunc(d.Gaps, func(g string) bool { return strings.Contains(g, text) })
	}
	if ledger := profileDatabase(t, p, "ledger"); ledger.SizeSource != neighbourSizeEmpty || len(ledger.Relations) != 0 ||
		!gap(ledger, "not readable in the catalog snapshot (no_connect): built as an empty database") {
		t.Errorf("ledger's sizes are %s, %+v with gaps %v; want it built empty, said why", ledger.SizeSource, ledger.Relations, ledger.Gaps)
	}
	if bet := profileDatabase(t, p, "legion_bet_v2"); bet.SizeSource != neighbourSizeSeed || !gap(bet, "no_connect") || !gap(bet, "-seed-sizes") {
		t.Errorf("legion_bet_v2's sizes are %s with gaps %v; want the seed's, said why", bet.SizeSource, bet.Gaps)
	}
	if !slices.ContainsFunc(p.Excluded, func(e neighbourExcluded) bool {
		return e.Name == "legion_retired" && e.Reason == "not in the catalog snapshot"
	}) {
		t.Errorf("the profile excludes %+v, want legion_retired, not in the catalog snapshot", p.Excluded)
	}
	if _, _, err := runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour, "-catalog-snapshots", snapshots); err == nil ||
		!strings.Contains(err.Error(), "legion_bet_v2") || !strings.Contains(err.Error(), "no_connect") {
		t.Errorf("legion_bet_v2, not readable and carrying load, with no seed sizes answered %v, want it refused naming it and why", err)
	}
	sources := neighbourTestFile(t, "sources.csv", "database,source\nlegion_retired,idle\n")
	if _, _, err := runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour, "-catalog-snapshots", snapshots, "-seed-sizes", seed, "-sources", sources); err == nil ||
		!strings.Contains(err.Error(), "legion_retired") {
		t.Errorf("-sources naming a database the snapshot does not hold answered %v, want it refused naming it", err)
	}
	p, _, err = runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour, "-seed-sizes", seed)
	if err != nil {
		t.Fatalf("neighbour-profile on seed sizes alone: %v", err)
	}
	var names []string
	for _, d := range p.Databases {
		names = append(names, d.Name)
	}
	if want := []string{"broker", "ledger", "legion_bet_v2", "legion_infra", "legion_linux_k8s", "legion_retired"}; !slices.Equal(names, want) ||
		p.Sizes.Older != nil || p.Sizes.Newer != nil || !strings.Contains(p.Sizes.Rule, "-seed-sizes") {
		t.Errorf("a profile on seed sizes alone carries %v and records sizes %+v; want %v, no pair, the seed's sizes said", names, p.Sizes, want)
	}
	if broker, bet := profileDatabase(t, p, "broker"), profileDatabase(t, p, "legion_bet_v2"); broker.SizeSource != neighbourSizeNone || len(broker.Gaps) == 0 || bet.SizeSource != neighbourSizeSeed {
		t.Errorf("on seed sizes alone broker's sizes are %s (gaps %v) and legion_bet_v2's %s, want none, said, and the seed's", broker.SizeSource, broker.Gaps, bet.SizeSource)
	}
	if _, _, err := runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour); err == nil || !strings.Contains(err.Error(), "-catalog-snapshots") {
		t.Errorf("a profile with neither a pair nor seed sizes answered %v, want it refused", err)
	}
}
