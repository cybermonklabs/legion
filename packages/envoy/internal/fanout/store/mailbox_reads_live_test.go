//go:build natslive

package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The first data copy of a mailbox subject above a handled position, read at ENVOY_MAILBOXES'
// leader up to the stream's last sequence as one read of it answers it, passes over every marker:
// on a subject holding the copy writer's term marker, a registration marker and a rebuild marker,
// then a copy, the read answers the copy with its stored time; with markers alone up to the tail it
// answers none waiting, and also where a copy is stored after it read the tail; from the copy's own
// sequence it answers the next copy.
func TestFirstWaitingCopyPassesOverMarkers(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	conn, _, proxy := w.fanout(t, 1)
	client := &bus.Client{Conn: conn}
	session := sid(0)
	first := w.storedSource(t, w.source(t, 0))
	read := func(t *testing.T, mailbox string, after uint64) protocol.OldestWaiting {
		t.Helper()
		got, err := store.FirstWaitingCopy(testnats.Context(t), client, mailbox, after)
		if err != nil {
			t.Fatalf("FirstWaitingCopy(%s, %d): %v", mailbox, after, err)
		}
		return got
	}
	markers := func(t *testing.T, ctx string) string {
		t.Helper()
		mailbox := mailboxOf(t, session, ctx)
		for _, m := range []store.Marker{
			{Kind: native.MarkerRegistration, Mailbox: mailbox, Registration: first.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
			{Kind: native.MarkerRebuildComplete, Mailbox: mailbox, RecoveryID: "restore-first-waiting"},
		} {
			if _, err := cw.StoreMarker(testnats.Context(t), m); err != nil {
				t.Fatalf("store the %s marker in %s: %v", m.Kind, mailbox, err)
			}
		}
		return mailbox
	}
	storedCopy := func(t *testing.T, ctx string) protocol.WaitingCopy {
		t.Helper()
		src := w.storedSource(t, w.source(t, 0))
		seq := storeOne(t, cw, copyTo(src, session, ctx), src)
		msg := w.messageAt(t, native.MailboxStream, seq)
		if msg == nil {
			t.Fatalf("%s holds no copy at %d", native.MailboxStream, seq)
		}
		return protocol.WaitingCopy{Seq: seq, StoredAt: msg.Time}
	}

	mailbox := markers(t, ctxN(1))
	if got := read(t, mailbox, 0); got != (protocol.NoneWaiting{}) {
		t.Errorf("with markers alone up to the tail the read answers %#v, want NoneWaiting", got)
	}
	copied := storedCopy(t, ctxN(1))
	if got := read(t, mailbox, 0); got != copied {
		t.Errorf("past three markers the read answers %#v, want the copy %#v", got, copied)
	}
	next := storedCopy(t, ctxN(1))
	if got := read(t, mailbox, copied.Seq); got != next {
		t.Errorf("after the copy's own sequence the read answers %#v, want the next copy %#v", got, next)
	}

	late := markers(t, ctxN(2))
	held := proxy.Withhold("$JS.API.STREAM.MSG.GET."+native.MailboxStream, "")
	answered := make(chan protocol.OldestWaiting, 1)
	go func() {
		got, err := store.FirstWaitingCopy(testnats.Context(t), client, late, 0)
		if err != nil {
			t.Errorf("FirstWaitingCopy(%s, 0) with a copy stored after its tail read: %v", late, err)
		}
		answered <- got
	}()
	testwait.Receive(t, "the read's first walk step, held after its tail read", held.Held())
	storedCopy(t, ctxN(2))
	held.Release()
	if got := testwait.Receive(t, "the read of a mailbox whose copy came after its tail", answered); got != (protocol.NoneWaiting{}) {
		t.Errorf("with a copy stored after the tail was read the read answers %#v, want NoneWaiting", got)
	}
}
