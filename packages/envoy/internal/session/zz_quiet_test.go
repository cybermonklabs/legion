package session

import (
	"testing"
	"time"
)

type quietStep struct {
	first    uint64
	through  uint64
	stream   int
	caughtUp bool
	answer   uint64
}

func quietNotices(t *testing.T, e *KnownExpiry, from uint64, confirms bool, steps []quietStep) int {
	t.Helper()
	told := 0
	for i, step := range steps {
		if step.answer > 0 {
			e.Answer(ExpiryKey{StreamID: positionStream, Sequence: step.answer})
		}
		now := positionNow.Add(time.Duration(i) * 2 * time.Hour)
		read := ExpiryRead{StreamID: positionStream, First: step.first, FirstAt: now.Add(-positionAge + time.Minute).UnixMilli(), MaxAge: positionAge, Now: now,
			Proof: ExpiryProof{Began: positionNow.Add(-100 * time.Hour), From: from, Through: step.through, At: now, CaughtUp: step.caughtUp}}
		e.Reconcile(read)
		reports := len(e.Reports)
		report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(uint64(i+1)))
		if len(e.Reports) > reports {
			e.ToldUnder = read.Proof.Began
		}
		if fresh {
			told++
			t.Logf("step %d (first %d): told %+v", i, step.first, *report)
		}
		if report != nil {
			e.Confirm(report.Key)
		}
		t.Logf("step %d: open %+v lost %+v told %t", i, e.Open, e.Lost, e.Told)
	}
	return told
}

func TestZZAQuietSessionsOpenPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		from  uint64
		steps []quietStep
		want  int
	}{
		{"one copy, no new mail", 1, []quietStep{{first: 3, through: 4}, {first: 10, through: 4}, {first: 20, through: 4}, {first: 30, through: 4}, {first: 40, through: 4}}, 1},
		{"one copy, then it answers new mail", 1, []quietStep{{first: 3, through: 4}, {first: 10, through: 4}, {first: 20, through: 4}, {first: 30, through: 4}, {first: 40, through: 90, caughtUp: true, answer: 90}, {first: 50, through: 95, caughtUp: true, answer: 95}}, 1},
		{"several copies, no new mail", 1, []quietStep{{first: 3, through: 80, caughtUp: true}, {first: 10, through: 85, caughtUp: true}, {first: 20, through: 90, caughtUp: true}}, 0},
		{"the consumer began after the place, then it answers new mail", 60, []quietStep{{first: 3, through: 59}, {first: 10, through: 59}, {first: 20, through: 59}, {first: 40, through: 90, caughtUp: true, answer: 90}, {first: 50, through: 95, caughtUp: true, answer: 95}}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := &KnownExpiry{StreamID: positionStream, Open: openAfter(4, 71*time.Hour)}
			if told := quietNotices(t, e, row.from, false, row.steps); told != row.want {
				t.Fatalf("told %d times, want %d", told, row.want)
			}
		})
	}
}
