//go:build natslive && unix

package slice

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) gapFor(seq uint64) native.FanoutGap {
	r.t.Helper()
	at := r.storedAt(bus.Stream, seq).UnixNano()
	return native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: seq, LogTime: at, Since: millis(at)}
}

func (r *rig) owns(process string, last uint64) *running {
	r.t.Helper()
	run := r.runner(r.take(process), nil)
	run.begin()
	r.passed(last)
	return run
}

func TestADueMessageWithoutACopyIsToldOnceInItsPlace(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.servedOnce(1)
	one := rig.copies(session)[0]
	missing, later := rig.mail(session, "missing"), rig.mail(session, "later")
	rig.storedCopy(session, one.seq, later, strings.Repeat("ab", 32))
	last := rig.mail(session, "last")

	second := rig.owns("second", last)
	want := []native.FanoutGap{rig.gapFor(missing)}
	if gaps := gapsOf(t, rig, session); !reflect.DeepEqual(gaps, want) {
		t.Fatalf("message %d has no copy under that of message %d, and the session has the gaps %+v, want %+v", missing, later, gaps, want)
	}
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{one.header.LogSeq, later, 0, last}) {
		t.Errorf("the session has copies of %v, want the gap between those of %d and %d", got, later, last)
	}
	if row, _ := rig.row(session); row.LogSeq != last || second.Counts().CopiesMissing != 1 {
		t.Errorf("the row is at message %d and %d copies count as missing, want %d and one", row.LogSeq, second.Counts().CopiesMissing, last)
	}
	second.stop()

	rig.putPlace(rig.placeAt(one.header.LogSeq))
	third := rig.owns("third", last)
	third.stop()
	if gaps := gapsOf(t, rig, session); !reflect.DeepEqual(gaps, want) || len(rig.copies(session)) != 4 {
		t.Fatalf("an owner that took the place at message %d left %d entries with the gaps %+v, want four with %+v", one.header.LogSeq, len(rig.copies(session)), gaps, want)
	}

	log := rig.toldLog()
	log.leads("a", settled, map[uint64]time.Time{missing: time.Now().Add(-time.Hour)})
	d := rig.takeover("fourth")
	d.Look = log.look
	rig.takingWith(d)
	note, _ := rig.notedBefore(func() bool { return false })
	if note.Seq != missing {
		t.Fatalf("another message took the number %d that a copy_missing gap names, and the note is %+v, want that number", missing, note)
	}
}

func TestALostPlaceBringsNoGapForServedMail(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	log := rig.toldLog()
	log.leads("a", settled, nil)
	first := log.begin(log.take("first"))
	var mails []uint64
	for _, text := range []string{"one", "two", "three"} {
		mails = append(mails, rig.mail(session, text))
	}
	rig.passed(mails[2])
	first.stop()
	rig.drop(native.MailboxStream, rig.copies(session)[1].seq)
	rig.forget(rig.placeKey())
	second := log.begin(log.take("second"))
	last := rig.mail(session, "four")
	rig.passed(last)
	second.stop()
	if got := reasonsOf(t, rig, session); !slices.Equal(got, []string{native.FanoutGapStoodStill}) || rig.madeOf(session, mails[1]) != 0 {
		t.Fatalf("after a lost place the session has the gaps %v and %d new copies of message %d, which it had got, want the one stood_still and none", got, rig.madeOf(session, mails[1]), mails[1])
	}
	for _, mail := range []uint64{mails[0], mails[2], last} {
		if made := rig.madeOf(session, mail); made != 1 {
			t.Errorf("message %d stands %d times after the lost place, want once", mail, made)
		}
	}
}

func TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce(t *testing.T) {
	const updated = "notifications.dispatch.project.ACME.updated"
	rig := newRig(t)
	session, behind, other := rig.name(0), rig.name(1), rig.name(2)
	rig.list(session, updated)
	rig.list(behind, updated)
	rig.list(other)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	one := rig.publish(updated, "one")
	rig.passed(one)
	first.stop()
	impossible := []uint64{rig.send(&nats.Msg{Subject: updated, Data: []byte("hello")})}
	between := rig.publish(updated, "between")
	impossible = append(impossible, rig.send(&nats.Msg{Subject: updated, Data: []byte("{\"event_id\":\"hell\xff\"}")}))
	last := rig.publish(updated, "last")
	want := []native.FanoutGap{rig.gapFor(impossible[0]), rig.gapFor(impossible[1])}
	rig.standsBehind(behind, rig.owedMark(behind, impossible[0]))

	marks := make(<-chan marked)
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	second.begin()
	rig.passed(last)
	rig.giveOwed(second, testwait.Receive(t, "the mark of the session that is behind", marks))
	testwait.Until(t, "the end of the mark", func() (bool, bool) {
		stands := rig.hasMark(behind)
		return stands, !stands
	})
	for name, of := range map[string]string{"a session": session, "the session that is behind": behind} {
		if gaps := gapsOf(t, rig, of); !reflect.DeepEqual(gaps, want) {
			t.Errorf("%s has the gaps %+v, want one for each message of which no copy can be made: %+v", name, gaps, want)
		}
		if got := sourcesOf(rig.copies(of)); !slices.Equal(got, []uint64{one, 0, between, 0, last}) {
			t.Errorf("%s has copies of %v, want each gap between the other copies %v", name, got, []uint64{one, between, last})
		}
	}
	if got := rig.copies(other); len(got) != 0 {
		t.Errorf("a session that does not follow the topic has %d entries, want none", len(got))
	}
	if got := second.Counts().CopiesImpossible; got != 4 {
		t.Errorf("%d gaps count for a message without a copy, want 4", got)
	}
	second.stop()

	rig.putPlace(rig.placeAt(one))
	third := rig.owns("third", last)
	third.stop()
	for _, of := range []string{session, behind} {
		if gaps := gapsOf(t, rig, of); !reflect.DeepEqual(gaps, want) {
			t.Errorf("the next owner left the gaps %+v, want the two that stood", gaps)
		}
	}
}
