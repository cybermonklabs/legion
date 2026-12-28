package session

import (
	"math"
	"slices"
	"strings"
)

// ExpiryRead is what the writer of a record has read of the stream and of the session's consumer. First, the stream's
// first sequence, was read after the answers that Missing holds, so a message that is missing and before First has left
// the stream. Answered holds the messages that the listener has seen the session answer.
type ExpiryRead struct {
	StreamID string
	First    uint64
	Floor    uint64
	Missing  func(sequence uint64) bool
	Answered func(sequence uint64) bool
}

func (r ExpiryRead) ended(message ExpiryCandidate) bool {
	return message.StreamID != r.StreamID || r.Missing(message.Sequence) && r.First > message.Sequence
}

// Pass records that the expiry walk passes next, which the session has not read.
func (e *KnownExpiry) Pass(next ExpiryCandidate) {
	if e.Covers(next) {
		return
	}
	e.takeSettled()
	e.Owe(next)
}

// Reconcile takes the owed messages that the session has read off the record, and records those that left the stream
// unread as lost.
func (e *KnownExpiry) Reconcile(read ExpiryRead) {
	e.takeSettled()
	e.take(func(owed ExpiryCandidate) bool {
		return owed.StreamID == read.StreamID &&
			(read.Answered(owed.Sequence) || !read.ended(owed) && read.Floor >= owed.Sequence)
	})
	e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
		if !read.ended(owed) {
			return false
		}
		e.Lose(owed)
		if owed.StreamID == read.StreamID {
			open := e.open(owed, read.First-1)
			open.Sequence, open.Told = max(open.Sequence, read.First-1), true
		}
		return true
	})
}

// Withhold records that the listener will not show the session the message under key.
func (e *KnownExpiry) Withhold(key ExpiryKey) {
	if e != nil {
		e.take(func(owed ExpiryCandidate) bool { return owed.Key() == key })
	}
}

// Answer records that the session has answered the message under key, first being the first sequence of the stream at
// streamID. What leaves the stream after a notice joins it only until the session's next answer, so the answer ends
// that for each open set, and moves the set's place up to the last sequence before first, where no search has read
// further. A loss that is recorded stays, whatever message it names: it can stand for others.
func (e *KnownExpiry) Answer(key ExpiryKey, streamID string, first uint64) {
	if e == nil {
		return
	}
	for i, open := range e.Open {
		if open.Told && open.StreamID == streamID {
			e.Open[i].Sequence, e.Open[i].Told = max(open.Sequence, max(first, 1)-1), false
		}
	}
	e.Withhold(key)
}

// Owes reports whether the session is owed the message under key.
func (e *KnownExpiry) Owes(key ExpiryKey) bool {
	return e != nil && slices.ContainsFunc(e.Owed, func(owed ExpiryCandidate) bool { return owed.Key() == key })
}

// AnswerCounts reports whether the session's answer to the message under key can change the record.
func (e *KnownExpiry) AnswerCounts(key ExpiryKey) bool {
	return e.Owes(key) || e != nil && slices.ContainsFunc(e.Open, func(open ExpiryOpenSet) bool { return open.Told })
}

func (e *KnownExpiry) takeSettled() {
	e.take(func(owed ExpiryCandidate) bool { return e.Settles(owed.StreamID, owed.Sequence, owed.Sequence) })
}

func (e *KnownExpiry) take(read func(ExpiryCandidate) bool) {
	e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
		if !read(owed) {
			return false
		}
		e.open(owed, owed.Sequence)
		return true
	})
}

func (e *KnownExpiry) open(ended ExpiryCandidate, after uint64) *ExpiryOpenSet {
	for i := range e.Open {
		if open := &e.Open[i]; open.StreamID == ended.StreamID && open.AccessFacts.Equal(ended.AccessFacts) {
			open.Build = oneBuild(open.Build, ended.Build)
			return open
		}
	}
	e.Open = append(e.Open, ExpiryOpenSet{StreamID: ended.StreamID, Sequence: after, AccessFacts: ended.AccessFacts, Build: ended.Build})
	return &e.Open[len(e.Open)-1]
}

func oneBuild(first, second string) string {
	if first != second {
		return ""
	}
	return first
}

func (e *KnownExpiry) leftUnseen(set ExpiryOpenSet, first uint64) bool {
	return first > set.Sequence+1 && !e.Settles(set.StreamID, set.Sequence+1, first-1)
}

// ExpirySearch is one try to find the next stored message of each set that a record has open. Through is the last
// sequence through which each of the session's filters has been read, math.MaxUint64 where each was read to its end.
// Behind mixed, the lowest place of a set that another build opened, the walk can have passed messages as covered whose
// access facts are others now, so others holds the oldest unread message there of each access facts that is the next of
// no set.
type ExpirySearch struct {
	Through  uint64
	streamID string
	sets     []ExpiryOpenSet
	next     []ExpiryCandidate
	mixed    uint64
	others   []ExpiryCandidate
}

// Search begins a try of the listener build for the sets that e has open on the stream at streamID.
func (e *KnownExpiry) Search(streamID, build string) *ExpirySearch {
	search := &ExpirySearch{Through: math.MaxUint64, streamID: streamID, mixed: math.MaxUint64}
	for _, set := range e.Open {
		if set.StreamID != streamID {
			continue
		}
		search.sets = append(search.sets, set)
		if set.Build != build {
			search.mixed = min(search.mixed, set.Sequence)
		}
	}
	search.next = make([]ExpiryCandidate, len(search.sets))
	return search
}

// From is the sequence after which the reads begin: the lowest place of a set.
func (s *ExpirySearch) From() uint64 {
	from := uint64(math.MaxUint64)
	for _, set := range s.sets {
		from = min(from, set.Sequence)
	}
	return from
}

// Find takes a stored message that the session has not read.
func (s *ExpirySearch) Find(found ExpiryCandidate) {
	for i, set := range s.sets {
		if set.AccessFacts.Equal(found.AccessFacts) && found.Sequence > set.Sequence {
			if s.next[i].Sequence == 0 || found.Sequence < s.next[i].Sequence {
				s.next[i] = found
			}
			return
		}
	}
	if found.Sequence <= s.mixed {
		return
	}
	for i, other := range s.others {
		if other.AccessFacts.Equal(found.AccessFacts) {
			if found.Sequence < other.Sequence {
				s.others[i] = found
			}
			return
		}
	}
	s.others = append(s.others, found)
}

// Enough is the sequence behind which no filter can hold an earlier message than those found: math.MaxUint64 while a
// set has none.
func (s *ExpirySearch) Enough() uint64 {
	enough := uint64(0)
	for _, next := range s.next {
		if next.Sequence == 0 {
			return math.MaxUint64
		}
		enough = max(enough, next.Sequence)
	}
	return enough
}

// EndSearch records what search has found, read.First having been read after it. The front is judged against each
// set's place before that place moves. A set closes once every filter has been read through its next message, or to the
// end where it has none. A message that was answered meanwhile is not owed, and as the search kept none behind it, the
// set's place moves no further than to that one. What another build opened stays marked so, in its next message too,
// until a search has read to the end. EndSearch reports whether an open set can be searched again at once.
func (e *KnownExpiry) EndSearch(search *ExpirySearch, read ExpiryRead) (again bool) {
	if e == nil || read.StreamID != search.streamID {
		return false
	}
	wasRead := func(found ExpiryCandidate) bool {
		return read.Answered(found.Sequence) || e.Settles(found.StreamID, found.Sequence, found.Sequence)
	}
	var open []ExpiryOpenSet
	for _, set := range e.Open {
		at := slices.IndexFunc(search.sets, func(searched ExpiryOpenSet) bool {
			return searched.StreamID == set.StreamID && searched.Sequence == set.Sequence && searched.Build == set.Build &&
				searched.AccessFacts.Equal(set.AccessFacts)
		})
		if set.StreamID != search.streamID {
			continue
		}
		if at < 0 {
			open = append(open, set)
			continue
		}
		next := search.next[at]
		found := next.Sequence != 0
		whole := search.Through == math.MaxUint64 || found && next.Sequence <= search.Through
		taken := found && wasRead(next)
		ended := found && !taken && read.First > next.Sequence
		if ended {
			e.Owed = slices.DeleteFunc(e.Owed, func(owed ExpiryCandidate) bool {
				return owed.Key() == next.Key() && owed.AccessFacts.Equal(next.AccessFacts)
			})
			if !e.Owes(next.Key()) && !slices.Contains(e.ConfirmedLosses, next.Key()) {
				e.Lose(next)
			}
		} else if !set.Told && e.leftUnseen(set, read.First) {
			e.LoseAfter(set)
			set.Told = true
		}
		if found && !taken && !ended {
			if search.Through != math.MaxUint64 {
				next.Build = oneBuild(set.Build, next.Build)
			}
			e.Owe(next)
		}
		if whole && !taken && !ended {
			continue
		}
		if whole {
			set.Sequence, again = next.Sequence, true
		} else {
			set.Sequence = max(set.Sequence, search.Through)
		}
		if ended {
			set.Told = true
		}
		set.Sequence = max(set.Sequence, read.First-1)
		open = append(open, set)
	}
	e.Open = open
	for _, other := range search.others {
		switch {
		case e.owesEarlier(other):
			continue
		case wasRead(other), read.First > other.Sequence:
			e.open(other, other.Sequence)
			again = true
		default:
			e.Owe(other)
		}
		for i, set := range e.Open {
			if set.StreamID == other.StreamID && set.AccessFacts.Equal(other.AccessFacts) {
				e.Open[i].Sequence = max(min(set.Sequence, other.Sequence), read.First-1)
			}
		}
	}
	e.keepConfirmedLosses()
	return again
}

// Settles reports whether a saved position settles each message from first through through.
func (e *KnownExpiry) Settles(streamID string, first, through uint64) bool {
	return e != nil && slices.ContainsFunc(e.Settled, func(s ExpirySettled) bool {
		return s.StreamID == streamID && s.FirstSequence <= first && s.Sequence >= through
	})
}

// Covers reports whether the expiry walk has nothing to record of next: next is settled, or an
// unsettled message of the same access facts, stored no later, is owed. Whatever ends that message
// opens its set, and the set's search then finds next.
func (e *KnownExpiry) Covers(next ExpiryCandidate) bool {
	return e.Settles(next.StreamID, next.Sequence, next.Sequence) || e.owesEarlier(next)
}

func (e *KnownExpiry) owesEarlier(next ExpiryCandidate) bool {
	return e != nil && slices.ContainsFunc(e.Owed, func(held ExpiryCandidate) bool {
		return held.StreamID == next.StreamID && held.Sequence <= next.Sequence && held.AccessFacts.Equal(next.AccessFacts) &&
			(held.Build == next.Build || held.Build == "") && !e.Settles(held.StreamID, held.Sequence, held.Sequence)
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

// Owe keeps the oldest owed message of each set of access facts, and each message once: what another build recorded
// under its own access facts stands for next too, and is of several builds from then on.
func (e *KnownExpiry) Owe(next ExpiryCandidate) {
	at := slices.IndexFunc(e.Owed, func(held ExpiryCandidate) bool { return held.Key() == next.Key() })
	if at < 0 {
		at = slices.IndexFunc(e.Owed, func(held ExpiryCandidate) bool {
			return held.StreamID == next.StreamID && held.AccessFacts.Equal(next.AccessFacts)
		})
	}
	if at < 0 {
		e.Owed = append(e.Owed, next)
		return
	}
	build := oneBuild(e.Owed[at].Build, next.Build)
	if next.Sequence < e.Owed[at].Sequence {
		e.Owed[at] = next
	}
	e.Owed[at].Build = build
}

// Lose keeps the oldest loss of each set that no outstanding report covers: a report's
// confirmation clears only its own, so a later loss of the same set stands beside it.
func (e *KnownExpiry) Lose(next ExpiryCandidate) {
	next.Build = ""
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

// LoseAfter records that what followed set's place can have left the stream unread. No message names that loss, so
// its number is the place's next one, or the next that no other such loss on the record has.
func (e *KnownExpiry) LoseAfter(set ExpiryOpenSet) {
	stream, number := AfterKeyStream(set.StreamID), set.Sequence+1
	for _, held := range e.Lost {
		if held.StreamID == stream {
			number = max(number, held.Sequence+1)
		}
	}
	e.Lose(ExpiryCandidate{StreamID: stream, Sequence: number, AccessFacts: set.AccessFacts})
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
	if e == nil || confirming == nil {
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

// Confirm clears exactly what the report under key covers.
func (e *KnownExpiry) Confirm(key ExpiryKey) {
	at := slices.IndexFunc(e.Reports, func(report ExpiryReport) bool { return report.Key == key })
	if at < 0 {
		return
	}
	report := e.Reports[at]
	e.Lost = slices.DeleteFunc(e.Lost, func(lost ExpiryCandidate) bool { return slices.Contains(report.Losses, lost.Key()) })
	e.Notices = slices.DeleteFunc(e.Notices, func(notice ExpiryKey) bool { return slices.Contains(report.Notices, notice) })
	for _, told := range report.Notices {
		e.keepConfirmed(told)
	}
	e.Reports = slices.Delete(e.Reports, at, at+1)
	e.keepConfirmedLosses(report.Losses...)
}

const confirmedLossesKept = 64

func (e *KnownExpiry) keepConfirmedLosses(confirmed ...ExpiryKey) {
	kept := slices.DeleteFunc(append(e.ConfirmedLosses, confirmed...), func(loss ExpiryKey) bool {
		return !slices.ContainsFunc(e.Open, func(set ExpiryOpenSet) bool {
			return set.StreamID == loss.StreamID && set.Sequence < loss.Sequence
		})
	})
	e.ConfirmedLosses = slices.Delete(kept, 0, max(len(kept)-confirmedLossesKept, 0))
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
func (e *KnownExpiry) Report(permits func(ExpiryAccessFacts) bool, key ExpiryKey) (report *ExpiryReport, fresh bool) {
	for i, held := range slices.Backward(e.Reports) {
		if e.stands(held, permits) {
			forbidden := e.forbidden(held, permits)
			held.Losses = slices.DeleteFunc(slices.Clone(held.Losses), func(loss ExpiryKey) bool { return slices.Contains(forbidden, loss) })
			e.Reports = append(slices.Delete(e.Reports, i, i+1), held)
			return &held, false
		}
	}
	report = &ExpiryReport{Key: key}
	for _, lost := range e.Lost {
		if !e.reported(lost.Key()) && permits(lost.AccessFacts) {
			report.Losses = append(report.Losses, lost.Key())
		}
	}
	for _, notice := range e.Notices {
		if !e.reported(notice) {
			report.Notices = append(report.Notices, notice)
		}
	}
	if len(report.Losses)+len(report.Notices) == 0 {
		return nil, false
	}
	e.Reports = append(e.Reports, *report)
	return report, true
}
