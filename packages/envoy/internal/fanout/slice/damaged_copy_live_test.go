//go:build natslive && unix

package slice

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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
