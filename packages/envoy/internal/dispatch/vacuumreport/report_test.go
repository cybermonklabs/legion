package vacuumreport

import (
	"strings"
	"testing"
)

// The heap and TOAST summaries of one VACUUM (VERBOSE, INDEX_CLEANUP ON, PARALLEL 0), each the
// message of one NoticeResponse, as PostgreSQL 18.6 sent them while another session's transaction
// held the cutoff back, but for the TOAST summary's cutoff line, written as 769 and 5 so that the
// two summaries' cutoffs differ.
const (
	heapSummary = `finished vacuuming "postgres.public.vr": index scans: 0
pages: 0 removed, 6 remain, 6 scanned (100.00% of total), 0 eagerly scanned
tuples: 0 removed, 139 remain, 11 are dead but not yet removable
removable cutoff: 767, which was 7 XIDs old when operation ended
frozen: 0 pages from table (0.00% of total) had 0 tuples frozen
visibility map: 0 pages set all-visible, 0 pages set all-frozen (0 were all-visible)
index scan not needed: 0 pages from table (0.00% of total) had 0 dead item identifiers removed
avg read rate: 0.000 MB/s, avg write rate: 0.000 MB/s
buffer usage: 46 hits, 0 reads, 0 dirtied
WAL usage: 1 records, 0 full page images, 307 bytes, 0 buffers full
system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 0.00 s`
	toastSummary = `finished vacuuming "postgres.pg_toast.pg_toast_16388": index scans: 0
pages: 0 removed, 0 remain, 0 scanned (100.00% of total), 0 eagerly scanned
tuples: 0 removed, 0 remain, 0 are dead but not yet removable
removable cutoff: 769, which was 5 XIDs old when operation ended
new relfrozenxid: 767, which is 3 XIDs ahead of previous value
frozen: 0 pages from table (100.00% of total) had 0 tuples frozen
visibility map: 0 pages set all-visible, 0 pages set all-frozen (0 were all-visible)
index scan not needed: 0 pages from table (100.00% of total) had 0 dead item identifiers removed
avg read rate: 31.758 MB/s, avg write rate: 0.000 MB/s
buffer usage: 32 hits, 1 reads, 0 dirtied
WAL usage: 1 records, 0 full page images, 258 bytes, 0 buffers full
system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 0.00 s`
)

// TestRemovableCutoffReadsTheHeapSummary: the heap's summary gives its removable cutoff and that
// cutoff's age, also where the TOAST summary, whose cutoff differs, comes first in the same text,
// and also for a relation whose quoted name holds a space and double quotes, as PostgreSQL prints
// "freeze schema"."heap ""quoted""" unescaped between its own quotes; a TOAST summary alone, a
// report with no cutoff line, and an empty report are errors.
func TestRemovableCutoffReadsTheHeapSummary(t *testing.T) {
	t.Parallel()
	quoted := strings.Replace(heapSummary, `"postgres.public.vr"`, `"db.freeze schema.heap "quoted""`, 1)
	for _, report := range []string{heapSummary, toastSummary + "\n" + heapSummary, heapSummary + "\n" + toastSummary,
		quoted, toastSummary + "\n" + quoted, quoted + "\n" + toastSummary} {
		cutoff, age, err := RemovableCutoff(report)
		if err != nil || cutoff != 767 || age != 7 {
			t.Errorf("RemovableCutoff = %d, %d, %v, want 767, 7 and no error, from:\n%s", cutoff, age, err, report)
		}
	}
	noCutoff := strings.Replace(heapSummary, "removable cutoff: 767, which was 7 XIDs old when operation ended\n", "", 1)
	for name, report := range map[string]string{
		"a TOAST summary alone":   toastSummary,
		"a heap with no cutoff":   noCutoff,
		"an empty report":         "",
		"a vacuum's opening line": `vacuuming "postgres.public.vr"`,
	} {
		if cutoff, age, err := RemovableCutoff(report); err == nil {
			t.Errorf("RemovableCutoff of %s = %d, %d, nil, want an error", name, cutoff, age)
		}
	}
}

// TestFullXIDWidensAcrossAnEpoch: a 32-bit cutoff read just before the transaction-ID counter
// wrapped into the next epoch is of the epoch before next's, and one read after the wrap is of
// next's own epoch.
func TestFullXIDWidensAcrossAnEpoch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		low       uint32
		next, got uint64
	}{
		{4294967290, 1<<32 + 5, 4294967290},
		{3, 1<<32 + 5, 1<<32 + 3},
		{5, 1<<32 + 5, 1<<32 + 5},
		{767, 770, 767},
	} {
		if got := FullXID(row.low, row.next); got != row.got {
			t.Errorf("FullXID(%d, %d) = %d, want %d", row.low, row.next, got, row.got)
		}
	}
}
