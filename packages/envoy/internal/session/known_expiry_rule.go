package session

import (
	"cmp"
	"iter"
	"slices"
	"strings"
	"time"
)

// ExpiryLossPatience is how long a possible loss waits for its session to catch up before the session is told of it.
const ExpiryLossPatience = time.Hour

// ExpiryBehindMost bounds the messages that a record names behind an owed one. The last of them stands for the rest.
const ExpiryBehindMost = 16

// ExpiryRead is what the writer of a record knows of the stream and of the session. First, the stream's first
// sequence, was read after the position that Proof rests on: the other way round, a message that expired between the
// two reads would count as read. FirstAt is when that first message was stored. NotedFrom is the walk's
// (ExpiryWalk.NotedFrom), and 0 where that is not known. Unanswered are the old messages that were handed to the session
// and wait for its answer. Answered reports whether the listener has seen the session answer a message of the stream, or
// has withheld it since it was last shown. StoredFrom reads when the first message from sequence on was stored, and gives
// 0 where the server does not say. It is asked where the time of an open set's place is too old to judge by.
type ExpiryRead struct {
	StreamID   string
	First      uint64
	FirstAt    int64
	NotedFrom  uint64
	MaxAge     time.Duration
	Now        time.Time
	Proof      ExpiryProof
	Unanswered []ExpiryCandidate
	Answered   func(message ExpiryCandidate) bool
	StoredFrom func(sequence uint64) int64
}

// WrittenAt is r as it may be written at now. That a session has caught up is the one part of r that ages: mail that was
// young grows old, and the walk records it an hour after a listener counts it as old. So r says it only where now is
// within ten minutes of the server's time on the position, for mail that lives 72 hours. Further apart, r has waited too
// long or this clock is wrong. Milliseconds of the wall clock are compared, since the monotonic clock of a time.Time
// stands still while the machine sleeps.
func (r ExpiryRead) WrittenAt(now time.Time) ExpiryRead {
	if selectedControl == "neither-check" {
		return r.WrittenAtControlNeitherCheck(now)
	}
	apart, most := now.UnixMilli()-r.Proof.At.UnixMilli(), (r.MaxAge / 72 / 6).Milliseconds()
	r.Proof.CaughtUp = r.Proof.CaughtUp && -most <= apart && apart <= most
	return r
}

func (r ExpiryRead) ended(message ExpiryCandidate) bool {
	return message.StreamID != r.StreamID || r.First > message.Sequence
}

func (r ExpiryRead) gone() ExpiryKey {
	return ExpiryKey{StreamID: r.StreamID, Sequence: max(r.First, 1) - 1}
}

// speaks reports whether the proof holds from next on, no message from next on being stored before storedAt: then no
// server had removed any of them when the position was read, and none was passed unread.
func (r ExpiryRead) speaks(next uint64, storedAt int64) bool {
	return r.reaches(next) && r.outlivedBy(storedAt)
}

func (r ExpiryRead) reaches(next uint64) bool {
	if selectedControl == "place-moves-past-the-front" {
		return r.reachesControlPlaceMovesPastTheFront(next)
	}
	return r.First <= next && r.Proof.From <= next && !r.Proof.At.IsZero()
}

func (r ExpiryRead) outlivedBy(storedAt int64) bool {
	return time.UnixMilli(storedAt).Add(r.MaxAge).After(r.Proof.At.Add(ExpiryFrontMargin))
}

// hasRead takes no proof from the consumer's position for a message that was shown again: an acknowledgement that
// answers an earlier delivery moves that position over the message as well.
func (r ExpiryRead) hasRead(owed ExpiryCandidate) bool {
	if selectedControl == "position" {
		return r.hasReadControlPosition(owed)
	}
	return owed.StreamID == r.StreamID && (r.Answered != nil && r.Answered(owed) ||
		owed.Shown == nil && owed.Sequence <= r.Proof.Through && r.speaks(owed.Sequence, owed.StoredAt))
}

// notedAfter reports whether each walker that passed a message after owed has noted it.
func (r ExpiryRead) notedAfter(owed ExpiryCandidate) bool {
	if selectedControl == "names-are-always-trusted" {
		return r.notedAfterControlNamesAreAlwaysTrusted(owed)
	}
	return r.NotedFrom > 0 && r.NotedFrom <= owed.Sequence+1
}

// Pass records that the expiry walk passes next, or that a relay hands it out, and that the session has not read it.
func (e *KnownExpiry) Pass(next ExpiryCandidate) {
	if e.Covers(next) {
		return
	}
	e.takeSettled()
	e.Owe(next)
}

// Show records the delivery at which a relay is about to show the session a message that can have been handed out
// before. From then on the message stands on the record for itself alone: a late word about an earlier delivery can end
// the consumer's wait for it, and then nothing else says that the session has not read it. What it stood for passes to
// the next message behind it and to its open set.
func (e *KnownExpiry) Show(shown ExpiryCandidate) {
	at := slices.IndexFunc(e.Owed, func(owed ExpiryCandidate) bool { return owed.Key() == shown.Key() })
	switch {
	case at < 0:
		if e.Judged.StreamID != shown.StreamID || shown.Sequence > e.Judged.Sequence {
			e.takeBehind(func(owed ExpiryCandidate) bool { return owed.Key() == shown.Key() })
			e.Owed = append(e.Owed, shown)
		}
	case e.Owed[at].Shown == nil:
		if next, waits := e.Owed[at].next(0); waits {
			e.Owed = append(e.Owed, next)
		}
		e.Owed[at].Behind = nil
		e.open(e.Owed[at])
		e.Owed[at].Shown = shown.Shown
	case shown.ShownAfter(*e.Owed[at].Shown):
		e.Owed[at].Shown = shown.Shown
	}
}

// Reconcile takes the owed messages that the session has read off the record and records those that left the stream
// unread as lost. Nothing hands out what lies before the start of the session's consumer. Once the session has caught
// up, that leaves the record: as lost, or without a record where the session was told already under this consumer. An
// open set's place moves as far as the proof speaks. Where the front has passed it first, what left in between is a
// possible loss. A set closes once its session has caught up, or once a loss leaves nothing for it to stand for (end).
func (e *KnownExpiry) Reconcile(read ExpiryRead) {
	e.takeSettled()
	e.take(read.hasRead)
	for _, message := range slices.SortedFunc(slices.Values(read.Unanswered), bySequence) {
		if e.Judged.StreamID != message.StreamID || message.Sequence > e.Judged.Sequence {
			e.Owe(message)
		}
	}
	for _, owed := range slices.SortedFunc(slices.Values(e.Owed), bySequence) {
		if read.ended(owed) {
			e.end(owed, read)
		}
	}
	e.Open = slices.DeleteFunc(e.Open, func(set ExpiryOpenSet) bool { return set.StreamID != read.StreamID })
	for i := range e.Open {
		e.judge(&e.Open[i], read)
	}
	if read.Proof.CaughtUp {
		e.settleBefore(read)
	}
	e.Open = slices.DeleteFunc(e.Open, func(set ExpiryOpenSet) bool {
		return read.Proof.CaughtUp && set.Sequence >= read.Proof.Through
	})
	for i, lost := range e.Lost {
		if read.Proof.CaughtUp || e.Stopped || !read.Now.Before(time.UnixMilli(lost.DueAt)) {
			e.Lost[i].DueAt = 0
		}
	}
}

// end records owed, which has left the stream unread, as lost. The loss stands for all of its set that left before it and
// with it. The next message behind it that is still stored takes its place. An open set goes on only where more can wait
// behind owed than the record says.
func (e *KnownExpiry) end(owed ExpiryCandidate, read ExpiryRead) {
	if selectedControl == "loss-opens-its-place" {
		e.endControlLossOpensItsPlace(owed, read)
		return
	}
	at := slices.IndexFunc(e.Owed, func(held ExpiryCandidate) bool { return held.Key() == owed.Key() })
	next, waits := owed.next(read.First)
	waits = waits && owed.StreamID == read.StreamID
	if waits {
		e.Owed[at] = next
	} else {
		e.Owed = slices.Delete(e.Owed, at, at+1)
	}
	e.Lose(owed)
	if owed.StreamID != read.StreamID {
		return
	}
	e.Judged = read.gone()
	if read.notedAfter(owed) && (owed.Noted || waits) {
		e.Open = slices.DeleteFunc(e.Open, func(set ExpiryOpenSet) bool {
			return set.StreamID == owed.StreamID && set.AccessFacts.Equal(owed.AccessFacts)
		})
		return
	}
	set := e.openSet(owed)
	if set == nil && owed.Shown == nil {
		set = e.open(owed)
	}
	if set != nil {
		set.passLoss(read)
	}
}

func (e *KnownExpiry) judge(set *ExpiryOpenSet, read ExpiryRead) {
	if selectedControl == "place-keeps-an-older-time" {
		e.judgeControlPlaceKeepsAnOlderTime(set, read)
		return
	}
	if selectedControl == "place-moves-by-any-time" {
		e.judgeControlPlaceMovesByAnyTime(set, read)
		return
	}
	for _, settled := range e.Settled {
		if settled.StreamID == set.StreamID && settled.FirstSequence <= set.Sequence+1 {
			set.Sequence = max(set.Sequence, settled.Sequence)
		}
	}
	if next := set.Sequence + 1; read.Proof.Through >= next && read.reaches(next) {
		if !read.outlivedBy(set.StoredAt) && read.StoredFrom != nil {
			set.StoredAt = max(set.StoredAt, read.StoredFrom(next))
		}
		if read.outlivedBy(set.StoredAt) {
			set.moveTo(read.Proof.Through, read.Proof.StoredAt)
		}
	}
	if read.First > set.Sequence+1 {
		e.loseAfter(*set, read.Now.Add(ExpiryLossPatience).UnixMilli())
		set.passLoss(read)
		e.Judged = read.gone()
	}
}

func (e *KnownExpiry) settleBefore(read ExpiryRead) {
	before := func(streamID string, sequence uint64) bool {
		return streamID == read.StreamID && sequence < read.Proof.From
	}
	told := !e.ToldUnder.IsZero() && e.ToldUnder.Equal(read.Proof.Began)
	e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
		if !before(owed.StreamID, owed.Sequence) {
			return false
		}
		if !told {
			e.Lose(owed)
		}
		return true
	})
	if told && read.First <= read.Proof.From {
		e.Lost = slices.DeleteFunc(e.Lost, func(lost ExpiryCandidate) bool {
			streamID, possible := strings.CutPrefix(lost.StreamID, afterKeyPrefix)
			return possible && before(streamID, lost.Sequence) && !e.reported(lost.Key())
		})
	}
	if told || slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool { return !e.reported(lost.Key()) }) {
		e.Open = slices.DeleteFunc(e.Open, func(set ExpiryOpenSet) bool {
			if !before(set.StreamID, set.Sequence+1) {
				return false
			}
			if !told {
				e.loseAfter(set, 0)
			}
			return true
		})
	}
}

func (s *ExpiryOpenSet) moveTo(sequence uint64, storedAt int64) {
	if sequence >= s.Sequence {
		s.Sequence, s.StoredAt = sequence, max(s.StoredAt, storedAt)
	}
}

// passLoss moves the set past what a loss that is recorded in the same write stands for: all that is gone, and all
// through the end of the proof, where a message can have left before it was handed out.
func (s *ExpiryOpenSet) passLoss(read ExpiryRead) {
	s.moveTo(read.gone().Sequence, read.FirstAt)
	if read.Proof.From <= read.First {
		s.moveTo(read.Proof.Through, read.Proof.StoredAt)
	}
}

// Withhold records that the listener, or the host, did not show the session the message under key at delivery. That
// says nothing of a message that has been shown again since.
func (e *KnownExpiry) Withhold(key ExpiryKey, delivery ExpiryDelivery) {
	if selectedControl == "fence" {
		e.WithholdControlFence(key, delivery)
		return
	}
	if e != nil {
		e.take(func(owed ExpiryCandidate) bool { return owed.Key() == key && !owed.ShownAfter(delivery) })
	}
}

// Answer records that the session has answered the message under key, at whichever delivery. It ends the wait for a
// notice after the last one. It moves no other place: what lies before that message can still have left unseen.
func (e *KnownExpiry) Answer(key ExpiryKey) {
	if selectedControl == "answers" {
		e.AnswerControlAnswers(key)
		return
	}
	if e != nil {
		e.Told, e.Stopped = false, false
		e.TakeAnswered(key)
	}
}

// TakeAnswered takes the message under key, which the session has answered at whichever delivery, off the record. The
// wait for a notice goes on.
func (e *KnownExpiry) TakeAnswered(key ExpiryKey) {
	e.take(func(owed ExpiryCandidate) bool { return owed.Key() == key })
}

// Stop makes each loss that waits due at the session's return, and so is one that is found then.
func (e *KnownExpiry) Stop() {
	if selectedControl == "stop-keeps-told" {
		e.StopControlStopKeepsTold()
		return
	}
	e.Told, e.Stopped = false, true
	for i := range e.Lost {
		e.Lost[i].DueAt = 0
	}
}

func (e *KnownExpiry) owed(key ExpiryKey) ExpiryCandidate {
	if e != nil {
		for _, owed := range e.Owed {
			if owed.Key() == key {
				return owed
			}
		}
	}
	return ExpiryCandidate{}
}

// EachOwed yields each message that the record names as owed, with those behind another one.
func (e *KnownExpiry) EachOwed() iter.Seq[ExpiryCandidate] {
	return func(yield func(ExpiryCandidate) bool) {
		if e == nil {
			return
		}
		for _, owed := range e.Owed {
			if !yield(owed) {
				return
			}
			for _, behind := range owed.Behind {
				if !yield(owed.following(behind)) {
					return
				}
			}
		}
	}
}

// OldestOwed is the first message from sequence from on, of the stream at streamID, that the session is owed, with
// those behind another one. It is 0 where the record names none.
func (e *KnownExpiry) OldestOwed(streamID string, from uint64) (oldest uint64) {
	if selectedControl == "names-behind-do-not-count" {
		return e.OldestOwedControlNamesBehindDoNotCount(streamID, from)
	}
	if selectedControl == "owed-of-another-stream-counts" {
		return e.OldestOwedControlOwedOfAnotherStreamCounts(streamID, from)
	}
	for owed := range e.EachOwed() {
		if owed.StreamID == streamID && owed.Sequence >= from && (oldest == 0 || owed.Sequence < oldest) {
			oldest = owed.Sequence
		}
	}
	return oldest
}

// Owes reports whether the session is owed the message under key.
func (e *KnownExpiry) Owes(key ExpiryKey) bool {
	for owed := range e.EachOwed() {
		if owed.Key() == key {
			return true
		}
	}
	return false
}

// ShownAfter reports whether the session is owed the message under key and was shown it again after delivery.
func (e *KnownExpiry) ShownAfter(key ExpiryKey, delivery ExpiryDelivery) bool {
	return e.owed(key).ShownAfter(delivery)
}

// ShownAgain reports whether the record alone can say that the session has answered the message under key.
func (e *KnownExpiry) ShownAgain(key ExpiryKey) bool {
	return e.owed(key).Shown != nil
}

// AnswerCounts reports whether the session's answer to the message under key changes the record.
func (e *KnownExpiry) AnswerCounts(key ExpiryKey) bool {
	return e != nil && (e.Told || e.Owes(key))
}

// Unsettled reports whether a later look at the stream or at the session's consumer can change the record.
func (e *KnownExpiry) Unsettled() bool {
	return e != nil && (len(e.Owed)+len(e.Open) > 0 || slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool { return lost.DueAt > 0 }))
}

// settlesOwed is Settles for an owed message. A saved position is a consumer's, so it does not speak for a message that
// was shown again (hasRead).
func (e *KnownExpiry) settlesOwed(owed ExpiryCandidate) bool {
	if selectedControl == "saved" {
		return e.settlesOwedControlSaved(owed)
	}
	return owed.Shown == nil && e.Settles(owed.StreamID, owed.Sequence, owed.Sequence)
}

func (e *KnownExpiry) takeSettled() { e.take(e.settlesOwed) }

func (e *KnownExpiry) take(read func(ExpiryCandidate) bool) {
	if selectedControl == "opens" {
		e.takeControlOpens(read)
		return
	}
	var taken []ExpiryCandidate
	e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
		if !read(owed) {
			return false
		}
		taken = append(taken, owed)
		return true
	})
	for _, owed := range taken {
		if owed.Shown == nil {
			e.open(owed)
		}
	}
	e.takeBehind(read)
}

func (e *KnownExpiry) takeBehind(read func(ExpiryCandidate) bool) {
	for i, owed := range e.Owed {
		waits := slices.DeleteFunc(slices.Clone(owed.Behind), func(behind ExpiryBehind) bool { return read(owed.following(behind)) })
		if len(waits) < len(owed.Behind) {
			e.Owed[i].Behind = waits
		}
	}
}

func (c ExpiryCandidate) following(behind ExpiryBehind) ExpiryCandidate {
	return ExpiryCandidate{StreamID: c.StreamID, Sequence: behind.Sequence, StoredAt: behind.StoredAt, AccessFacts: c.AccessFacts}
}

// next is the first message behind c at from or after it, with what stands behind that one.
func (c ExpiryCandidate) next(from uint64) (next ExpiryCandidate, waits bool) {
	at := slices.IndexFunc(c.Behind, func(behind ExpiryBehind) bool { return behind.Sequence >= from })
	if at < 0 {
		return ExpiryCandidate{}, false
	}
	next = c.following(c.Behind[at])
	next.Noted, next.Behind = c.Noted, slices.Clone(c.Behind[at+1:])
	return next, true
}

// covers reports whether nothing is to record of next, which is c itself or a later message of its set.
func (c ExpiryCandidate) covers(next ExpiryCandidate) bool {
	if selectedControl == "later-mail-is-not-named" {
		return c.coversControlLaterMailIsNotNamed(next)
	}
	last := c.Sequence
	if len(c.Behind) > 0 {
		last = c.Behind[len(c.Behind)-1].Sequence
	}
	switch {
	case next.Sequence == c.Sequence:
		return c.Noted || !next.Noted
	case next.Sequence > last:
		return !c.Noted
	default:
		return slices.ContainsFunc(c.Behind, func(behind ExpiryBehind) bool { return behind.Sequence == next.Sequence })
	}
}

// noting is c with next, a later message of its set, named behind it.
func (c ExpiryCandidate) noting(next ExpiryCandidate) ExpiryCandidate {
	if selectedControl == "names-without-end" {
		return c.notingControlNamesWithoutEnd(next)
	}
	at, _ := slices.BinarySearchFunc(c.Behind, next.Sequence, func(behind ExpiryBehind, sequence uint64) int {
		return cmp.Compare(behind.Sequence, sequence)
	})
	c.Behind = slices.Insert(slices.Clone(c.Behind), at, ExpiryBehind{Sequence: next.Sequence, StoredAt: next.StoredAt})
	if len(c.Behind) > ExpiryBehindMost {
		c.Behind, c.Noted = c.Behind[:ExpiryBehindMost], false
	}
	return c
}

func (e *KnownExpiry) openSet(owed ExpiryCandidate) *ExpiryOpenSet {
	for i := range e.Open {
		if e.Open[i].StreamID == owed.StreamID && e.Open[i].AccessFacts.Equal(owed.AccessFacts) {
			return &e.Open[i]
		}
	}
	return nil
}

// open returns the open set of owed's access facts, which stands for what can wait behind owed. A new one begins at owed.
// From then on the record does not name all that can wait behind an earlier message of the set, unless it names all that
// waits behind owed.
func (e *KnownExpiry) open(owed ExpiryCandidate) *ExpiryOpenSet {
	if !owed.Noted || len(owed.Behind) > 0 {
		for i, held := range e.Owed {
			if held.Sequence < owed.Sequence && held.StreamID == owed.StreamID && held.AccessFacts.Equal(owed.AccessFacts) {
				e.Owed[i].Noted = false
			}
		}
	}
	if set := e.openSet(owed); set != nil {
		return set
	}
	e.Open = append(e.Open, ExpiryOpenSet{StreamID: owed.StreamID, Sequence: owed.Sequence, StoredAt: owed.StoredAt, AccessFacts: owed.AccessFacts})
	return &e.Open[len(e.Open)-1]
}

// Settles reports whether a saved position settles each message from first through through.
func (e *KnownExpiry) Settles(streamID string, first, through uint64) bool {
	return e != nil && slices.ContainsFunc(e.Settled, func(s ExpirySettled) bool {
		return s.StreamID == streamID && s.FirstSequence <= first && s.Sequence >= through
	})
}

// Covers reports whether the expiry walk has nothing to record of next: next is settled, or the record names it, or it
// can wait unnamed behind an unsettled message of the same access facts that is owed. Whatever ends that message opens
// its set at it, before next.
func (e *KnownExpiry) Covers(next ExpiryCandidate) bool {
	if selectedControl == "covers" {
		return e.CoversControlCovers(next)
	}
	return e.Settles(next.StreamID, next.Sequence, next.Sequence) ||
		e != nil && slices.ContainsFunc(e.Owed, func(held ExpiryCandidate) bool {
			if held.Shown != nil {
				return held.Key() == next.Key()
			}
			return held.StreamID == next.StreamID && held.Sequence <= next.Sequence && held.AccessFacts.Equal(next.AccessFacts) &&
				!e.settlesOwed(held) && held.covers(next)
		})
}

// Followed reports whether topic was followed when the message at sequence was stored. A record
// with no boundary for the stream comes from a build that kept none, so its mail counts as owed.
func (e *KnownExpiry) Followed(streamID, topic string, sequence uint64) bool {
	if e == nil || e.StreamID != streamID {
		return true
	}
	for _, follow := range e.Follows {
		if follow.Topic == topic {
			return sequence > follow.AfterSequence
		}
	}
	return sequence > e.RegisteredAfter
}

func bySequence(a, b ExpiryCandidate) int { return cmp.Compare(a.Sequence, b.Sequence) }

// Owe keeps the oldest owed message of each set of access facts, with those that it names behind it, beside those that a
// relay has shown (Show). A message stands once, under the facts it had first.
func (e *KnownExpiry) Owe(next ExpiryCandidate) {
	if selectedControl == "replaces" {
		e.OweControlReplaces(next)
		return
	}
	for i, held := range e.Owed {
		if held.Key() == next.Key() {
			e.Owed[i].Noted = held.Noted || next.Noted
			return
		}
	}
	if e.Owes(next.Key()) {
		return
	}
	for i, held := range e.Owed {
		if held.Shown == nil && held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts) {
			switch {
			case next.Sequence < held.Sequence:
				e.Owed[i] = next
			case !held.covers(next):
				e.Owed[i] = held.noting(next)
			}
			return
		}
	}
	e.Owed = append(e.Owed, next)
}

// Lose keeps the oldest loss of each set that no outstanding report covers: a report's
// confirmation clears only its own, so a later loss of the same set stands beside it.
func (e *KnownExpiry) Lose(next ExpiryCandidate) {
	if slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool { return lost.Key() == next.Key() }) {
		return
	}
	next.Shown, next.Noted, next.Behind = nil, false, nil
	for i, held := range e.Lost {
		if held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts) && !e.reported(held.Key()) {
			if next.Sequence < held.Sequence {
				e.Lost[i] = next
			}
			return
		}
	}
	e.Lost = append(e.Lost, next)
}

// loseAfter records that what followed set's place can have left the stream unread. No message names that loss, so
// its number is the place's next one, or the next that no other such loss on the record has. It joins one that the
// session is not told of yet, and that one keeps its time.
func (e *KnownExpiry) loseAfter(set ExpiryOpenSet, dueAt int64) {
	stream, number := AfterKeyStream(set.StreamID), set.Sequence+1
	for _, held := range e.Lost {
		if held.StreamID == stream {
			number = max(number, held.Sequence+1)
		}
	}
	e.Lose(ExpiryCandidate{StreamID: stream, Sequence: number, DueAt: dueAt, AccessFacts: set.AccessFacts})
}

// KeepSettled saves a consumer's position, joined with those that it touches, and takes what it settles off the record.
func (e *KnownExpiry) KeepSettled(next ExpirySettled) {
	if next.Sequence < next.FirstSequence {
		return
	}
	defer e.takeSettled()
	kept := make([]ExpirySettled, 0, len(e.Settled)+1)
	for _, held := range e.Settled {
		if held.StreamID == next.StreamID && next.FirstSequence <= held.Sequence+1 && held.FirstSequence <= next.Sequence+1 {
			next.FirstSequence = min(next.FirstSequence, held.FirstSequence)
			next.Sequence = max(next.Sequence, held.Sequence)
			continue
		}
		kept = append(kept, held)
	}
	e.Settled = append(kept, next)
}

// ConfirmedPosition is the last sequence before the stream's front in the newest front gap the session has confirmed.
func (e *KnownExpiry) ConfirmedPosition(streamID string) uint64 {
	if e == nil || streamID == "" {
		return 0
	}
	return e.confirmedUnder(FrontKeyStream(streamID))
}

func (e *KnownExpiry) confirmedUnder(keyStream string) uint64 {
	for _, held := range e.Confirmed {
		if held.StreamID == keyStream {
			return held.Sequence
		}
	}
	return 0
}

// EffectivePosition is position, or the last sequence before the front in a front gap that the session has confirmed,
// where that is later. confirming is the notice that the registration at hand confirms: the record still holds its
// report, and without it the answer would tell the session the very gap that it confirms.
func (e *KnownExpiry) EffectivePosition(streamID string, position uint64, confirming *ExpiryKey) uint64 {
	position = max(position, e.ConfirmedPosition(streamID))
	if confirming == nil {
		return position
	}
	if confirming.StreamID == FrontKeyStream(streamID) {
		position = max(position, confirming.Sequence)
	}
	if e == nil {
		return position
	}
	for _, report := range e.Reports {
		for _, notice := range report.Notices {
			if report.Key == *confirming && notice.StreamID == FrontKeyStream(streamID) {
				position = max(position, notice.Sequence)
			}
		}
	}
	return position
}

// FrontNoticed reports whether the record keeps a gap of the stream's front past position until the session confirms
// it, or holds that the session has.
func (e *KnownExpiry) FrontNoticed(streamID string, position uint64) bool {
	return e.ConfirmedPosition(streamID) > position || e != nil && slices.ContainsFunc(e.Notices, func(notice ExpiryKey) bool {
		return notice.StreamID == FrontKeyStream(streamID) && notice.Sequence > position
	})
}

func (e *KnownExpiry) keepConfirmed(key ExpiryKey) {
	if !strings.HasPrefix(key.StreamID, frontKeyPrefix) {
		return
	}
	for i, held := range e.Confirmed {
		if held.StreamID == key.StreamID {
			e.Confirmed[i].Sequence = max(held.Sequence, key.Sequence)
			return
		}
	}
	e.Confirmed = append(e.Confirmed, key)
}

// Notice owes the session one notice that no message stands behind. Of one stream only the newest waits, since its
// confirmation covers each earlier one.
func (e *KnownExpiry) Notice(key ExpiryKey) {
	if key.StreamID != DamagedRecordStream && e.confirmedUnder(key.StreamID) >= key.Sequence || e.reported(key) {
		return
	}
	for i, held := range e.Notices {
		if held.StreamID == key.StreamID && !e.reported(held) {
			e.Notices[i].Sequence = max(held.Sequence, key.Sequence)
			return
		}
	}
	e.Notices = append(e.Notices, key)
}

// Confirm clears exactly what the report under key covers. A front gap goes out under its own key before the record
// holds it, so its confirmation can come first, and then it keeps the later write from telling it again.
func (e *KnownExpiry) Confirm(key ExpiryKey) {
	at := slices.IndexFunc(e.Reports, func(report ExpiryReport) bool { return report.Key == key })
	if at < 0 {
		e.keepConfirmed(key)
		return
	}
	report := e.Reports[at]
	e.Lost = slices.DeleteFunc(e.Lost, func(lost ExpiryCandidate) bool { return slices.Contains(report.Losses, lost.Key()) })
	e.Notices = slices.DeleteFunc(e.Notices, func(notice ExpiryKey) bool { return slices.Contains(report.Notices, notice) })
	for _, told := range report.Notices {
		e.keepConfirmed(told)
	}
	e.Reports = slices.Delete(e.Reports, at, at+1)
}

func (e *KnownExpiry) reported(key ExpiryKey) bool {
	return slices.ContainsFunc(e.Reports, func(report ExpiryReport) bool {
		return slices.Contains(report.Losses, key) || slices.Contains(report.Notices, key)
	})
}

func (e *KnownExpiry) stands(report ExpiryReport, permits func(ExpiryAccessFacts) bool) bool {
	return len(report.Notices) > 0 || slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool {
		return slices.Contains(report.Losses, lost.Key()) && permits(lost.AccessFacts)
	})
}

// Carries reports whether a frame may tell the session of the report under key, permits being what its access is now.
// A frame changes no record, and the session's confirmation clears each loss of the report, so a frame carries it only
// while the session may read all of them.
func (e *KnownExpiry) Carries(key ExpiryKey, permits func(ExpiryAccessFacts) bool) bool {
	return e != nil && slices.ContainsFunc(e.Reports, func(report ExpiryReport) bool {
		return report.Key == key && len(e.forbidden(report, permits)) == 0
	})
}

func (e *KnownExpiry) forbidden(report ExpiryReport, permits func(ExpiryAccessFacts) bool) []ExpiryKey {
	var forbidden []ExpiryKey
	for _, lost := range e.Lost {
		if slices.Contains(report.Losses, lost.Key()) && !permits(lost.AccessFacts) {
			forbidden = append(forbidden, lost.Key())
		}
	}
	return forbidden
}

// Report returns the notice that the session is told now, nil for none, and whether it is a new one, which goes out
// under key: one that no report of the session ever had, since a host shows nothing for a key that it has confirmed. A
// report that was given keeps its key until it is confirmed, and of its losses those that the session may read now: its
// confirmation clears what it holds, so the others go back and are told by a later one. While the session may read none
// of them it is silent, and what may be told meanwhile has a report of its own. Of several that stand, the one that was
// told last goes on.
//
// A new report covers each loss that no other does, once one of them is due. After it neither a loss nor a gap of the
// stream's front is told until the session answers a message or comes back after a stop. A gap of the front does not
// wait behind a report that may not be told now, since the session may never have heard that one. under is the consumer
// that the session has now, by the time at which it was made, and zero where that is not known.
func (e *KnownExpiry) Report(permits func(ExpiryAccessFacts) bool, key ExpiryKey, under time.Time) (report *ExpiryReport, fresh bool) {
	for i, held := range slices.Backward(e.Reports) {
		if e.stands(held, permits) {
			forbidden := e.forbidden(held, permits)
			held.Losses = slices.DeleteFunc(slices.Clone(held.Losses), func(loss ExpiryKey) bool { return slices.Contains(forbidden, loss) })
			e.Reports = append(slices.Delete(e.Reports, i, i+1), held)
			return &held, false
		}
	}
	return e.report(permits, key, under)
}

// ReportFront records the front gap that a frame carries under its own key gone. The notice says that messages are
// missing, so it stands for each loss on the record as well. answered says that the session has answered a message since
// that frame, so the wait for a further notice is over before it is written.
func (e *KnownExpiry) ReportFront(permits func(ExpiryAccessFacts) bool, gone ExpiryKey, answered bool, under time.Time) {
	e.Notice(gone)
	if slices.Contains(e.Notices, gone) && !e.reported(gone) {
		e.Told = false
		e.report(permits, gone, under)
		e.Told = e.Told && !answered
	}
}

func (e *KnownExpiry) report(permits func(ExpiryAccessFacts) bool, key ExpiryKey, under time.Time) (report *ExpiryReport, fresh bool) {
	if selectedControl == "gap-beside-confirmed" {
		return e.reportControlGapBesideConfirmed(permits, key, under)
	}
	if selectedControl == "hidden-sets-told-under" {
		return e.reportControlHiddenSetsToldUnder(permits, key, under)
	}
	report = &ExpiryReport{Key: key}
	for _, notice := range e.Notices {
		if !e.reported(notice) {
			report.Notices = append(report.Notices, notice)
		}
	}
	due := len(report.Notices) > 0 && (!e.Told || len(e.Reports) > 0)
	if !e.Told {
		for _, lost := range e.Lost {
			if !e.reported(lost.Key()) && permits(lost.AccessFacts) {
				report.Losses = append(report.Losses, lost.Key())
				due = due || lost.DueAt == 0
			}
		}
	}
	if !due {
		return nil, false
	}
	e.Told, e.Stopped = true, false
	if !under.IsZero() && !e.hides(permits) {
		e.ToldUnder = under
	}
	e.Reports = append(e.Reports, *report)
	return report, true
}

func (e *KnownExpiry) hides(permits func(ExpiryAccessFacts) bool) bool {
	hidden := func(message ExpiryCandidate) bool { return !permits(message.AccessFacts) }
	return slices.ContainsFunc(e.Lost, hidden) || slices.ContainsFunc(e.Owed, hidden) ||
		slices.ContainsFunc(e.Open, func(set ExpiryOpenSet) bool { return !permits(set.AccessFacts) })
}

func (e *KnownExpiry) AnswerControlAnswers(key ExpiryKey) {
	if e != nil {
		e.Told, e.Stopped = false, false
		e.take(func(owed ExpiryCandidate) bool { return owed.Key() == key && owed.Shown == nil })
	}
}

func (e *KnownExpiry) CoversControlCovers(next ExpiryCandidate) bool {
	return e.Settles(next.StreamID, next.Sequence, next.Sequence) ||
		e != nil && slices.ContainsFunc(e.Owed, func(held ExpiryCandidate) bool {
			return held.StreamID == next.StreamID && held.Sequence <= next.Sequence && held.AccessFacts.Equal(next.AccessFacts) &&
				!e.settlesOwed(held) && held.covers(next)
		})
}

func (e *KnownExpiry) WithholdControlFence(key ExpiryKey, delivery ExpiryDelivery) {
	if e != nil {
		e.take(func(owed ExpiryCandidate) bool { return owed.Key() == key })
	}
}

func (e *KnownExpiry) reportControlGapBesideConfirmed(permits func(ExpiryAccessFacts) bool, key ExpiryKey, under time.Time) (report *ExpiryReport, fresh bool) {
	report = &ExpiryReport{Key: key}
	for _, notice := range e.Notices {
		if !e.reported(notice) {
			report.Notices = append(report.Notices, notice)
		}
	}
	due := len(report.Notices) > 0
	if !e.Told {
		for _, lost := range e.Lost {
			if !e.reported(lost.Key()) && permits(lost.AccessFacts) {
				report.Losses = append(report.Losses, lost.Key())
				due = due || lost.DueAt == 0
			}
		}
	}
	if !due {
		return nil, false
	}
	e.Told, e.Stopped = true, false
	if !under.IsZero() && !e.hides(permits) {
		e.ToldUnder = under
	}
	e.Reports = append(e.Reports, *report)
	return report, true
}

func (e *KnownExpiry) reportControlHiddenSetsToldUnder(permits func(ExpiryAccessFacts) bool, key ExpiryKey, under time.Time) (report *ExpiryReport, fresh bool) {
	report = &ExpiryReport{Key: key}
	for _, notice := range e.Notices {
		if !e.reported(notice) {
			report.Notices = append(report.Notices, notice)
		}
	}
	due := len(report.Notices) > 0 && (!e.Told || len(e.Reports) > 0)
	if !e.Told {
		for _, lost := range e.Lost {
			if !e.reported(lost.Key()) && permits(lost.AccessFacts) {
				report.Losses = append(report.Losses, lost.Key())
				due = due || lost.DueAt == 0
			}
		}
	}
	if !due {
		return nil, false
	}
	e.Told, e.Stopped = true, false
	if !under.IsZero() {
		e.ToldUnder = under
	}
	e.Reports = append(e.Reports, *report)
	return report, true
}

func (c ExpiryCandidate) coversControlLaterMailIsNotNamed(next ExpiryCandidate) bool {
	last := c.Sequence
	if len(c.Behind) > 0 {
		last = c.Behind[len(c.Behind)-1].Sequence
	}
	switch {
	case next.Sequence == c.Sequence:
		return c.Noted || !next.Noted
	case next.Sequence > last:
		return true
	default:
		return slices.ContainsFunc(c.Behind, func(behind ExpiryBehind) bool { return behind.Sequence == next.Sequence })
	}
}

func (e *KnownExpiry) endControlLossOpensItsPlace(owed ExpiryCandidate, read ExpiryRead) {
	at := slices.IndexFunc(e.Owed, func(held ExpiryCandidate) bool { return held.Key() == owed.Key() })
	next, waits := owed.next(read.First)
	waits = waits && owed.StreamID == read.StreamID
	if waits {
		e.Owed[at] = next
	} else {
		e.Owed = slices.Delete(e.Owed, at, at+1)
	}
	e.Lose(owed)
	if owed.StreamID != read.StreamID {
		return
	}
	e.Judged = read.gone()
	if false && read.notedAfter(owed) {
		e.Open = slices.DeleteFunc(e.Open, func(set ExpiryOpenSet) bool {
			return set.StreamID == owed.StreamID && set.AccessFacts.Equal(owed.AccessFacts)
		})
		return
	}
	set := e.openSet(owed)
	if set == nil && owed.Shown == nil {
		set = e.open(owed)
	}
	if set != nil {
		set.passLoss(read)
	}
}

func (r ExpiryRead) notedAfterControlNamesAreAlwaysTrusted(owed ExpiryCandidate) bool {
	_ = owed
	return true
}

func (e *KnownExpiry) OldestOwedControlNamesBehindDoNotCount(streamID string, from uint64) (oldest uint64) {
	if e == nil {
		return 0
	}
	for _, owed := range e.Owed {
		if owed.StreamID == streamID && owed.Sequence >= from && (oldest == 0 || owed.Sequence < oldest) {
			oldest = owed.Sequence
		}
	}
	return oldest
}

func (c ExpiryCandidate) notingControlNamesWithoutEnd(next ExpiryCandidate) ExpiryCandidate {
	at, _ := slices.BinarySearchFunc(c.Behind, next.Sequence, func(behind ExpiryBehind, sequence uint64) int {
		return cmp.Compare(behind.Sequence, sequence)
	})
	c.Behind = slices.Insert(slices.Clone(c.Behind), at, ExpiryBehind{Sequence: next.Sequence, StoredAt: next.StoredAt})
	if len(c.Behind) > ExpiryBehindMost {
		c.Behind = c.Behind[:ExpiryBehindMost]
	}
	return c
}

func (r ExpiryRead) WrittenAtControlNeitherCheck(now time.Time) ExpiryRead {
	apart, most := now.UnixMilli()-r.Proof.At.UnixMilli(), (r.MaxAge / 72 / 6).Milliseconds()
	_, _ = apart, most
	return r
}

func (e *KnownExpiry) takeControlOpens(read func(ExpiryCandidate) bool) {
	var taken []ExpiryCandidate
	e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
		if !read(owed) {
			return false
		}
		taken = append(taken, owed)
		return true
	})
	for _, owed := range taken {
		e.open(owed)
	}
	e.takeBehind(read)
}

func (e *KnownExpiry) OldestOwedControlOwedOfAnotherStreamCounts(streamID string, from uint64) (oldest uint64) {
	for owed := range e.EachOwed() {
		if owed.Sequence >= from && (oldest == 0 || owed.Sequence < oldest) {
			oldest = owed.Sequence
		}
	}
	return oldest
}

func (e *KnownExpiry) judgeControlPlaceKeepsAnOlderTime(set *ExpiryOpenSet, read ExpiryRead) {
	for _, settled := range e.Settled {
		if settled.StreamID == set.StreamID && settled.FirstSequence <= set.Sequence+1 {
			set.Sequence = max(set.Sequence, settled.Sequence)
		}
	}
	if next := set.Sequence + 1; read.Proof.Through >= next && read.reaches(next) {
		if false && !read.outlivedBy(set.StoredAt) && read.StoredFrom != nil {
			set.StoredAt = max(set.StoredAt, read.StoredFrom(next))
		}
		if read.outlivedBy(set.StoredAt) {
			set.moveTo(read.Proof.Through, read.Proof.StoredAt)
		}
	}
	if read.First > set.Sequence+1 {
		e.loseAfter(*set, read.Now.Add(ExpiryLossPatience).UnixMilli())
		set.passLoss(read)
		e.Judged = read.gone()
	}
}

func (e *KnownExpiry) judgeControlPlaceMovesByAnyTime(set *ExpiryOpenSet, read ExpiryRead) {
	for _, settled := range e.Settled {
		if settled.StreamID == set.StreamID && settled.FirstSequence <= set.Sequence+1 {
			set.Sequence = max(set.Sequence, settled.Sequence)
		}
	}
	if next := set.Sequence + 1; read.Proof.Through >= next && read.reaches(next) {
		if !read.outlivedBy(set.StoredAt) && read.StoredFrom != nil {
			set.StoredAt = max(set.StoredAt, read.StoredFrom(next))
		}
		if true || read.outlivedBy(set.StoredAt) {
			set.moveTo(read.Proof.Through, read.Proof.StoredAt)
		}
	}
	if read.First > set.Sequence+1 {
		e.loseAfter(*set, read.Now.Add(ExpiryLossPatience).UnixMilli())
		set.passLoss(read)
		e.Judged = read.gone()
	}
}

func (r ExpiryRead) reachesControlPlaceMovesPastTheFront(next uint64) bool {
	return r.Proof.From <= next && !r.Proof.At.IsZero()
}

func (r ExpiryRead) hasReadControlPosition(owed ExpiryCandidate) bool {
	return owed.StreamID == r.StreamID && (r.Answered != nil && r.Answered(owed) ||
		owed.Sequence <= r.Proof.Through && r.speaks(owed.Sequence, owed.StoredAt))
}

func (e *KnownExpiry) OweControlReplaces(next ExpiryCandidate) {
	for i, held := range e.Owed {
		if held.Key() == next.Key() {
			e.Owed[i].Noted = held.Noted || next.Noted
			return
		}
	}
	if e.Owes(next.Key()) {
		return
	}
	for i, held := range e.Owed {
		if held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts) {
			switch {
			case next.Sequence < held.Sequence:
				e.Owed[i] = next
			case !held.covers(next):
				e.Owed[i] = held.noting(next)
			}
			return
		}
	}
	e.Owed = append(e.Owed, next)
}

func (e *KnownExpiry) settlesOwedControlSaved(owed ExpiryCandidate) bool {
	return e.Settles(owed.StreamID, owed.Sequence, owed.Sequence)
}

func (e *KnownExpiry) StopControlStopKeepsTold() {
	e.Stopped = true
	for i := range e.Lost {
		e.Lost[i].DueAt = 0
	}
}
