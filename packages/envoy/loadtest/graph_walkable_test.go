package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const graphWalkableSchema = `create extension if not exists vector;
create table public.projects (key text primary key, visibility text not null default 'public');
create table public.project_privacy_preparations (project_key text not null, revision bigint not null, state text not null);
create function public.meaning_vectors_partition_name(p_key text) returns text
language sql immutable strict parallel safe as $$
  select 'meaning_vectors_p_' || pg_catalog.lower(p_key)
$$;
create table public.meaning_vectors (
  project_key text not null,
  kind text not null,
  id text not null,
  embedding public.halfvec(3) not null,
  primary key (project_key, kind, id)
) partition by list (project_key);
create table public.meaning_vectors_default partition of public.meaning_vectors default;`

const graphWalkableResidencySchema = `create unlogged table meaning_vectors_residency_epochs (
  singleton boolean primary key default true check (singleton),
  epoch uuid not null,
  server_started timestamptz not null
);
create unlogged table meaning_vectors_residency (
  partition_oid oid primary key,
  partition_filenode oid not null,
  graph_oid oid not null,
  graph_filenode oid not null,
  epoch uuid not null,
  read_at timestamptz not null
);`

const graphWalkableRows = `insert into public.projects values ('BIG'), ('SMALL');
create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
create table public.meaning_vectors_p_small partition of public.meaning_vectors for values in ('SMALL');
insert into public.meaning_vectors select 'BIG', 'issue', 'BIG-' || g, '[1,2,3]' from generate_series(1, 8) g;
insert into public.meaning_vectors select 'SMALL', k, k || '-' || g, '[1,2,3]'
  from unnest(array['issue', 'comment_block']) k, generate_series(1, 3) g;
create index meaning_vectors_p_big_hnsw on public.meaning_vectors_p_big using hnsw (embedding halfvec_cosine_ops);
create index meaning_vectors_p_small_hnsw on public.meaning_vectors_p_small using hnsw (embedding halfvec_cosine_ops);`

const (
	graphWalkableBig    = "public.meaning_vectors_p_big"
	graphWalkableSmall  = "public.meaning_vectors_p_small"
	graphWalkableBounds = "comment_block>5,issue>5"
)

func graphBytes(t *testing.T, conn *pgx.Conn, graph string) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(context.Background(), `select pg_relation_size($1::regclass)`, graph).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func graphWalkableDB(t *testing.T, sql ...string) (string, *pgx.Conn) {
	t.Helper()
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	dsn := testdb.DatabaseOn(t, admin, "", "graph_walkable_test")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, s := range sql {
		graphWalkableExec(t, conn, s)
	}
	return credentialFileAt(t, "pg-url", dsn+"\n"), conn
}

func graphWalkableExec(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func recordResident(t *testing.T, conn *pgx.Conn, partition string) time.Time {
	t.Helper()
	ctx := context.Background()
	graphWalkableExec(t, conn, `insert into public.meaning_vectors_residency_epochs (epoch, server_started)
		values (gen_random_uuid(), pg_postmaster_start_time()) on conflict (singleton) do nothing`)
	var at time.Time
	if err := conn.QueryRow(ctx, `insert into public.meaning_vectors_residency
		  (partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
		select c.oid, pg_relation_filenode(c.oid), x.oid, pg_relation_filenode(x.oid), e.epoch, clock_timestamp()
		  from pg_class c, pg_class x, public.meaning_vectors_residency_epochs e
		 where c.oid = $1::regclass and x.oid = ($1 || '_hnsw')::regclass
		on conflict (partition_oid) do update
		   set partition_filenode = excluded.partition_filenode, graph_oid = excluded.graph_oid,
		       graph_filenode = excluded.graph_filenode, epoch = excluded.epoch, read_at = excluded.read_at
		returning read_at`, partition).Scan(&at); err != nil {
		t.Fatalf("recording %s resident: %v", partition, err)
	}
	return at
}

func serverStarted(t *testing.T, conn *pgx.Conn) time.Time {
	t.Helper()
	var at time.Time
	if err := conn.QueryRow(context.Background(), `select pg_postmaster_start_time()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func testGraphKindsFileFor(t *testing.T, args []string) []string {
	t.Helper()
	bounds := meaningBoundsFlag{}
	for i := 0; i < len(args); i++ {
		if args[i] == "-graph-kinds" {
			return args
		}
		if args[i] == "-bound" && i+1 < len(args) {
			if err := bounds.Set(args[i+1]); err != nil {
				return args
			}
			i++
		}
	}
	if len(bounds) == 0 {
		return args
	}
	defs := map[string]struct{ key, col, pred string }{
		"issue":          {"issue", "embedding_prefix", "kind = 'issue'"},
		"ask_part":       {"ask", "embedding_prefix", "kind = 'ask_part'"},
		"message_block":  {"message", "embedding_prefix", "kind = 'message_block'"},
		"document_block": {"document", "document_bits", ""},
		"comment_block":  {"comment", "comment_bits", ""},
	}
	kinds := meaningGraphKinds{}
	for k, b := range bounds {
		d := defs[k]
		kinds[k] = meaningGraphKindRecord{Key: d.key, Column: d.col, Predicate: d.pred, Bound: b.Bound, LargeWhen: b.LargeWhen}
	}
	path := filepath.Join(t.TempDir(), "graph-kinds.json")
	if err := writeIndentedJSON(path, map[string]any{"bounds": kinds}); err != nil {
		t.Fatal(err)
	}
	return append(append([]string{}, args...), "-graph-kinds", path)
}

func runGraphWalkableAgainst(t *testing.T, pgFile string, extra ...string) (graphWalkableOut, []byte, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "graph-walkable.json")
	err := runGraphWalkable(append([]string{"-pg-file", pgFile, "-out", out}, testGraphKindsFileFor(t, extra)...))
	raw, readErr := os.ReadFile(out)
	if readErr != nil {
		return graphWalkableOut{}, nil, err
	}
	var f graphWalkableOut
	if jsonErr := json.Unmarshal(raw, &f); jsonErr != nil {
		t.Fatalf("%s is not JSON: %v: %s", out, jsonErr, raw)
	}
	return f, raw, err
}

func readGraphs(t *testing.T, pgFile string) graphWalkableOut {
	t.Helper()
	f, raw, err := runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds)
	if err != nil || raw == nil {
		t.Fatalf("graph-walkable: %v, wrote %q", err, raw)
	}
	return f
}

func graphOf(t *testing.T, r meaningGraphsReading, partition string) meaningGraph {
	t.Helper()
	for _, g := range r.Graphs {
		if g.Partition == partition {
			return g
		}
	}
	t.Fatalf("the reading holds no partition %s: %+v", partition, r.Graphs)
	return meaningGraph{}
}

func copiesOf(issue, comment int64) map[string]int64 {
	return map[string]int64{"ask_part": 0, "comment_block": comment, "document_block": 0, "issue": issue, "message_block": 0}
}

// TestGraphWalkableReadsEachGraphByItsResidencyInTheCurrentStart: a graph is walkable where it is
// valid, ready and live and a residency row names its partition's and its own current files under
// the epoch of the server's current start. A partition counts as above the bound by the copies of
// one kind, so SMALL, with 6 copies but 3 of each kind, never holds all_large_walkable back, and
// all_valid_resident waits for it too. An epoch of another start, a row of an older graph file or of
// an older partition file, and a dropped graph each leave BIG not walkable.
func TestGraphWalkableReadsEachGraphByItsResidencyInTheCurrentStart(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	started := serverStarted(t, conn)

	r := readGraphs(t, pgFile)
	wantBounds := map[string]meaningBound{"comment_block": {Bound: 5, LargeWhen: ">"}, "issue": {Bound: 5, LargeWhen: ">"}}
	if r.Unmeasured != "" || !maps.Equal(r.Bounds, wantBounds) || r.ServerStarted == nil || !r.ServerStarted.Equal(started) {
		t.Fatalf("the reading is unmeasured %q, bounds %v, server_started %v; want a measured reading at %v of a server started %s", r.Unmeasured, r.Bounds, r.ServerStarted, wantBounds, started)
	}
	if len(r.Graphs) != 3 {
		t.Fatalf("the reading holds %+v, want the default partition, BIG's and SMALL's", r.Graphs)
	}
	big, small, def := graphOf(t, r.meaningGraphsReading, graphWalkableBig), graphOf(t, r.meaningGraphsReading, graphWalkableSmall), graphOf(t, r.meaningGraphsReading, "public.meaning_vectors_default")
	if big.Graph != graphWalkableBig+"_hnsw" || big.CopiesFrom != "count" || !maps.Equal(big.Copies, copiesOf(6, 0)) || !big.Large {
		t.Errorf("BIG is %+v, want its graph, 6 issue copies counted (8 capped at the bound and one more) and above the bound", big)
	}
	if want := graphBytes(t, conn, graphWalkableBig+"_hnsw"); big.Bytes == nil || *big.Bytes != want || def.Bytes != nil {
		t.Errorf("BIG's graph is %v bytes and the default partition's %v, want %d and none", shown(big.Bytes), shown(def.Bytes), want)
	}
	if !big.Present || !big.Valid || !big.Ready || !big.Live || big.Resident || big.ReadAt != nil || big.Walkable || big.Why == "" {
		t.Errorf("BIG before any residency row is %+v, want a present, valid, ready and live graph that is not resident, not walkable, and why", big)
	}
	if !maps.Equal(small.Copies, copiesOf(3, 3)) || small.Large || small.Resident || small.Walkable {
		t.Errorf("SMALL is %+v, want 3 issue and 3 comment_block copies, not above the bound and not resident", small)
	}
	if def.Present || def.Large || def.Walkable || def.Why == "" {
		t.Errorf("the default partition is %+v, want no graph, not above the bound and not walkable", def)
	}
	if r.AllLargeWalkable || r.AllValidResident {
		t.Errorf("before any residency row all_large_walkable is %t and all_valid_resident %t, want both false", r.AllLargeWalkable, r.AllValidResident)
	}

	bigAt := recordResident(t, conn, graphWalkableBig)
	r = readGraphs(t, pgFile)
	big = graphOf(t, r.meaningGraphsReading, graphWalkableBig)
	if !big.Resident || !big.Walkable || big.ReadAt == nil || !big.ReadAt.Equal(bigAt) || big.Why != "" {
		t.Errorf("BIG with its row in the current start is %+v, want resident and walkable, read at %s", big, bigAt)
	}
	if !r.AllLargeWalkable || r.AllValidResident {
		t.Errorf("with BIG resident alone all_large_walkable is %t and all_valid_resident %t, want true and false: SMALL is not above the bound, and its graph is not resident", r.AllLargeWalkable, r.AllValidResident)
	}
	recordResident(t, conn, graphWalkableSmall)
	if r = readGraphs(t, pgFile); !r.AllLargeWalkable || !r.AllValidResident {
		t.Errorf("with both resident all_large_walkable is %t and all_valid_resident %t, want both true", r.AllLargeWalkable, r.AllValidResident)
	}

	notWalkable := func(step string) {
		t.Helper()
		r := readGraphs(t, pgFile)
		big := graphOf(t, r.meaningGraphsReading, graphWalkableBig)
		if big.Resident || big.Walkable || big.Why == "" || r.AllLargeWalkable {
			t.Errorf("%s: BIG is %+v and all_large_walkable %t, want BIG neither resident nor walkable, with why", step, big, r.AllLargeWalkable)
		}
	}
	graphWalkableExec(t, conn, `update public.meaning_vectors_residency_epochs set server_started = server_started - interval '1 hour'`)
	notWalkable("an epoch of another start")
	graphWalkableExec(t, conn, `update public.meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time()`)
	if r = readGraphs(t, pgFile); !r.AllLargeWalkable {
		t.Fatalf("with the epoch of the current start again BIG is %+v, want it walkable", graphOf(t, r.meaningGraphsReading, graphWalkableBig))
	}

	graphWalkableExec(t, conn, `reindex index public.meaning_vectors_p_big_hnsw`)
	notWalkable("a row of the graph's file before its reindex")
	recordResident(t, conn, graphWalkableBig)

	graphWalkableExec(t, conn, `vacuum full public.meaning_vectors_p_big`)
	graphWalkableExec(t, conn, `update public.meaning_vectors_residency set graph_filenode = pg_relation_filenode(graph_oid)
		where partition_oid = 'public.meaning_vectors_p_big'::regclass`)
	notWalkable("a row of the partition's file before its rewrite")
	recordResident(t, conn, graphWalkableBig)
	if r = readGraphs(t, pgFile); !r.AllLargeWalkable {
		t.Fatalf("with a row of the current files BIG is %+v, want it walkable", graphOf(t, r.meaningGraphsReading, graphWalkableBig))
	}

	graphWalkableExec(t, conn, `drop index public.meaning_vectors_p_big_hnsw`)
	r = readGraphs(t, pgFile)
	big = graphOf(t, r.meaningGraphsReading, graphWalkableBig)
	if big.Present || !big.Large || big.Walkable || big.Why == "" || big.Bytes != nil || r.AllLargeWalkable {
		t.Errorf("with its graph dropped BIG is %+v and all_large_walkable %t, want no graph and no bytes, above the bound, not walkable, with why", big, r.AllLargeWalkable)
	}
	if !r.AllValidResident {
		t.Errorf("with BIG's graph dropped and SMALL's resident all_valid_resident is false, want true: no graph that is present and valid is cold")
	}
}

// TestGraphWalkableCountsCopiesAsTheSearchCountsThem: a project's partition is counted by its
// statistics where it has them, even where they are out of date, a kind they do not hold counting
// 0; the default partition is counted for each project with no partition of its own, so two
// projects of 3 copies each do not put it above a bound of 5, and one project of 6 does, where it
// has no graph and so is not walkable.
func TestGraphWalkableCountsCopiesAsTheSearchCountsThem(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows,
		`insert into public.projects values ('LOOSE1'), ('LOOSE2')`,
		`insert into public.meaning_vectors select p, 'issue', p || '-' || g, '[1,2,3]'
		   from unnest(array['LOOSE1', 'LOOSE2']) p, generate_series(1, 3) g`)

	def := graphOf(t, readGraphs(t, pgFile).meaningGraphsReading, "public.meaning_vectors_default")
	if def.CopiesFrom != "count" || !maps.Equal(def.Copies, copiesOf(3, 0)) || def.Large {
		t.Errorf("the default partition is %+v, want 3 issue copies counted for each of its two projects, not above the bound", def)
	}

	graphWalkableExec(t, conn, `insert into public.meaning_vectors select 'LOOSE1', 'issue', 'LOOSE1-' || g, '[1,2,3]' from generate_series(4, 6) g`)
	r := readGraphs(t, pgFile)
	def = graphOf(t, r.meaningGraphsReading, "public.meaning_vectors_default")
	if !maps.Equal(def.Copies, copiesOf(6, 0)) || !def.Large || def.Present || def.Walkable || def.Why == "" || r.AllLargeWalkable {
		t.Errorf("with LOOSE1 at 6 copies the default partition is %+v and all_large_walkable %t, want 6 issue copies, above the bound, no graph and not walkable", def, r.AllLargeWalkable)
	}

	graphWalkableExec(t, conn, `analyze public.meaning_vectors_p_big`)
	graphWalkableExec(t, conn, `delete from public.meaning_vectors where project_key = 'BIG' and id > 'BIG-3'`)
	big := graphOf(t, readGraphs(t, pgFile).meaningGraphsReading, graphWalkableBig)
	if big.CopiesFrom != "statistics" || !maps.Equal(big.Copies, copiesOf(6, 0)) || !big.Large {
		t.Errorf("BIG is %+v, want 6 issue copies from its statistics (8 capped at the bound and one more), above the bound", big)
	}
}

// TestGraphWalkableLeavesOutAProjectThatTheServerHides: the server gives a hidden project no
// partition, so its copies in the default one never get a graph, and a wait that counted them
// would never end.
func TestGraphWalkableLeavesOutAProjectThatTheServerHides(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows,
		`insert into public.projects values ('LOOSE')`,
		`insert into public.meaning_vectors select 'LOOSE', 'issue', 'LOOSE-' || g, '[1,2,3]' from generate_series(1, 6) g`)
	for _, c := range []struct {
		change string
		issues int64
	}{
		{`update public.projects set visibility = 'private' where key = 'LOOSE'`, 0},
		{`update public.projects set visibility = 'public' where key = 'LOOSE'`, 6},
		{`insert into public.project_privacy_preparations values ('LOOSE', 1, 'preparing')`, 0},
		{`insert into public.project_privacy_preparations values ('LOOSE', 2, 'cancelled')`, 6},
	} {
		graphWalkableExec(t, conn, c.change)
		def := graphOf(t, readGraphs(t, pgFile).meaningGraphsReading, "public.meaning_vectors_default")
		if !maps.Equal(def.Copies, copiesOf(c.issues, 0)) || def.Large != (c.issues > 0) {
			t.Errorf("after %s the default partition is %+v, want %d issue copies", c.change, def, c.issues)
		}
	}
}

// TestGraphWalkableWaitsForEachLargeGraph: -wait reads until every graph above the bound is
// walkable, and SMALL's graph, not above it, does not hold it. BIG's row, written after the first
// reading, and HUGE's, after the second, end the wait at the third, with walkable_at the newer
// row's read_at; the series holds each reading's large graphs, how many were resident and their
// bytes.
func TestGraphWalkableWaitsForEachLargeGraph(t *testing.T) {
	const huge = "public.meaning_vectors_p_huge"
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows,
		`insert into public.projects values ('HUGE');
		 create table public.meaning_vectors_p_huge partition of public.meaning_vectors for values in ('HUGE');
		 insert into public.meaning_vectors select 'HUGE', 'issue', 'HUGE-' || g, '[1,2,3]' from generate_series(1, 7) g;
		 create index meaning_vectors_p_huge_hnsw on public.meaning_vectors_p_huge using hnsw (embedding halfvec_cosine_ops)`)
	started := serverStarted(t, conn)
	bigBytes, hugeBytes := graphBytes(t, conn, graphWalkableBig+"_hnsw"), graphBytes(t, conn, huge+"_hnsw")
	var hugeAt time.Time
	opens := 0
	real := openPGStats
	openPGStats = func(ctx context.Context, url string) (pgStatsDB, error) {
		opens++
		switch opens {
		case 2:
			recordResident(t, conn, graphWalkableBig)
		case 3:
			hugeAt = recordResident(t, conn, huge)
		}
		return real(ctx, url)
	}
	t.Cleanup(func() { openPGStats = real })

	f, _, err := runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "20s", "-interval", "20ms")
	if err != nil {
		t.Fatalf("graph-walkable -wait: %v", err)
	}
	if f.Readings != 3 || f.NoLargeGraph || !f.AllLargeWalkable || f.AllValidResident || f.GaveUp != "" {
		t.Errorf("the wait ended after %d readings, no_large_graph %t, all_large_walkable %t, all_valid_resident %t, gave_up %q; want 3 readings ending at HUGE's row with SMALL still cold", f.Readings, f.NoLargeGraph, f.AllLargeWalkable, f.AllValidResident, f.GaveUp)
	}
	if f.WalkableAt == nil || !f.WalkableAt.Equal(hugeAt) {
		t.Errorf("walkable_at is %v, want HUGE's row's read_at %s", f.WalkableAt, hugeAt)
	}
	seconds := hugeAt.Sub(started).Seconds()
	if f.SecondsFromStart == nil || math.Abs(*f.SecondsFromStart-seconds) > 1e-6 {
		t.Errorf("seconds_from_start is %v, want %f", f.SecondsFromStart, seconds)
	}
	if f.LargeGraphBytes == nil || *f.LargeGraphBytes != bigBytes+hugeBytes {
		t.Errorf("large_graph_bytes is %v, want BIG's and HUGE's graphs' %d", shown(f.LargeGraphBytes), bigBytes+hugeBytes)
	}
	if want := float64(bigBytes+hugeBytes) / seconds; f.ColdReadBytesPerS == nil || math.Abs(*f.ColdReadBytesPerS-want) > want*1e-9 {
		t.Errorf("cold_read_bytes_per_s is %v, want %d bytes over %f s, %f", shown(f.ColdReadBytesPerS), bigBytes+hugeBytes, seconds, want)
	}
	want := []graphWalkableStep{
		{Large: 2, LargeResident: 0, LargeResidentBytes: 0},
		{Large: 2, LargeResident: 1, LargeResidentBytes: bigBytes},
		{Large: 2, LargeResident: 2, LargeResidentBytes: bigBytes + hugeBytes},
	}
	if len(f.Series) != len(want) {
		t.Fatalf("the series is %+v, want one entry for each of the 3 readings", f.Series)
	}
	for i, s := range f.Series {
		at := s.ReadAt
		s.ReadAt = time.Time{}
		if s != want[i] {
			t.Errorf("reading %d of the series is %+v, want %+v", i+1, s, want[i])
		}
		if i > 0 && !at.After(f.Series[i-1].ReadAt) || i == len(want)-1 && !at.Equal(f.ReadAt) {
			t.Errorf("reading %d of the series was read at %s, want after the one before it, and the last at the file's read_at %s", i+1, at, f.ReadAt)
		}
	}
}

// TestGraphWalkableWaitsForNothingWithNoLargeGraph: where no graph is above the bound, every
// partition is read exactly, so -wait answers at its first reading with walkable_at that reading's
// read_at, though no graph is resident.
func TestGraphWalkableWaitsForNothingWithNoLargeGraph(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	started := serverStarted(t, conn)
	f, _, err := runGraphWalkableAgainst(t, pgFile, "-bound", "comment_block>8,issue>8", "-wait", "-timeout", "20s", "-interval", "20ms")
	if err != nil {
		t.Fatalf("graph-walkable -wait: %v", err)
	}
	if f.Readings != 1 || !f.NoLargeGraph || f.AllValidResident || f.WalkableAt == nil || !f.WalkableAt.Equal(f.ReadAt) {
		t.Errorf("the wait read %d times, no_large_graph %t, all_valid_resident %t, walkable_at %v; want one reading, no large graph, no graph resident and walkable_at its read_at %s", f.Readings, f.NoLargeGraph, f.AllValidResident, f.WalkableAt, f.ReadAt)
	}
	if want := f.ReadAt.Sub(started).Seconds(); f.SecondsFromStart == nil || math.Abs(*f.SecondsFromStart-want) > 1e-6 {
		t.Errorf("seconds_from_start is %v, want %f", f.SecondsFromStart, want)
	}
	if f.LargeGraphBytes != nil || f.ColdReadBytesPerS != nil {
		t.Errorf("with no large graph large_graph_bytes is %v and cold_read_bytes_per_s %v, want both null", shown(f.LargeGraphBytes), shown(f.ColdReadBytesPerS))
	}
}

// TestColdReadRateIsTheLargeGraphsBytesOverTheTimeToTheirRecord: the rate is the large graphs'
// bytes, a small graph's left out, over the seconds from the server's start; it is null with no
// time to divide by, and both are null with no large graph.
func TestColdReadRateIsTheLargeGraphsBytesOverTheTimeToTheirRecord(t *testing.T) {
	graphs := []meaningGraph{
		{Graph: "public.meaning_vectors_p_a_hnsw", Large: true, Bytes: new(int64(600 << 20))},
		{Graph: "public.meaning_vectors_p_b_hnsw", Large: true, Bytes: new(int64(400 << 20))},
		{Graph: "public.meaning_vectors_p_c_hnsw", Large: false, Bytes: new(int64(50 << 20))},
	}
	for _, tc := range []struct {
		graphs  []meaningGraph
		seconds float64
		bytes   *int64
		rate    *float64
	}{
		{graphs, 100, new(int64(1000 << 20)), new(float64(10 << 20))},
		{graphs, 0, new(int64(1000 << 20)), nil},
		{graphs, -3, new(int64(1000 << 20)), nil},
		{graphs[2:], 100, nil, nil},
	} {
		bytes, rate := coldReadRate(tc.graphs, tc.seconds)
		if shown(bytes) != shown(tc.bytes) || (rate == nil) != (tc.rate == nil) || rate != nil && *rate != *tc.rate {
			t.Errorf("coldReadRate of %d graphs over %v s is %v bytes at %v, want %v at %v", len(tc.graphs), tc.seconds, shown(bytes), shown(rate), shown(tc.bytes), shown(tc.rate))
		}
	}
}

// TestGraphWalkableGivesUpNamingEachColdLargeGraph: a wait that ends at -timeout before BIG's graph
// is walkable fails naming BIG's graph and not SMALL's, and writes its last reading with
// walkable_at null and gave_up "timeout".
func TestGraphWalkableGivesUpNamingEachColdLargeGraph(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	code, stderr, f, raw := runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "2s", "-interval", "100ms")
	if code != 1 || !strings.Contains(stderr, graphWalkableBig+"_hnsw") || strings.Contains(stderr, graphWalkableSmall+"_hnsw") {
		t.Errorf("the wait exited %d with %q, want 1 and an error naming BIG's graph and not SMALL's", code, stderr)
	}
	if raw == nil {
		t.Fatal("the wait wrote no file")
	}
	if f.GaveUp != "timeout" || f.WalkableAt != nil || f.SecondsFromStart != nil || f.Readings < 1 || f.AllLargeWalkable {
		t.Errorf("gave_up %q, walkable_at %v, seconds_from_start %v after %d readings, all_large_walkable %t; want timeout, both null, a reading and BIG cold", f.GaveUp, f.WalkableAt, f.SecondsFromStart, f.Readings, f.AllLargeWalkable)
	}
	if f.LargeGraphBytes != nil || f.ColdReadBytesPerS != nil || f.LastProgressAt != nil || f.StallAfter != nil {
		t.Errorf("a wait with no -stall-log that gave up wrote large_graph_bytes %v, cold_read_bytes_per_s %v, last_progress_at %v and stall_after %v, want all null", shown(f.LargeGraphBytes), shown(f.ColdReadBytesPerS), f.LastProgressAt, shown(f.StallAfter))
	}
	if !strings.Contains(string(raw), `"walkable_at": null`) {
		t.Errorf("the file holds no walkable_at null: %s", raw)
	}
}

func runGraphWalkableCommand(t *testing.T, pgFile string, extra ...string) (int, string, graphWalkableOut, []byte) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "graph-walkable.json")
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen(append([]string{"graph-walkable", "-pg-file", pgFile, "-out", out}, testGraphKindsFileFor(t, extra)...), &stdout, &stderr)
	raw, err := os.ReadFile(out)
	if err != nil {
		return code, stderr.String(), graphWalkableOut{}, nil
	}
	var f graphWalkableOut
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%s is not JSON: %v: %s", out, err, raw)
	}
	return code, stderr.String(), f, raw
}

func stallLogLine(at time.Time, blocks int) string {
	return fmt.Sprintf(`dispatch-5d9c: time=%s level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[BIG] cold=[] blocks=%d windows=8 took=1.5s bound_passed=false`,
		at.UTC().Format("2006-01-02T15:04:05.000Z07:00"), blocks)
}

func stallSessionLine(at time.Time, sequential, probe int) string {
	return fmt.Sprintf(`dispatch-5d9c: time=%s level=INFO msg="dispatch: meaning vector prewarm session read" pass=1 session=0 scope=graphs sequential_bytes=%d sequential_seconds=1 probe_bytes=%d probe_seconds=0 read_bytes=%d read_ms=1 graphs_recorded=0 graphs_left=1`,
		at.UTC().Format("2006-01-02T15:04:05.000Z07:00"), sequential, probe, sequential+probe)
}

func stallUncountedLine(at time.Time) string {
	return strings.Replace(stallSessionLine(at, 0, 0), "graphs_left=1", "graphs_left=-1", 1)
}

func stallUnreadLine(at time.Time) string {
	return strings.Replace(stallSessionLine(at, 0, 0), "read_bytes=0 read_ms=1", `read_error="read the prewarm's reads: unexpected EOF"`, 1)
}

// TestGraphWalkableGivesUpWhenThePrewarmStalls: the prewarm's last progress is the later of the
// wait's start and its newest pass-end line that read blocks, or session line that read sequential
// or probe bytes. With no such line, a stall log that does not exist yet, a pass or a session line
// that read nothing or a pass from before the wait, the wait gives up "stalled" once a reading is
// -stall-after past the wait's start, naming BIG's graph and that time; a line that read after it
// keeps the wait until BIG's graph is walkable. The two lines of a pass that a restart of the
// database cut off, one with no count of the graphs left and one with no count of its reads, are
// such lines that read nothing: they end no wait before its limit, and hide no later progress.
func TestGraphWalkableGivesUpWhenThePrewarmStalls(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	dir := t.TempDir()
	now := time.Now()
	for _, tc := range []struct {
		name, log string
	}{
		{"no stall log yet", ""},
		{"a pass that read nothing", stallLogLine(now.Add(time.Hour), 0) + "\n"},
		{"a session line that read nothing", stallSessionLine(now.Add(time.Hour), 0, 0) + "\n"},
		{"a pass that counted no graphs", stallUncountedLine(now.Add(time.Hour)) + "\n"},
		{"a pass that counted no reads", stallUnreadLine(now.Add(time.Hour)) + "\n"},
		{"a pass before the wait", stallLogLine(now.Add(-time.Hour), 1024) + "\n"},
	} {
		stallLog := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-")+".txt")
		if tc.log != "" {
			if err := os.WriteFile(stallLog, []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		before := time.Now()
		code, stderr, f, raw := runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "20s", "-interval", "50ms",
			"-stall-log", stallLog, "-stall-after", "300ms")
		after := time.Now()
		if raw == nil {
			t.Fatalf("%s: the wait wrote no file; it exited %d with %q", tc.name, code, stderr)
		}
		if f.GaveUp != "stalled" || code != 1 || f.WalkableAt != nil || f.StallAfter == nil || *f.StallAfter != "300ms" {
			t.Errorf("%s: the wait exited %d with gave_up %q, walkable_at %v and stall_after %v, want 1, stalled, null and 300ms", tc.name, code, f.GaveUp, f.WalkableAt, shown(f.StallAfter))
		}
		if f.LastProgressAt == nil || f.LastProgressAt.Before(before) || f.LastProgressAt.After(after) {
			t.Errorf("%s: last_progress_at is %v, want the wait's start, between %s and %s", tc.name, f.LastProgressAt, before, after)
		} else if !strings.Contains(stderr, graphWalkableBig+"_hnsw") || !strings.Contains(stderr, f.LastProgressAt.Format(time.RFC3339Nano)) {
			t.Errorf("%s: the wait's error is %q, want it to name BIG's graph and the last progress %s", tc.name, stderr, f.LastProgressAt.Format(time.RFC3339Nano))
		}
	}

	opens := 0
	real := openPGStats
	openPGStats = func(ctx context.Context, url string) (pgStatsDB, error) {
		if opens++; opens == 8 {
			recordResident(t, conn, graphWalkableBig)
		}
		return real(ctx, url)
	}
	t.Cleanup(func() { openPGStats = real })
	progress := now.Add(time.Hour).Truncate(time.Millisecond)
	for name, line := range map[string]string{
		"a pass that read blocks":          stallLogLine(progress, 1024),
		"a session line that read a probe": stallSessionLine(progress, 0, 8192),
		"a read after two that were cut":   stallUncountedLine(now) + "\n" + stallUnreadLine(now) + "\n" + stallSessionLine(progress, 8192, 0),
	} {
		stallLog := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".txt")
		if err := os.WriteFile(stallLog, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		graphWalkableExec(t, conn, `delete from public.meaning_vectors_residency`)
		opens = 0
		code, stderr, f, _ := runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "20s", "-interval", "50ms",
			"-stall-log", stallLog, "-stall-after", "100ms")
		if code != 0 || f.Readings != 8 || f.WalkableAt == nil || f.LastProgressAt == nil || !f.LastProgressAt.Equal(progress) {
			t.Errorf("with %s the wait exited %d (%q) after %d readings, walkable_at %v, last_progress_at %v; want 0 after 8 readings with the line's time %s", name, code, stderr, f.Readings, f.WalkableAt, f.LastProgressAt, progress)
		}
	}
}

// TestGraphWalkableStopsOnAStallLogItCannotRead: a stall log holding a pass-end line the prewarm's
// parser refuses ends the wait at once, exit 4, with gave_up "stall-log" and the error, rather than
// reading as a stall; a last line still being written, with no newline yet, is not read.
func TestGraphWalkableStopsOnAStallLogItCannotRead(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	dir := t.TempDir()
	partial := filepath.Join(dir, "partial.txt")
	unfinished := stallLogLine(time.Now(), 1)
	unfinished = unfinished[:strings.Index(unfinished, "blocks=")]
	if err := os.WriteFile(partial, []byte(stallLogLine(time.Now().Add(time.Hour), 1024)+"\n"+unfinished), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr, f, _ := runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "300ms", "-interval", "50ms", "-stall-log", partial)
	if code != 1 || f.GaveUp != "timeout" || f.StallLogError != "" {
		t.Errorf("with an unfinished last line the wait exited %d (%q) with gave_up %q and stall_log_error %q, want it read past to the timeout", code, stderr, f.GaveUp, f.StallLogError)
	}

	renamed := filepath.Join(dir, "renamed.txt")
	line := strings.Replace(stallLogLine(time.Now(), 1024), "blocks=", "pages=", 1)
	if err := os.WriteFile(renamed, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr, f, _ = runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "20s", "-interval", "50ms", "-stall-log", renamed)
	if code != 4 || f.GaveUp != "stall-log" || f.Readings != 1 || !strings.Contains(f.StallLogError, "blocks") || !strings.Contains(stderr, renamed) {
		t.Errorf("with a pass-end line of no blocks the wait exited %d (%q) after %d readings with gave_up %q and stall_log_error %q, want 4 at the first reading, stall-log, and an error naming blocks", code, stderr, f.Readings, f.GaveUp, f.StallLogError)
	}

	mixed := filepath.Join(dir, "mixed.txt")
	if err := os.WriteFile(mixed, []byte(stallLogLine(time.Now(), 1024)+"\n"+stallSessionLine(time.Now(), 1024, 0)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr, f, _ = runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "20s", "-interval", "50ms", "-stall-log", mixed)
	if code != 4 || f.GaveUp != "stall-log" || !strings.Contains(f.StallLogError, "session read") {
		t.Errorf("with pass-end and session lines both the wait exited %d (%q) with gave_up %q and stall_log_error %q, want 4, stall-log, and an error naming both", code, stderr, f.GaveUp, f.StallLogError)
	}
}

// TestGraphWalkableGivesUpLateAtTheDeadline: a reading past -deadline with BIG's graph cold ends
// the wait with exit 3 and gave_up "late", naming BIG's graph; a reading past it with BIG's graph
// walkable ends the wait walkable.
func TestGraphWalkableGivesUpLateAtTheDeadline(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	code, stderr, f, raw := runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-deadline", "2000-01-01T00:00:00Z", "-interval", "50ms")
	if raw == nil || code != 3 || f.GaveUp != "late" || f.WalkableAt != nil || f.Readings != 1 || !strings.Contains(stderr, graphWalkableBig+"_hnsw") {
		t.Errorf("past the deadline the wait exited %d (%q) after %d readings with gave_up %q and walkable_at %v, want 3 at the first reading, late, null, naming BIG's graph", code, stderr, f.Readings, f.GaveUp, f.WalkableAt)
	}
	recordResident(t, conn, graphWalkableBig)
	code, stderr, f, _ = runGraphWalkableCommand(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-deadline", "2000-01-01T00:00:00Z", "-interval", "50ms")
	if code != 0 || f.GaveUp != "" || f.WalkableAt == nil {
		t.Errorf("with BIG walkable past the deadline the wait exited %d (%q) with gave_up %q and walkable_at %v, want it walkable", code, stderr, f.GaveUp, f.WalkableAt)
	}
}

// TestGraphWalkableIsUnmeasuredWithoutTheTables: a database with no meaning_vectors, or with no
// residency tables, is read as unmeasured, never as walkable, and a wait on it gives up.
func TestGraphWalkableIsUnmeasuredWithoutTheTables(t *testing.T) {
	for name, sql := range map[string][]string{
		"no meaning_vectors":  nil,
		"no residency tables": {graphWalkableSchema, graphWalkableRows},
	} {
		pgFile, _ := graphWalkableDB(t, sql...)
		f := readGraphs(t, pgFile)
		if f.Unmeasured == "" || f.AllLargeWalkable || f.AllValidResident || len(f.Graphs) != 0 {
			t.Errorf("%s: the reading is unmeasured %q, all_large_walkable %t, all_valid_resident %t, graphs %+v; want unmeasured with why and nothing walkable", name, f.Unmeasured, f.AllLargeWalkable, f.AllValidResident, f.Graphs)
		}
		f, _, err := runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds, "-wait", "-timeout", "200ms", "-interval", "50ms")
		if err == nil || f.WalkableAt != nil || f.NoLargeGraph || f.GaveUp != "timeout" {
			t.Errorf("%s: the wait ended with %v, walkable_at %v, no_large_graph %t, gave_up %q; want it to give up at -timeout", name, err, f.WalkableAt, f.NoLargeGraph, f.GaveUp)
		}
	}
}

// TestGraphWalkableRefusesBadFlags: the flags are judged before any connection.
func TestGraphWalkableRefusesBadFlags(t *testing.T) {
	real := openPGStats
	openPGStats = func(context.Context, string) (pgStatsDB, error) {
		t.Error("graph-walkable connected before it refused its flags")
		return nil, errors.New("no connection")
	}
	t.Cleanup(func() { openPGStats = real })
	pgFile := credentialFileAt(t, "pg-url", "postgres://u:p@127.0.0.1:5432/dispatch\n")
	out := filepath.Join(t.TempDir(), "graph-walkable.json")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-out", out}, "-pg-file"},
		{[]string{"-pg-file", pgFile}, "-out"},
		{[]string{"-pg-file", pgFile, "-out", out}, "-bound is required"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>-1"}, "-bound"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue=5"}, "-bound"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issues>=5100"}, "-bound"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-bound", "issue>=6"}, "-bound"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-wait"}, "-stall-log"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-timeout", "1m"}, "-wait"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-stall-log", out + ".log"}, "-wait"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-deadline", "2026-12-23T00:00:00Z"}, "-wait"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-wait", "-timeout", "1m", "-interval", "0s"}, "-interval"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-wait", "-stall-log", out + ".log", "-stall-after", "0s"}, "-stall-after"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-wait", "-deadline", "tomorrow"}, "-deadline"},
		{[]string{"-pg-file", pgFile, "-out", out, "-bound", "issue>5", "-wait", "-timeout", "1m", "-start-bound", "6h"}, "start-bound"},
		{[]string{"-pg-file", pgFile, "-out", out, "extra"}, "extra"},
		{[]string{"-pg-file", credentialFileAt(t, "not-a-url", "dispatch\n"), "-out", out, "-bound", "issue>5"}, "not a Postgres URL"},
	} {
		if err := runGraphWalkable(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("runGraphWalkable(%v): want an error naming %q, got %v", tc.args, tc.want, err)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused command wrote %s", out)
	}
}

// TestGraphWalkableJudgesEachKindByItsOwnBound: a partition is large by its kind's own bound and
// comparison. At issue>=5100 and message_block>=11669, a partition of 6,000 issue copies is large
// and one of 6,000 message_block copies is not; a partition of exactly 6,590 ask_part copies is
// large at ask_part>=6590 and not at ask_part>6590. The reading records the bounds it judged by.
func TestGraphWalkableJudgesEachKindByItsOwnBound(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema,
		`insert into public.projects values ('ISSUES'), ('MESSAGES'), ('ASKS');
		 create table public.meaning_vectors_p_issues partition of public.meaning_vectors for values in ('ISSUES');
		 create table public.meaning_vectors_p_messages partition of public.meaning_vectors for values in ('MESSAGES');
		 create table public.meaning_vectors_p_asks partition of public.meaning_vectors for values in ('ASKS');
		 insert into public.meaning_vectors select 'ISSUES', 'issue', 'I-' || g, '[1,2,3]' from generate_series(1, 6000) g;
		 insert into public.meaning_vectors select 'MESSAGES', 'message_block', 'M-' || g, '[1,2,3]' from generate_series(1, 6000) g;
		 insert into public.meaning_vectors select 'ASKS', 'ask_part', 'A-' || g, '[1,2,3]' from generate_series(1, 6590) g`)
	for _, tc := range []struct {
		asks      string
		asksLarge bool
	}{{"ask_part>=6590", true}, {"ask_part>6590", false}} {
		f, raw, err := runGraphWalkableAgainst(t, pgFile, "-bound", "issue>=5100,message_block>=11669", "-bound", tc.asks)
		if err != nil || raw == nil {
			t.Fatalf("%s: graph-walkable: %v, wrote %q", tc.asks, err, raw)
		}
		issues := graphOf(t, f.meaningGraphsReading, "public.meaning_vectors_p_issues")
		messages := graphOf(t, f.meaningGraphsReading, "public.meaning_vectors_p_messages")
		asks := graphOf(t, f.meaningGraphsReading, "public.meaning_vectors_p_asks")
		if !issues.Large || issues.Copies["issue"] != 5101 {
			t.Errorf("%s: the issues partition is %+v, want 5,101 issue copies (6,000 capped at the bound and one more), large at >=5100", tc.asks, issues)
		}
		if messages.Large || messages.Copies["message_block"] != 6000 {
			t.Errorf("%s: the messages partition is %+v, want 6,000 message_block copies, not large at >=11669", tc.asks, messages)
		}
		if asks.Large != tc.asksLarge || asks.Copies["ask_part"] != 6590 {
			t.Errorf("%s: the asks partition is %+v, want 6,590 ask_part copies, large %t", tc.asks, asks, tc.asksLarge)
		}
		if f.Bounds["issue"] != (meaningBound{Bound: 5100, LargeWhen: ">="}) || f.Bounds["message_block"] != (meaningBound{Bound: 11669, LargeWhen: ">="}) || len(f.Bounds) != 3 {
			t.Errorf("%s: the reading records bounds %v, want the three given", tc.asks, f.Bounds)
		}
	}
}

// TestGraphWalkableRefusesAKindWithNoBound: a catalog holding copies of a kind -bound names no bound
// for is refused, naming the kind, with exit 4 and no file, by a reading and by a wait.
func TestGraphWalkableRefusesAKindWithNoBound(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	for _, wait := range [][]string{nil, {"-wait", "-timeout", "20s", "-interval", "50ms"}} {
		code, stderr, _, raw := runGraphWalkableCommand(t, pgFile, append([]string{"-bound", "issue>5"}, wait...)...)
		if code != 4 || raw != nil || !strings.Contains(stderr, "comment_block") {
			t.Errorf("%v: with no bound for comment_block the command exited %d (%q) and wrote %q, want 4, an error naming comment_block and no file", wait, code, stderr, raw)
		}
	}
}

const graphWalkablePerKindSchema = `alter table public.meaning_vectors add column embedding_prefix halfvec(3);
alter table public.meaning_vectors add column document_bits bit(8);
alter table public.meaning_vectors add column comment_bits bit(8);
alter table public.meaning_vectors_residency drop constraint meaning_vectors_residency_pkey;
alter table public.meaning_vectors_residency add primary key (graph_oid);`

const graphWalkableKindBounds = `{
  "issue":{"key":"issue","column":"embedding_prefix","predicate":"kind = 'issue'","bound":5,"large_when":">="},
  "ask_part":{"key":"ask","column":"embedding_prefix","predicate":"kind = 'ask_part'","bound":9,"large_when":">="},
  "message_block":{"key":"message","column":"embedding_prefix","predicate":"kind = 'message_block'","bound":4,"large_when":">="},
  "document_block":{"key":"document","column":"document_bits","predicate":"","bound":3,"large_when":">"},
  "comment_block":{"key":"comment","column":"comment_bits","predicate":"","bound":9,"large_when":">"}
}`

func perKindBounds(t *testing.T) meaningGraphKinds {
	t.Helper()
	kinds := meaningGraphKinds{}
	if err := json.Unmarshal([]byte(graphWalkableKindBounds), &kinds); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func recordGraphResident(t *testing.T, conn *pgx.Conn, graph string) {
	t.Helper()
	graphWalkableExec(t, conn, `insert into public.meaning_vectors_residency_epochs (epoch, server_started)
		values (gen_random_uuid(), pg_postmaster_start_time()) on conflict (singleton) do nothing`)
	_, err := conn.Exec(context.Background(), `insert into public.meaning_vectors_residency
		(partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
		select i.indrelid, pg_relation_filenode(i.indrelid), i.indexrelid, pg_relation_filenode(i.indexrelid), e.epoch, clock_timestamp()
		from pg_index i cross join public.meaning_vectors_residency_epochs e where i.indexrelid = $1::regclass
		on conflict (graph_oid) do update set graph_filenode = excluded.graph_filenode, read_at = excluded.read_at`, graph)
	if err != nil {
		t.Fatal(err)
	}
}

func graphJSON(t *testing.T, r meaningGraphsReading, name string) map[string]json.RawMessage {
	t.Helper()
	for _, g := range r.Graphs {
		if g.Graph == name {
			raw, err := json.Marshal(g)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			return fields
		}
	}
	t.Fatalf("no graph %s in %+v", name, r.Graphs)
	return nil
}

func TestGraphWalkableReadsSeveralKindsOnOnePartition(t *testing.T) {
	_, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkablePerKindSchema,
		`insert into public.projects values ('BIG');
		create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
		insert into public.meaning_vectors
			select 'BIG', k, k || g, '[1,2,3]', '[1,2,3]', B'01010101', B'10101010'
			from unnest(array['issue','ask_part','message_block','document_block','comment_block']) k, generate_series(1, 6) g;
		create index meaning_vectors_p_big_ask_hnsw on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'issue';
		create index arbitrary_ask_graph on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'ask_part';
		create index arbitrary_message_graph on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'message_block';
		create index arbitrary_document_graph on public.meaning_vectors_p_big using hnsw (document_bits bit_hamming_ops);
		create index arbitrary_comment_graph on public.meaning_vectors_p_big using hnsw (comment_bits bit_hamming_ops);
		create index misleading_hnsw on public.meaning_vectors_p_big (kind);`)
	recordGraphResident(t, conn, "public.meaning_vectors_p_big_ask_hnsw")
	recordGraphResident(t, conn, "public.arbitrary_document_graph")
	read := func() meaningGraphsReading {
		t.Helper()
		r, err := readMeaningGraphs(context.Background(), conn, perKindBounds(t))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := read()
	if len(r.Graphs) != 6 {
		t.Fatalf("graphs = %+v, want five independent HNSW graphs and the graph-less default partition", r.Graphs)
	}
	for _, want := range []struct {
		name, kind, key string
		bound           int64
		large, resident bool
	}{
		{"meaning_vectors_p_big_ask_hnsw", "issue", "issue", 5, true, true},
		{"arbitrary_ask_graph", "ask_part", "ask", 9, false, false},
		{"arbitrary_message_graph", "message_block", "message", 4, true, false},
		{"arbitrary_document_graph", "document_block", "document", 3, true, true},
		{"arbitrary_comment_graph", "comment_block", "comment", 9, false, false},
	} {
		fields := graphJSON(t, r, "public."+want.name)
		var bound meaningBound
		if err := json.Unmarshal(fields["bound"], &bound); err != nil {
			t.Fatal(err)
		}
		if string(fields["kind"]) != strconv.Quote(want.kind) || string(fields["kind_key"]) != strconv.Quote(want.key) ||
			bound.Bound != want.bound || string(fields["large"]) != strconv.FormatBool(want.large) ||
			string(fields["resident"]) != strconv.FormatBool(want.resident) {
			t.Errorf("%s = %s, want kind %s (%s), bound %d, large %t, resident %t", want.name, fields, want.kind, want.key, want.bound, want.large, want.resident)
		}
	}
	if r.AllLargeWalkable || r.AllValidResident {
		t.Fatalf("a cold large message graph was ignored: %+v", r)
	}
	recordGraphResident(t, conn, "public.arbitrary_message_graph")
	if r = read(); !r.AllLargeWalkable || r.AllValidResident {
		t.Fatalf("small cold ask/comment graphs changed the large-graph wait: %+v", r)
	}
	graphWalkableExec(t, conn, `reindex index public.meaning_vectors_p_big_ask_hnsw`)
	if r = read(); r.AllLargeWalkable {
		t.Fatal("reindexing one resident graph left all graphs walkable")
	}
}

func TestGraphWalkableReportsUnmatchedKindsAsUnknown(t *testing.T) {
	_, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkablePerKindSchema,
		`insert into public.projects values ('BIG');
		create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
		create index meaning_vectors_p_big_issue_hnsw on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'future_kind';
		create index extra_unfiltered_graph on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops);
		create index wrong_column_graph on public.meaning_vectors_p_big using hnsw (embedding halfvec_cosine_ops) where kind = 'issue';`)
	r, err := readMeaningGraphs(context.Background(), conn, perKindBounds(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"meaning_vectors_p_big_issue_hnsw", "extra_unfiltered_graph", "wrong_column_graph"} {
		fields := graphJSON(t, r, "public."+name)
		if string(fields["kind"]) != `"unknown"` || string(fields["bound"]) != "null" || len(fields["unmeasured"]) == 0 {
			t.Errorf("%s = %s, want unknown kind, no bound and why", name, fields)
		}
	}
	if r.AllLargeWalkable {
		t.Fatal("unknown graph kinds ended the graph wait as walkable")
	}
}

func TestGraphWalkableKeepsASingleUnfilteredGraphForAllKinds(t *testing.T) {
	_, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	recordResident(t, conn, graphWalkableBig)
	r, err := readMeaningGraphs(context.Background(), conn, perKindBounds(t))
	if err != nil {
		t.Fatal(err)
	}
	fields := graphJSON(t, r, graphWalkableBig+"_hnsw")
	if string(fields["kind"]) != `"all"` || string(fields["predicate"]) != `""` || string(fields["bound"]) != "null" ||
		string(fields["walkable"]) != "true" || string(fields["large"]) != "true" {
		t.Fatalf("the single unfiltered graph = %s, want all kinds with their separate bounds, large and walkable", fields)
	}
}

func TestGraphWalkableIgnoresUnusableReindexTwins(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkablePerKindSchema,
		`insert into public.projects values ('BIG');
		create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
		insert into public.meaning_vectors select 'BIG', 'issue', g::text, '[1,2,3]', '[1,2,3]', null, null from generate_series(1, 6) g;
		create index live_issue on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'issue';`)
	recordGraphResident(t, conn, "public.live_issue")
	dsnBytes, err := os.ReadFile(pgFile)
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := pgx.Connect(context.Background(), strings.TrimSpace(string(dsnBytes)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Close(context.Background()) }()
	tx, err := blocker.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `update public.meaning_vectors_p_big set id = id where id = '1'`); err != nil {
		t.Fatal(err)
	}
	graphWalkableExec(t, conn, `set lock_timeout = '200ms'`)
	_, buildErr := conn.Exec(context.Background(), `create index concurrently live_issue_ccnew on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'issue'`)
	graphWalkableExec(t, conn, `reset lock_timeout`)
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if buildErr == nil {
		t.Fatal("expected concurrent twin build to fail under lock_timeout")
	}
	var twinValid bool
	if err := conn.QueryRow(context.Background(), `select i.indisvalid from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = 'live_issue_ccnew'`).Scan(&twinValid); err != nil {
		t.Fatalf("expected invalid twin live_issue_ccnew in pg_index: %v", err)
	}
	if twinValid {
		t.Fatal("expected live_issue_ccnew to have indisvalid = false")
	}
	r, err := readMeaningGraphs(context.Background(), conn, perKindBounds(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Graphs) != 2 || !r.AllLargeWalkable {
		t.Fatalf("an unusable twin changed the live graph's reading: %+v", r)
	}
	graphWalkableExec(t, conn, `drop index public.live_issue`)
	r, err = readMeaningGraphs(context.Background(), conn, perKindBounds(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.AllLargeWalkable {
		t.Fatal("an invalid twin alone was treated as a usable graph")
	}
	for _, g := range r.Graphs {
		if g.Graph == "public.live_issue_ccnew" || g.Present || g.Walkable {
			t.Fatalf("the invalid twin alone became a graph entry: %+v", g)
		}
	}
}

func TestGraphWalkableRequiresTheServerKindsRecord(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	out := filepath.Join(t.TempDir(), "graphs.json")
	for _, extra := range [][]string{nil, {"-graph-kinds", filepath.Join(t.TempDir(), "absent.json")}} {
		err := runGraphWalkable(append([]string{"-pg-file", pgFile, "-out", out, "-bound", graphWalkableBounds}, extra...))
		if err == nil || !strings.Contains(err.Error(), "-graph-kinds") {
			t.Fatalf("graph-walkable %v returned %v, want the missing server-kind record refused", extra, err)
		}
	}
}

func TestGraphWalkableFindsAKindWhoseGraphIsMissing(t *testing.T) {
	_, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkablePerKindSchema,
		`insert into public.projects values ('BIG');
		create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
		insert into public.meaning_vectors select 'BIG', k, k || g, '[1,2,3]', '[1,2,3]', null, null
			from unnest(array['issue','message_block']) k, generate_series(1, 6) g;
		create index only_issue on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'issue';`)
	recordGraphResident(t, conn, "public.only_issue")
	r, err := readMeaningGraphs(context.Background(), conn, perKindBounds(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.AllLargeWalkable {
		t.Fatal("the issue graph hid a large message kind with no graph")
	}
	missing := false
	for _, g := range r.Graphs {
		raw, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		if g.Partition == graphWalkableBig && strings.Contains(string(raw), `"kind":"message_block"`) {
			missing = !g.Present && g.Large && !g.Walkable && g.Why != ""
		}
	}
	if !missing {
		t.Fatalf("no missing large message graph in %+v", r.Graphs)
	}
}

func TestGraphWalkableWaitRefusesAnUnknownKind(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkablePerKindSchema,
		`insert into public.projects values ('BIG');
		 create table public.meaning_vectors_p_big partition of public.meaning_vectors for values in ('BIG');
		 insert into public.meaning_vectors select 'BIG', 'issue', g::text, '[1,2,3]', '[1,2,3]', null, null from generate_series(1, 6) g;
		 create index unknown_kind_graph on public.meaning_vectors_p_big using hnsw (embedding_prefix halfvec_cosine_ops) where kind = 'retired_kind';`)
	kindsFile := filepath.Join(t.TempDir(), "graph-kinds.json")
	if err := os.WriteFile(kindsFile, []byte(`{"bounds":`+graphWalkableKindBounds+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr, f, _ := runGraphWalkableCommand(t, pgFile, "-bound", "issue>=5,ask_part>=9,message_block>=4,document_block>3,comment_block>9",
		"-graph-kinds", kindsFile, "-wait", "-timeout", "20s", "-interval", "20ms")
	if code != 4 || f.GaveUp != graphWaitUnknownKind || f.WalkableAt != nil || !strings.Contains(stderr, "public.unknown_kind_graph") {
		t.Fatalf("wait on unknown-kind graph exited %d (%q), output %+v; want exit 4, gave_up %q naming public.unknown_kind_graph",
			code, stderr, f, graphWaitUnknownKind)
	}
}

func TestGraphWalkableImageCopyRefusesUnrecordedResidencyWithoutWaiting(t *testing.T) {
	pgFile, _ := graphWalkableDB(t, graphWalkableSchema, graphWalkableRows)
	copyFile := filepath.Join(t.TempDir(), "copy.json")
	if err := os.WriteFile(copyFile, []byte(`{"image_migrated":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	out, raw, err := runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds,
		"-copy-meta", copyFile, "-wait", "-timeout", "5s", "-interval", "10ms")
	if err == nil || len(raw) == 0 || out.Readings != 1 || out.GaveUp != "unmeasured" ||
		out.WalkableAt != nil || out.AllLargeWalkable || out.AllValidResident ||
		!strings.Contains(out.Unmeasured, "not measured: this server keeps no such record") {
		t.Fatalf("unrecorded residency: %+v, %v", out, err)
	}
}

func TestGraphWalkableImageCopyNeedsFreshResidencyAfterRestart(t *testing.T) {
	pgFile, conn := graphWalkableDB(t, graphWalkableSchema, graphWalkableResidencySchema, graphWalkableRows)
	copyFile := filepath.Join(t.TempDir(), "copy.json")
	if err := os.WriteFile(copyFile, []byte(`{"image_migrated":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	recordResident(t, conn, graphWalkableBig)
	graphWalkableExec(t, conn, `update meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time() - interval '1 day'`)
	out, _, err := runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds,
		"-copy-meta", copyFile, "-wait", "-timeout", "30ms", "-interval", "10ms")
	if err == nil || out.WalkableAt != nil || out.AllLargeWalkable {
		t.Fatalf("previous-start residency accepted: %+v, %v", out, err)
	}
	graphWalkableExec(t, conn, `update meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time()`)
	recordResident(t, conn, graphWalkableBig)
	out, _, err = runGraphWalkableAgainst(t, pgFile, "-bound", graphWalkableBounds,
		"-copy-meta", copyFile, "-wait", "-timeout", "1s", "-interval", "10ms")
	if err != nil || out.WalkableAt == nil || !out.AllLargeWalkable {
		t.Fatalf("fresh residency refused: %+v, %v", out, err)
	}
}
