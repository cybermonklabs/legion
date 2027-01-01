//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type keysRead struct {
	Kept
	before func(store string)
}

func (k keysRead) ReadLoss(ctx context.Context, store string) (native.FanoutLoss, uint64, error) {
	k.before(store)
	return k.Kept.ReadLoss(ctx, store)
}

func (r *rig) tookOver(slice int, d Takeover) (Start, error) {
	d.History = oldlog.NewWalker(rigStores{r})
	return Take(r.ctx, Config{Slice: slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond, LossMargin: time.Nanosecond}, d)
}

func TestNewMailboxesAloneBringEachLostCopyAgain(t *testing.T) {
	r := newRig(t)
	plain, behind, moved, fresh := r.name(0), r.name(1), r.name(2), r.name(3)
	run := r.served(r.take("first"), nil)
	run.begin()
	want := map[string][]uint64{}
	send := func(session string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			want[session] = append(want[session], r.mail(session, text))
		}
	}
	copied := func(sessions ...string) {
		t.Helper()
		for _, session := range sessions {
			r.untilCopied(session, want[session][len(want[session])-1])
		}
	}
	for _, session := range []string{plain, behind} {
		r.list(session)
		send(session, "stands")
		copied(session)
	}
	stands := want[behind][0]

	send(fresh, "waits, one", "waits, two", "waits, three")
	r.passed(want[fresh][2])
	r.list(fresh)
	copied(fresh)
	left := r.mail(r.foreign(), "where the session left")
	send(moved, "waits, one", "waits, two")
	list := r.moved(moved, 2, look.Known{LogID: r.logID, Seq: left})
	r.passed(list)
	for _, session := range []string{plain, behind, moved, fresh} {
		send(session, "live, one", "live, two")
	}
	copied(plain, behind, moved, fresh)
	last := r.mail(r.foreign(), "later")
	r.passed(last)
	testwait.Until(t, "the start of the look to pass the lists", func() (uint64, bool) {
		at := lookStart(r.place()).Seq
		return at, at > list
	})
	run.stop()
	r.standsBehind(behind, r.owedMark(behind, last))

	log, cut := r.identity(bus.Stream), r.copies(fresh)[0].seq
	for seq := r.lastOf(native.MailboxStream); seq > cut; seq-- {
		r.drop(native.MailboxStream, seq)
	}
	r.recovered(native.MailboxStream, cut)
	start, err := r.tookOver(r.slice, r.takeover("second"))
	if err != nil {
		t.Fatal(err)
	}
	r.goOnUnder(start)
	if start.Stores.Log.Now.Stream != log || start.Stores.Log.LossThrough != last || start.Place.LogSeq > stands || start.Place.LogSeq < stands-1 {
		t.Errorf("the slice goes on from message %d of %s, which counts as whole through %d, want %d of %s and %d",
			start.Place.LogSeq, start.Stores.Log.Now.Stream, start.Stores.Log.LossThrough, stands, log, last)
	}
	r.served(start, nil).begin()
	for _, session := range []string{plain, behind, moved, fresh} {
		send(session, "after the recovery")
		copied(session)
		if got := sourcesOf(r.copies(session)); !slices.Equal(got, want[session]) {
			t.Errorf("the mailbox of %s holds %v, want each of %v once", session, r.entriesOf(session), want[session])
		}
	}
}

func TestAStartDuringARecoveryKeepsTheValueThatAnotherDrew(t *testing.T) {
	r := newRig(t)
	r.mail(r.foreign(), "the only one")
	r.taken("first")
	for _, store := range []string{native.FanoutLossStoreMailboxes, native.FanoutLossStoreLog} {
		before, _ := r.loss(native.FanoutLossStoreLog)
		var drawn native.FanoutLoss
		recovery := sync.OnceFunc(func() {
			r.recovered(native.MailboxStream, r.lastOf(native.MailboxStream))
			if _, err := r.tookOver(r.slice+1, r.takeover("another")); err != nil {
				t.Error(err)
			}
			drawn, _ = r.loss(native.FanoutLossStoreLog)
		})
		late := r.takeover("late")
		late.Kept = keysRead{Kept: late.Kept, before: func(read string) {
			if read == store {
				recovery()
			}
		}}
		start, err := r.tookOver(r.slice, late)
		if kept, _ := r.loss(native.FanoutLossStoreLog); err != nil || drawn.Before != before.Value || kept != drawn || start.Stores.Log.Now.Loss != drawn.Value {
			t.Errorf("with the recovery right before the read of loss.%s: the other owner drew %+v behind %s, then the start left %+v and goes by %s (%v)",
				store, drawn, before.Value, kept, start.Stores.Log.Now.Loss, err)
		}
	}
}

func TestAStartThatWaitsAtANoteSeesTheNextRecovery(t *testing.T) {
	r := newRig(t)
	seq := r.mail(r.foreign(), "the only one")
	r.taken("first")
	old := r.place()
	r.recovered(native.MailboxStream, 0)
	r.taken("second")
	r.putPlace(old)
	r.otherSign(r.slice+1, native.FanoutSign{Store: r.logID, Seq: seq, StoredAt: millis(r.storedAt(bus.Stream, seq).UnixNano())})
	waits := make(chan struct{})
	d, ended := r.takeover("third"), make(chan error, 1)
	d.Waits = func(o Owing) {
		if o.Stopped == native.FanoutStopSignNote && waits != nil {
			close(waits)
			waits = nil
		}
	}
	waiting := waits
	go func() {
		_, err := r.tookOver(r.slice, d)
		ended <- err
	}()
	testwait.Receive(t, "the start to wait at the note", waiting)
	r.recovered(native.MailboxStream, 0)
	if err := testwait.Receive(t, "the start to end", ended); !errors.Is(err, ErrStoreChanged) {
		t.Errorf("the start ended with %v, want %v", err, ErrStoreChanged)
	}
}
