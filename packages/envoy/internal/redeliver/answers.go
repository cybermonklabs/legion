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
// attempts back to the oldest request awaiting its answer, less listingLookback, and closes each
// record whose OK attempt it finds there. A record is not asked for again while its answer is
// unread (decide), and it awaits from the request itself until a sweep settles it, so every read
// for it goes back to that request. With no request awaiting, a sweep reads no OK attempt.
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

// answersProgress is what of GitHub's listing of OK attempts the sweeps still owe the requests
// awaiting their answers, when a cap, a rate limit or a failure cut a sweep's listing short. Top is
// the start of the last sweep that read the OK attempts: every OK attempt GitHub logged from Top
// less listingLookback up to that sweep's first page is read, and so is everything below, down to
// the oldest request's bound, but the stretches in Owed, in the order the sweeps read them. The
// next sweep reads each stretch in Owed, then its newest OK attempts down to Top less
// listingLookback, all under the one page cap, and writes what it did not reach, so the answers to
// requests behind a gap of any length are read once, over as many sweeps as the cap needs, and an
// answer GitHub logs meanwhile is read too.
type answersProgress struct {
	Top  time.Time        `json:"top"`
	Owed []answersStretch `json:"owed,omitempty"`
}

// answersStretch is a stretch of GitHub's listing of OK attempts still unread: from the page Next
// names, the newest page when empty, down to the first attempt older than Bound.
type answersStretch struct {
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

func (p answersProgress) held() bool { return len(p.Owed) > 0 }

// answerWindow is what this sweep's listing of OK attempts read for the answers to its requests:
// newest reports that it read its newest OK attempts to their end, which it reads only after every
// stretch it owed (readAnswers), and at is when it began that read, on the sweeper's clock.
type answerWindow struct {
	newest bool
	at     time.Time
}

// covers reports whether the sweep read every OK attempt that could answer one delivery's request
// awaiting its answer, made at requested, the request's claim: every stretch it owed and its
// newest OK attempts, which together reach down to the oldest request it read for less
// listingLookback (readAnswers), and a request listingLookback or more older than the moment the
// sweep began that read. GitHub gives a redelivery at most ten seconds for its answer, and the
// look-back is three times that, so the answer to such a request is in GitHub's log by the read. A
// request made later -- another sweeper's, claimed as this sweep reads, its claim run out before
// this sweep reaches the delivery -- may have an answer the read could not list: the sweep holds
// that delivery, and the sweep after reads for it (decide).
func (w answerWindow) covers(requested time.Time) bool {
	return w.newest && !requested.After(w.at.Add(-listingLookback))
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
// whose OK attempt it finds (decidePage). With no progress held it reads its newest OK attempts
// down to the oldest request less listingLookback. With progress held it reads each owed stretch
// first, the oldest lowered to the oldest request less listingLookback when that is older, and
// then its newest OK attempts down to the progress's Top less listingLookback: the owed stretches
// are finite, so a cap that cuts every sweep short still reads on in them and they end, where the
// newest attempts grow with the traffic and, read first, could take every page of a small cap. All
// of it is under the sweep's page cap. What it does not reach is written as progress, Top this
// sweep's start; with nothing owed, or no request awaiting, the progress is deleted. An owed
// stretch whose first page fails for anything but a rate limit or the sweep's own end deletes the
// progress, so a link GitHub no longer takes does not stop every sweep there: the next sweep reads
// from the newest OK attempts down to the oldest request instead, and this one counts no answer
// read. Two stretches that start at the same page are read as one, down to the older bound
// (keepAnswers). It keeps when it began, before its first page (answerWindow.at), which decide
// holds each request's claim against (answerWindow.covers).
func (r *sweepRun) readAnswers(awaiting map[string]time.Time, held answersProgress) (limited bool, err error) {
	r.awaiting, r.answersHeld = awaiting, held.held()
	if len(awaiting) == 0 {
		r.saveAnswers(answersProgress{})
		return false, nil
	}
	r.answers.at = r.s.now()
	var oldest time.Time
	for _, since := range awaiting {
		oldest = earliest(oldest, since)
	}
	floor := r.now.Add(-retention)
	owed := slices.Clone(held.Owed)
	newest := answersStretch{Bound: oldest.Add(-listingLookback)}
	if held.held() {
		newest.Bound = held.Top.Add(-listingLookback)
		lowest := slices.IndexFunc(owed, func(s answersStretch) bool {
			return !slices.ContainsFunc(owed, func(o answersStretch) bool { return o.Bound.Before(s.Bound) })
		})
		owed[lowest].Bound = earliest(owed[lowest].Bound, oldest.Add(-listingLookback))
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
		r.saveAnswers(answersProgress{Top: r.now, Owed: left})
		return limited, err
	}
	r.saveAnswers(answersProgress{})
	return false, nil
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
