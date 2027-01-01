//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) readsOfMailboxes(name string, take func(seq uint64, answer []byte) []byte) jetstream.JetStream {
	r.t.Helper()
	return r.intercepted(name, func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			return false
		}
		answer, err := r.conn.Request(target, req.Data, 5*time.Second)
		if err != nil {
			return true
		}
		var found struct{ Message struct{ Seq uint64 } }
		_ = json.Unmarshal(answer.Data, &found)
		_ = req.Respond(take(found.Message.Seq, answer.Data))
		return true
	})
}

var unreadable = []byte(`{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`)

func (r *rig) damaged(name string, seqs ...uint64) jetstream.JetStream {
	r.t.Helper()
	return r.readsOfMailboxes(name, func(seq uint64, answer []byte) []byte {
		if slices.Contains(seqs, seq) {
			return unreadable
		}
		return answer
	})
}

func (r *rig) ownerReading(process string, js jetstream.JetStream) *running {
	r.t.Helper()
	d := r.takeover(process)
	d.Mailboxes = js
	start := testwait.Receive(r.t, "the slice to be taken", r.takingWith(d))
	return r.runner(start, func(_ *Config, d *Dependencies) {
		leader := look.NewStreamLeader(js, native.MailboxStream)
		writer := copywrite.New(js, copywrite.Config{MailboxID: r.mailboxID, QuietOpen: 4})
		r.t.Cleanup(func() {
			ended, cancel := context.WithCancel(context.Background())
			cancel()
			_ = writer.Close(ended)
		})
		d.Mailboxes, d.Writer = js, writer
		d.OwnCopies = look.NewMailboxes(leader, leader, look.Config{
			Judge: look.NewJudge(), Loss: r.stores.Mailboxes.Now.Loss, SignPause: 20 * time.Millisecond, Retry: 20 * time.Millisecond, WrongRetry: 100 * time.Millisecond,
		})
	})
}

func (r *rig) wantBehind(session string, damaged, message uint64) (gap uint64) {
	r.t.Helper()
	after := slices.DeleteFunc(r.copies(session), func(c storedCopy) bool { return c.seq <= damaged })
	if len(after) != 2 || after[0].header.MailboxBefore != damaged || after[0].header.Kind != native.SessionLiveGap ||
		r.gapAt(after[0].seq).Reason != native.FanoutGapRowLost || after[1].header.LogSeq != message {
		r.t.Fatalf("behind copy %d, which nobody can read, stand %+v of %v, want one gap for a lost row that names it, and then message %d", damaged, after, r.entriesOf(session), message)
	}
	return after[0].seq
}

func TestASessionGoesOnBehindANewestCopyThatNobodyCanRead(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(4)
	named, unnamed, lower, other := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	seqOf := func(session string) uint64 { return rig.copies(session)[0].seq }
	place := rig.placeAt(rig.mail(rig.foreign(), "for another slice"))
	above := rig.storedCopy(unnamed, seqOf(unnamed), place.LogSeq, messageID)
	gone := rig.storedCopy(lower, seqOf(lower), place.LogSeq, messageID)
	row, _ := rig.row(lower)
	row.Copy = gone
	rig.put(rig.rowKey(lower), row)
	rig.drop(native.MailboxStream, gone)
	rig.putPlace(place)

	run := rig.ownerReading("second", rig.damaged("newest", seqOf(named), above, seqOf(lower)))
	run.begin()
	due := map[string]uint64{}
	for _, session := range []string{named, unnamed, lower, other} {
		due[session] = rig.mail(session, "after the takeover")
	}
	rig.passed(due[other])
	beside := rig.copies(other)
	for session, damaged := range map[string]uint64{named: seqOf(named), unnamed: above, lower: seqOf(lower)} {
		gap := rig.wantBehind(session, damaged, due[session])
		if last := beside[len(beside)-1]; last.header.LogSeq != due[other] || last.seq > gap {
			t.Fatalf("the copy of message %d for another session stands at %d, want it before the gap at %d", due[other], last.seq, gap)
		}
	}
	if missing := run.Counts().MissingCopies; missing != 4 {
		t.Fatalf("%d copies count as missing, want the three that nobody can read and the one that is gone", missing)
	}
}

func TestASessionGoesOnBehindANewestCopyWhoseHeaderIsBroken(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	run := rig.served(rig.take("first"), nil)
	run.begin()
	first := rig.mail(session, "first")
	rig.passed(first)
	broken := rig.send(&nats.Msg{Subject: rig.mailbox(session), Data: []byte("damaged")})
	owed := rig.mail(session, "owed")
	testwait.Until(t, "the row to name the owed message, and no mark to stand", func() (native.FanoutRow, bool) {
		row, _ := rig.row(session)
		return row, row.LogSeq == owed && !rig.hasMark(session)
	})
	rig.drop(native.MailboxStream, broken)
	rig.wantBehind(session, broken, owed)
	if got := sourcesOf(rig.copies(session)); got[0] != first {
		t.Fatalf("the mailbox names messages %v, want message %d first", got, first)
	}
	if missing := run.Counts().MissingCopies; missing != 1 {
		t.Fatalf("%d copies count as missing, want the broken one", missing)
	}
}

func TestTwoOwnersTellOnceOfACopyBelowTheNewestThatNobodyCanRead(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(3)
	session, other, ended := rig.name(0), rig.name(1), rig.name(2)
	served := rig.copies(session)[0]
	place, row := rig.place(), func() native.FanoutRow { row, _ := rig.row(session); return row }()
	gone := rig.storedCopy(ended, rig.copies(ended)[0].seq, rig.copies(ended)[0].header.LogSeq, messageID)
	rig.storedCopy(ended, gone, rig.mail(ended, "copied before the takeover"), messageID)
	rig.drop(native.MailboxStream, gone)
	damaged := rig.storedCopy(session, served.seq, served.header.LogSeq, messageID)
	rig.storedCopy(session, damaged, rig.mail(session, "copied before the takeover"), messageID)
	js := rig.damaged("middle", damaged)

	for _, process := range []string{"second", "third"} {
		rig.putPlace(place)
		rig.put(rig.rowKey(session), row)
		run := rig.ownerReading(process, js)
		run.begin()
		rig.passed(rig.mail(session, "for "+process))
		rig.passed(rig.mail(other, "beside "+process))
		if reasons := reasonsOf(t, rig, session); !slices.Equal(reasons, []string{native.FanoutGapRowLost}) {
			t.Fatalf("after the %s owner the session has %v, want one gap for a lost row in all", process, rig.entriesOf(session))
		}
		run.stop()
	}
	if reasons := reasonsOf(t, rig, other); len(reasons) != 0 {
		t.Fatalf("a session all of whose copies can be read has the gaps %v", reasons)
	}
	if reasons := reasonsOf(t, rig, ended); len(reasons) != 0 {
		t.Fatalf("a session with a copy that has ended below its newest one has the gaps %v", reasons)
	}
}

func TestOnlyAGapThatReachesBackFarEnoughTellsOfADamagedCopyBelowIt(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	place := rig.place()
	near, far := rig.name(0), rig.name(1)
	began := map[string]time.Duration{near: time.Hour, far: look.NewJudge().Kept}
	var damaged []uint64
	for session, before := range began {
		served := rig.copies(session)[0]
		unreadable := rig.storedCopy(session, served.seq, served.header.LogSeq, messageID)
		damaged = append(damaged, unreadable)
		gap := rig.storedGap(session, unreadable, native.FanoutGap{Reason: native.FanoutGapRowLost, Since: uint64(time.Now().Add(-before).UnixMilli())})
		rig.storedCopy(session, gap, rig.mail(session, "copied before the takeover"), messageID)
	}
	rig.putPlace(place)
	run := rig.ownerReading("second", rig.damaged("covered", damaged...))
	run.begin()
	for session := range began {
		rig.passed(rig.mail(session, "after the takeover"))
	}
	if gaps := gapsOf(t, rig, far); len(gaps) != 1 {
		t.Fatalf("a session whose gap already reaches back over its damaged copy has the gaps %+v, want that one alone", gaps)
	}
	kept := uint64(time.Now().Add(time.Minute - look.NewJudge().Kept).UnixMilli())
	if gaps := gapsOf(t, rig, near); len(gaps) != 2 || gaps[1].Reason != native.FanoutGapRowLost || gaps[1].Since > kept {
		t.Fatalf("a session whose gap reaches back an hour only has the gaps %+v, want another one for a lost row that reaches back over its damaged copy", gaps)
	}
}

func TestAWalkThroughALongMailboxTakesLongerThanOneOfItsReadsMay(t *testing.T) {
	const entries = 40
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	before := rig.copies(session)[0].seq
	for range entries {
		before = rig.storedCopy(session, before, 1, messageID)
	}
	place := rig.place()
	place.MailboxSeq = before
	rig.putPlace(place)
	rig.otherWritten(time.Now().Add(-25 * time.Hour))
	var slow atomic.Bool
	js := rig.readsOfMailboxes("slow", func(_ uint64, answer []byte) []byte {
		if slow.Load() {
			time.Sleep(50 * time.Millisecond)
		}
		return answer
	})
	run := rig.ownerReading("second", js)
	rig.otherWritten(time.Now())
	slow.Store(true)
	run.core.step = time.Second
	run.begin()
	rig.untilCopied(session, rig.mail(session, "after the takeover"))
	if reasons := reasonsOf(t, rig, session); !slices.Equal(reasons, []string{native.FanoutGapStoodStill}) {
		t.Fatalf("the session has the gaps %v, want the one for the slice that stood still", reasons)
	}
}

func TestAWordAfterARecoveryGoesPastADamagedCopyAndTheSessionIsTold(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	both, one, names := rig.twoRights(session)
	rig.listWith(session, both)
	first := rig.runner(rig.take("first"), byProjects)
	first.begin()
	rig.passed(rig.issueEvent("ACME"))
	first.stop()
	served := rig.copies(session)[0]
	header, newest := served.header, served.seq
	header.LogID = look.Identity{Stream: "stream-before", Loss: id.New()}.String()
	var before []uint64
	for n := range 3 {
		header.MailboxBefore, header.MessageID = newest, fmt.Sprintf("%064x", 0xabc0+n)
		newest = rig.storedAs(session, header)
		before = append(before, newest)
	}
	place := rig.place()
	place.MailboxSeq = newest
	rig.putPlace(place)

	second := rig.ownerReading("second", rig.damaged("before", before[0]))
	byProjects(&second.cfg, &second.d)
	second.Runner = New(second.cfg, second.d)
	second.begin()
	removing := rig.listWith(session, one)
	later := rig.issueEvent("ACME")
	rig.passed(later)
	want := []string{
		fmt.Sprintf("project_removed BETA of %d by list %d under one", removing, removing),
		"gap of 0 by list 0 under one",
		fmt.Sprintf("message of %d by list %d under one", later, removing),
	}
	if got := rig.heldBy(session, names)[4:]; !slices.Equal(got, want) {
		t.Fatalf("behind the copies of the log before stand %v, want %v", got, want)
	}
	if reasons := reasonsOf(t, rig, session); !slices.Equal(reasons, []string{native.FanoutGapRowLost}) {
		t.Fatalf("the session has the gaps %v, want one for a lost row", reasons)
	}
}

func TestThePlaceWaitsForTheGapBehindADamagedCopy(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, other := rig.name(0), rig.name(1)
	rig.list(session)
	rig.list(other)
	var damaged atomic.Uint64
	js := rig.readsOfMailboxes("damaged", func(seq uint64, answer []byte) []byte {
		if seq != 0 && seq == damaged.Load() {
			return unreadable
		}
		return answer
	})
	first := rig.ownerReading("first", js)
	held := make(chan route.Copy, 8)
	first.d.Writer = heldWriter{Writer: first.d.Writer, held: held, holds: func(c route.Copy) bool { return c.Kind == native.SessionLiveGap }}
	first.Runner = New(first.cfg, first.d)
	first.begin()
	served := rig.mail(session, "served")
	rig.passed(served)
	damaged.Store(rig.lastOf(native.MailboxStream) + 1)
	rig.storedCopy(session, rig.copies(session)[0].seq, served, messageID)
	behind := rig.mail(session, "behind the damaged copy")
	testwait.Receive(t, "the gap to be under way", held)
	passing := rig.mail(other, "passes the held gap")
	testwait.Until(t, "the other session's row", func() (uint64, bool) {
		row, _ := rig.row(other)
		return row.LogSeq, row.LogSeq == passing
	})
	time.Sleep(5 * first.cfg.PlaceEvery)
	first.stop()
	if place := rig.place(); place.LogSeq >= behind {
		t.Errorf("the place passed message %d to %d before the gap behind it was stored", behind, place.LogSeq)
	}

	second := rig.ownerReading("second", js)
	second.begin()
	rig.passed(rig.mail(session, "after the takeover"))
	if reasons := reasonsOf(t, rig, session); !slices.Equal(reasons, []string{native.FanoutGapRowLost}) || rig.madeOf(session, behind) != 1 {
		t.Fatalf("after the takeover the mailbox holds %v, want one gap for a lost row and one copy of message %d", rig.entriesOf(session), behind)
	}
}

func TestALostRowAndABrokenChainAboveADamagedCopyAreToldOnce(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	served := rig.copies(session)[0]
	damaged := rig.storedCopy(session, served.seq, served.header.LogSeq, messageID)
	rig.forgetRow(session)
	rig.loseList(session)
	run := rig.ownerReading("second", rig.damaged("newest", damaged))
	run.begin()
	rig.list(session)
	due := rig.mail(session, "after the takeover")
	rig.passed(due)
	rig.wantBehind(session, damaged, due)
}

func TestANumberAboveTheEndOfTheLeadersMailboxesIsNotMissing(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	e, err := newEntries(rig.js, rig.slice)
	if err != nil {
		t.Fatal(err)
	}
	next := rig.lastOf(native.MailboxStream) + 1
	if raw, err := e.at(rig.ctx, next); err == nil || errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("a number above the leader's last one reads as %v (%v), want no answer", raw, err)
	}
	served := rig.copies(session)[0]
	rig.storedCopy(session, served.seq, served.header.LogSeq, messageID)
	if raw, err := e.at(rig.ctx, next); err != nil || raw.Sequence != next {
		t.Fatalf("once the leader has number %d it reads as %v (%v)", next, raw, err)
	}
}

func TestWhatNobodyCanReadAboveASessionsPlaceCountsAsUnread(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(4)
	told := native.FanoutGap{Reason: native.FanoutGapListMissing, LastLostLogSeq: 1, Since: 1}
	sessions := []string{rig.name(0), rig.name(1), rig.name(2)}
	var below, above []uint64
	for _, session := range sessions {
		served := rig.copies(session)[0]
		below = append(below, rig.storedCopy(session, served.seq, served.header.LogSeq, messageID))
		above = append(above, rig.storedGap(session, below[len(below)-1], told))
	}
	rig.drop(native.MailboxStream, below[1])
	above[2] = rig.storedGap(sessions[2], above[2]+100, told)
	e, err := newEntries(rig.damaged("below", below[0]), rig.slice)
	if err != nil {
		t.Fatal(err)
	}
	w := &wakes{c: &core{entries: e}}
	for _, c := range []struct {
		what            string
		newest, handled uint64
		want            bool
	}{
		{"an entry that the leader lists and never gives out", above[0], below[0] - 1, true},
		{"the same entry at the session's place", above[0], below[0], false},
		{"an entry that has ended", above[1], 0, false},
		{"an entry that names a later one before it", above[2], 0, true},
	} {
		if got, err := w.holdsUnread(rig.ctx, c.newest, c.handled, false); err != nil || got != c.want {
			t.Errorf("below a gap stands %s: unread mail %t (%v), want %t", c.what, got, err, c.want)
		}
	}
}
