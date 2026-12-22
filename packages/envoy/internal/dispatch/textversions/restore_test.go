package textversions

import (
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// TestTheRestoreWritesInBatchesWithinItsBounds clones kindsTemplate, a fixture of short specs that
// holds each kind of version (textversionstest.WriteVersionKinds) filled with every row whole,
// sweeps it (SweepToEnd), and restores it (filler.restoreSpecVectors) on a filler that does not
// rest between batches (testFiller), with bounds lower than the defaults, set from the bytes of the
// rows marked 'version' as a batch of the restore reads them (restoreBounds), so that its batches
// are cut by rows, cut by bytes before the rows bound, and hold the long version's row alone, past
// the byte bound. Before the restore one spec version loses its vector: one whose rows fall inside
// a batch cut by rows that is not the last (goneSpecVersion). It has three leaves over the clone,
// each starting from the state the one before it leaves, so each runs only where the one before it
// passed.
//
// The first sweeps the clone, reads its rows marked 'version', sets the bounds from them, and
// fails where the batches it plans for those bounds lack one of the three cuts
// (requireRestoreCuts). In the second, with the vector gone, the rows the restore wrote, grouped
// by the transaction that wrote them (xmin), are runs of consecutive keys, more than one, each
// batch one transaction; each batch holds at most maxSweepRows rows, and at most maxSweepBytes
// bytes unless it holds one row; and the batches hold each of the three cuts. The rows of the gone
// vector keep their narrowed vector and their mark 'version', the restore counts each of them once
// as failed and names them in key order, and the batches after theirs write: every other row
// marked 'version' holds its vector from before the sweep with its mark gone, and no 'row' mark is
// left. In the third, with the vector back, a second restore writes those rows and fails none, and
// every row of the table holds its vector from before the sweep.
func TestTheRestoreWritesInBatchesWithinItsBounds(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, kindsTemplate)
	kinds := kindsWritten
	// What the first leaf leaves for the ones after it: each row's vector before and after the
	// sweep; the rows marked 'version', the long version's among them; the bounds and the batches
	// planned for them; the rows of the spec version whose vector goes, that version and its
	// markdown. And the second's filler, which the third restores with again.
	var (
		whole, narrowed map[string]string
		marked          []markedRow
		long, maxRows   int
		maxBytes        int64
		planned         []rowSpan
		gone            []int
		goneRows        []string
		spec            textversionstest.SpecVersion
		markdown        string
		fill            *filler
	)

	if !t.Run("the sweep narrows the fixture, and the planned batches hold each cut", func(t *testing.T) {
		ctx := t.Context()
		whole = textversionstest.RowVectors(t, database)
		if swept, err := SweepToEnd(ctx, database); err != nil || swept.Narrowed == 0 {
			t.Fatalf("the sweep did %+v, %v; want rows narrowed", swept, err)
		}
		narrowed = textversionstest.RowVectors(t, database)
		marked = readMarkedRows(t, database)
		isLong := func(row markedRow) bool { return row.spec == kinds.Long }
		long = slices.IndexFunc(marked, isLong)
		if long < 0 || slices.ContainsFunc(marked[long+1:], isLong) {
			t.Fatalf("the rows marked 'version' %v name the long version %+v in other than one row", marked, kinds.Long)
		}
		maxRows, maxBytes = restoreBounds(t, marked, long)
		planned = restoreBatchesOf(marked, maxRows, maxBytes)
		requireRestoreCuts(t, t.Fatalf, marked, planned, long, maxRows, maxBytes, "planned")
		gone = goneSpecVersion(t, marked, planned, maxRows)
		goneRows = make([]string, len(gone))
		for index, at := range gone {
			goneRows[index] = marked[at].String()
		}
		spec = marked[gone[0]].spec
		if err := database.Pool.QueryRow(ctx, `
			select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`, spec.Artifact, spec.Number).Scan(&markdown); err != nil {
			t.Fatalf("read the markdown of %+v: %v", spec, err)
		}
	}) {
		return
	}

	if !t.Run("with one spec vector gone it writes every other row in batches within its bounds", func(t *testing.T) {
		ctx := t.Context()
		// The update that sets the markdown null keeps the row's vector (artifact_versions_search
		// keeps it, as for a row turned into a delta), so a statement of its own nulls the vector
		// after it.
		for _, statement := range []string{
			`update artifact_versions set markdown = null where artifact_id = $1::uuid and number = $2`,
			`update artifact_versions set search = null where artifact_id = $1::uuid and number = $2`,
		} {
			if _, err := database.Pool.Exec(ctx, statement, spec.Artifact, spec.Number); err != nil {
				t.Fatalf("take away the vector of %+v: %v", spec, err)
			}
		}
		fill = testFiller(database, nil, io.Discard)
		fill.maxSweepRows, fill.maxSweepBytes = maxRows, maxBytes
		restore, err := fill.restoreSpecVectors(ctx)
		if err != nil || restore.Written != len(marked)-len(gone) || restore.Failed != len(gone) || restore.Stale != 0 ||
			!slices.Equal(restore.FailedRows, goneRows) {
			t.Fatalf("the restore with the vector of %+v gone did %+v, %v; want %d rows written, the %d rows %v failed, none stale",
				spec, restore, err, len(marked)-len(gone), len(gone), goneRows)
		}
		written := restoredBatches(t, database, marked, gone)
		t.Logf("the restore of %d rows marked 'version', of bytes %v, at most %d rows and %d bytes a batch, wrote the batches %v and failed %v (planned %v)",
			len(marked), markedBytes(marked), maxRows, maxBytes, written, goneRows, planned)
		if len(written) < 2 {
			t.Errorf("the restore wrote %d rows in %d transactions; want more than one", restore.Written, len(written))
		}
		for index, batch := range written {
			rows, bytes := batch.rows(), batch.bytes(marked)
			if rows > maxRows {
				t.Errorf("batch %d of the restore (%s) holds %d rows, past maxSweepRows (%d)", index+1, batch.keys(marked), rows, maxRows)
			}
			if rows > 1 && bytes > maxBytes {
				t.Errorf("batch %d of the restore (%s) holds %d rows of %d bytes, past maxSweepBytes (%d) with more than one row",
					index+1, batch.keys(marked), rows, bytes, maxBytes)
			}
		}
		requireRestoreCuts(t, t.Errorf, marked, written, long, maxRows, maxBytes, "written")
		if last := written[len(written)-1]; gone[0] > last.first {
			t.Errorf("the rows of the gone vector %v fall in the last batch the restore wrote (%s); want batches after theirs, written", goneRows, last.keys(marked))
		}

		vectors := textversionstest.RowVectors(t, database)
		for index, row := range marked {
			key, want, what := "issue/"+row.String(), whole, "its vector from before the sweep"
			if slices.Contains(gone, index) {
				want, what = narrowed, "its narrowed vector"
			}
			if vectors[key] != want[key] {
				t.Errorf("after the restore with the vector of %+v gone, %s does not hold %s", spec, row, what)
			}
		}
		if versions, rows := textversionstest.MarkedKeys(t, database, "version"), textversionstest.MarkedKeys(t, database, "row"); !slices.Equal(versions, goneRows) || len(rows) != 0 {
			t.Errorf("after the restore with the vector of %+v gone, the table holds the marks 'version' %v and 'row' %v; want the marks 'version' of %v alone",
				spec, versions, rows, goneRows)
		}
	}) {
		return
	}

	t.Run("with the vector back a second restore writes those rows, and each row is as before the sweep", func(t *testing.T) {
		ctx := t.Context()
		if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`, spec.Artifact, spec.Number, markdown); err != nil {
			t.Fatalf("give %+v its markdown back: %v", spec, err)
		}
		restore, err := fill.restoreSpecVectors(ctx)
		if err != nil || restore.Written != len(gone) || restore.Failed != 0 || restore.Stale != 0 {
			t.Errorf("the restore with the vector of %+v back did %+v, %v; want the %d rows %v written and none failed", spec, restore, err, len(gone), goneRows)
		}
		if versions, rows := textversionstest.MarkedKeys(t, database, "version"), textversionstest.MarkedKeys(t, database, "row"); len(versions)+len(rows) != 0 {
			t.Errorf("after the restore with the vector back the table holds the marks 'version' %v and 'row' %v; want none", versions, rows)
		}
		vectors := textversionstest.RowVectors(t, database)
		var differing []string
		for key, vector := range whole {
			if vectors[key] != vector {
				differing = append(differing, key)
			}
		}
		slices.Sort(differing)
		if len(differing) > 0 || len(vectors) != len(whole) {
			t.Errorf("after the restore with the vector back the table holds %d rows, of which %v hold another vector than before the sweep; want its %d rows each as it was",
				len(vectors), differing, len(whole))
		}
	})
}

// markedRow is a row search_text_versions_spec marks 'version' as a batch of the restore reads it
// (restoreFromQuery): its key, the spec version it names, and the bytes of its vectors.
type markedRow struct {
	key   sweepKey
	spec  textversionstest.SpecVersion
	bytes int64
}

// String is the row's key as the restore names it: "<key>/<event_seq>".
func (r markedRow) String() string { return fmt.Sprintf("%s/%d", r.key.ID, r.key.Seq) }

// readMarkedRows reads the rows search_text_versions_spec marks 'version', in its primary key's
// order, each with the bytes a batch of the restore counts against its byte bound: pg_column_size
// of the row's stored, narrowed search and of its spec version's artifact_versions.search, as
// restoreFromQuery reads them, spelled here apart from it.
func readMarkedRows(t *testing.T, database *store.Store) []markedRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select s.id, s.event_seq, v.spec_artifact_id::text, v.spec_version,
		       pg_column_size(v.search) + coalesce(pg_column_size(av.search), 0)
		  from search_text_versions_spec s
		  join search_text_versions v on v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
		  left join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
		 where s.spec_vector = 'version'
		 order by s.id, s.event_seq`)
	if err != nil {
		t.Fatalf("read the rows marked 'version': %v", err)
	}
	marked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markedRow, error) {
		var r markedRow
		err := row.Scan(&r.key.ID, &r.key.Seq, &r.spec.Artifact, &r.spec.Number, &r.bytes)
		r.spec.Issue = r.key.ID
		return r, err
	})
	if err != nil {
		t.Fatalf("read the rows marked 'version': %v", err)
	}
	return marked
}

// markedBytes is the bytes of each of marked, in order: restoreBounds sets the test's bounds from
// them, and the test's log and failures name them.
func markedBytes(marked []markedRow) []int64 {
	bytes := make([]int64, len(marked))
	for index, row := range marked {
		bytes[index] = row.bytes
	}
	return bytes
}

// restoreBounds is the rows bound and the byte bound the test restores marked with, from the bytes
// of its rows, of which the one at long names the long version (VersionKinds.Long). The byte bound
// is the bytes of the heaviest of the other rows with those of the lightest, less one: each row but
// the long version's fits it alone, so the long version's row is a batch alone, past the bound, and
// the heaviest row shares a batch with no other, so the batch that holds it is cut by the bytes of
// the row after it, a row that fits the bound alone. The rows bound is how many rows of the next
// heaviest fit the byte bound, so a batch of the rows lighter than those two is cut by rows.
func restoreBounds(t *testing.T, marked []markedRow, long int) (int, int64) {
	t.Helper()
	others := markedBytes(slices.Delete(slices.Clone(marked), long, long+1))
	slices.Sort(others)
	if len(others) < 3 {
		t.Fatalf("the rows marked 'version' %v are %d; the test needs at least four", marked, len(marked))
	}
	heaviest, next, lightest := others[len(others)-1], others[len(others)-2], others[0]
	maxBytes := heaviest + lightest - 1
	maxRows := int(maxBytes / next)
	if maxRows < 2 || marked[long].bytes <= maxBytes {
		t.Fatalf("the rows marked 'version' %v, of bytes %v, give the bounds of %d rows and %d bytes; the test needs at least two rows a batch, and the long version's row past the byte bound",
			marked, markedBytes(marked), maxRows, maxBytes)
	}
	return maxRows, maxBytes
}

// rowSpan is a batch of a restore over rows marked 'version' in key order: the index of its first
// row and of the row after its last.
type rowSpan struct{ first, end int }

// rows is how many rows the batch holds.
func (s rowSpan) rows() int { return s.end - s.first }

// bytes is the bytes of the batch's rows' vectors.
func (s rowSpan) bytes(marked []markedRow) int64 {
	var bytes int64
	for _, row := range marked[s.first:s.end] {
		bytes += row.bytes
	}
	return bytes
}

// keys is the batch's first and last key, for a message.
func (s rowSpan) keys(marked []markedRow) string {
	return marked[s.first].String() + " to " + marked[s.end-1].String()
}

// String is the batch as the indices of its rows, for the log.
func (s rowSpan) String() string { return fmt.Sprintf("[%d,%d)", s.first, s.end) }

// restoreBatchesOf is the batches a restore bounded by maxRows rows and maxBytes bytes cuts marked
// into, spelled here apart from filler.batchFull: each takes the rows in key order, the first
// whatever its bytes, until it holds maxRows rows or the next row would take its bytes past
// maxBytes.
func restoreBatchesOf(marked []markedRow, maxRows int, maxBytes int64) []rowSpan {
	var batches []rowSpan
	for first := 0; first < len(marked); {
		end, bytes := first+1, marked[first].bytes
		for end < len(marked) && end-first < maxRows && bytes+marked[end].bytes <= maxBytes {
			bytes += marked[end].bytes
			end++
		}
		batches = append(batches, rowSpan{first: first, end: end})
		first = end
	}
	return batches
}

// requireRestoreCuts calls fail where batches, of marked in key order, lack one of the cuts the
// test needs: a batch cut by rows (maxRows rows); a batch cut by bytes before the rows bound that
// is not the last, of fewer rows than maxRows, whose bytes with those of the next row pass
// maxBytes though that row fits it alone; and the long version's row, at long, alone in its batch
// and past maxBytes. what says which batches they are: those the test planned, or those the restore
// wrote.
func requireRestoreCuts(t *testing.T, fail func(format string, args ...any), marked []markedRow, batches []rowSpan, long, maxRows int, maxBytes int64, what string) {
	t.Helper()
	byRows := slices.ContainsFunc(batches, func(batch rowSpan) bool { return batch.rows() == maxRows })
	byBytes := slices.ContainsFunc(batches[:len(batches)-1], func(batch rowSpan) bool {
		cutter := marked[batch.end].bytes
		return batch.rows() < maxRows && batch.bytes(marked)+cutter > maxBytes && cutter <= maxBytes
	})
	alone := slices.Contains(batches, rowSpan{first: long, end: long + 1}) && marked[long].bytes > maxBytes
	if !byRows || !byBytes || !alone {
		fail("the %s batches %v of the rows marked 'version' %v, at most %d rows (maxSweepRows) and %d bytes (maxSweepBytes) a batch, hold a batch cut by rows: %t, "+
			"a batch cut by bytes before the rows bound that is not the last: %t, and the long version's row %s alone, past the byte bound: %t; want each",
			what, batches, markedBytes(marked), maxRows, maxBytes, byRows, byBytes, marked[long], alone)
	}
}

// goneSpecVersion answers the indices in marked of the rows that name the spec version whose
// vector the test takes away: of the spec versions whose rows all fall inside one planned batch cut
// by rows (maxRows rows) that is not the last, after its first row and before its last, the one the
// most rows name, the first in key order. Its rows then count fewer bytes in the restore than
// marked says, which changes no batch: theirs still holds maxRows rows within the byte bound, and
// its first row, whose bytes cut the batch before it where bytes cut it, keeps its own.
func goneSpecVersion(t *testing.T, marked []markedRow, planned []rowSpan, maxRows int) []int {
	t.Helper()
	var gone []int
	for _, batch := range planned[:len(planned)-1] {
		if batch.rows() != maxRows {
			continue
		}
		for at := batch.first + 1; at < batch.end-1; at++ {
			var naming []int
			for index, row := range marked {
				if row.spec == marked[at].spec {
					naming = append(naming, index)
				}
			}
			if naming[0] == at && naming[len(naming)-1] < batch.end-1 && len(naming) > len(gone) {
				gone = naming
			}
		}
	}
	if len(gone) == 0 {
		t.Fatalf("no spec version's rows fall inside a planned batch cut by rows that is not the last, of the batches %v of the rows marked 'version' %v",
			planned, markedBytes(marked))
	}
	return gone
}

// restoredBatches reads the batches the restore wrote over marked in key order: the rows it wrote,
// all of marked but those at gone, grouped by the transaction that wrote each (xmin), each group
// a run of consecutive keys, with the rows at gone inside a run counted in its batch. It fails the
// test where one transaction wrote rows apart from each other, or where a row at gone falls between
// two runs, in no batch it can tell.
func restoredBatches(t *testing.T, database *store.Store, marked []markedRow, gone []int) []rowSpan {
	t.Helper()
	ids, seqs := make([]string, len(marked)), make([]int32, len(marked))
	for index, row := range marked {
		ids[index], seqs[index] = row.key.ID, row.key.Seq
	}
	rows, err := database.Pool.Query(t.Context(), `
		select v.xmin::text
		  from unnest($1::text[], $2::integer[]) with ordinality as r (id, event_seq, n)
		  join search_text_versions v on v.kind = 'issue' and v.id = r.id and v.event_seq = r.event_seq
		 order by r.n`, ids, seqs)
	if err != nil {
		t.Fatalf("read the transactions that wrote the restored rows: %v", err)
	}
	xmins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(xmins) != len(marked) {
		t.Fatalf("read the transactions of %d of the %d restored rows: %v", len(xmins), len(marked), err)
	}
	var batches []rowSpan
	seen := map[string]bool{}
	for index, xmin := range xmins {
		switch {
		case slices.Contains(gone, index):
		case len(batches) > 0 && xmins[batches[len(batches)-1].end-1] == xmin:
			batches[len(batches)-1].end = index + 1
		case seen[xmin]:
			t.Fatalf("the transaction %s that wrote %s wrote rows before it too, with others between; want each batch one transaction over consecutive keys: %v",
				xmin, marked[index], xmins)
		default:
			seen[xmin] = true
			batches = append(batches, rowSpan{first: index, end: index + 1})
		}
	}
	for _, at := range gone {
		if !slices.ContainsFunc(batches, func(batch rowSpan) bool { return batch.first < at && at < batch.end-1 }) {
			t.Fatalf("the row of the gone vector %s falls between the batches the restore wrote, %v; the test chose it inside a batch", marked[at], batches)
		}
	}
	return batches
}
