package explaintest

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
)

const bitmapOrPlan = "testdata/bitmap_or_scan_reads.json"

const bitmapRecheckPlan = "testdata/bitmap_recheck.json"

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
