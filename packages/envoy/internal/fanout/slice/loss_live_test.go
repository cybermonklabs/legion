//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestANoteOfAnotherSliceStopsThisOneUntilItIsGone(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	before := rig.mail(session, "before the note")
	rig.passed(before)
	digest := messageID
	old := rig.otherSign(rig.slice+1, native.FanoutSign{Store: rig.stores.Log.Now.Stream + ".00000000000000000000000000000000", Seq: 1, PublicationDigest: digest, StoredAt: 1})
	second := rig.mail(session, "beside a note of an earlier identity")
	rig.passed(second)
	rig.endSign(rig.slice+1, old)
	revision := rig.otherSign(rig.slice+2, native.FanoutSign{Store: rig.mailboxID, Seq: 1, PublicationDigest: digest, StoredAt: 1})
	run.looksOn()
	during := rig.mail(session, "during the note")
	run.reads(during)
	run.looksOn()
	stopped := rig.place()
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{before, second}) || stopped.LogSeq >= during {
		t.Fatalf("while another slice's note stands the session has copies of %v and the place is %d, want %v and a place below %d", got, stopped.LogSeq, []uint64{before, second}, during)
	}
	if stopped.Stopped == nil || stopped.Stopped.Cause != native.FanoutStopSignNote {
		t.Fatalf("the slice stands still and its place says %+v, want the cause %s", stopped.Stopped, native.FanoutStopSignNote)
	}
	run.looksOn()
	if again := rig.place().Stopped; again == nil || again.Since != stopped.Stopped.Since {
		t.Fatalf("the place says %+v at a later look, want the first start %d", again, stopped.Stopped.Since)
	}
	rig.endSign(rig.slice+2, revision)
	if place := rig.passed(during); place.Stopped != nil {
		t.Fatalf("the place moved on and still says %+v", place.Stopped)
	}
}

func TestAnotherMessageAtThePlaceIsNotedAndNothingMoves(t *testing.T) {
	rig := newRig(t)
	last := rig.mail(rig.foreign(), "in the place of another message")
	start := rig.start("first")
	start.Place.LogSeq, start.Place.LogAt = last, rig.storedAt(bus.Stream, last).Add(-time.Hour).UnixNano()
	run := rig.runner(start, nil)
	run.begin()
	run.reads(rig.mail(rig.foreign(), "after it"))
	rig.stoppedFor(native.FanoutStopSignNote)
	run.looksOn()
	note, _, err := rig.states.ReadSign(rig.ctx, rig.slice)
	if place := rig.place(); err != nil || note.Store != rig.logID || note.Seq != last || note.StoredAt != millis(start.Place.LogAt) || place.LogSeq != last {
		t.Fatalf("another message at the place left the note %+v (%v) and the place at %d, want message %d of %s", note, err, place.LogSeq, last, rig.logID)
	}
}

func TestAYoungCopyBelowTheMailboxesFirstIsNotedForEverySlice(t *testing.T) {
	rig := newRig(t)
	session, other := rig.name(0), rig.name(1)
	rig.list(session)
	rig.list(other)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	rig.passed(rig.mail(session, "the first copy of the mailboxes"))
	own := rig.copies(session)[0]
	at := rig.storedAt(native.MailboxStream, own.seq).UnixNano()
	row, _ := rig.row(session)
	rig.drop(native.MailboxStream, own.seq)
	rig.mail(session, "after it")
	rig.stoppedFor(native.FanoutStopSignNote)
	run.reads(rig.mail(other, "while the note stands"))
	run.looksOn()
	note, revision, err := rig.states.ReadSign(rig.ctx, rig.slice)
	if err != nil || note.Store != rig.mailboxID || note.Seq != own.seq || note.PublicationDigest != own.header.MessageID || note.StoredAt != millis(row.StoredAt) || note.StoredAt > millis(at) || len(rig.copies(other)) != 0 {
		t.Fatalf("a young copy %d that is gone left the note %+v (%v) and %d copies of another session, want that copy noted and no copy", own.seq, note, err, len(rig.copies(other)))
	}
	rig.endSign(rig.slice, revision)
	testwait.Until(t, "the note again, since the copy is still gone", func() (uint64, bool) {
		_, again, err := rig.states.ReadSign(rig.ctx, rig.slice)
		return again, err == nil && again > revision
	})
}

func TestADamagedNewestCopyGivesItsSessionAGapAndStopsNoSlice(t *testing.T) {
	rig := newRig(t)
	damaged, other := rig.name(0), rig.name(1)
	rig.list(damaged)
	rig.list(other)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	rig.passed(rig.mail(other, "before it"))
	rig.passed(rig.mail(damaged, "the damaged one"))
	rig.passed(rig.mail(other, "beside it"))
	own := rig.copies(damaged)[0]
	rig.drop(native.MailboxStream, own.seq)
	next := rig.mail(damaged, "after it")
	copies := testwait.Until(t, "the next copy of the session", func() ([]storedCopy, bool) {
		copies := rig.copies(damaged)
		return copies, len(copies) > 0 && copies[len(copies)-1].header.LogSeq == next
	})
	gaps := gapsOf(t, rig, damaged)
	if len(copies) != 2 || len(gaps) != 1 || gaps[0].Reason != native.FanoutGapRowLost || copies[0].header.MailboxBefore != own.seq {
		t.Fatalf("after its damaged copy %d the session has %d entries with the gaps %+v, want one gap that names it as the one before, and then the mail", own.seq, len(copies), gaps)
	}
	if place := rig.passed(next); place.Stopped != nil {
		t.Fatalf("a damaged copy stopped the slice: %+v", place.Stopped)
	}
}

func (r *rig) leftBehind(session string, list, owed, passed uint64) Start {
	r.t.Helper()
	start := r.start("first")
	start.Place.LogSeq, start.Place.LogAt = passed, r.storedAt(bus.Stream, passed).UnixNano()
	start.Lists, _ = r.Entries(r.ctx, r.slice, r.logID, passed)
	start.Rows = make(map[string]Row)
	for name, list := range newestPassed(start.Lists, passed) {
		start.Rows[name] = r.store(name, native.FanoutRow{LogID: r.logID, List: &native.FanoutListEntry{
			LogSeq: list.Entry.Seq, WriteID: list.Entry.WriteID, FirstSeq: list.Entry.Seq, StoredAt: list.Entry.StoredAt, LogID: r.logID, RecordsID: fanouttest.FixtureRecordsID,
		}})
	}
	start.Behind = map[string]native.FanoutBehind{session: {
		LogID: r.logID, LogSeq: owed, List: start.Lists[0].Raw, ListLogSeq: list, ListLogID: r.logID, ListWriteID: writeID(1), ListCountFrom: list,
		Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}}
	return start
}

type heldNote struct {
	State
	asked, release chan struct{}
}

func (h heldNote) WriteSign(ctx context.Context, slice int, sign native.FanoutSign, owner state.Owner) (state.Answer, error) {
	select {
	case h.asked <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
	case <-ctx.Done():
		return state.Answer{}, ctx.Err()
	}
	return h.State.WriteSign(ctx, slice, sign, owner)
}

type refusedNote struct {
	State
	notes   atomic.Int32
	did     chan string
	release chan struct{}
}

func (r *refusedNote) WriteSign(ctx context.Context, slice int, sign native.FanoutSign, owner state.Owner) (state.Answer, error) {
	if r.notes.Add(1) == 1 {
		return state.Answer{Outcome: state.Refused}, nil
	}
	r.did <- "the note is written again"
	return r.State.WriteSign(ctx, slice, sign, owner)
}

func (r *refusedNote) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner state.Owner) (state.Answer, error) {
	r.did <- "a mark's write begins"
	select {
	case <-r.release:
	case <-ctx.Done():
		return state.Answer{}, ctx.Err()
	}
	answer, err := r.State.WriteBehind(ctx, slice, session, mark, owner)
	r.did <- "a mark's write ends"
	return answer, err
}

func (r *refusedNote) ReadOwner(ctx context.Context, slice int) (state.Owner, error) {
	r.did <- "the claim is read"
	return r.State.ReadOwner(ctx, slice)
}

type signOnce struct {
	Look
	given atomic.Bool
}

func (s *signOnce) Mark(ctx context.Context, mark look.Known, place look.Place) (look.Look, error) {
	if s.given.CompareAndSwap(false, true) {
		return look.Look{Verdict: look.Sign}, nil
	}
	return s.Look.Mark(ctx, mark, place)
}

func TestASignStopsTheSliceWhileItsNoteIsNotStoredYet(t *testing.T) {
	rig := newRig(t)
	owes, other := rig.name(0), rig.name(1)
	list := rig.list(owes)
	owed := rig.mail(owes, "owed")
	start := rig.leftBehind(owes, list, owed, rig.list(other))
	note := heldNote{State: rig.states, asked: make(chan struct{}, 1), release: make(chan struct{})}
	var marks <-chan marked
	run := rig.runner(start, func(_ *Config, d *Dependencies) {
		marks = tellMarks(d)
		d.State, d.Look = note, &signOnce{Look: d.Look}
	})
	run.begin()
	mark := testwait.Receive(t, "the mark", marks)
	placed := rig.mail(rig.foreign(), "the message at the place")
	rig.passed(placed)
	run.Lost(owes, mark.turn, nil)
	testwait.Receive(t, "the note's write", note.asked)
	run.looksOn()
	during := rig.mail(other, "while the note is on its way")
	run.reads(during)
	run.looksOn()
	if got := sourcesOf(rig.copies(other)); len(got) != 0 {
		t.Fatalf("while the note of a sign is on its way the session has copies of %v, want none", got)
	}
	close(note.release)
	revision := testwait.Until(t, "the note", func() (uint64, bool) {
		_, revision, err := rig.states.ReadSign(rig.ctx, rig.slice)
		return revision, err == nil
	})
	noted, _, err := rig.states.ReadSign(rig.ctx, rig.slice)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := rig.raw.GetMsg(bus.Stream, placed, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	shown := signkey.Shown{Standing: &signkey.Message{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StoredAt: raw.Time}, First: 1, At: time.Now()}
	if got := signkey.Judge(signkey.Log, noted, shown); got != signkey.Right {
		t.Fatalf("the operator's command reads %q at the note %+v, want %q, since message %d stands", got, noted, signkey.Right, placed)
	}
	rig.endSign(rig.slice, revision)
	testwait.Until(t, "the copy after the note", func() ([]uint64, bool) {
		got := sourcesOf(rig.copies(other))
		return got, slices.Equal(got, []uint64{during})
	})
}

func TestARefusedNoteHasTheClaimReadOnlyAfterTheOpenWrite(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	calls := &refusedNote{State: rig.states, did: make(chan string, 16), release: make(chan struct{})}
	run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.State, d.Writer = calls, heldWriter{d.Writer, func(route.Copy) bool { return true }, make(chan route.Copy, 4)}
	})
	run.begin()
	rig.list(session)
	run.reads(rig.mail(session, "waits for its copy"))
	do := func(what string, event func()) {
		t.Helper()
		done := make(chan struct{})
		run.core.r.queue.put(func() { event(); close(done) })
		testwait.Receive(t, what, done)
	}
	want := func(steps ...string) {
		t.Helper()
		for _, step := range steps {
			if got := testwait.Receive(t, step, calls.did); got != step {
				t.Fatalf("the slice's next step is %q, want %q", got, step)
			}
		}
	}
	do("the session to fall behind", func() { run.core.fallBehind(run.core.sessions[session], copyUnclear) })
	want("a mark's write begins")
	do("the slice to note a loss", func() {
		run.core.noteLoss(native.FanoutSign{Store: run.core.mailboxID, Seq: 1, PublicationDigest: "digest", StoredAt: uint64(time.Now().UnixMilli())})
	})
	want("the note is written again")
	close(calls.release)
	want("a mark's write ends", "the claim is read")
	testwait.Until(t, "the mark", func() (bool, bool) {
		has := rig.hasMark(session)
		return has, has
	})
}

func TestOwedMailThatIsGoneIsPassedOnlyAfterALookWithoutASign(t *testing.T) {
	for _, c := range []struct {
		name  string
		ended time.Duration
		aged  bool
	}{{"ended by age", time.Nanosecond, true}, {"a sign at the place", 71 * time.Hour, false}} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			list := rig.list(session)
			owed := rig.mail(session, "owed")
			passed := rig.mail(rig.foreign(), "passed")
			start := rig.leftBehind(session, list, owed, passed)
			var marks <-chan marked
			run := rig.runner(start, func(_ *Config, d *Dependencies) {
				marks = tellMarks(d)
				leader := look.NewStreamLeader(rig.js, bus.Stream)
				d.Look = look.NewLog(leader, leader, look.Config{
					Judge: look.Judge{Ended: c.ended, Kept: 72 * time.Hour}, Loss: rig.stores.Log.Now.Loss, SignPause: 50 * time.Millisecond,
				})
			})
			rig.endLogBelow(rig.mail(rig.foreign(), "the first that is left"))
			run.begin()
			first := testwait.Receive(t, "the mark", marks)
			run.Lost(session, first.turn, nil)
			if !c.aged {
				rig.stoppedFor(native.FanoutStopSignNote)
				if gaps := gapsOf(t, rig, session); len(gaps) != 0 {
					t.Fatalf("mail was skipped while the place shows a sign of loss: the session has the gaps %+v", gaps)
				}
				return
			}
			again := testwait.Receive(t, "the mark to go on at the first message that is left", marks)
			gaps := gapsOf(t, rig, session)
			if len(gaps) != 1 || gaps[0].Reason != native.FanoutGapStoodStill || gaps[0].LastLostLogSeq != passed || again.mark.LogSeq != passed+1 || again.turn <= first.turn {
				t.Fatalf("aged owed mail gave the gaps %+v and the mark %+v, want one stood_still through %d and the mark at %d", gaps, again, passed, passed+1)
			}
		})
	}
}

func TestALostBucketEndsARunningOwnerWithoutARowOrAGap(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	rig.passed(rig.mail(session, "before the loss"))
	if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	rig.mail(session, "after the loss")
	if err := testwait.Receive(t, "the slice to end", run.ended); !errors.Is(err, ErrClaimLost) && !errors.Is(err, state.ErrOwnerNumberLowered) {
		t.Fatalf("an owner whose bucket was lost ended with %v, want %v or %v", err, ErrClaimLost, state.ErrOwnerNumberLowered)
	}
	if row, revision := rig.row(session); revision != 0 || len(gapsOf(t, rig, session)) != 0 {
		t.Fatalf("an owner that lost its claim wrote the row %+v and the gaps %+v, want neither", row, gapsOf(t, rig, session))
	}
}

func TestALossKeyThatNobodyCanProveIsNotDrawnAnew(t *testing.T) {
	rig := newRig(t)
	kept, _ := rig.loss(native.FanoutLossStoreMailboxes)
	if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	if start := rig.take("first"); start.Stores.Mailboxes.Now.Loss == kept.Value || start.Stores.Mailboxes.LossThrough != 0 {
		t.Fatalf("a first use with empty mailboxes has the loss value %+v, want a new one", start.Stores.Mailboxes)
	}
	if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	rig.send(&nats.Msg{Subject: rig.mailbox(rig.name(0)), Data: []byte("no header")})
	if _, err := Take(rig.ctx, Config{Slice: rig.slice}, rig.takeover("second")); !errors.Is(err, ErrLossUnproven) {
		t.Fatalf("a lost value beside a copy that names none gave %v, want %v", err, ErrLossUnproven)
	}
	mail := rig.mail(rig.foreign(), "copied")
	unread := rig.storedCopy(rig.foreign(), rig.storedCopy(rig.foreign(), 0, mail, messageID), mail, messageID)
	d := rig.takeover("third")
	d.Mailboxes = rig.intercepted("unread", func(target string, req *nats.Msg) bool {
		asks := target == "$JS.API.STREAM.MSG.GET."+native.MailboxStream && string(req.Data) == fmt.Sprintf(`{"seq":%d}`, unread)
		if asks {
			_ = req.Respond([]byte(`{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`))
		}
		return asks
	})
	if _, err := Take(rig.ctx, Config{Slice: rig.slice}, d); !errors.Is(err, ErrLossUnproven) {
		t.Fatalf("a lost value below a copy that the leader lists and does not give out gave %v, want %v", err, ErrLossUnproven)
	}
}

func TestAgedMailAndAnOldRowAreToldApart(t *testing.T) {
	rig := newRig(t)
	served, late := rig.name(0), rig.name(1)
	rig.list(served)
	at := rig.list(late)
	unread := rig.mail(late, "ended by its age")
	rig.mail(served, "the first message that stands")
	rig.endLogBelow(unread + 1)
	old := time.Now().Add(-73 * time.Hour).UnixNano()
	rig.putPlace(native.FanoutPlace{LogID: rig.logID, LogSeq: at, LogAt: old, MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID, LogSeq: at}})
	for session, through := range map[string]uint64{served: unread, late: at} {
		list := newestPassed(rig.stored, at)[session]
		row := native.FanoutRow{Copy: rig.storedCopy(session, 0, through, messageID), StoredAt: old, MailboxID: rig.mailboxID, MessageID: messageID, LogID: rig.logID, LogSeq: through, LogTime: 1, Change: 1, Steps: []uint64{0}}
		row.List = &native.FanoutListEntry{LogSeq: list.Entry.Seq, WriteID: list.Entry.WriteID, FirstSeq: list.Entry.Seq, StoredAt: old, LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID}
		rig.put(rig.rowKey(session), row)
	}
	for before, process := range []string{"first", "second"} {
		want := map[string]map[string]int{
			served: {native.FanoutGapRowLost: 1, native.FanoutGapStoodStill: 1},
			late:   {native.FanoutGapRowLost: before + 1, native.FanoutGapStoodStill: 1},
		}
		run := rig.runner(rig.take(process), nil)
		run.begin()
		rig.passed(rig.mail(served, "to the served one under "+process))
		rig.passed(rig.mail(late, "to the late one under "+process))
		rig.passed(rig.list(served))
		for session, reasons := range want {
			got := map[string]int{}
			for _, gap := range gapsOf(t, rig, session) {
				got[gap.Reason]++
			}
			if !maps.Equal(got, reasons) {
				t.Fatalf("under the %s owner %s has the gaps %v, want %v", process, session, got, reasons)
			}
		}
		run.stop()
	}
}
