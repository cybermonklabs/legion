//go:build natslive

package store_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAQuickAcknowledgementNamesItsArrivalTimeNotItsPublishTime(t *testing.T) {
	w := startWorld(t)
	now := clocktest.New(time.Now().Add(time.Second).Truncate(time.Millisecond).Add(time.Nanosecond))
	cfg := config(0, holderA)
	cfg.Clock = clocktest.WithNow(clock.Real(), now.Now)
	a, _, proxy := w.acquire(t, 0, cfg)
	proxy.SetLatency(90 * time.Millisecond)
	cw := writerOf(t, a, 0)
	s1 := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, s1.Seq-1)
	write := copyTo(s1, sid(0), ctxN(1))
	storeOne(t, cw, write, s1)
	s2 := w.storedSource(t, w.source(t, 0))
	last := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, write.Mailbox)
	held := proxy.WithholdPublishAck(native.MailboxStream, last.Sequence+1)
	defer held.Release()
	done := make(chan error, 1)
	go func() {
		_, err := cw.Store(testnats.Context(t), copyTo(s2, sid(0), ctxN(1)), s2)
		done <- err
	}()
	testwait.Receive(t, "the second copy's acknowledgement", held.Held())
	now.Advance(45 * time.Millisecond)
	arrival := now.Now().UnixMilli() + 1
	held.Release()
	if err := testwait.Receive(t, "the acknowledged copy", done); err != nil {
		t.Fatal(err)
	}
	s3 := w.storedSource(t, w.source(t, 0))
	seq := storeOne(t, cw, copyTo(s3, sid(0), ctxN(1)), s3)
	msg := w.messageAt(t, native.MailboxStream, seq)
	pred, ok := native.ParseMailboxPredecessor(msg.Header[native.HeaderMailboxPredecessor][0])
	if !ok || pred.Seq != last.Sequence+1 || pred.UnixMs != arrival {
		t.Fatalf("the next copy names %+v, want sequence %d and rounded-up acknowledgement arrival %d", pred, last.Sequence+1, arrival)
	}
}
