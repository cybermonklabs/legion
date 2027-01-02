// Package look says whether a store still has what fan-out knows from its own confirmed work, and
// which gap a session is owed. Judge and the functions beside it are pure: they decide over the
// numbers, times and identities that they are given. Log and Mailboxes read those at the stream's
// leader and count a sign of a loss only once the leader has shown it twice. The package writes to
// no store: its caller stops slices, writes gaps and moves places.
package look

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Verdict is what a store shows of a number that fan-out knows. Its zero value says nothing.
type Verdict int

const (
	// Uncounted says nothing: the number counts under another identity than the store has now.
	Uncounted Verdict = iota
	// NoLoss is a message that still stands at its number, or a place above which nothing has ended.
	NoLoss
	// Sign is a sign of a loss. From Judge it is one reading's; Log and Mailboxes return it only
	// confirmed, and every slice stops on it.
	Sign
	// EndedByAge is a message that the store ended at its age.
	EndedByAge
	// Above is a copy whose number lies above the mailboxes' last one: it is not there yet.
	Above
	// Missing is a copy that is not found between the mailboxes' first number and their last.
	Missing
	// Damaged is a copy that stayed Missing for every try: its session alone is owed a gap.
	Damaged
)

// String is the verdict in words, for an alarm or a log line.
func (v Verdict) String() string {
	return [...]string{"uncounted", "no loss", "sign", "ended by age", "above the last", "missing", "damaged"}[v]
}

// Judge compares stored times in whole milliseconds, as rows, notes and keys of every program hold them. It
// holds the two ages of its rules: Ended, from which a message below its store's first number
// has ended by age, and Kept, for which the stores keep every message.
type Judge struct{ Ended, Kept time.Duration }

// NewJudge judges stores that keep every message for 72 hours, with an hour for the clocks.
func NewJudge() Judge { return Judge{Ended: Ended, Kept: Kept} }

// Bounds is what a stream's leader says of it in one answer: its complete identity, its first and
// last numbers and the leader's clock, by which every age counts.
type Bounds struct {
	ID          string
	First, Last uint64
	At          time.Time
}

// Known is a message of the log: its number, the complete log identity under which the number
// counts, and when the log stored it, in nanoseconds since 1970, or 0 where nobody knows it. Write is the write id of a
// list entry. Where it is known it says alone whether the same message stands, since the time of a list that comes from
// a session's record can be its writer's own, from before the log took it.
type Known struct {
	LogID    string
	Seq      uint64
	StoredAt int64
	Write    string
}

func (k Known) is(standing Known) bool {
	if k.Write != "" {
		return standing.Write == k.Write
	}
	return sameTime(standing.StoredAt, k.StoredAt)
}

// StartOf is the message of the log after which a slice with this place starts to read: that of its look, or the place
// itself where no look is left open.
func StartOf(p native.FanoutPlace) Known {
	if p.LookSum == "" {
		return Known{LogID: p.LogID, Seq: p.LogSeq, StoredAt: p.LogAt}
	}
	return Known{LogID: p.LogID, Seq: p.LookSeq, StoredAt: p.LookAt}
}

// Copy is an entry of the mailboxes as a session's row knows it: its number under the mailboxes'
// complete identity, its session and Envoy-Message-Id, and when it was stored.
type Copy struct {
	MailboxID string
	Session   string
	Seq       uint64
	MessageID string
	StoredAt  int64
}

// Range is an inclusive run of log numbers.
type Range struct{ First, Last uint64 }

// Place is a slice's place in the log. EmptyAt is when its last write found nothing left to read,
// on the leader's clock, and 0 where that write had more to read.
type Place struct {
	Known
	EmptyAt int64
}

// Look is what one look at a place or a mark found. Unread is set with EndedByAge alone: the owed
// numbers that ended before anybody read them. Store is the answer by which the look was judged.
type Look struct {
	Verdict Verdict
	Unread  Range
	Store   Bounds
}

// Number judges a log number that fan-out knows by what stands there, nil for nothing. A number without a
// stored time can show a loss by its position alone.
func (j Judge) Number(known Known, standing *Known, log Bounds) Verdict {
	verdict := j.absent(known.Seq, known.StoredAt, log)
	switch {
	case known.LogID != log.ID:
		return Uncounted
	case known.StoredAt == 0 && verdict != Above:
		return NoLoss
	case standing != nil && known.is(*standing):
		return NoLoss
	case standing != nil || verdict == Above || verdict == Missing:
		return Sign
	}
	return verdict
}

// Limit judges the last number that a loss value has proved by the message that stands there, or by the
// nearest lower one, nil for neither. at is its stored time in whole milliseconds.
func (j Judge) Limit(through uint64, at time.Time, standing *Known, log Bounds) Verdict {
	switch {
	case log.Last < through:
		return Sign
	case standing != nil && standing.StoredAt/1e6 == at.UnixMilli():
		return NoLoss
	case standing != nil, j.young(at.UnixNano(), log):
		return Sign
	}
	return EndedByAge
}

// Copy judges a session's own copy by what stands at its number, nil for nothing. Unlike a hole in
// the log, a copy that is not found damages its session alone, and one above the last number can
// still come.
func (j Judge) Copy(own Copy, standing *Copy, mailboxes Bounds) Verdict {
	switch {
	case own.MailboxID != mailboxes.ID:
		return Uncounted
	case standing != nil && standing.Session == own.Session && standing.MessageID == own.MessageID:
		return NoLoss
	case standing != nil:
		return Sign
	}
	return j.absent(own.Seq, own.StoredAt, mailboxes)
}

func (j Judge) absent(seq uint64, storedAt int64, store Bounds) Verdict {
	switch {
	case seq > store.Last:
		return Above
	case seq >= store.First:
		return Missing
	case j.young(storedAt, store):
		return Sign
	}
	return EndedByAge
}

func (j Judge) young(at int64, store Bounds) bool {
	return store.At.Sub(time.Unix(0, at)) < j.Ended
}

func sameTime(a, b int64) bool { return a/1e6 == b/1e6 }

// SameNumber judges the sources of two copies: one number of the log with two stored times is a sign.
func SameNumber(a, b Known, logID string) Verdict {
	switch {
	case a.LogID != logID || b.LogID != logID:
		return Uncounted
	case a.Seq == b.Seq && !sameTime(a.StoredAt, b.StoredAt):
		return Sign
	}
	return NoLoss
}

// Place judges a slice's place by the message at it and by the log's first number. Whatever lies
// above a place that was last written with nothing left to read came after that write, so a first
// number that has passed some of it is a sign until the write is old enough. A place written with
// mail left to read gives no such sign: that mail can have ended by age while the slice stood still.
func (j Judge) Place(place Place, standing *Known, log Bounds) Look {
	look := Look{Verdict: NoLoss, Store: log}
	if place.Seq > 0 || place.LogID != log.ID {
		if at := j.Number(place.Known, standing, log); at == Uncounted || at == Sign {
			look.Verdict = at
			return look
		}
	}
	switch {
	case log.First <= place.Seq+1:
	case j.young(place.EmptyAt, log):
		look.Verdict = Sign
	default:
		look.Verdict, look.Unread = EndedByAge, Range{First: place.Seq + 1, Last: log.First - 1}
	}
	return look
}

// Mark judges a behind mark, whose number is the first that its session is still owed, 0 for the
// log's very first. first is the reading of the log's first number at which the session's copies
// would go on, and place is a look at the slice's own place. EndedByAge owes the session one
// stood_still gap through Unread.Last. With Sign or Uncounted no gap is written and no number is
// skipped.
func Mark(mark Known, first Bounds, place Look) Look {
	look, owed := Look{Store: first}, max(mark.Seq, 1)
	switch {
	case mark.LogID != first.ID:
	case place.Verdict == Sign:
		look.Verdict = Sign
	case first.First <= owed:
		look.Verdict = NoLoss
	case place.Verdict != Uncounted && place.Store.At.After(first.At):
		look.Verdict, look.Unread = EndedByAge, Range{First: owed, Last: first.First - 1}
	}
	return look
}

// Start is where a slice without a place begins, and the log's last number then. Lost says that it had a
// place, which raises the alarm.
type Start struct {
	Place   Place
	LogLast uint64
	Lost    bool
}

// Start places a slice that has none. before is the log as read before anybody looked for what a slice
// leaves behind; hadPlace says that something of it stands. A lost place begins just below the log's first
// number. A first one begins at backlog, the message some way below the log's last one, or just below the
// first number where backlog is nil. A number whose message is gone takes the newest time at which a
// message that has ended can have been stored.
func (j Judge) Start(before Bounds, backlog *Known, hadPlace bool) Start {
	start := Start{Place: Place{Known: j.gone(before, before.First-min(before.First, 1))}, LogLast: before.Last, Lost: hadPlace}
	if hadPlace {
		return start
	}
	if backlog != nil {
		start.Place.Known = *backlog
	}
	if start.Place.Seq == before.Last {
		start.Place.EmptyAt = before.At.UnixNano()
	}
	return start
}

func (j Judge) gone(log Bounds, seq uint64) Known {
	known := Known{LogID: log.ID, Seq: seq}
	if seq > 0 {
		known.StoredAt = log.At.Add(-j.Kept).UnixNano()
	}
	return known
}

// Entry is what the judge reads of one entry on a session's list subject: its kind, by route's
// words; for a handover, the session that gets the mail; its own number; the number, where 0 reads
// as its own, and the Envoy-List-Write of its first writing (first_seq and first_write); the number
// and the Envoy-List-Write of the entry before it (Envoy-List-Before and Envoy-List-Write-Before);
// and the number of the list on which it rests. 0 and "" stand for none.
type Entry struct {
	Kind        string
	Successor   string
	Seq         uint64
	FirstSeq    uint64
	FirstWrite  string
	Before      uint64
	WriteBefore string
	RestsOn     uint64
}

func (e Entry) first() uint64 {
	if e.FirstSeq != 0 {
		return e.FirstSeq
	}
	return e.Seq
}

func (e Entry) firstList() bool {
	return e.Kind == route.EntryList && e.first() == e.Seq && e.FirstWrite == "" && e.WriteBefore == "" && e.RestsOn == 0
}

// MissingRow says whether a row that its owner does not find was lost, which owes its session a
// row_lost gap: the slice has passed an entry of the session since its first place under this
// bucket. began is that first place, nil where it cannot be read; entries are the session's. Where
// none of them lies at or below the place, FirstRowAt judges the session at its next one.
func MissingRow(began *native.FanoutBegan, logID string, place uint64, entries []Entry) bool {
	var passed uint64
	for _, e := range entries {
		if e.Seq <= place {
			passed = max(passed, e.Seq)
		}
	}
	return passed != 0 && passedSince(began, logID, passed)
}

func passedSince(began *native.FanoutBegan, logID string, passed uint64) bool {
	if began == nil || began.LogID != logID {
		return true
	}
	return passed != 0 && passed >= began.LogSeq
}

// FirstRow is how a session without a row gets one. Lost writes the session a row_lost gap before
// it. Copy is the newest number in the session's mailbox, 0 only where that holds nothing: the next
// copy names it as the one before it, so a row that starts lower leaves unread copies beside the
// chain.
type FirstRow struct {
	Lost bool
	Copy uint64
}

// FirstRowAt judges a session without a row at an entry that its owner reads. newest is the number of
// the newest entry in the session's mailbox, 0 for none, which the owner reads at the leader for each
// such row. Only a first list beside an empty mailbox is a new session's, which gets no gap whatever
// began says. For any other entry the row was lost if the slice has passed the one that
// Envoy-List-Before names, and always where began is unreadable or of another log. This says nothing
// of a list that is missing below the entry.
func FirstRowAt(began *native.FanoutBegan, logID string, entry Entry, newest uint64) FirstRow {
	fresh := newest == 0 && entry.firstList()
	return FirstRow{Lost: !fresh && passedSince(began, logID, entry.Before), Copy: newest}
}

// RowState is what an owner does before its first write of a row that stands: Lost writes the
// session a row_lost gap, and Older raises the alarm and tells the session nothing.
type RowState struct{ Lost, Older bool }

// Row judges a standing row by the list entry that it names, and by passed, the newest entry of the
// session that the slice's place has passed, the zero Known for none. A row whose list is old enough
// can hide copies that ended unread, whatever identity it names.
func (j Judge) Row(list native.FanoutListEntry, passed Known, log Bounds) RowState {
	return RowState{
		Lost:  !j.young(list.StoredAt, log),
		Older: list.LogID == log.ID && passed.LogID == log.ID && passed.Seq > list.LogSeq,
	}
}

// RowLostSince is a row_lost gap's since, in milliseconds since 1970, for the time of its writing.
func (j Judge) RowLostSince(writing time.Time) uint64 {
	return uint64(writing.Add(-j.Kept).UnixMilli())
}

// HearsStoodStill says whether a session gets the stood_still gap of a range that ended by age: it
// still gets mail of its own, by a list, by its own end, or by a handover that leads nowhere.
// newest gives a session's newest entry at or below the slice's place, and false for none that
// still counts.
func HearsStoodStill(session string, newest func(session string) (Entry, bool)) bool {
	own, ok := newest(session)
	if !ok {
		return false
	}
	switch own.Kind {
	case route.EntryList, route.EntryOwnEnd:
		return true
	case route.EntryHandover:
		return leadsNowhere(own, newest)
	}
	return false
}

func leadsNowhere(link Entry, newest func(session string) (Entry, bool)) bool {
	for {
		next, ok := newest(link.Successor)
		switch {
		case !ok || next.Kind == route.EntryList || next.Kind == route.EntryOwnEnd:
			return false
		case next.Kind == route.EntryMoveBackEnd || next.first() <= link.first():
			return true
		}
		link = next
	}
}
