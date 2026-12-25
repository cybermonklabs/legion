package marks_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func withPriorEnds(rec native.MarkRecord, ends ...native.MarkPriorEnd) native.MarkRecord {
	rec.PriorEnds = ends
	return rec
}

func TestReleasedByTable(t *testing.T) {
	t.Parallel()
	endB := t0.Add(2 * time.Hour)
	ended := endedBy(standing(owner, 2, 5, 3), native.MarkEndCaseB, 5, endedTime)
	newer := standing(owner, 3, 1, 4)
	var dropped []native.MarkPriorEnd
	for i := range uint64(native.MarkPriorEndsMax) {
		dropped = append(dropped, priorEnd(other, 10+i, native.MarkEndCaseC, 1, t0))
	}
	for _, row := range []struct {
		name     string
		rec      native.MarkRecord
		auth     marks.Authority
		released bool
		from     time.Time
	}{
		{"an ended record's context of its binding", ended, decoded(owner, 2), true, endedTime},
		{"an ended record's context of another owner", ended, decoded(other, 7), true, endedTime},
		{"an ended record's void context", ended, marks.Void{Context: "ctx-void"}, true, endedTime},
		{"an ended record's unanswered context", ended, marks.Unanswered{Context: "ctx-unanswered"}, true, endedTime},
		{"beside a standing mark, a context of a retained (b)'s owner and binding", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseB, 5, endB)), decoded(owner, 2), true, endB},
		{"beside a standing mark, generation 0 with a retained (b) of generation 0", withPriorEnds(newer, priorEnd(owner, 0, native.MarkEndCaseB, 4, endB)), decoded(owner, 0), true, endB},
		{"beside a standing mark, a retained (b) among other entries", withPriorEnds(newer, priorEnd(owner, 1, native.MarkEndCaseA, 2, t0), priorEnd(owner, 2, native.MarkEndCaseB, 5, endB), priorEnd(owner, 2, native.MarkEndCaseC, 6, t0)), decoded(owner, 2), true, endB},
		{"a lower generation with no entry", newer, decoded(owner, 2), false, time.Time{}},
		{"a lower generation whose entry was dropped", withPriorEnds(newer, dropped...), decoded(owner, 2), false, time.Time{}},
		{"a lower generation whose entry a later end replaced", withPriorEnds(standing(owner, 4, 1, 6), priorEnd(owner, 3, native.MarkEndCaseB, 2, endB)), decoded(owner, 2), false, time.Time{}},
		{"generation 0 with no entry", newer, decoded(owner, 0), false, time.Time{}},
		{"another owner's binding", withPriorEnds(newer, priorEnd(other, 2, native.MarkEndCaseB, 5, endB)), decoded(owner, 2), false, time.Time{}},
		{"an entry of kind (a) alone", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseA, 5, endB)), decoded(owner, 2), false, time.Time{}},
		{"entries of kinds (c) and (m) alone", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseC, 5, endB), priorEnd(owner, 2, native.MarkEndCaseM, 6, endB)), decoded(owner, 2), false, time.Time{}},
		{"the standing binding with no retained (b)", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseB, 5, endB)), decoded(owner, 3), false, time.Time{}},
		{"a void context beside a retained (b)", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseB, 5, endB)), marks.Void{Context: "ctx-void"}, false, time.Time{}},
		{"an unanswered context beside a retained (b)", withPriorEnds(newer, priorEnd(owner, 2, native.MarkEndCaseB, 5, endB)), marks.Unanswered{Context: "ctx-unanswered"}, false, time.Time{}},
	} {
		from, released := marks.ReleasedBy(row.rec, row.auth)
		if released != row.released || !from.Equal(row.from) {
			t.Errorf("%s: ReleasedBy = %s, %t; want %s, %t", row.name, from, released, row.from, row.released)
		}
	}
}

func TestAbsenceFromTakesTheLaterTime(t *testing.T) {
	t.Parallel()
	later := t0.Add(time.Minute)
	if got := marks.AbsenceFrom(t0, later); !got.Equal(later) {
		t.Errorf("AbsenceFrom(end, a later presence) = %s, want %s", got, later)
	}
	if got := marks.AbsenceFrom(later, t0); !got.Equal(later) {
		t.Errorf("AbsenceFrom(a later end, presence) = %s, want %s", got, later)
	}
}
