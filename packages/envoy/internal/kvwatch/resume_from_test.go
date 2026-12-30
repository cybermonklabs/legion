package kvwatch

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestResumeFromResumesOnlyWhileTheStreamHoldsEveryRevisionSinceTheLastRead(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	followed := bus.StreamState{Created: created, MaxAge: time.Hour}
	at := func(first, last uint64, maxAge time.Duration) bus.StreamState {
		return bus.StreamState{Created: created, FirstSeq: first, LastSeq: last, MaxAge: maxAge}
	}
	for _, row := range []struct {
		name     string
		followed bus.StreamState
		current  bus.StreamState
		through  uint64
		from     uint64
		gap      string
	}{
		{"nothing written since", followed, at(3, 10, time.Hour), 10, 11, ""},
		{"written since", followed, at(3, 14, time.Hour), 10, 11, ""},
		{"the first revision held is the next one", followed, at(11, 14, time.Hour), 10, 11, ""},
		{"an empty stream after the last read", followed, at(11, 10, time.Hour), 10, 11, ""},
		{"a stream that never held a record", followed, at(0, 0, time.Hour), 0, 1, ""},
		{"a shorter MaxAge", followed, at(3, 14, time.Minute), 10, 11, ""},
		{"no read in full", bus.StreamState{}, at(3, 14, time.Hour), 10, 0, GapNoRead},
		{"a stream made again", followed, bus.StreamState{Created: created.Add(time.Second), FirstSeq: 1, LastSeq: 14, MaxAge: time.Hour}, 10, 0, GapRecreated},
		{"a stream gone back", followed, at(3, 9, time.Hour), 10, 0, GapWentBack},
		{"the next revision removed", followed, at(12, 14, time.Hour), 10, 0, GapRemoved},
		{"a longer MaxAge", followed, at(3, 14, 2*time.Hour), 10, 0, GapMaxAgeGrown},
		{"no MaxAge where there was one", followed, at(3, 14, 0), 10, 0, GapMaxAgeGrown},
		{"no MaxAge before or after", bus.StreamState{Created: created}, at(3, 14, 0), 10, 11, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if from, gap := ResumeFrom(row.followed, row.current, row.through); from != row.from || gap != row.gap {
				t.Fatalf("ResumeFrom(%+v, %+v, %d) = %d, %q; want %d, %q", row.followed, row.current, row.through, from, gap, row.from, row.gap)
			}
		})
	}
}
