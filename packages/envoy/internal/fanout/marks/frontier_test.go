package marks_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/marks"
)

// The ends frontier's value and the owed time it is set from.
func TestEndsFrontierTable(t *testing.T) {
	t.Parallel()
	const hold, otherStream = "NOTIFY1", "NOTIFY2"
	skew := 2 * contracts.ClockSkewBound
	stored := t0.Add(-3 * time.Hour)
	quietRead := t0.Add(4 * 24 * time.Hour)

	for _, row := range []struct {
		name    string
		reading marks.OwedReading
		want    time.Time
		ok      bool
	}{
		{"an owed answer gives its source's stored time", marks.OwedAnswer{StoredTime: stored, Identity: hold}, stored, true},
		{"a nothing-owed answer days after the newest source gives its server time less twice the bound", marks.NothingOwedAnswer{ServerTime: quietRead, Identity: hold}, quietRead.Add(-2 * contracts.ClockSkewBound), true},
		{"a nothing-owed answer with the zero server time", marks.NothingOwedAnswer{Identity: hold}, time.Time{}, false},
		{"no answered read", marks.NoAnsweredRead{}, time.Time{}, false},
		{"an owed answer under another identity than the hold's", marks.OwedAnswer{StoredTime: stored, Identity: otherStream}, time.Time{}, false},
		{"a nothing-owed answer under another identity than the hold's", marks.NothingOwedAnswer{ServerTime: quietRead, Identity: otherStream}, time.Time{}, false},
	} {
		got, ok := marks.OwedTime(row.reading, hold, skew)
		if ok != row.ok || !got.Equal(row.want) {
			t.Errorf("OwedTime of %s = %s, %t; want %s, %t", row.name, got, ok, row.want, row.ok)
		}
	}

	var unset marks.EndsFrontier
	requireFrontier(t, "the zero frontier", unset, time.Time{}, false)
	next, needOwed := unset.Observe(true)
	if !needOwed {
		t.Error("Observe(true) on an unset frontier does not ask for the owed time")
	}
	requireFrontier(t, "an unset frontier observed holding", next, time.Time{}, false)

	set := must(t, "Set", func() (marks.EndsFrontier, error) { return unset.Set(stored) })
	requireFrontier(t, "a frontier Set", set, stored, true)
	again := must(t, "a second Set", func() (marks.EndsFrontier, error) { return set.Set(t0) })
	requireFrontier(t, "a frontier Set twice", again, stored, true)
	if next, needOwed = set.Observe(true); needOwed {
		t.Error("Observe(true) on a set frontier asks for the owed time")
	}
	requireFrontier(t, "a set frontier observed holding", next, stored, true)
	next, needOwed = set.Observe(false)
	if needOwed {
		t.Error("Observe(false) asks for the owed time")
	}
	requireFrontier(t, "a set frontier observed holding nothing", next, time.Time{}, false)

	earliest := must(t, "SetEarliest", func() (marks.EndsFrontier, error) { return unset.SetEarliest(702, hold) })
	requireFrontier(t, "a frontier set to the earliest time", earliest, marks.EarliestFrontierAt, true)
	requireKeptMove(t, "a frontier set to the earliest time", earliest, 702, hold, true)
	if !marks.EarliestFrontierAt.Equal(time.Time{}.Add(time.Nanosecond)) {
		t.Errorf("EarliestFrontierAt = %s, want one nanosecond after the zero time", marks.EarliestFrontierAt)
	}
	kept := must(t, "SetEarliest over a set frontier", func() (marks.EndsFrontier, error) { return set.SetEarliest(702, hold) })
	requireFrontier(t, "SetEarliest over a set frontier", kept, stored, true)
	requireKeptMove(t, "SetEarliest over a set frontier", kept, 0, "", false)
	for _, refused := range []struct {
		name     string
		seq      uint64
		streamID string
	}{{"sequence 0", 0, hold}, {"an empty identity", 702, ""}} {
		if _, err := unset.SetEarliest(refused.seq, refused.streamID); err == nil {
			t.Errorf("SetEarliest with %s is accepted", refused.name)
		}
	}

	moved := must(t, "Move under the kept identity", func() (marks.EndsFrontier, error) { return earliest.Move(stored, hold) })
	requireFrontier(t, "a frontier moved under the kept identity", moved, stored, true)
	requireKeptMove(t, "a frontier moved under the kept identity", moved, 0, "", false)
	if _, err := moved.Move(t0, hold); err == nil {
		t.Error("a second Move is accepted")
	}
	stayed := must(t, "Move under another identity", func() (marks.EndsFrontier, error) { return earliest.Move(stored, otherStream) })
	requireFrontier(t, "a frontier moved under another identity", stayed, marks.EarliestFrontierAt, true)
	requireKeptMove(t, "a frontier moved under another identity", stayed, 0, "", false)
	if _, err := stayed.Move(stored, hold); err == nil {
		t.Error("a Move after the kept move was dropped is accepted")
	}
	if _, err := set.Move(t0, hold); err == nil {
		t.Error("a Move of a frontier that keeps no move is accepted")
	}

	resumed := must(t, "Resume", func() (marks.EndsFrontier, error) { return unset.Resume(marks.EarliestFrontierAt) })
	requireFrontier(t, "a frontier resumed from its record", resumed, marks.EarliestFrontierAt, true)
	requireKeptMove(t, "a frontier resumed from its record", resumed, 0, "", false)

	if _, err := unset.Set(time.Time{}); err == nil {
		t.Error("Set of the zero time is accepted")
	}
	if _, err := earliest.Move(time.Time{}, hold); err == nil {
		t.Error("Move to the zero time is accepted")
	}
	if _, err := unset.Resume(time.Time{}); err == nil {
		t.Error("Resume of the zero time is accepted")
	}
}

// must answers step's frontier, failing t where step refuses it.
func must(t *testing.T, what string, step func() (marks.EndsFrontier, error)) marks.EndsFrontier {
	t.Helper()
	f, err := step()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return f
}

func requireFrontier(t *testing.T, what string, f marks.EndsFrontier, want time.Time, set bool) {
	t.Helper()
	if at, ok := f.At(); ok != set || !at.Equal(want) {
		t.Errorf("%s: At() = %s, %t; want %s, %t", what, at, ok, want, set)
	}
}

func requireKeptMove(t *testing.T, what string, f marks.EndsFrontier, seq uint64, streamID string, kept bool) {
	t.Helper()
	if gotSeq, gotID, ok := f.KeptMove(); ok != kept || gotSeq != seq || gotID != streamID {
		t.Errorf("%s: KeptMove() = %d, %q, %t; want %d, %q, %t", what, gotSeq, gotID, ok, seq, streamID, kept)
	}
}
