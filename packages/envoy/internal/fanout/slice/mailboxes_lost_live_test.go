//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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
		at := look.StartOf(r.place()).Seq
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

func TestASliceThatWasBehindMakesTheLostCopiesOfOlderMessagesAgain(t *testing.T) {
	const margin = 500 * time.Millisecond
	r := newRig(t)
	r.servedOnce(1)
	session := r.name(0)
	var want []uint64
	for _, c := range r.copies(session) {
		want = append(want, c.header.LogSeq)
	}
	for _, text := range []string{"one", "two", "three", "four"} {
		want = append(want, r.mail(session, text))
	}
	other := r.mail(r.foreign(), "of a slice that is up to date")
	r.namedAs(r.foreign(), other, r.storedAt(bus.Stream, other))
	testwait.Pause(margin + 100*time.Millisecond)

	r.capMailboxes(int64(r.lastOf(native.MailboxStream)) + 1)
	behind := r.served(r.take("behind"), nil)
	behind.begin()
	r.untilCopied(session, want[1])
	testwait.Pause(margin + 100*time.Millisecond)
	r.capMailboxes(-1)
	r.untilCopied(session, want[4])
	r.passed(other)
	behind.stop()
	r.goesOnWithoutTheCopiesAfter(session, r.copies(session)[2].seq, margin, want)
}

func TestASliceThatWasUpToDateMakesTheCopiesLostWithinTheMarginAgain(t *testing.T) {
	const margin = 2 * time.Second
	r := newRig(t)
	r.servedOnce(1)
	session := r.name(0)
	want := sourcesOf(r.copies(session))
	testwait.Pause(margin + 100*time.Millisecond)

	run := r.served(r.take("up to date"), nil)
	run.begin()
	for _, text := range []string{"one", "two", "three"} {
		want = append(want, r.mail(session, text))
		r.untilCopied(session, want[len(want)-1])
	}
	run.stop()
	r.goesOnWithoutTheCopiesAfter(session, r.copies(session)[1].seq, margin, want)
}

// goesOnWithoutTheCopiesAfter takes session's copies after stands away, recovers the mailboxes there and requires that
// the next owner brings back each message of want once.
func (r *rig) goesOnWithoutTheCopiesAfter(session string, stands uint64, margin time.Duration, want []uint64) {
	r.t.Helper()
	for _, c := range r.copies(session) {
		if c.seq > stands {
			r.drop(native.MailboxStream, c.seq)
		}
	}
	r.recovered(native.MailboxStream, stands)

	start, err := Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond, LossMargin: margin}, r.takeover("after the recovery"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.goOnUnder(start)
	r.served(start, nil).begin()
	want = append(want, r.mail(session, "after the recovery"))
	r.untilCopied(session, want[len(want)-1])
	if got := sourcesOf(r.copies(session)); !slices.Equal(got, want) {
		r.t.Errorf("the mailbox holds copies of %v, want %v: each that the recovery lost again, also of a message from long before it", got, want)
	}
}

func TestOnlyASliceThatWasBehindGoesBackToItsOwnCopy(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	old, earlier := now.Add(-time.Hour), strings.Replace(r.logID, r.stores.Log.Now.Loss, strings.Repeat("e", 32), 1)
	stores := r.stores
	stores.Log.LossBefore, stores.Log.LossThrough = strings.Repeat("e", 32), 60
	for _, tc := range []struct {
		what   string
		copies func()
		want   uint64
	}{
		{"another slice's copies alone", func() { r.namedAs(r.foreign(), 90, old) }, math.MaxUint64},
		{"a copy of an old message under a log that nothing names any more", func() {
			r.storedAs(r.name(0), native.CopyHeader{
				MailboxID: r.mailboxID, LogSeq: 20, LogID: look.Identity{Stream: "before", Loss: "before"}.String(), ListSeq: 1, MessageID: messageID,
				Kind: native.SessionMailCopyKindMessage, LogTime: old.UnixNano(), Change: 1,
			})
		}, 0},
		{"copies of old messages", func() { r.namedAs(r.name(0), 50, old); r.namedAs(r.name(1), 40, old) }, 49},
		{"such copies below one of another slice", func() { r.namedAs(r.foreign(), 95, now) }, 49},
		{"an old message too large to copy, under the log's earlier identity", func() {
			r.storedAs(r.name(0), native.CopyHeader{
				MailboxID: r.mailboxID, LogSeq: 70, LogID: earlier, ListSeq: 1, MessageID: messageID, Kind: native.SessionMailCopyKindTooLarge, LogTime: old.UnixNano(), Change: 1,
			})
		}, 60},
		{"these below more gaps in a row than the copies that are looked at", func() {
			for range wholeCopies {
				r.storedGap(r.name(0), 0, native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: 60, Since: 1})
			}
		}, 60},
		{"a copy of a new message, and then one of a session that alone was behind", func() {
			r.namedAs(r.name(0), 80, now)
			r.namedAs(r.name(1), 45, old)
		}, math.MaxUint64},
	} {
		tc.copies()
		if behind, err := r.goesBackTo(stores, r.takeover("reads")); err != nil || behind != tc.want {
			t.Errorf("%s: the slice goes back to %d, want %d (%v)", tc.what, behind, tc.want, err)
		}
	}
}

func (r *rig) goesBackTo(stores Stores, d Takeover) (uint64, error) {
	r.t.Helper()
	mailboxes := &lossOf{leader: look.NewStreamLeader(r.js, native.MailboxStream)}
	if err := mailboxes.readInfo(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	stores.Mailboxes.LossThrough = mailboxes.info.Last
	return (&losses{cfg: Config{Slice: r.slice, LossMargin: look.LossMargin}, d: d, mailboxes: mailboxes}).behindAt(r.ctx, stores)
}

func TestACopyThatTheLeaderGivesOutOnlyLaterStillSaysThatTheSliceWasBehind(t *testing.T) {
	r := newRig(t)
	r.namedAs(r.name(0), 50, time.Now().Add(-time.Hour))
	stores := r.stores
	stores.Log.LossThrough = 60
	d := r.takeover("reads")
	var refused atomic.Int64
	d.Mailboxes = r.intercepted("later", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+native.MailboxStream || refused.Add(1) > 3 {
			return false
		}
		_ = req.Respond([]byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`))
		return true
	})
	if behind, err := r.goesBackTo(stores, d); err != nil || behind != 49 || refused.Load() < 3 {
		t.Errorf("the slice goes back to %d after %d reads of its copy, want 49 and a read after the third (%v)", behind, refused.Load(), err)
	}
}

func TestAStartDuringARecoveryKeepsTheValueThatAnotherDrew(t *testing.T) {
	r := newRig(t)
	r.rowsReader(r.slice + 1)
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

type taking struct {
	started chan Start
	waits   chan struct{}
	ended   chan error
}

func (r *rig) takes(process string) taking {
	r.t.Helper()
	t, d := taking{make(chan Start, 1), make(chan struct{}), make(chan error, 1)}, r.takeover(process)
	waits := sync.OnceFunc(func() { close(t.waits) })
	d.Waits = func(o Owing) {
		if o.Stopped == native.FanoutStopSignNote {
			waits()
		}
	}
	go func() {
		start, err := r.tookOver(r.slice, d)
		if err != nil {
			t.ended <- err
			return
		}
		t.started <- start
	}()
	return t
}

func TestASliceEndsWhereAStoreGetsAnotherIdentity(t *testing.T) {
	r := newRig(t)
	for n, tc := range []struct {
		what, stream string
		runs, noted  bool
	}{
		{"a start at a note, and then a new log", bus.Stream, false, true},
		{"a start at a note, and then new mailboxes", native.MailboxStream, false, true},
		{"a slice at a note, and then a new log", bus.Stream, true, true},
		{"a slice at a note, and then new mailboxes", native.MailboxStream, true, true},
		{"a slice without a note, and then new mailboxes", native.MailboxStream, true, false},
	} {
		start := testwait.Receive(t, tc.what+": the slice to start", r.takes("before "+tc.what).started)
		r.goOnUnder(start)
		run := r.served(start, nil)
		run.begin()
		r.passed(r.mail(r.foreign(), tc.what))
		ended := run.ended
		if !tc.runs {
			run.stop()
		}
		if tc.noted {
			place := r.place()
			r.otherSign((r.slice+1+n)%native.FanoutSlices, native.FanoutSign{Store: r.logID, Seq: place.LogSeq, StoredAt: millis(place.LogAt)})
		}
		if !tc.runs {
			waiting := r.takes("waits, " + tc.what)
			testwait.Receive(t, tc.what+": the start to wait", waiting.waits)
			ended = waiting.ended
		} else if tc.noted {
			r.stoppedFor(native.FanoutStopSignNote)
		}
		r.recovered(tc.stream, r.lastOf(tc.stream))
		if err := testwait.Receive(t, tc.what+": the slice to end", ended); !errors.Is(err, ErrStoreChanged) {
			t.Fatalf("%s: the slice ended with %v, want %v", tc.what, err, ErrStoreChanged)
		}
		if tc.noted && tc.stream == native.MailboxStream {
			next := r.takes("next, " + tc.what)
			testwait.Receive(t, tc.what+": the next start to wait for the log", next.waits)
			r.recovered(bus.Stream, r.lastOf(bus.Stream))
			testwait.Receive(t, tc.what+": the next start to go on", next.started)
		}
	}
}
