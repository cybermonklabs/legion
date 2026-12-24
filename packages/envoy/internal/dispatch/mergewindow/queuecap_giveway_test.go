package mergewindow_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestWindowGivesWayUnderAQueueCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stale, fresh, read := now.Add(-16*time.Minute), now.Add(-time.Minute), now.Add(-time.Hour)
	const why = "GitHub not read since 2026-11-29T11:44:00Z"
	build := func(readAt time.Time, limit int, queueUnread string) mergewindow.Snapshot {
		s := snapshotOf(readAt, now, linked(1, "ACME-2", &read, queued), linked(2, "ACME-2", &read, queued),
			linked(3, "ACME-2", &read, queued), linked(10, "ACME-1", &read))
		s.QueueCap, s.Queue, s.QueueUnread = limit, inQueue(1, 2, 3), queueUnread
		s.RequiredChecks = append(s.RequiredChecks, checknames.MergeWindowCheck)
		return s
	}
	requireQueued := func(t *testing.T, verdicts []mergewindow.HeadVerdict) {
		t.Helper()
		for n := 1; n <= 3; n++ {
			requireKind(t, verdicts, n, mergewindow.Queued, queuedTitle(n))
		}
	}
	requireGaveWay := func(t *testing.T, verdicts []mergewindow.HeadVerdict) {
		t.Helper()
		head, v := verdictOf(t, verdicts, 10)
		if head.Conclusion != "success" || head.Title != gaveWayPrefix+why || v.Kind != mergewindow.GivesWay {
			t.Fatalf("#10 = kind %d, head %s %q; want the give-way success %q", v.Kind, head.Conclusion, head.Title, gaveWayPrefix+why)
		}
		for _, h := range verdicts {
			for _, v := range h.PullRequests {
				if v.Kind == mergewindow.WaitsForCap || v.Kind == mergewindow.WaitsForLayer {
					t.Fatalf("#%d waits for the queue cap in the read gap: %+v", v.Number, v)
				}
			}
		}
	}
	t.Run("in the read gap, no head waits for the cap, and the queue is untouched", func(t *testing.T) {
		for _, queueUnread := range []string{"", "the merge queue of acme/widgets"} {
			verdicts := evaluate(build(stale, 3, queueUnread)).Heads
			requireGaveWay(t, verdicts)
			requireQueued(t, verdicts)
		}
	})
	t.Run("when the reads come back, a new entry waits while the queue is at its cap", func(t *testing.T) {
		verdicts := evaluate(build(fresh, 3, "")).Heads
		requireWait(t, verdicts, 10, 3, 3, 0)
		requireQueued(t, verdicts)
	})
	t.Run("when the reads come back, a new entry takes the one place a larger cap leaves", func(t *testing.T) {
		verdicts := evaluate(build(fresh, 4, "")).Heads
		requireKind(t, verdicts, 10, mergewindow.Free, freeTitle(10))
		requireQueued(t, verdicts)
	})
}
