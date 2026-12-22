package redeliver

import (
	"encoding/json"
	"slices"
	"time"
)

// The sweep lists GitHub's failed attempts alone (status=failure). A redelivery's answer is a new
// attempt of the delivery: a failed one is in that listing, but an OK one only in GitHub's listing
// of OK attempts (status=success). So every request marks its record awaiting its answer
// (record.Awaiting), the record is due at once (attention), and the next sweep reads the OK
// attempts GitHub logged since the last read began, less listingLookback, and closes each record
// whose OK attempt it finds there. A read that settles that no answer came while the next request
// is not due marks the record unanswered (record.Unanswered), and the record is then due at its
// next request's time and not before: no sweep reads for it until then. When that request is due,
// a sweep reads the OK attempts back to the request itself, less listingLookback, once, and asks
// GitHub again only if that read-back finds no answer (decide): GitHub can list an OK answer late,
// below newer attempts, where the read after the request did not reach it. With no request
// awaiting, a sweep reads no OK attempt.
//
// The sweep's two listings assume every attempt GitHub logs is OK or failed by its status code, 200
// to 399 or 400 to 599. GitHub documents no status code for an attempt that got no HTTP answer,
// which neither listing returns, so the sweep never redelivers such an attempt and never reads such
// an answer. In the seven days before 2026-12-21T03:33Z, every one of the 4,619 failed attempts
// Dispatch's sweep redelivered, from a listing of every status, had a status code of 500, 502, 503
// or 504 (its "webhook redelivered" log lines).

// answersKey is the key of the stretches of GitHub's OK attempts a sweep left unread
// (answersProgress).
const answersKey = "answers"

// answersProgress is how far the sweeps' listing of OK attempts has got. Top is when the last read
// of them began (answerWindow.at): every OK attempt GitHub logged from Top less listingLookback up
// to that read's first page is read, and so is everything below, down to the bound of the oldest
// stretch, but the stretches in Owed, in the order the sweeps read them: what a cap, a rate limit
// or a failure cut a read short of. The next sweep that reads for an answer reads each stretch in
// Owed, then its newest OK attempts down to Top less listingLookback, all under the one page cap,
// and writes what it did not reach, so a read-back behind a gap of any length is read once, over as
// many sweeps as the cap needs, and an answer GitHub logs meanwhile is read too. Back and Low name
// the read-back such a cut left unfinished (answerWindow.back, answerWindow.low): Back is when it
// began, from GitHub's newest OK attempt, and Low the bound it reads down to; every page of it is
// read at Back or later. A sweep that has no request to read for deletes the progress, so a Top is
// never older than the sweeps that read since.
type answersProgress struct {
	Top  time.Time        `json:"top"`
	Back time.Time        `json:"back,omitzero"`
	Low  time.Time        `json:"low,omitzero"`
	Owed []answersStretch `json:"owed,omitempty"`
}

// answersStretch is a stretch of GitHub's listing of OK attempts still unread: from the page Next
// names, the newest page when empty, down to the first attempt older than Bound.
type answersStretch struct {
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

// held reports that the bucket holds a progress: the start of the last read, and perhaps stretches
// owed.
func (p answersProgress) held() bool { return !p.Top.IsZero() }

// owes reports that a read was cut short and left stretches unread.
func (p answersProgress) owes() bool { return len(p.Owed) > 0 }

// answerWindow is what this sweep's listing of OK attempts read for the answers to its requests:
// newest reports that it read its newest OK attempts to their end, which it reads only after every
// stretch it owed (readAnswers), and at is when it began that read, on the sweeper's clock. back
// and low are the read-back the read carries, begun at back from GitHub's newest OK attempt and
// read down to low, this sweep's or one an earlier sweep began and a cut left unfinished; zero when
// the read carries none.
type answerWindow struct {
	newest bool
	at     time.Time
	back   time.Time
	low    time.Time
}

// covers reports whether the sweep read every OK attempt that could answer one delivery's request
// awaiting its answer, made at requested, the request's claim, that the reads since the request
// had not: every stretch it owed and its newest OK attempts, which together reach down to the last
// read's start less listingLookback, or with no last read to the oldest request it read for
// (readAnswers), and a request listingLookback or more older than the moment the sweep began that
// read. GitHub gives a redelivery at most ten seconds for its answer, and the look-back is three
// times that, so the answer to such a request is in GitHub's log by the read. A request made later
// -- another sweeper's, claimed as this sweep reads, its claim run out before this sweep reaches
// the delivery -- may have an answer the read could not list: the sweep holds that delivery, and
// the sweep after reads for it (decide).
func (w answerWindow) covers(requested time.Time) bool {
	return w.newest && !requested.After(w.at.Add(-listingLookback))
}

// reachedBack reports whether the read finished a read-back, begun at or after due, a request's
// next request's time, down to since, the request's time, less listingLookback: the read-back a
// request awaiting its answer is owed once its next request is due, before that request is made
// (decide). Only pages read at or after due count: GitHub can list an answer late, below newer
// attempts, after a read that began before due passed those pages, and by due it has listed it. A
// read-back starts only for the due requests a sweep read for (readAnswers); a delivery whose claim
// ran out after the sweep read its index awaits from that claim, which the read did not go back
// to, and one that fell due after an unfinished read-back began waits for the read-back after it.
func (w answerWindow) reachedBack(since, due time.Time) bool {
	return w.newest && !w.back.IsZero() && !w.back.Before(due) && !w.low.After(since.Add(-listingLookback))
}

// awaitedRequest is a request this sweep reads for the answer to: when it was made, and whether its
// delivery's next request is due, which owes it a read back to that time (readAnswers).
type awaitedRequest struct {
	since time.Time
	due   bool
}

// awaited is each due delivery this sweep has not decided whose request's answer no sweep has read
// (record.awaitingSince), by GUID: one whose first read is still owed, and one marked unanswered
// whose next request is due. A record marked unanswered whose next request is still ahead, which
// the index brings in a sweep of the minute that request is due in, is read for no more.
func (r *sweepRun) awaited(due []openRecord) map[string]awaitedRequest {
	awaiting := map[string]awaitedRequest{}
	for _, open := range due {
		since := open.record.awaitingSince(r.now)
		if since.IsZero() || r.decided[open.guid] {
			continue
		}
		request := awaitedRequest{since: since, due: !r.now.Before(open.record.NextAttemptAt)}
		if !request.due && open.record.unanswered() {
			continue
		}
		awaiting[open.guid] = request
	}
	return awaiting
}

// readAnswers reads GitHub's OK attempts for the answers awaiting holds, and closes each record
// whose OK attempt it finds (decidePage). Its newest OK attempts it reads down to the last read's
// start less listingLookback (answersProgress.Top), or, with no last read held, down to the oldest
// request less listingLookback. A read-back an earlier sweep began and a cut left unfinished
// (answersProgress.Back) goes on in the stretches owed, whichever requests are due. With none
// unfinished, a request whose next one is due starts one: the newest OK attempts are read down to
// the oldest such request less listingLookback, from GitHub's newest page as this sweep finds it,
// so every page of the read-back is read at or after the moment that request fell due, however the
// cap spreads it, and none a read before that passed is trusted (answerWindow.reachedBack). The
// owed stretches are read first and the newest OK attempts last: the owed stretches are finite, so
// a cap that cuts every sweep short still reads on in them and they end, where the newest attempts
// grow with the traffic and, read first, could take every page of a small cap. All of it is under
// the sweep's page cap. What it does not reach is written as progress with its own start as Top
// and the read-back it carries as Back and Low, and its start alone when it reaches everything;
// with no request awaiting, the progress is deleted. An owed stretch whose first page fails for
// anything but a rate limit or the sweep's own end deletes the progress, so a link GitHub no longer
// takes does not stop every sweep there: the next sweep reads from the newest OK attempts down to
// the oldest request instead, and this one counts no answer read. Two stretches that start at the
// same page are read as one, down to the older bound (keepAnswers). It keeps when it began, before
// its first page (answerWindow.at), which decide holds each request's claim against
// (answerWindow.covers), and the read-back it carries (answerWindow.back and low), which decide
// holds each due request's read-back against (answerWindow.reachedBack).
func (r *sweepRun) readAnswers(awaiting map[string]awaitedRequest, held answersProgress) (limited bool, err error) {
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

// readAnswersProgress reads the unfinished listing of OK attempts the bucket holds, the zero value
// when it holds none.
func (s *Sweeper) readAnswersProgress() (answersProgress, error) {
	progress, _, err := readState[answersProgress](s.state, s.key(answersKey), "answers progress")
	return progress, err
}

// saveAnswers writes progress over whatever the bucket holds, or deletes the progress the bucket
// holds when progress names no last read. Two sweepers that overlap each write only pages they
// read, so the worst a lost or overwritten write does is make a later sweep read again what one of
// them read, or settle a first read too soon, which the read-back at the next request's time
// repairs; a write that fails is logged and no more.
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

// keepAnswers is stretches with two that start at the same page kept as one, where the first of
// them stands, down to the older of their bounds, which reads every attempt either would. A sweep
// the cap cuts before it reads its newest OK attempts owes a stretch from the newest page at each
// such cut, and kept apart they would cost one request each, more with every cut sweep.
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

// earliest is the earlier of a and b, a zero time standing for neither.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
