package indexupkeep

import (
	"strings"
	"testing"
)

// megabyte is the decimal megabyte the starting policy's examples are written in.
const megabyte = int64(1_000_000)

// dueRow is one judgement of Due: the baseline and the reading now, and the answer it must give.
type dueRow struct {
	name       string
	baseline   Baseline
	current    Current
	due        bool
	rebase     bool
	reasonWord string // the reason's first word where due or rebase, "" where neither
}

// requireDue fails t for each row whose Due answer differs from the row's.
func requireDue(t *testing.T, rows []dueRow) {
	t.Helper()
	for _, row := range rows {
		due, rebase, reason := Due(row.baseline, row.current)
		if due != row.due || rebase != row.rebase {
			t.Errorf("%s: Due(%+v, %+v) = due %t, rebase %t (%q), want due %t, rebase %t",
				row.name, row.baseline, row.current, due, rebase, reason, row.due, row.rebase)
			continue
		}
		if word, _, _ := strings.Cut(reason, ":"); word != row.reasonWord {
			t.Errorf("%s: Due's reason is %q, want one that begins %q", row.name, reason, row.reasonWord)
		}
	}
}

// TestAnIndexIsDueByItsSizeAgainstItsPopulation holds Due to R7's size rule: an index is due when
// its size passes twice its baseline size multiplied by its population now over its population at
// the baseline, the population being the planner's estimate of the rows its predicate matches.
// From 100 MB at population 1,000, the bound at population 3,000 is 600 MB, so 590 MB and 600 MB
// itself are not due and 610 MB is. At an unchanged population of 1,000 the bound stays 200 MB, so
// 210 MB is due even while the table's rows tripled outside the predicate: a rule scaled by the
// table's rows would have tripled the bound and flagged nothing, and Due reads no table rows at
// all. A population of zero now counts as one, so from that baseline the bound falls to 200,000
// bytes. A zero population at the baseline is no baseline: the first later positive estimate
// replaces it with no rebuild, however large the index has grown, and a reading still at zero
// replaces nothing.
func TestAnIndexIsDueByItsSizeAgainstItsPopulation(t *testing.T) {
	t.Parallel()
	base := Baseline{Size: 100 * megabyte, Population: 1000}
	requireDue(t, []dueRow{
		{"population 3,000 at 590 MB", base, Current{Size: 590 * megabyte, Population: 3000}, false, false, ""},
		{"population 3,000 at exactly the bound, 600 MB", base, Current{Size: 600 * megabyte, Population: 3000}, false, false, ""},
		{"population 3,000 at 610 MB", base, Current{Size: 610 * megabyte, Population: 3000}, true, false, DueSize},
		{"population unchanged at 190 MB", base, Current{Size: 190 * megabyte, Population: 1000}, false, false, ""},
		{"population unchanged at 210 MB while the table's rows tripled outside the predicate", base,
			Current{Size: 210 * megabyte, Population: 1000}, true, false, DueSize},
		{"population 0 now, counted as one, at the bound of 200,000 bytes", base, Current{Size: 200_000, Population: 0}, false, false, ""},
		{"population 0 now, counted as one, one byte past the bound", base, Current{Size: 200_001, Population: 0}, true, false, DueSize},
		{"base population 0 and a first positive estimate", Baseline{Size: 100 * megabyte},
			Current{Size: 5000 * megabyte, Population: 1000}, false, true, DueRebase},
		{"base population 0 and a reading still at 0", Baseline{Size: 100 * megabyte},
			Current{Size: 5000 * megabyte}, false, false, ""},
	})
}

// TestAPartitionIndexIsDueAtTenPercentUpdatesAndDeletes holds Due to R7's rule for an index of a
// meaning_vectors partition: it is also due when the partition's updates and deletes since the
// baseline reach 10% of its population now, or cannot be counted because its counters fell below
// the baseline (a statistics reset). Inserts move neither counter, so inserts alone make nothing
// due. At population 1,000, 60 updates and 40 deletes are due and 99 writes are not; once deletes
// have brought the population down to 500, 50 writes are its 10% and 49 are not. A table that is
// no partition is not judged by its counters at all, reset or not.
func TestAPartitionIndexIsDueAtTenPercentUpdatesAndDeletes(t *testing.T) {
	t.Parallel()
	base := Baseline{Size: 100 * megabyte, Population: 1000, Upd: 500, Del: 20}
	partition := func(population float64, upd, del int64) Current {
		return Current{Size: 100 * megabyte, Population: population, Upd: upd, Del: del, Partition: true}
	}
	requireDue(t, []dueRow{
		{"inserts only", base, partition(1500, 500, 20), false, false, ""},
		{"60 updates and 40 deletes at population 1,000", base, partition(1000, 560, 60), true, false, DuePartitionWrites},
		{"99 updates and deletes at population 1,000", base, partition(1000, 559, 60), false, false, ""},
		{"10 updates and 40 deletes at population 500", base, partition(500, 510, 60), true, false, DuePartitionWrites},
		{"9 updates and 40 deletes at population 500", base, partition(500, 509, 60), false, false, ""},
		{"updates below the baseline", base, partition(1000, 10, 20), true, false, DueCountersReset},
		{"deletes below the baseline", base, partition(1000, 500, 0), true, false, DueCountersReset},
		{"no partition, 100 updates and deletes", base,
			Current{Size: 100 * megabyte, Population: 1000, Upd: 560, Del: 60}, false, false, ""},
		{"no partition, counters below the baseline", base,
			Current{Size: 100 * megabyte, Population: 1000, Upd: 10, Del: 0}, false, false, ""},
	})
}

// TestTheOptionAlreadyOffMakesAnIndexDueAtOnce: an index whose table's vacuum_index_cleanup was
// already off when the server first read it carries due_now in its baseline, and is due at once
// with no growth at all, since nothing has repaired it; its first positive population still
// replaces a zero baseline. The same index without due_now is not due.
func TestTheOptionAlreadyOffMakesAnIndexDueAtOnce(t *testing.T) {
	t.Parallel()
	unchanged := Current{Size: 100 * megabyte, Population: 1000}
	requireDue(t, []dueRow{
		{"due_now, no growth", Baseline{Size: 100 * megabyte, Population: 1000, DueNow: true}, unchanged, true, false, DueOptionOff},
		{"due_now, zero baseline population", Baseline{Size: 100 * megabyte, DueNow: true}, unchanged, true, true, DueOptionOff},
		{"no due_now, no growth", Baseline{Size: 100 * megabyte, Population: 1000}, unchanged, false, false, ""},
	})
}
