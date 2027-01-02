//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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

func TestAReadingThatItsCallerEndsNeverCountsAsWhole(t *testing.T) {
	ended, end := context.WithCancel(t.Context())
	end()
	if _, err := (&entries{}).once(ended, numbers(1, 3), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a reading that ends before its first read answers with %v, want the end of its caller", err)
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
