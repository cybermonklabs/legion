package redeliver

import (
	"encoding/json"
	"slices"
	"time"
)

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

func (p answersProgress) held() bool { return !p.Top.IsZero() }

func (p answersProgress) owes() bool { return len(p.Owed) > 0 }

type answerWindow struct {
	newest     bool
	at         time.Time
	back       time.Time
	low        time.Time
	manualOpen bool
}

func (w answerWindow) covers(requested time.Time) bool {
	return w.newest && !requested.After(w.at.Add(-listingLookback))
}

func (w answerWindow) reachedBack(since, due time.Time) bool {
	return w.newest && !w.back.IsZero() && !w.back.Before(due) && !w.low.After(since.Add(-listingLookback))
}

type awaitedRequest struct {
	since time.Time
	due   bool
}

func (r *sweepRun) awaited(due []openRecord) map[string]awaitedRequest {
	awaiting := map[string]awaitedRequest{}
	for _, open := range due {
		since := open.record.awaitingSince(r.now)
		if since.IsZero() || r.decided[open.guid] || r.s.EventWait > 0 && r.now.Before(r.s.attention(open.record)) {
			continue
		}
		if i, queued := r.queued[open.guid]; queued {
			id := r.queue[i].attempt.ID
			if id > open.record.Delivery.ID && !open.record.decidedFrom(id) {
				continue
			}
		}
		request := awaitedRequest{since: since, due: !r.now.Before(open.record.NextAttemptAt)}
		if !request.due && open.record.unanswered() {
			continue
		}
		awaiting[open.guid] = request
	}
	return awaiting
}

func (r *sweepRun) readAnswers(awaiting map[string]awaitedRequest, held answersProgress, mixed bool) (limited bool, err error) {
	r.awaiting, r.answersHeld = awaiting, held.held()
	if len(awaiting) == 0 {
		r.saveAnswers(answersProgress{})
		return false, nil
	}
	r.answers.at = r.s.now()
	var oldest, back time.Time
	for _, request := range awaiting {
		oldest = earliest(oldest, request.since)
		if request.due {
			back = earliest(back, request.since)
		}
	}
	floor := r.now.Add(-retention)
	owed := slices.Clone(held.Owed)
	newest := answersStretch{Bound: oldest.Add(-listingLookback)}
	if held.held() {
		newest.Bound = held.Top.Add(-listingLookback)
	}
	if held.owes() {
		r.answers.back, r.answers.low = held.Back, held.Low
	}
	if r.answers.back.IsZero() && !back.IsZero() {
		newest.Bound = earliest(newest.Bound, back.Add(-listingLookback))
		r.answers.back, r.answers.low = r.answers.at, newest.Bound
	}
	if mixed {
		if r.mixedHeadRead && !r.mixedBound.After(later(newest.Bound, floor)) {
			r.answers.newest, r.answers.at = true, r.now
			if !r.answers.back.IsZero() {
				r.answers.back = r.now
			}
			r.saveAnswers(answersProgress{Top: r.now})
		}
		return false, nil
	}
	stretches := append(owed, newest)
	stretches = keepAnswers(stretches)
	for i, stretch := range stretches {
		limited, err := r.read(segment{from: stretch.Next, bound: later(stretch.Bound, floor), answers: true})
		if i == len(stretches)-1 {
			r.answers.newest = r.answersRead
		}
		if r.answersRead {
			continue
		}
		if stretch.Next != "" && err != nil && !limited && r.answersStop == stretch.Next && r.ctx.Err() == nil {
			r.s.Logger.Warn("webhook redelivery cannot take up the listing of OK attempts an earlier sweep left unfinished; the next sweep reads those answers from the newest OK attempts instead",
				append(r.s.hookAttrs(), "bound", stretch.Bound.Format(time.RFC3339), "error", err)...)
			r.saveAnswers(answersProgress{})
			r.answers = answerWindow{}
			r.report.Complete = false
			return false, nil
		}
		left := append([]answersStretch{{Next: r.answersStop, Bound: stretch.Bound}}, stretches[i+1:]...)
		r.saveAnswers(answersProgress{Top: r.answers.at, Back: r.answers.back, Low: r.answers.low, Owed: left})
		return limited, err
	}
	r.saveAnswers(answersProgress{Top: r.answers.at})
	return false, nil
}

func (s *Sweeper) readAnswersProgress() (answersProgress, error) {
	progress, _, err := readState[answersProgress](s.state, s.key(answersKey), "answers progress")
	return progress, err
}

func (r *sweepRun) saveAnswers(progress answersProgress) {
	key := r.s.key(answersKey)
	var err error
	switch {
	case progress.held():
		var value []byte
		if value, err = json.Marshal(progress); err == nil {
			_, err = r.s.state.Put(key, value)
		}
		r.answersHeld = err == nil
	case r.answersHeld:
		if err = r.s.state.Delete(key); err == nil {
			r.answersHeld = false
		}
	}
	if err != nil {
		r.s.Logger.Warn("webhook redelivery answers progress not written; the next sweep reads again what this one read", "error", bucketErr(err))
	}
}

func keepAnswers(stretches []answersStretch) []answersStretch {
	kept := make([]answersStretch, 0, len(stretches))
	for _, next := range stretches {
		if i := slices.IndexFunc(kept, func(k answersStretch) bool { return k.Next == next.Next }); i >= 0 {
			kept[i].Bound = earliest(kept[i].Bound, next.Bound)
			continue
		}
		kept = append(kept, next)
	}
	return kept
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
