//go:build natslive

package store_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestATermMarkerRejectsAnOlderMailboxTip(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	proxy.SetLatency(90 * time.Millisecond)
	cw := writerOf(t, a, 0)
	s1 := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, cw, s1.Seq-1)
	write := copyTo(s1, sid(0), ctxN(1))
	storeOne(t, cw, write, s1)
	read := fanouttest.LastRead(write.Mailbox)
	recorded := proxy.RecordAnswers(fanouttest.MessageGet(native.MailboxStream), read)
	if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), native.MailboxStream, write.Mailbox); err != nil {
		t.Fatal(err)
	}
	s2 := w.storedSource(t, w.source(t, 0))
	last := storeOne(t, cw, copyTo(s2, sid(0), ctxN(1)), s2)
	b, _, bProxy := w.acquire(t, 1, config(0, holderB))
	bProxy.SetLatency(90 * time.Millisecond)
	stale := bProxy.StaleAnswers(fanouttest.MessageGet(native.MailboxStream), read, 1, recorded.Answers()[0])
	bw := writerOf(t, b, 0)
	s3 := w.storedSource(t, w.source(t, 0))
	storeOne(t, bw, copyTo(s3, sid(0), ctxN(1)), s3)
	fanouttest.RequireReplaced(t, "B's older mailbox tip", stale)
	messages, _ := requirePredecessorChain(t, w, write.Mailbox)
	requireTermMarker(t, messages[len(messages)-2], write.Mailbox, last)
}
