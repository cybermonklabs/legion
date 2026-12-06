package explaintest

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
)

// bitmapOrPlan is testdata/bitmap_or_scan_reads.json, PostgreSQL 18.7's `EXPLAIN (ANALYZE,
// BUFFERS, FORMAT JSON)` of a nested loop that reads t once for each of u's ten rows by a bitmap
// heap scan over a BitmapOr of two Bitmap Index Scans: one of t_a keyed by the outer row, and one
// that reads the partial index t_b7 whole, with no Index Cond, since the index's predicate is its
// arm's own condition. The heap scan's Filter removes rows, and u, which no index keys, is read by
// a Seq Scan. It was captured at commit 76acf10ae5f7 of cybermonklabs/legion, on the server
// LEGION_TEST_PG_DSN names, whose `select version()` answers "PostgreSQL 18.7 (Debian
// 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit", by:
//
//	psql "$LEGION_TEST_PG_DSN" -X -q -At -o testdata/bitmap_or_scan_reads.json -f capture.sql
//
// where capture.sql is:
//
//	create temp table t as select g as a, g % 100 as b from generate_series(1, 100000) g; create index t_a on t (a); create index t_b7 on t (a) where b = 7; create temp table u as select g as x from generate_series(1, 10) g; analyze t; analyze u; set enable_seqscan = off; set enable_indexscan = off; explain (analyze, buffers, format json) select u.x, t.a from u, t where (t.a < u.x * 10 or t.b = 7) and t.a % 3 = 0;
const bitmapOrPlan = "testdata/bitmap_or_scan_reads.json"

// fixturePlan is the one plan of the fixture at path.
func fixturePlan(t *testing.T, path string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the fixture %s: %v", path, err)
	}
	return OnePlan(t, raw)
}

// ScanReads reads a Bitmap Index Scan as a read of the relation of the Bitmap Heap Scan its bitmap
// feeds, directly (bitmapRecheckPlan) or through a BitmapOr (bitmapOrPlan), and counts the rows each
// scan read as Loops × (Rows + RowsRemovedByFilter + RowsRemovedByIndexRecheck): bitmapRecheckPlan's
// heap scan read the rows it answered and the rows its recheck removed, and bitmapOrPlan's heap scan
// and both its Bitmap Index Scans ran ten times, the heap scan's Filter removing 702 rows a time.
// The nested loop and the BitmapOr read no relation and are left out.
func TestScanReadsReadABitmapIndexScanAsItsHeapScansRelation(t *testing.T) {
	type read struct {
		node, relation string
		rows           float64
	}
	for _, fixture := range []struct {
		path string
		want []read
	}{
		{bitmapRecheckPlan, []read{
			{"Bitmap Heap Scan on t", "t", 999399 + 934983},
			{"Bitmap Index Scan using t_a_idx", "t", 999399},
		}},
		{bitmapOrPlan, []read{
			{"Seq Scan on u", "u", 10},
			{"Bitmap Heap Scan on t", "t", 10 * (350.7 + 702)},
			{"Bitmap Index Scan using t_a", "t", 10 * 54},
			{"Bitmap Index Scan using t_b7", "t", 10 * 1000},
		}},
	} {
		reads := ScanReads(t, fixturePlan(t, fixture.path))
		got := make([]read, len(reads))
		for index, r := range reads {
			got[index] = read{node: r.Node.String(), relation: r.Relation, rows: math.Round(r.RowsRead)}
		}
		if !slices.Equal(got, fixture.want) {
			t.Errorf("ScanReads(%s) = %+v; want %+v", fixture.path, got, fixture.want)
		}
	}
}

// ScansWithoutIndexCondOf names a Bitmap Index Scan that carries no Index Cond among the scans of
// its bitmap heap scan's relation: bitmapOrPlan's scan of t_b7, which reads that partial index
// whole, is an unkeyed scan of t, and the Seq Scan of u an unkeyed scan of u alone. Its scan of t_a,
// and bitmapRecheckPlan's one Bitmap Index Scan, each carry an Index Cond and are named for no
// relation.
func TestScansWithoutIndexCondOfNameABitmapIndexScanByItsHeapScansRelation(t *testing.T) {
	for _, c := range []struct {
		path, relation string
		want           []string
	}{
		{bitmapOrPlan, "t", []string{"Bitmap Index Scan using t_b7"}},
		{bitmapOrPlan, "u", []string{"Seq Scan on u"}},
		{bitmapRecheckPlan, "t", nil},
	} {
		if got := ScansWithoutIndexCondOf(t, fixturePlan(t, c.path), c.relation); !slices.Equal(got, c.want) {
			t.Errorf("ScansWithoutIndexCondOf(%s, %s) = %q; want %q", c.path, c.relation, got, c.want)
		}
	}
}

// ReadsOf names how a plan reads one relation, each way once and in byte order: an index scan by
// its index (filteredJoinPlan's scans of owners and pets), a bitmap heap scan by the indexes of
// the Bitmap Index Scans its bitmap is built from and never by itself (bitmapOrPlan's BitmapOr of
// t_a and t_b7, bitmapRecheckPlan's one scan of t_a_idx), any other read by its node type
// (bitmapOrPlan's Seq Scan of u), and a relation the plan does not read by nothing.
func TestReadsOfNamesEachIndexAPlanReadsARelationByAndEachOtherReadByItsType(t *testing.T) {
	joined := OnePlan(t, []byte(filteredJoinPlan))
	for _, c := range []struct {
		name     string
		plan     json.RawMessage
		relation string
		want     []string
	}{
		{bitmapOrPlan, fixturePlan(t, bitmapOrPlan), "t", []string{"t_a", "t_b7"}},
		{bitmapOrPlan, fixturePlan(t, bitmapOrPlan), "u", []string{"Seq Scan"}},
		{bitmapRecheckPlan, fixturePlan(t, bitmapRecheckPlan), "t", []string{"t_a_idx"}},
		{"filteredJoinPlan", joined, "owners", []string{"owners_pkey"}},
		{"filteredJoinPlan", joined, "pets", []string{"pets_pkey"}},
		{"filteredJoinPlan", joined, "t", nil},
	} {
		if got := ReadsOf(t, c.plan, c.relation); !slices.Equal(got, c.want) {
			t.Errorf("ReadsOf(%s, %s) = %q; want %q", c.name, c.relation, got, c.want)
		}
	}
}
