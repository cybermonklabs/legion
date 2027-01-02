//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type readNumbers struct {
	mu   sync.Mutex
	seqs map[uint64]int
}

func (n *readNumbers) take(target string, req *nats.Msg) bool {
	var asked struct{ Seq uint64 }
	if target == "$JS.API.STREAM.MSG.GET."+bus.Stream && json.Unmarshal(req.Data, &asked) == nil {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.seqs[asked.Seq]++
	}
	return false
}

func (n *readNumbers) between(above, below uint64) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	reads := 0
	for seq, times := range n.seqs {
		if seq > above && seq < below {
			reads += times
		}
	}
	return reads
}

func (r *rig) goesOn(taken <-chan Start) func() bool { return func() bool { return len(taken) > 0 } }

func TestANewOwnerComparesEachNumberThatItsStoresName(t *testing.T) {
	rig := newRig(t)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	aged := foreign()
	rig.servedOnce(2)
	rig.endLogBelow(aged + 1)
	a, b := rig.name(0), rig.name(1)
	rowA, _ := rig.row(a)
	rowB, _ := rig.row(b)
	below := foreign()
	for range 3 {
		foreign()
	}
	placed, lost, right := foreign(), foreign(), foreign()
	old := time.Now().Add(-time.Hour)
	at := func(seq uint64) look.Known { return look.Known{Seq: seq, StoredAt: old.UnixNano()} }
	gap := func(seq uint64) func() {
		return func() {
			rig.storedGap(a, rowA.Copy, native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: seq, LogTime: old.UnixNano(), Since: uint64(old.UnixMilli())})
		}
	}
	names := func(session string, row native.FanoutRow, seq uint64, at, gapAt int64) {
		row.LogSeq, row.LogTime, row.GapAt, row.Gap = seq, at, gapAt, gapAt != 0
		rig.put(rig.rowKey(session), row)
	}
	newer := func() { names(b, rowB, right, rig.storedAt(bus.Stream, right).UnixNano(), 0) }

	for _, c := range []struct {
		name  string
		store func()
		want  look.Known
	}{
		{"a_copy_above_the_place", func() { rig.namedAs(a, lost, old) }, at(lost)},
		{"a_copy_below_the_place", func() { rig.namedAs(a, below, old) }, at(below)},
		{"a_gap_above_the_place", gap(lost), at(lost)},
		{"a_gap_below_the_place", gap(below), at(below)},
		{"a_row_beside_a_newer_one", func() { names(a, rowA, lost, old.UnixNano(), 0); newer() }, at(lost)},
		{"a_mark", func() {
			mark := rig.owedMark(a, lost)
			mark.LogAt = old.UnixNano()
			if answer, err := rig.states.WriteBehind(rig.ctx, rig.slice, a, mark, rig.owner()); err != nil || answer.Outcome != state.Stored {
				t.Fatalf("the mark: %+v %v", answer, err)
			}
		}, at(lost)},
		{"the_place_of_the_mailboxes", func() {
			place := rig.placeAt(placed)
			place.NamedLogID, place.NamedSeq, place.NamedAt = rig.logID, lost, old.UnixNano()
			rig.putPlace(place)
		}, at(lost)},
		{"a_gaps_number_above_the_last", func() { names(a, rowA, right+10, 0, old.UnixNano()) }, at(right + 10)},
		{"a_gaps_number_that_stands", func() { names(a, rowA, right, 0, old.UnixNano()) }, look.Known{}},
		{"a_row_below_the_place", func() { names(a, rowA, below, old.UnixNano(), 0) }, look.Known{}},
		{"a_copy_of_a_message_that_ended", func() { rig.storedCopy(a, rowA.Copy, aged, messageID) }, look.Known{}},
		{"the_newest_copies_where_the_place_is_lost", func() {
			rig.forget(rig.placeKey())
			rig.namedAs(a, lost, old)
			rig.namedAs(b, right, rig.storedAt(bus.Stream, right))
		}, at(lost)},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			standing := rig.lastOf(native.MailboxStream)
			t.Cleanup(func() {
				if _, revision, stands := rig.noted(); stands {
					rig.endSign(rig.slice, revision)
				}
				if _, err := rig.states.EndBehind(rig.ctx, rig.slice, a, rig.owner()); err != nil {
					t.Fatal(err)
				}
				for seq := rig.lastOf(native.MailboxStream); seq > standing; seq-- {
					rig.drop(native.MailboxStream, seq)
				}
			})
			rig.put(rig.rowKey(a), rowA)
			rig.put(rig.rowKey(b), rowB)
			rig.putPlace(rig.placeAt(placed))
			c.store()
			reads := &readNumbers{seqs: map[uint64]int{}}
			d := rig.takeover("new")
			d.Log = rig.intercepted(c.name, reads.take)
			d.Look = func(stores Stores) Look {
				leader := look.NewStreamLeader(d.Log, bus.Stream)
				return look.NewLog(leader, leader, look.Config{Loss: stores.Log.Now.Loss, SignPause: 20 * time.Millisecond})
			}
			note, _ := rig.notedBefore(rig.goesOn(rig.takingWith(d)))
			if note.Seq != c.want.Seq || note.StoredAt != millis(c.want.StoredAt) {
				t.Errorf("%s names message %d, stored at %d, and the new owner went on with the note %+v", c.name, c.want.Seq, c.want.StoredAt, note)
			}
			if n := reads.between(below, placed); n != 0 {
				t.Errorf("the new owner read %d messages that nothing names between message %d and the place", n, below)
			}
		})
	}
}

func (r *rig) recorded(seq uint64, change func(*route.ListEntry)) {
	r.keeping.Lock()
	defer r.keeping.Unlock()
	for i := range r.stored {
		if r.stored[i].Entry.Seq == seq {
			change(&r.stored[i].Entry)
		}
	}
}

func TestAListGoesByItsWriteAndNotByTheTimeOfItsRecord(t *testing.T) {
	r := newRig(t)
	r.servedOnce(1)
	session := r.name(1)
	takes := func(what string) (Start, native.FanoutSign) {
		t.Helper()
		taken := r.takingBy(Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, r.takeover(what))
		if note, _ := r.notedBefore(r.goesOn(taken)); note.Seq != 0 {
			return Start{}, note
		}
		return testwait.Receive(t, what, taken), native.FanoutSign{}
	}
	serves := func(what string) {
		t.Helper()
		start, note := takes(what)
		if note.Seq != 0 {
			t.Fatalf("%s: every slice stops at the note %+v, and the log lost nothing", what, note)
		}
		run := r.runner(start, nil)
		run.begin()
		seq := r.mail(session, what)
		r.passed(seq)
		r.untilCopied(session, seq)
		run.stop()
	}
	list := r.list(session)
	early := r.storedAt(bus.Stream, list).Add(-5 * time.Millisecond).UnixNano()
	r.recorded(list, func(e *route.ListEntry) { e.StoredAt = early })
	before := r.place()
	serves("a list that was stored while nobody owned the slice")
	row, _ := r.row(session)
	row.List.StoredAt = early
	r.store(session, row)
	r.forget(r.placeKey())
	serves("a row with such a time where the place is lost")
	r.putPlace(before)
	r.standsBehind(session, native.FanoutBehind{
		LogID: r.logID, LogSeq: list, LogAt: early, List: r.entriesNow()[1].Raw, ListLogSeq: list, ListLogID: r.logID, ListWriteID: writeID(1),
		ListCountFrom: list, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	})
	if _, note := takes("a mark at the list's own number with such a time"); note.Seq != 0 {
		t.Errorf("a mark at the list's own number with such a time leaves the note %+v", note)
	}
	r.keeping.Lock()
	lists := r.stored
	r.stored = lists[:1]
	r.keeping.Unlock()
	if _, note := takes("a row whose list the records lack"); note.Seq != 0 {
		t.Errorf("a row whose list the records lack leaves the note %+v", note)
	}
	r.stored = lists
	r.recorded(list, func(e *route.ListEntry) { e.WriteID = writeID(9) })
	if _, note := takes("a record whose number another message has"); note.Seq != list || note.WriteID != writeID(9) {
		t.Errorf("a record whose number another message has leaves the note %+v, want message %d and write %s", note, list, writeID(9))
	}
}

func TestANewOwnerWaitsForACopyOnlyWhileItsReadHasNoAnswer(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(3)
	a, b, other := rig.name(0), rig.name(1), rig.name(2)
	place := rig.placeAt(rig.mail(rig.foreign(), "for another slice"))
	unanswered := rig.storedCopy(a, place.MailboxSeq, place.LogSeq, messageID)
	gone := rig.storedCopy(a, unanswered, place.LogSeq, messageID)
	rig.drop(native.MailboxStream, gone)
	word := rig.storedKind(native.SessionMailCopyKindProjectRemoved, b, gone, place.LogSeq, strings.Repeat("cd", 32))
	unread := rig.storedCopy(b, word, place.LogSeq, messageID)
	rig.putPlace(place)

	var answers atomic.Bool
	var asked atomic.Int64
	d := rig.takeover("new")
	d.Mailboxes = rig.intercepted("waits", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			return false
		}
		switch string(req.Data) {
		case fmt.Sprintf(`{"seq":%d}`, unanswered):
			if answers.Load() {
				return false
			}
			_ = req.Respond([]byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
		case fmt.Sprintf(`{"seq":%d}`, unread):
			asked.Add(1)
			_ = req.Respond([]byte(`{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`))
		default:
			return false
		}
		return true
	})
	taken := rig.takingWith(d)
	goesOn := rig.goesOn(taken)
	testwait.Until(t, "the new owner to say that it waits, or to go on", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.Stopped != nil && place.Stopped.Cause == native.FanoutStopLossLook || goesOn()
	})
	if goesOn() {
		t.Fatalf("a new owner went on while its read of copy %d had no answer", unanswered)
	}
	asked.Store(0)
	answers.Store(true)
	testwait.Until(t, "the new owner to go on, or to ask for the copy without an end", func() (int64, bool) {
		n := asked.Load()
		return n, goesOn() || n > 200
	})
	if !goesOn() {
		t.Fatalf("a new owner asked %d times for copy %d, which the leader lists and does not give out, and waits for it", asked.Load(), unread)
	}
	run := rig.runner(<-taken, func(_ *Config, deps *Dependencies) { deps.Mailboxes = d.Mailboxes })
	run.begin()
	mail := rig.mail(other, "beside the missing copies")
	rig.passed(mail)
	passed := testwait.Until(t, "the mailbox place to pass the missing copies", func() (uint64, bool) {
		seq := rig.place().MailboxSeq
		return seq, seq >= unread
	})
	if missing := run.Counts().MissingCopies; missing != 2 || rig.madeOf(other, mail) != 1 {
		t.Fatalf("the mailbox place is at %d, %d copies count as missing and %d copies of the later mail stand, want copies %d and %d missing and one copy", passed, missing, rig.madeOf(other, mail), gone, unread)
	}
}

type countedSigns struct {
	Kept
	reads atomic.Int64
}

func (k *countedSigns) ReadSign(ctx context.Context, slice int) (native.FanoutSign, uint64, error) {
	k.reads.Add(1)
	return k.Kept.ReadSign(ctx, slice)
}

func TestANewOwnerThatWaitsAtANoteComparesTheCopiesThatLand(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	lost := rig.mail(rig.foreign(), "the lost one")
	rig.putPlace(rig.placeAt(lost))
	rig.otherSign(rig.slice+1, native.FanoutSign{Store: rig.logID, Seq: lost + 1, PublicationDigest: messageID, StoredAt: uint64(time.Now().UnixMilli())})
	d := rig.takeover("new")
	signs := &countedSigns{Kept: d.Kept}
	d.Kept = signs
	rig.takingWith(d)
	rig.stoppedFor(native.FanoutStopSignNote)
	old := time.Now().Add(-time.Hour)
	rig.namedAs(rig.name(0), lost, old)
	enough := signs.reads.Load() + 5*native.FanoutSlices
	if note, _ := rig.notedBefore(func() bool { return signs.reads.Load() >= enough }); note.Seq != lost || note.StoredAt != millis(old.UnixNano()) {
		t.Fatalf("a former owner's copy landed while a note stood and names an older lost message %d, and the waiting owner noted %+v", lost, note)
	}
}

func TestAMessageThatOnlyTheRowCoversIsNotPassed(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	own := rig.copies(session)[0]
	place := rig.placeAt(own.header.LogSeq - 1)
	place.MailboxSeq = own.seq
	rig.drop(native.MailboxStream, own.seq)
	rig.putPlace(place)
	rig.runner(rig.take("second"), nil).begin()
	note, _ := rig.notedBefore(func() bool { return rig.place().LogSeq >= own.header.LogSeq })
	if note.Store != rig.mailboxID || note.Seq != own.seq {
		t.Fatalf("the place passed message %d on the word of the row, although the mailboxes lost its copy %d: the note is %+v", own.header.LogSeq, own.seq, note)
	}
}

func TestANewOwnerLooksAtTheLastNumberThatTheLossValueProved(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	low, limit, high := foreign(), foreign(), foreign()
	old := time.UnixMilli(time.Now().Add(-time.Hour).UnixMilli())
	former := rig.logID
	rig.storedCopy(session, 0, low, messageID)
	rig.storedCopy(session, 0, high, messageID)
	value := strings.Repeat("ab", 16)
	drawn := func(at time.Time) {
		t.Helper()
		standing, revision := rig.loss(native.FanoutLossStoreLog)
		next := native.FanoutLoss{Value: value, Before: rig.stores.Log.Now.Loss, Through: limit, At: uint64(at.UnixMilli()), StreamID: standing.StreamID}
		if answer, err := rig.states.WriteLoss(rig.ctx, native.FanoutLossStoreLog, next, revision); err != nil || answer.Outcome != state.Stored {
			t.Fatalf("the loss value: %+v %v", answer, err)
		}
	}
	present := look.Identity{Stream: rig.stores.Log.Now.Stream, Loss: value}.String()
	placeUnder := func(logID string, seq uint64) {
		place := rig.placeAt(seq)
		place.LogID, place.Began = logID, &native.FanoutBegan{LogID: logID}
		rig.putPlace(place)
	}
	for _, c := range []struct {
		name, logID string
		place       uint64
		at          time.Time
		sign        bool
	}{
		{"at_a_later_takeover", present, low, old, true},
		{"before_the_first_place", former, low, old, true},
		{"below_the_former_place", former, high, old, true},
		{"where_the_message_stands", former, high, rig.storedAt(bus.Stream, limit), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			t.Cleanup(func() {
				if _, revision, stands := rig.noted(); stands {
					rig.endSign(rig.slice, revision)
				}
			})
			drawn(c.at)
			placeUnder(c.logID, c.place)
			note, _ := rig.notedBefore(rig.goesOn(rig.taking("new")))
			if c.sign != (note.Seq == limit && note.Store == present && note.StoredAt == millis(old.UnixNano())) {
				t.Fatalf("another message than the one of %s stands at the limit %d: %t, and the new owner went on with the note %+v", c.at, limit, c.sign, note)
			}
		})
	}
	t.Run("under_a_later_lead", func(t *testing.T) {
		rig.in(t)
		drawn(old)
		placeUnder(present, low)
		log := rig.toldLog()
		log.leads("a", settled, map[uint64]time.Time{limit: old})
		start := log.take("new")
		rig.goOnUnder(start)
		log.leads("b", settled, nil)
		log.begin(start)
		note, _ := rig.notedBefore(func() bool { return rig.place().LogSeq >= high })
		if note.Seq != limit || note.StoredAt != millis(old.UnixNano()) {
			t.Fatalf("the running slice passed the limit %d, whose message another one replaced under the next lead: the note is %+v", limit, note)
		}
	})
}

func TestALostLogKeyGoesByTheMessageThatThePlacesName(t *testing.T) {
	rig := newRig(t)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	aged := foreign()
	identity := look.Identity{Stream: streamBefore, Loss: lossBefore}.String()
	recovered := rig.storedAs(rig.foreign(), native.CopyHeader{MailboxID: identity, LogID: identity, LogSeq: 1, LogTime: 1, ListSeq: 1, MessageID: messageID, Kind: native.SessionMailCopyKindMessage, Change: 1})
	rig.servedOnce(1)
	rig.endLogBelow(aged + 1)
	own, stands := rig.placeAt(foreign()), foreign()
	old := time.Now().Add(-time.Hour)
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	kept := rig.stores.Log.Now.Loss
	logID := rig.logID
	session := rig.name(0)
	mark := rig.owedMark(session, own.LogSeq)
	mark.LogID = look.Identity{Stream: rig.stores.Log.Now.Stream, Loss: lossBefore}.String()
	rig.standsBehind(session, mark)
	var start Start
	taken := 0
	take := func() native.FanoutLoss {
		taken++
		start = rig.take(fmt.Sprintf("owner-%d", taken))
		loss, _ := rig.loss(native.FanoutLossStoreLog)
		return loss
	}
	comesFrom := func(stream string) {
		info, err := rig.raw.StreamInfo(native.MailboxStream, nats.Context(rig.ctx))
		if err != nil {
			t.Fatal(err)
		}
		info.Config.Metadata[recoveryBefore], info.Config.Metadata[recoveryThrough] = stream, jsonNumber(recovered)
		if _, err := rig.raw.UpdateStream(&info.Config, nats.Context(rig.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name      string
		stream    string
		seq       uint64
		at        time.Time
		value     bool
		before    string
		through   uint64
		throughAt time.Time
		// older is the log's stream in the newest copy of the mailboxes before, where these have a new identity.
		older string
	}{
		{"the_same_message", streamBefore, stands, rig.storedAt(bus.Stream, stands), true, "", stands, rig.storedAt(bus.Stream, stands), ""},
		{"the_same_message_under_the_first_value", "", stands, rig.storedAt(bus.Stream, stands), true, "", stands, rig.storedAt(bus.Stream, stands), ""},
		{"ended_by_its_age", streamBefore, aged, time.Now().Add(-73 * time.Hour), true, lossBefore, 0, time.Time{}, ""},
		{"another_message", streamBefore, stands, old, false, kept, 0, time.Time{}, ""},
		{"no_message", streamBefore, stands + 10, old, false, kept, 0, time.Time{}, ""},
		{"the_same_message_where_both_stores_were_lost", streamBefore, stands, rig.storedAt(bus.Stream, stands), true, "", stands, rig.storedAt(bus.Stream, stands), streamBefore},
		{"the_same_message_where_the_mailboxes_alone_were_lost", streamBefore, stands, rig.storedAt(bus.Stream, stands), true, lossBefore, stands, rig.storedAt(bus.Stream, stands), rig.stores.Log.Now.Stream},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			if c.older != "" {
				recovered = rig.storedAs(rig.foreign(), native.CopyHeader{
					MailboxID: identity, LogID: look.Identity{Stream: c.older, Loss: lossBefore}.String(), LogSeq: 1, LogTime: 1, ListSeq: 1,
					MessageID: messageID, Kind: native.SessionMailCopyKindMessage, Change: 1,
				})
				mailboxes := &lossOf{info: logread.Info{LogID: rig.stores.Mailboxes.Now.Stream}}
				kept = (&losses{mailboxes: mailboxes}).renewal(lossBefore)
				logID = look.Identity{Stream: rig.stores.Log.Now.Stream, Loss: kept}.String()
				own.LogID = logID
				rig.storedAs(rig.foreign(), native.CopyHeader{MailboxID: rig.mailboxID, LogID: logID, LogSeq: 1, LogTime: 1, ListSeq: 1, MessageID: messageID, Kind: native.SessionMailCopyKindMessage, Change: 1})
			}
			comesFrom(c.stream)
			rig.forget(key)
			place := native.FanoutPlace{LogID: logID, LogSeq: c.seq, LogAt: c.at.UnixNano(), MailboxID: rig.mailboxID, MailboxSeq: rig.lastOf(native.MailboxStream), Began: &native.FanoutBegan{LogID: logID}}
			other := place
			if c.seq == stands {
				other.LookSum, other.LookSeq, other.LookAt = rig.stretchOf(own.LogSeq, stands, nil), own.LogSeq, own.LogAt
			}
			rig.putPlaceOf(rig.slice+1, other)
			if c.seq > own.LogSeq {
				place = own
			}
			rig.putPlace(place)
			loss := take()
			if (loss.Value == kept) != c.value || loss.Before != c.before || loss.Through != c.through || !c.throughAt.IsZero() && loss.At != uint64(c.throughAt.UnixMilli()) {
				t.Fatalf("the places name message %d of %s, and the log's key is rebuilt as %+v; the copies name the value %s", c.seq, c.at, loss, kept)
			}
			if owed := start.Behind[session].OwesSince != 0; c.through != 0 && owed != (c.before == "") {
				t.Fatalf("a session whose mark counts under %s is owed a gap: %v, want that where the log lost messages since", lossBefore, owed)
			}
			if again := take(); again != loss {
				t.Fatalf("before the first copy under the value the next owner changed the key from %+v to %+v", loss, again)
			}
		})
	}
}
