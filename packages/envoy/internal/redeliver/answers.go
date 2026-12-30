package redeliver

import "time"

const answersKey = "answers"

type answersProgress struct {
	Top  time.Time        `json:"top"`
	Back time.Time        `json:"back,omitzero"`
	Low  time.Time        `json:"low,omitzero"`
	Owed []answersStretch `json:"owed,omitempty"`
}

type answersStretch struct {
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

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
	return !requested.After(now) && (!w.pending || !now.Before(first.Add(retention-Interval)))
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

func (s *Sweeper) readAnswersProgress() (answersProgress, error) {
	progress, _, err := readState[answersProgress](s.state, s.key(answersKey), "answers progress")
	return progress, err
}

func (r *sweepRun) takeUpAnswers(held answersProgress, headBound time.Time) {
	if held.Top.IsZero() || len(held.Owed) > 0 && len(r.awaiting) == 0 {
		return
	}
	for i := len(held.Owed) - 1; i >= 0; i-- {
		owed := held.Owed[i]
		if owed.Next == "" || owed.Bound.IsZero() {
			continue
		}
		r.owed = append(r.owed, stretch{Next: owed.Next, Bound: owed.Bound})
		r.report.Since = earliest(r.report.Since, later(owed.Bound, r.now.Add(-retention)))
		r.report.Resumed = true
	}
	if len(r.owed) > 0 {
		r.owed = keepOwed(r.owed)
		if !r.progress.held() {
			r.progress.At = headBound.Add(cursorOverlap)
		}
		r.syncProgress()
		if !r.progress.same(r.saved) {
			return
		}
	}
	if err := r.s.state.Delete(r.s.key(answersKey)); err != nil {
		r.s.Logger.Warn("webhook redelivery could not remove the previous build's answers progress", "error", bucketErr(err))
	}
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
