package redeliver

import (
	"encoding/json"
	"time"
)

// The sweep lists GitHub's failed attempts alone (status=failure). A redelivery's answer is a new
// attempt of the delivery: a failed one is in that listing, but an OK one only in GitHub's listing
// of OK attempts (status=success). So every request marks its record awaiting its answer
// (record.Awaiting), the record is due at once (attention), and the next sweep reads the OK
// attempts back to the oldest request awaiting its answer, less listingLookback, and closes each
// record whose OK attempt it finds there. A record is not asked for again while its answer is
// unread (decide). With no request awaiting, a sweep reads no OK attempt.
//
// The sweep's two listings assume every attempt GitHub logs is OK or failed by its status code, 200
// to 399 or 400 to 599. GitHub documents no status code for an attempt that got no HTTP answer,
// which neither listing returns, so the sweep never redelivers such an attempt and never reads such
// an answer. In the seven days before 2026-12-21T03:33Z, every one of the 4,619 failed attempts
// Dispatch's sweep redelivered, from a listing of every status, had a status code of 500, 502, 503
// or 504 (its "webhook redelivered" log lines).

// answersKey is the key of a listing of OK attempts a sweep left unfinished (answersProgress).
const answersKey = "answers"

// answersProgress is how far a listing of OK attempts read for answers got when a cap, a rate limit
// or a failure cut it short: Top is the start of the sweep that began it, and every OK attempt
// GitHub logged between Top and the page Next names is read, but not those from that page down to
// Bound. The next sweep reads the rest, so the answers to requests behind a gap of any length are
// read once, over as many sweeps as the page cap needs, and never given up.
type answersProgress struct {
	Top   time.Time `json:"top"`
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

func (p answersProgress) held() bool { return p.Next != "" }

// answerWindow is what a sweep's listing of OK attempts read for the answers to its requests: the
// head, every OK attempt from headFrom to the sweep's start, when headRead; and the rest an earlier
// sweep left unfinished, every one from restFrom to restTo, when restRead.
type answerWindow struct {
	headFrom         time.Time
	headRead         bool
	restFrom, restTo time.Time
	restRead         bool
}

// covers reports whether the window read the answer to a request made at since, listingLookback or
// more before now, the sweep's start, by when GitHub has logged its attempt.
func (w answerWindow) covers(since, now time.Time) bool {
	switch {
	case since.After(now.Add(-listingLookback)):
		return false
	case w.headRead && !since.Before(w.headFrom):
		return true
	}
	return w.restRead && !since.Before(w.restFrom) && !since.After(w.restTo)
}

// awaited is each due delivery this sweep has not decided whose request's answer no sweep has read
// (record.awaitingSince), by GUID, with the time of that request.
func (r *sweepRun) awaited(due []openRecord) map[string]time.Time {
	awaiting := map[string]time.Time{}
	for _, open := range due {
		if since := open.record.awaitingSince(r.now); !since.IsZero() && !r.decided[open.guid] {
			awaiting[open.guid] = since
		}
	}
	return awaiting
}

// readAnswers reads GitHub's OK attempts for the answers awaiting holds, and closes each record
// whose OK attempt it finds (decidePage). With no unfinished listing held, it reads one stretch,
// from the newest OK attempt down to the oldest request less listingLookback. With one held, whose
// sweep began at Top, it reads from the newest down to the oldest request made after Top less
// listingLookback, which that sweep's listing did not reach, and then the held rest, from its Next
// down to its Bound, lowered to the oldest request older than that when there is one. A stretch it
// does not finish is written as progress (answersProgress); a rest it does finish, or one no
// request still needs, is deleted. A rest whose first page fails for anything but a rate limit or
// the sweep's own end is deleted too, so a link GitHub no longer takes does not stop every sweep
// there: the next sweep reads those answers from the newest OK attempts instead.
func (r *sweepRun) readAnswers(awaiting map[string]time.Time, held answersProgress) (limited bool, err error) {
	r.awaiting, r.answersHeld = awaiting, held.held()
	split := time.Time{}
	if held.held() {
		split = held.Top.Add(-listingLookback)
	}
	var headFrom, restFrom time.Time
	for _, since := range awaiting {
		if held.held() && !since.After(split) {
			restFrom = earliest(restFrom, since)
		} else {
			headFrom = earliest(headFrom, since)
		}
	}
	floor := r.now.Add(-retention)
	if !headFrom.IsZero() {
		bound := later(headFrom.Add(-listingLookback), floor)
		r.answers.headFrom = bound.Add(listingLookback)
		limited, err := r.read(segment{bound: bound, answers: true})
		r.answers.headRead = r.answersRead
		if !r.answersRead && !held.held() && r.answersStop != "" {
			r.saveAnswers(answersProgress{Top: r.now, Next: r.answersStop, Bound: bound})
		}
		if limited || err != nil || !r.answersRead {
			return limited, err
		}
	}
	if !held.held() {
		return false, nil
	}
	if restFrom.IsZero() {
		r.saveAnswers(answersProgress{})
		return false, nil
	}
	bound := later(earliest(held.Bound, restFrom.Add(-listingLookback)), floor)
	r.answers.restFrom, r.answers.restTo = bound.Add(listingLookback), split
	limited, err = r.read(segment{from: held.Next, bound: bound, answers: true})
	r.answers.restRead = r.answersRead
	switch {
	case err != nil && !limited && r.answersStop == held.Next && r.ctx.Err() == nil:
		r.s.Logger.Warn("webhook redelivery cannot take up the listing of OK attempts an earlier sweep left unfinished; the next sweep reads those answers from the newest OK attempts instead",
			append(r.s.hookAttrs(), "bound", bound.Format(time.RFC3339), "error", err)...)
		r.saveAnswers(answersProgress{})
		r.report.Complete = false
		return false, nil
	case r.answersRead:
		r.saveAnswers(answersProgress{})
	case r.answersStop != "":
		r.saveAnswers(answersProgress{Top: held.Top, Next: r.answersStop, Bound: bound})
	}
	return limited, err
}

// readAnswersProgress reads the unfinished listing of OK attempts the bucket holds, the zero value
// when it holds none.
func (s *Sweeper) readAnswersProgress() (answersProgress, error) {
	progress, _, err := readState[answersProgress](s.state, s.key(answersKey), "answers progress")
	return progress, err
}

// saveAnswers writes progress over whatever the bucket holds, or deletes the progress the bucket
// holds when progress names no link. Two sweepers that overlap each write only pages they read, so
// the worst a lost or overwritten write does is make a later sweep read again what one of them
// read; a write that fails is logged and no more.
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

// earliest is the earlier of a and b, a zero time standing for neither.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
