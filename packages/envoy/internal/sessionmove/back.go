package sessionmove

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	placesLieBack = 120 * time.Hour
	placesWaitFor = 30 * time.Minute
)

type reading struct {
	log     LogState
	entries ListEntries
	places  *Places
	mark    *Mark
	newest  *NewestCopy
	session *SessionRecord
	direct  *LogMessage
	unread  error
}

var (
	errOtherStore = errors.New("its stores name another state of the log or of the mailboxes than the present one")
	errNoRecord   = errors.New("the session's record is missing, and copies for it stand")
)

func (r reading) markOf(stay uint64) *Mark {
	if r.mark != nil && r.mark.Stay == stay {
		return r.mark
	}
	return nil
}

func (r reading) began(stay uint64, earlier *native.TransferStart) uint64 {
	var from uint64
	list, first := r.entries.listOf(stay), r.entries.firstOf(stay)
	switch {
	case list != nil && list.List.From != nil:
		from, _ = r.log.number(list.List.From.LogID, list.List.From.LogSeq)
	case stay == 0 && first != nil && first.Count == 1 && r.log.Before == "":
		if from = first.Seq; r.direct != nil {
			from = min(from, r.direct.Seq-1)
		}
	case earlier != nil && earlier.Log == r.log.stream() && r.log.keptSince(earlier.At):
		from = earlier.Seq
	}
	return from
}

func (r reading) finished() uint64 {
	if r.unread != nil || r.session == nil {
		return 0
	}
	seq, _ := r.log.number(r.session.LogID, r.session.LogSeq)
	return seq
}

func (r reading) settled(stay uint64) (seq uint64, waited bool, err error) {
	own := r.places.Each[r.places.Own]
	upTo, counts := r.log.number(own.LogID, own.LookSeq)
	if !counts {
		return 0, false, errOtherStore
	}
	mark := r.markOf(stay)
	if mark != nil {
		at, counts := r.log.number(mark.LogID, mark.Seq)
		if !counts {
			return 0, false, errOtherStore
		}
		upTo = min(upTo, at)
	}
	copied := r.newest != nil && r.newest.Stay == stay && r.newest.Copy > 0
	if copied {
		if r.session == nil {
			return 0, false, errNoRecord
		}
		finished, counts := r.log.number(r.session.LogID, r.session.LogSeq)
		_, copyCounts := r.log.number(r.newest.LogID, 0)
		if !copyCounts || !counts && r.session.Place > 0 || r.newest.MailboxID != r.session.MailboxID {
			return 0, false, errOtherStore
		}
		if r.newest.Copy > r.session.Place {
			return min(finished, upTo), true, nil
		}
	}
	reached, _ := r.log.number(own.LogID, own.Seq)
	if first := r.entries.firstOf(stay); mark == nil && !copied && first != nil && reached < first.Seq {
		return 0, true, nil
	}
	newest := r.entries.listOf(stay)
	return upTo, mark != nil || newest != nil && reached < newest.Seq, nil
}

func (r reading) start(stay uint64, earlier *native.TransferStart, opened string) (start native.TransferStart, waited bool) {
	start = native.TransferStart{Source: native.StartSourceNewSide, Log: r.log.stream()}
	list, began := r.entries.listOf(stay), r.began(stay, earlier)
	floor := max(began, r.entries.signedInOver())
	switch {
	case list != nil && list.List.Topics != nil:
		start.Topics = followedBy(list)
	case earlier != nil:
		start.Topics = earlier.Topics
	}
	unknown := func(reason native.FloorUnknownReason, seq uint64) {
		start.Source, start.Reason, start.Seq = native.StartSourceNone, reason, seq
	}
	handover := r.entries.handover()
	statedNone := earlier != nil && earlier.Log == start.Log && r.log.keptSince(earlier.At) && r.log.holdsAllSince(earlier.At)
	switch {
	case handover != nil:
		start.Source, start.Seq = native.StartSourceEnd, handover.Seq
	case list == nil && !statedNone:
		unknown(native.FloorUnknownNoList, r.log.beforeOldest())
	case start.Log != opened:
		unknown(native.FloorUnknownStreamReplaced, r.log.beforeOldest())
	case r.log.Unread != nil, list != nil && r.unread != nil:
		unknown(native.FloorUnknownUnreadable, max(r.log.beforeOldest(), floor))
	case list == nil:
		start.Seq, start.At, start.Source, start.Reason = began, earlier.At, earlier.Source, earlier.Reason
	default:
		start.Seq, waited, _ = r.settled(stay)
		start.Seq = max(start.Seq, floor)
	}
	return start, waited
}

func followedBy(list *ListEntry) []string {
	topics := slices.Clone(list.List.Topics)
	if waiting := list.List.Waiting; waiting != nil {
		for _, topic := range waiting.Topics {
			if !slices.Contains(topics, topic) {
				topics = append(topics, topic)
			}
		}
	}
	return topics
}

func (r reading) lost(stay uint64, earlier *native.TransferStart) []native.TransferLoss {
	var lost []native.TransferLoss
	list := r.entries.listOf(stay)
	if list != nil && list.List.Waiting != nil && len(list.List.Waiting.Topics) > 0 {
		lost = append(lost, native.TransferLoss{Since: milliseconds(list.List.Waiting.Since)})
	}
	if list != nil && list.List.Topics == nil && (earlier == nil || len(earlier.Topics) == 0) {
		lost = append(lost, native.TransferLoss{Since: milliseconds(list.List.Handover.Since)})
	}
	if mark := r.markOf(stay); mark != nil {
		lost = append(lost, owing(mark))
	}
	if earlier != nil && (list == nil || r.session == nil || r.session.LostOf == stay) {
		lost = append(lost, earlier.Lost...)
	}
	return joined(lost...)
}

func owing(mark *Mark) native.TransferLoss {
	return native.TransferLoss{Since: mark.OwesSince, OpenStart: true}
}

func joined(lost ...native.TransferLoss) []native.TransferLoss {
	var one native.TransferLoss
	for _, loss := range lost {
		if loss.Since.IsZero() {
			continue
		}
		if one.Since.IsZero() || loss.Since.Before(one.Since) {
			one.Since = loss.Since
		}
		one.OpenStart = one.OpenStart || loss.OpenStart
	}
	if one.Since.IsZero() {
		return nil
	}
	return []native.TransferLoss{one}
}

func milliseconds[T int64 | uint64](since T) time.Time { return time.UnixMilli(int64(since)).UTC() }

func (r reading) owed(stay uint64) *native.TransferEndOwed {
	owed := &native.TransferEndOwed{Stay: stay}
	if last := r.entries.last(); last != nil && r.log.Unread == nil {
		owed.LogID, owed.LogSeq = r.entries.LogID, last.Seq
	}
	return owed
}

func (r reading) comparison() *native.TransferPlaces {
	if r.places == nil {
		return nil
	}
	return &native.TransferPlaces{Since: r.places.oldestWrite().Add(-placesLieBack).UTC()}
}

func stayOf(change *native.TransferChange) (stay uint64, start *native.TransferStart) {
	if change == nil {
		return 0, nil
	}
	return change.Place, change.Start
}

func dated(record native.Transfer) *native.TransferChange {
	change := record.Change
	if change == nil || change.Start == nil || !change.Start.At.IsZero() {
		return change
	}
	since, start := *change, *change.Start
	if start.At = change.At; record.OpenedAt.Before(start.At) {
		start.At = record.OpenedAt
	}
	since.Start = &start
	return &since
}

func openedBack(change *native.TransferChange, session, transfer, log, link string, now time.Time) native.Transfer {
	return native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: transfer, To: native.SideLegacy, OpenedAt: now,
		Log: log, Step: native.TransferStepAsk, StepSince: now, PathLink: link,
		Request: &native.TransferRequest{To: native.SideLegacy, After: link}, Change: change,
	}
}

func changedBack(record native.Transfer, change Change, now time.Time) native.Transfer {
	if earlier := record.Change; earlier != nil && earlier.Start != nil {
		record.Before = earlier
	}
	record.TransferID, record.Change, record.PathLink, record.Request = change.TransferID, changeOf(change, record), change.Link, nil
	return atStep(record, native.TransferStepLogins, now)
}

func endingBack(record native.Transfer, found reading, unreadSince time.Time, now time.Time) native.Transfer {
	stay, earlier := stayOf(record.Before)
	start, _ := found.start(stay, earlier, record.Log)
	start.Lost = found.lost(stay, earlier)
	start.Back = &native.TransferBack{EndOwed: found.owed(stay), UnreadSince: unreadSince, Places: found.comparison()}
	change := *record.Change
	change.Start = &start
	record.Change, record.Before = &change, nil
	return atStep(record, native.TransferStepEnd, now)
}

func withStart(record native.Transfer, change func(start *native.TransferStart, back *native.TransferBack)) native.Transfer {
	own, start, back := *record.Change, *record.Change.Start, native.TransferBack{}
	if start.Back != nil {
		back = *start.Back
	}
	change(&start, &back)
	start.Back = &back
	if back == (native.TransferBack{}) {
		start.Back = nil
	}
	own.Start, record.Change = &start, &own
	return record
}

func correctedStart(record native.Transfer, found reading) (start native.TransferStart, waited, anew bool) {
	start = *record.Change.Start
	owed := start.Back.EndOwed
	if start.Source == native.StartSourceEnd && found.entries.endOf(record.Change.Place) != nil {
		return start, false, false
	}
	list := found.entries.listOf(owed.Stay)
	if found.entries.handover() != nil || start.Source == native.StartSourceEnd && list != nil {
		start, waited = found.start(owed.Stay, &native.TransferStart{Log: start.Log, Topics: start.Topics}, record.Log)
		return start, waited, true
	}
	if list != nil && list.List.Topics != nil {
		start.Topics = followedBy(list)
	}
	return atPresent(record, start, found.log), false, false
}

func atPresent(record native.Transfer, start native.TransferStart, log LogState) native.TransferStart {
	seq, counts := start.Seq, log.keptSince(record.StepSince)
	if name := record.Change.Start.Back.EndOwed.LogID; name != "" {
		seq, counts = log.number(name, start.Seq)
	}
	if !counts {
		start.Source, start.Log = native.StartSourceNone, log.stream()
		if start.Reason != native.FloorUnknownNoList {
			start.Reason = native.FloorUnknownStreamReplaced
		}
		seq = log.beforeOldest()
	}
	start.Seq = seq
	return start
}

func corrected(record native.Transfer, found reading, lostSince, unreadSince time.Time) native.Transfer {
	old := record.Change.Start
	stay := old.Back.EndOwed.Stay
	if record.State == native.TransferOpen {
		fresh, _, anew := correctedStart(record, found)
		if !lostSince.IsZero() {
			fresh.Topics = old.Topics
		}
		back := *old.Back
		if anew {
			back.UnreadSince = unreadSince
		}
		fresh.Lost, fresh.Back = joined(append(found.lost(stay, old), old.Lost...)...), &back
		change := *record.Change
		change.Start, record.Change = &fresh, &change
	}
	return withStart(record, func(start *native.TransferStart, back *native.TransferBack) {
		back.EndOwed = found.owed(stay)
		start.Lost = joined(append(start.Lost, native.TransferLoss{Since: lostSince})...)
	})
}

func answered(record native.Transfer, result native.MoveEndResult, left *native.TransferLeft, log LogState) native.Transfer {
	return withStart(record, func(start *native.TransferStart, back *native.TransferBack) {
		if record.State == native.TransferOpen {
			switch atEnd := start.Source == native.StartSourceEnd && result.Status == native.MoveEndStatusEnded; {
			case !atEnd:
				*start = atPresent(record, *start, log)
			case result.End == nil:
				start.Source, start.Reason, start.Seq = native.StartSourceNone, native.FloorUnknownNoList, log.beforeOldest()
			default:
				start.Seq, start.Log = result.End.LogSeq, streamOf(result.End.LogID)
			}
		}
		back.EndOwed, back.Left = nil, left
		if result.WentTo != nil {
			back.WentTo = &native.TransferWentTo{SessionID: result.WentTo.Session, Since: milliseconds(result.WentTo.Since)}
		}
		if result.Lost != nil {
			start.Lost = joined(append(start.Lost, native.TransferLoss{Since: milliseconds(result.Lost.Since), OpenStart: result.Lost.OpenStart})...)
		}
	})
}

func leftOf(counted *native.MoveEndLeft, subagents []string, moreSubagents uint64) *native.TransferLeft {
	left := &native.TransferLeft{Subagents: subagents, MoreSubagents: moreSubagents}
	if counted == nil || !counted.Known {
		return left
	}
	left.Known, left.Messages, left.MoreSenders = true, counted.Messages, counted.MoreSenders
	if counted.Messages > 0 {
		left.OldestAt = milliseconds(counted.OldestAt)
	}
	var more uint64
	left.Sessions, more = named(counted.Sessions)
	left.MoreSessions = counted.MoreSessions + more
	left.Senders, more = named(counted.Senders)
	left.MoreSenders = left.MoreSenders || more > 0
	if left.Messages == 0 && len(left.Sessions) == 0 && left.MoreSessions == 0 && len(subagents) == 0 && moreSubagents == 0 {
		return nil
	}
	return left
}

func named(all []string) (names []string, more uint64) {
	for _, name := range all {
		text, _ := json.Marshal(name)
		if len(names) == native.LeftNamesMax || name == "" || !utf8.ValidString(name) || len(text) > native.LeftNameMaxBytes+len(`""`) || strings.ContainsFunc(name, unicode.IsControl) {
			more++
			continue
		}
		names = append(names, name)
	}
	return names, more
}

func closedBack(record native.Transfer, newest *Change, now time.Time) native.Transfer {
	record = withStart(record, func(_ *native.TransferStart, back *native.TransferBack) {
		if back.Places != nil {
			back.Places = &native.TransferPlaces{Since: back.Places.Since, Until: now.Add(placesWaitFor)}
		}
	})
	if newest != nil && newest.Link != record.Change.Link {
		change := changeOf(*newest, record)
		change.Start, record.Change = record.Change.Start, change
	}
	return closed(record)
}

func compared(record native.Transfer, lost []native.TransferLoss) native.Transfer {
	return withStart(record, func(start *native.TransferStart, back *native.TransferBack) {
		back.Places = nil
		start.Lost = joined(append(start.Lost, lost...)...)
	})
}
