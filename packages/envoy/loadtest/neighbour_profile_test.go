package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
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
		case "CUMULATIVE", "DISTRIBUTION":
			if i == 0 {
				pts = append(pts, pt{cumStart, minute, cum})
			}
			cum += v
			pts = append(pts, pt{cumStart, minute.Add(time.Minute), cum})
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

var neighbourTestExec = map[string]float64{"dispatch": 4e6, "broker": 1.2e6, "legion_infra": 2e6, "legion_bet_v2": 2e6, "legion_linux_k8s": 1e6, "postgres": 0}

func writeNeighbourTestSeries(t *testing.T, mutate func(f *storedTestFixture)) string {
	t.Helper()
	f := newStoredTestFixture(t)
	f.add(neighbourSeriesCPUUsage, "DELTA", map[string]string{}, map[string]string{"database_id": "example-project:dispatch-example"},
		everyMinute(600).with(1200, 7))
	for i := range 60 {
		f.files[neighbourSeriesCPUUsage][0]["points"].([]map[string]any)[179-i]["value"] = map[string]any{"doubleValue": 900.0}
	}
	exec := neighbourTestExec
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
		blocks := everyMinute(0)
		if hash == "s1" {
			blocks = everyMinute(400).with(0, 4).with(4, 6)
		}
		f.insights(neighbourSeriesQueryBlocks, db, labels, blocks)
		rows := calls
		for m := range rows {
			rows[m] *= 3
		}
		f.insights(neighbourSeriesQueryRows, db, labels, rows)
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
	withIndex := func(d catalogSnapshotDatabase, table, index string, size int64) catalogSnapshotDatabase {
		d.Indexes = append(d.Indexes, catalogTestIndex("public", index, table, size, "CREATE UNIQUE INDEX "+index+" ON public."+table+" USING btree (id)"))
		return d
	}
	snapshot := func(at time.Time, infra, k8s catalogSnapshotDatabase) catalogSnapshot {
		return catalogTestSnapshot(at,
			withIndex(catalogTestRead("broker", catalogTestRelation("public", "requests", 3000000, 0, 0, 0)), "requests", "requests_pkey", 1000000),
			catalogTestUnreadable("cloudsqladmin", "cloud_sql_own"),
			catalogTestRead("dispatch", catalogTestRelation("public", "issues", 6000000000, 0, 0, 0)),
			withIndex(catalogTestRead("dispatch_stg", catalogTestRelation("public", "issues", 2000000, 0, 0, 0)), "issues", "issues_pkey", 500000),
			catalogTestUnreadable("ledger", "no_connect"),
			catalogTestUnreadable("legion_bet_v2", "no_connect"),
			infra, k8s,
			catalogTestRead("legion_vlx"),
			catalogTestRead("postgres"),
			catalogTestRead("template0"))
	}
	newer := snapshot(newerAt,
		withIndex(catalogTestRead("legion_infra", catalogTestRelation("public", "claims", 4000000, 400, 250, 30),
			catalogTestRelation("public", "pending_task_deliveries", 0, 110, 0, 10), catalogTestRelation("public", "unread", 0, 0, 0, 0)), "claims", "claims_pkey", 1000000),
		catalogTestRead("legion_linux_k8s", catalogTestRelation("public", "processed_events", 500000, 1050, 0, 520), catalogTestRelation("public", "claims", 200000, 5, 140, 0)))
	older := snapshot(olderAt,
		catalogTestRead("legion_infra", catalogTestRelation("public", "claims", 3000000, 100, 50, 0), catalogTestRelation("public", "pending_task_deliveries", 0, 10, 0, 0),
			catalogTestRelation("public", "unread", 0, 0, 0, 0), catalogTestRelation("public", "retired", 8192, 900, 0, 0)),
		catalogTestRead("legion_linux_k8s", catalogTestRelation("public", "processed_events", 400000, 1000, 0, 500), catalogTestRelation("public", "claims", 200000, 5, 100, 0)))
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

func TestTheNeighbourProfileScalesEachMixToItsDatabasesWork(t *testing.T) {
	p, _, err := runNeighbourTestProfile(t, writeNeighbourTestSeries(t, nil), storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if !p.Hour.Equal(storedTestHour) || p.Multiple != 10 || len(p.Groups) != 2 {
		t.Fatalf("the profile is of %s at %g with %d groups, want 22:00 at 10 with two", p.Hour, p.Multiple, len(p.Groups))
	}
	if s := profileStatement(t, profileDatabase(t, p, "legion_infra"), "s1"); !nearRel(s.MeanBlocks, 2) || !nearRel(s.MeanRows, 3) {
		t.Errorf("s1 touches %g blocks and returns %g rows a call, want 2 and 3", s.MeanBlocks, s.MeanRows)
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
	if b.Mix == nil || !nearRel(b.Mix.Factor[3], 1/0.6) || !nearRel(b.Mix.Factor[7], 1/0.6) || !nearRel(profileStatement(t, b, "b1").Calls[3], 833.333) || !nearRel(profileStatement(t, b, "b1").ProductionCalls[3], 500) {
		t.Errorf("broker's factors in minutes 3 and 7 are %g and %g, want its 1 s of work over its mix's 0.6 in both, so b1 runs that much of 10 x 50 calls, the 500 production's own",
			b.Mix.Factor[3], b.Mix.Factor[7])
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
	if p.Setting != nil {
		t.Errorf("a profile made with no -trials records the setting %+v", p.Setting)
	}
}

// Query Insights holds the first 4,500 bytes of a statement, and a server runs only the whole.
func TestTheNeighbourProfileTakesTheWholeOfAStatementHeldInPart(t *testing.T) {
	const held = "select id,  coalesce(state, $2) from claims where project = $1 and n = $"
	const whole = "select id, coalesce(state, 'it''s') from claims where project = $1 and n = 12 order by id"
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		for _, file := range f.files {
			for _, series := range file {
				if labels, ok := series["metric"].(map[string]any)["labels"].(map[string]string); ok && labels["query_hash"] == "s1" {
					labels["querystring"] = held
				}
			}
		}
	})
	texts := func(text string) string {
		b, err := json.Marshal(map[string]string{"s1": text})
		if err != nil {
			t.Fatal(err)
		}
		return neighbourTestFile(t, "texts.json", string(b))
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-statement-texts", texts(whole))
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, db := range []string{"legion_infra", "legion_bet_v2"} {
		if s := profileStatement(t, profileDatabase(t, p, db), "s1"); s.Text != whole {
			t.Errorf("%s's s1 is %q, want the whole text", db, s.Text)
		}
	}
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-statement-texts", texts("select id, state from claims")); err == nil || !strings.Contains(err.Error(), "s1") {
		t.Errorf("a text that is not the stored one's whole ended with %v, want it refused naming s1", err)
	}
}

func TestTheNeighbourProfileCarriesProductionsMeanBlocks(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	means := func(db string, blocks float64) string {
		return neighbourTestFile(t, "stat-blocks.json", fmt.Sprintf(`{%q: {"mean_blocks": %g, "read_at": "2026-12-28T01:45:00Z", "source": "the read login"}}`, db, blocks))
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-stat-blocks", means("legion_bet_v2", 82))
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if s := profileDatabase(t, p, "legion_bet_v2").StatBlocks; s == nil || s.MeanBlocks != 82 || s.Source != "the read login" || profileDatabase(t, p, "broker").StatBlocks != nil {
		t.Errorf("legion_bet_v2 carries %+v, want the mean given for it alone", s)
	}
	for _, path := range []string{means("legion_none", 82), means("legion_bet_v2", 0)} {
		if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-stat-blocks", path); err == nil || !strings.Contains(err.Error(), "legion_") {
			t.Errorf("a mean of no database of the profile, or of 0 blocks, ended with %v, want it refused by name", err)
		}
	}
}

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
	if !nearRel(d.Fitted.Selects[0], 100.0) || !nearRel(d.Fitted.TuplesPerRead, 5) || d.Fitted.Unfitted["UTILITY"] != 180 {
		t.Errorf("broker is fitted to %+v, want 100 reads in minute 0 (its 10 SELECTs at ten times), 5 tuples a read, 180 utility statements unfitted", d.Fitted)
	}
}

// TestTheTablesThatTheDaemonUpsertsAreWrittenByInserts: the pair counts an upsert among the table's updates,
// and the statement is an INSERT. Such a table takes one statement of one row for each row that the pair
// counted, out of the INSERT's own statements and tuples, and the database's UPDATE statements are the other
// tables' alone. Where the INSERT has too few for them, it gives all that it has and the profile says so.
func TestTheTablesThatTheDaemonUpsertsAreWrittenByInserts(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	for _, c := range []struct {
		what      string
		positions int64
		want      map[string]float64
		gap       bool
	}{
		{"40 and 20 rows an hour", 40, map[string]float64{"consumer_positions": 400, "state_published": 200}, false},
		{"more rows than the INSERT has", 980, map[string]float64{"consumer_positions": 3540 * 0.98, "state_published": 3540 * 0.02}, true},
	} {
		snapshots, _, _ := neighbourTestSnapshots(t, func(older, newer *catalogSnapshot) {
			was, is := neighbourTestSnapshotDatabase(older, "legion_infra"), neighbourTestSnapshotDatabase(newer, "legion_infra")
			was.Relations = append(was.Relations, catalogTestRelation("public", "consumer_positions", 8192, 3, 1000, 0))
			is.Relations = append(is.Relations, catalogTestRelation("public", "consumer_positions", 8192, 3, 1000+c.positions, 0),
				catalogTestRelation("public", "state_published", 8192, 1, 19, 0))
		})
		p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
		if err != nil {
			t.Fatalf("neighbour-profile with %s: %v", c.what, err)
		}
		infra := profileDatabase(t, p, "legion_infra")
		upserts, shares := map[string]float64{}, map[string]float64{}
		insert := profileWriteOp(t, infra, "INSERT")
		for _, table := range insert.Tables {
			if table.Upserts == nil {
				shares[table.Table] = table.Share
				continue
			}
			upserts[table.Table] = table.Upserts.sum()
			if table.Share != 0 || table.Upserts[9] != 0 || !nearRel(table.Upserts[3], table.Upserts.sum()/59) {
				t.Errorf("%s: %s has the share %g and %v upserts; want none, and as many in each minute but the one of no INSERT", c.what, table.Table, table.Share, table.Upserts)
			}
		}
		if !maps.EqualFunc(upserts, c.want, nearRel) || !maps.Equal(shares, map[string]float64{"claims": 0.75, "pending_task_deliveries": 0.25}) {
			t.Errorf("%s: the INSERT upserts %v and divides the rest by %v, want the pair's rows at ten times, %v, and the other tables' inserts alone", c.what, upserts, shares, c.want)
		}
		if update := profileWriteOp(t, infra, "UPDATE"); len(update.Tables) != 1 || update.Tables[0].Table != "claims" || update.Tables[0].Share != 1 {
			t.Errorf("%s: the UPDATE statements are on %+v, want claims alone", c.what, update.Tables)
		}
		if said := slices.ContainsFunc(infra.Gaps, func(g string) bool { return strings.Contains(g, "upsert") }); said != c.gap {
			t.Errorf("%s: the gaps are %q, want one of the upserts %t", c.what, infra.Gaps, c.gap)
		}
		stored, differs := neighbourWrites{Operations: slices.Clone(infra.Writes.Operations)}, []string{}
		stored.Operations[0].Tables = slices.Clone(insert.Tables)
		for i, table := range insert.Tables {
			if table.Table == "consumer_positions" {
				stored.Operations[0].Tables[i].Upserts = new(table.Upserts.scaled(0.5))
			}
		}
		checkNeighbourWrites("legion_infra", &stored, infra.Writes, func(what string, got, want neighbourMinutes) {
			if got != want {
				differs = append(differs, what)
			}
		}, func(what string) { differs = append(differs, what) })
		if !slices.Equal(differs, []string{"legion_infra's INSERT consumer_positions upserts"}) {
			t.Errorf("%s: a profile with half of consumer_positions' upserts differs from its recount in %q, want those upserts alone", c.what, differs)
		}
	}
}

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
		k8s.Relations = append(k8s.Relations, catalogTestRelation("public", "events", 8192, 25, 0, 0))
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
		neighbourTestSnapshotDatabase(newer, "legion_infra").Relations[0].Updates = new(int64(40))
	})
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", fell); err == nil || !strings.Contains(err.Error(), "legion_infra") ||
		!strings.Contains(err.Error(), "claims") || !strings.Contains(err.Error(), "updates fell") {
		t.Errorf("claims' updates falling from 50 to 40 answered %v, want no pair, the refusal naming legion_infra, claims and its updates", err)
	}
}

func TestTheNeighbourProfileCheckRecomputesItFromTheSeries(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, _, newerAt := neighbourTestSnapshots(t, nil)
	seed := neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV)
	base, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	trial := writeSetTestTrial(t, base, "first", storedTestStart, setTestCPUPerLoad(base)/1.4, nil)
	_, path, err := runNeighbourTestProfile(t, dir, storedTestHour, append(setTestRulings(), "-catalog-snapshots", snapshots, "-trials", trial)...)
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
	if err := check(path, "-trials", trial); err == nil || !strings.Contains(err.Error(), "-trials") {
		t.Errorf("a check given -trials answered %v, want it refused", err)
	}
	other, _, otherNewerAt := neighbourTestSnapshots(t, func(_, newer *catalogSnapshot) {
		neighbourTestSnapshotDatabase(newer, "broker").Relations[0].Size = new(int64(3100000))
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
	if infra := profileDatabase(t, stored, "legion_infra"); !nearRel(infra.Mix.Factor[3], 2/1.5) {
		t.Fatalf("legion_infra's factor is %g in minute 3, want its 2 s of work over its mix's 1.5", infra.Mix.Factor[3])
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
	older := func(p *neighbourProfile) {
		for i := range p.Databases {
			for j := range p.Databases[i].Statements {
				p.Databases[i].Statements[j].ProductionCalls = nil
			}
		}
	}
	if err := check(rewrite(older)); err != nil {
		t.Errorf("the check of a profile made before production_calls answered %v, want it to hold by the figures they come from", err)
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
		{"every call of a read taken as production's own", func(p *neighbourProfile) {
			for j := range database(p, "legion_infra").Statements {
				s := &database(p, "legion_infra").Statements[j]
				s.ProductionCalls = &s.Calls
			}
		}, "legion_infra's statement s1's production calls"},
		{"a profile that cannot tell production's own calls", func(p *neighbourProfile) {
			older(p)
			database(p, "legion_infra").Statements[0].MeasuredCalls = nil
		}, "production_calls"},
		{"a factor of another minute's work", func(p *neighbourProfile) { database(p, "legion_infra").Mix.Factor[3] = 1.8 / 1.5 }, "legion_infra's factor"},
		{"another CPU in a minute of the trial", func(p *neighbourProfile) { p.Setting.Trials[0].Readings[2].CPU *= 1.5 }, "cpu_rise"},
		{"another time of a statement in the trial", func(p *neighbourProfile) { p.Setting.Trials[0].Databases["legion_infra"][0].MeanMs *= 2 }, "legion_infra's statement"},
		{"another forecast", func(p *neighbourProfile) { p.Setting.Forecast.Peak = 1.2 }, "setting's forecast"},
		{"a setting beyond a limit with no ruling", func(p *neighbourProfile) { p.Setting.Rulings = nil }, "ruling"},
		{"reads set by no trial", func(p *neighbourProfile) { p.Setting = nil }, "legion_infra's statement s1's calls"},
		{"a sparse minute on its own handful of calls", func(p *neighbourProfile) {
			s := &database(p, "legion_infra").Statements[slices.IndexFunc(database(p, "legion_infra").Statements, func(s neighbourStatement) bool { return s.Hash == "s1" })]
			s.BaseCalls[6] = 2
		}, "legion_infra's statement s1's base calls"},
		{"no sparse minutes", func(p *neighbourProfile) { database(p, "legion_infra").Mix.SparseMinutes = nil }, "legion_infra's base calls are the hour's mean"},
		{"legion_bet_v2 left on its own statement", func(p *neighbourProfile) { database(p, "legion_bet_v2").Source = neighbourSourceOwn }, "legion_bet_v2's source"},
		{"legion_bet_v2 no longer held", func(p *neighbourProfile) { database(p, "legion_bet_v2").Held = "" }, "legion_bet_v2 is held"},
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

func TestTheInstancesWorkIsTheSameEachTimeItIsSummed(t *testing.T) {
	f := neighbourHourFigures{exec: map[string]neighbourMinutes{}}
	for i := range 12 {
		f.exec[fmt.Sprintf("db%d", i)] = everyNeighbourMinute(1e5 * float64(3*i+1))
	}
	first := f.instanceStatementS()
	for range 200 {
		if again := f.instanceStatementS(); again != first {
			t.Fatalf("the instance's work is %v and then %v in minute 0 from the same series", first[0], again[0])
		}
	}
}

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
	gauge := writeNeighbourTestSeries(t, func(f *storedTestFixture) { f.files[neighbourSeriesCPUUsage][0]["metricKind"] = "GAUGE" })
	if _, _, err := runNeighbourTestProfile(t, gauge, storedTestHour); err == nil || !strings.Contains(err.Error(), "GAUGE") {
		t.Errorf("a stored gauge answered %v, want it refused, since its points are no increments", err)
	}
}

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

func TestANeighbourTheCatalogSnapshotCannotReadIsBuiltEmptyOrHeld(t *testing.T) {
	dir := writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		f.database(neighbourSeriesTransactions, "legion_retired", map[string]string{"transaction_type": "commit"}, everyMinute(5))
	})
	hour := storedTestHour.Format(time.RFC3339)
	snapshots, olderAt, newerAt := neighbourTestSnapshots(t, func(_, newer *catalogSnapshot) {
		*neighbourTestSnapshotDatabase(newer, "legion_vlx") = catalogTestUnreadable("legion_vlx", "private")
	})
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
	if ledger := profileDatabase(t, p, "ledger"); ledger.SizeSource != neighbourSizeEmpty || len(ledger.Relations) != 0 || ledger.Held != "" ||
		!gap(ledger, "not readable in the catalog snapshot (no_connect): built as an empty database") {
		t.Errorf("ledger's sizes are %s, %+v with gaps %v, held %q; want it built empty, said why, holding nothing", ledger.SizeSource, ledger.Relations, ledger.Gaps, ledger.Held)
	}
	if bet := profileDatabase(t, p, "legion_bet_v2"); bet.SizeSource != neighbourSizeSeed || !gap(bet, "-seed-sizes") ||
		!strings.Contains(bet.Held, "(no_connect)") || !strings.Contains(bet.Held, "not idle") {
		t.Errorf("legion_bet_v2's sizes are %s with gaps %v, held %q; want the seed's, held as no_connect and not idle", bet.SizeSource, bet.Gaps, bet.Held)
	}
	if vlx := profileDatabase(t, p, "legion_vlx"); vlx.SizeSource != neighbourSizeUnreadable || len(vlx.Relations) != 0 ||
		!strings.Contains(vlx.Held, "(private)") || !strings.Contains(vlx.Held, "and idle") {
		t.Errorf("legion_vlx's sizes are %s, %+v, held %q; want no relation, unreadable, held as private though idle", vlx.SizeSource, vlx.Relations, vlx.Held)
	}
	if !slices.ContainsFunc(p.Excluded, func(e neighbourExcluded) bool {
		return e.Name == "legion_retired" && e.Reason == "not in the catalog snapshot"
	}) {
		t.Errorf("the profile excludes %+v, want legion_retired, not in the catalog snapshot", p.Excluded)
	}
	p, _, err = runNeighbourTestProfileOf(t, "-series", dir, "-hour", hour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile with no seed sizes for legion_bet_v2, not readable and carrying load: %v", err)
	}
	if bet := profileDatabase(t, p, "legion_bet_v2"); bet.SizeSource != neighbourSizeUnreadable || len(bet.Relations) != 0 || !strings.Contains(bet.Held, "(no_connect)") {
		t.Errorf("legion_bet_v2 with no seed sizes takes %s, %+v, held %q; want no relation, unreadable, held", bet.SizeSource, bet.Relations, bet.Held)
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

func TestAnIdleSourceOverrideDoesNotReleaseUnreadableLoad(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	sources := neighbourTestFile(t, "sources.csv", "database,source\nlegion_bet_v2,idle\n")
	p, _, err := runNeighbourTestProfileOf(t, "-series", dir, "-hour", storedTestHour.Format(time.RFC3339),
		"-catalog-snapshots", snapshots, "-sources", sources)
	if err != nil {
		t.Fatal(err)
	}
	bet := profileDatabase(t, p, "legion_bet_v2")
	if bet.SizeSource != neighbourSizeUnreadable || !strings.Contains(bet.Held, "not idle") {
		t.Errorf("an idle source override gives unreadable legion_bet_v2 sizes %s, held %q; want it still held for its replayed load", bet.SizeSource, bet.Held)
	}
}

// TestEachReadKeepsProductionsOwnCalls: production_calls is ten times the series' calls of the minute, a
// sparse minute's own handful too, and of a borrowed mix the lender's calls scaled to the borrower's work
// alone; the reads that a trial sets do not move it. A profile made before it gives the same from
// measured_calls, or a borrowed mix's base calls and work, and one with neither is refused by name.
func TestEachReadKeepsProductionsOwnCalls(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, c := range []struct {
		db, hash string
		minute   int
		want     float64
	}{
		{"legion_infra", "s1", 3, 2000}, {"legion_infra", "s1", 4, 0}, {"legion_infra", "s1", 6, 20}, {"legion_infra", "s1", 7, 2000}, {"broker", "b1", 7, 500},
		{"legion_linux_k8s", "s1", 3, 200 * 10 / 1.5}, {"legion_linux_k8s", "s1", 7, 200 * 10 / 1.5}, {"legion_linux_k8s", "s1", 4, 10 * 193.367 * 1e6 / 1450500}, {"legion_bet_v2", "s2", 3, 100 * 10 * 2 / 1.5},
	} {
		s := profileStatement(t, profileDatabase(t, given, c.db), c.hash)
		if s.ProductionCalls == nil || math.Abs(s.ProductionCalls[c.minute]-c.want) > 1e-3 {
			t.Errorf("production's own calls of %s's %s in minute %d are %v, want %g", c.db, c.hash, c.minute, s.ProductionCalls, c.want)
		}
	}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(setTestRulings(),
		"-trials", writeSetTestTrial(t, given, "first", storedTestStart, setTestCPUPerLoad(given), nil))...)
	if err != nil {
		t.Fatalf("neighbour-profile -trials: %v", err)
	}
	for _, d := range p.Databases {
		before := profileDatabase(t, given, d.Name)
		for i, s := range d.Statements {
			if s.ProductionCalls == nil || *s.ProductionCalls != *before.Statements[i].ProductionCalls || s.Calls == before.Statements[i].Calls {
				t.Errorf("a trial leaves %s's %s at %g calls in minute 3, production's %v; want its calls moved and production's as they were", d.Name, s.Hash, s.Calls[3], s.ProductionCalls)
				continue
			}
			older := s
			older.ProductionCalls = nil
			if got, err := d.productionCalls(older, p.Multiple); err != nil || got != *s.ProductionCalls {
				t.Errorf("a profile without production_calls gives %s's %s %g in minute 3 (%v), want the same as with them, %g", d.Name, s.Hash, got[3], err, s.ProductionCalls[3])
			}
			older.MeasuredCalls, d.Mix = nil, nil
			if _, err := d.productionCalls(older, p.Multiple); err == nil || !strings.Contains(err.Error(), "production_calls") || !strings.Contains(err.Error(), d.Name) || !strings.Contains(err.Error(), s.Hash) {
				t.Errorf("a profile that cannot tell %s's %s gave %v, want a refusal that names both and production_calls", d.Name, s.Hash, err)
			}
			d.Mix = before.Mix
		}
	}
}

func TestCPUPerWorkTargetsReachTheProfileRunAndCheck(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	p, path, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots,
		"-cpu-per-work", "*=1.5", "-cpu-per-work", "legion_infra=1.55", "-cpu-per-work", "legion_vlx=2.58")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		database string
		minute   int
		want     float64
	}{
		{"broker", 0, 0.25},
		{"legion_infra", 0, 31.0 / 60},
		{"legion_infra", 7, 31.0 / 60},
		{"legion_linux_k8s", 0, 0.25},
	} {
		d := profileDatabase(t, p, c.database)
		run := neighbourDatabaseRunOf(d, p.Instance)
		if got := run.CPUTarget[c.minute]; math.Abs(got-c.want) > 1e-6 {
			t.Errorf("%s minute %d target = %g, want %g", c.database, c.minute, got, c.want)
		}
	}
	all, by, _, _ := neighbourCPUTargets(p)
	groups, _ := neighbourGroupsTotal(p.Groups)
	for m := range all {
		if !nearRel(all[m], groups[m]) || !nearRel(by["broker"][m], 0.25) {
			t.Fatalf("setting targets %v do not match group targets %v", all, groups)
		}
	}
	args := []string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-catalog-snapshots", snapshots,
		"-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV), "-check", path}
	if err := runNeighbourProfile(args); err != nil {
		t.Fatalf("check must recover the recorded CPU coefficients: %v", err)
	}
	args = append(args, "-cpu-per-work", "*=1.5", "-cpu-per-work", "legion_infra=1.6", "-cpu-per-work", "legion_vlx=2.58")
	if err := runNeighbourProfile(args); err == nil {
		t.Fatal("check accepted different CPU coefficients")
	}
}

func TestCPUPerWorkRefusesInvalidOrIncompleteCoefficients(t *testing.T) {
	dir := writeNeighbourTestSeries(t, nil)
	for _, value := range []string{"*=0", "*=-1", "*=NaN", "*=+Inf", "=1.5", "legion_infra=1.55", "missing=1.5"} {
		t.Run(value, func(t *testing.T) {
			if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-cpu-per-work", value); err == nil {
				t.Fatalf("accepted -cpu-per-work %s", value)
			}
		})
	}
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-cpu-per-work", "*=1.5", "-cpu-per-work", "missing=1.6"); err == nil {
		t.Fatal("accepted a coefficient for a database outside the profile")
	}
}
