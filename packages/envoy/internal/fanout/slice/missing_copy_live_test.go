//go:build natslive && unix

package slice

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const dispatched = "notifications.dispatch.project.ACME.updated"

func (r *rig) gapFor(seq uint64) native.FanoutGap {
	r.t.Helper()
	at := r.storedAt(bus.Stream, seq).UnixNano()
	return native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: seq, LogTime: at, Since: millis(at)}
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

	place := rig.placeAt(one.header.LogSeq)
	place.MailboxSeq = one.seq
	rig.putPlace(place)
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
	rig.begun()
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

type withholds struct {
	route.Visibility
	seq uint64
}

func (w withholds) Judge(j route.Judgement) visible.Verdict {
	if j.Seq == w.seq {
		return visible.Verdict{Answer: visible.Withheld}
	}
	return w.Visibility.Judge(j)
}

func TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, behind, other := rig.name(0), rig.name(1), rig.name(2)
	const team = "notifications.team.build"
	rig.list(session, dispatched, team)
	rig.list(behind, dispatched, team)
	rig.list(other)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	one := rig.publish(dispatched, "one")
	rig.passed(one)
	first.stop()
	impossible := []uint64{rig.send(&nats.Msg{Subject: dispatched, Data: []byte("hello")})}
	withheld := rig.mail(session, "withheld")
	rig.send(&nats.Msg{Subject: team, Data: []byte("a forged message")})
	between := rig.publish(dispatched, "between")
	impossible = append(impossible, rig.send(&nats.Msg{Subject: dispatched, Data: []byte("{\"event_id\":\"hell\xff\"}")}))
	last := rig.publish(dispatched, "last")
	want := []native.FanoutGap{rig.gapFor(impossible[0]), rig.gapFor(impossible[1])}
	rig.standsBehind(behind, rig.owedMark(behind, impossible[0]))

	marks := make(<-chan marked)
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
		marks, d.Visible = tellMarks(d), withholds{d.Visible, withheld}
	})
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
	third := rig.runner(rig.take("third"), func(_ *Config, d *Dependencies) { d.Visible = withholds{d.Visible, withheld} })
	third.begin()
	rig.passed(last)
	third.stop()
	for _, of := range []string{session, behind} {
		if gaps := gapsOf(t, rig, of); !reflect.DeepEqual(gaps, want) {
			t.Errorf("the next owner left the gaps %+v, want the two that stood", gaps)
		}
	}
}

type heldEnds struct{ State }

func (heldEnds) EndBehind(ctx context.Context, _ int, _ string, _ state.Owner) (state.Answer, error) {
	<-ctx.Done()
	return state.Answer{}, ctx.Err()
}

func TestAPassThatStoppedBeforeItsMarkTellsNoGapTwice(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	under, above := rig.name(0), rig.name(1)
	rig.list(under, dispatched)
	rig.list(above, dispatched)
	one := rig.publish(dispatched, "one")
	first := rig.owns("first", one)
	first.stop()
	missing, later := rig.publish(dispatched, "missing"), rig.publish(dispatched, "later")
	rig.storedCopy(under, rig.copies(under)[0].seq, later, strings.Repeat("ab", 32))
	impossible := rig.send(&nats.Msg{Subject: dispatched, Data: []byte("hello")})
	want := map[string][]native.FanoutGap{under: {rig.gapFor(missing), rig.gapFor(impossible)}, above: {rig.gapFor(impossible)}}
	for session := range want {
		rig.standsBehind(session, rig.owedMark(session, missing))
	}
	rig.putPlace(rig.placeAt(later))
	second := rig.served(rig.take("second"), func(_ *Config, d *Dependencies) { d.State = heldEnds{d.State} })
	second.begin()
	for session, gaps := range want {
		rig.untilGaps(session, gaps...)
	}
	second.stop()
	third := rig.served(rig.take("third"), nil)
	third.begin()
	for session, gaps := range want {
		testwait.Until(t, "the end of the mark", func() (bool, bool) { return false, !rig.hasMark(session) })
		if got := gapsOf(t, rig, session); !reflect.DeepEqual(got, gaps) {
			t.Errorf("the pass before stopped between its gaps and its mark, and %s has the gaps %+v, want %+v", session, got, gaps)
		}
	}
	if got := sourcesOf(rig.copies(above)); !slices.Equal(got, []uint64{one, missing, later, 0}) {
		t.Errorf("the session without a late copy has copies of %v, want one of each message and the gap", got)
	}
}

func TestARefusedGapForAMissingCopyIsJudgedAgain(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	one := rig.copies(session)[0]
	missing, later := rig.mail(session, "missing"), rig.mail(session, "later")
	rig.storedCopy(session, one.seq, later, strings.Repeat("ab", 32))
	rig.capMailboxes(int64(rig.lastOf(native.MailboxStream)))
	run := rig.served(rig.take("second"), nil)
	run.begin()
	last := rig.mail(session, "last")
	rig.passed(last)
	if !rig.hasMark(session) {
		t.Fatalf("the gap for message %d was refused, and the place passed it without a mark", missing)
	}
	rig.capMailboxes(-1)
	testwait.Until(t, "the end of the mark", func() (bool, bool) { return false, !rig.hasMark(session) })
	if got, want := gapsOf(t, rig, session), []native.FanoutGap{rig.gapFor(missing)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("with room again the session has the gaps %+v, want %+v", got, want)
	}
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{one.header.LogSeq, later, 0, last}) {
		t.Errorf("with room again the session has copies of %v, want the gap before message %d", got, last)
	}
}
