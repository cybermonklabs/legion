package redeliver

import "time"

type answerWindow struct {
	newest     bool
	at         time.Time
	back       time.Time
	low        time.Time
	manualOpen bool
	scheduled  bool
	pending    bool
}

func (w answerWindow) coversRequest(since, requested, due, now, first time.Time) bool {
	covered := w.newest && !requested.After(w.at.Add(-listingLookback))
	if !w.scheduled {
		return covered && (now.Before(due) || !w.back.IsZero() && !w.back.Before(due) && !w.low.After(since.Add(-listingLookback)))
	}
	if now.Before(due) {
		return covered
	}
	return w.newest && !requested.After(now) && (!w.pending || !now.Before(first.Add(retention-Interval)))
}

type awaitedRequest struct{}

func (r *sweepRun) awaited(due []openRecord) map[string]awaitedRequest {
	awaiting := make(map[string]awaitedRequest)
	for _, open := range due {
		if !open.record.awaitingSince(r.now).IsZero() {
			awaiting[open.guid] = awaitedRequest{}
		}
	}
	return awaiting
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
