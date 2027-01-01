//go:build natslive

package logread

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sharedReadLimit is the reader's wait for each answer here. The steps between the read's publish and
// the client's parse of the earlier refusal are local, so the wait only has to outlast them.
const sharedReadLimit = 2 * time.Second

// TestLiveAnotherSendsRefusalDoesNotEndAPermittedRead gives a reader's connection, which other
// senders share, the server's refusal of an earlier read of the log by another sender, and lets the
// client parse it only after the reader's own read of the log went out. The grant permits that read,
// and the network loses it, so it goes unanswered. The refusal is not the read's own, so it ends
// nothing: the read asks again on a connection of its own and gets message 1. It catches a reader
// that takes any refusal of its subject that came in while its read waited, and so ends the whole
// reading on a missing right that the reader holds.
func TestLiveAnotherSendsRefusalDoesNotEndAPermittedRead(t *testing.T) {
	const subject = "$JS.API.STREAM.MSG.GET.LOG"
	seed, user := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, user, ">")
	setup, err := nats.Connect(grant.URL, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	rig := rigOn(t, setup)
	rig.publish(t, 1)
	proxy := testnats.StartProxy(t, grant.URL)
	conn, err := nats.Connect(proxy.URL(), testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(sharedReadLimit))
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, liveRig{js: js, conn: conn, stream: rig.stream}, 1)

	grant.Grant(t, "_INBOX.>")
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	if err := conn.Publish(subject, []byte(`{"seq":2}`)); err != nil {
		t.Fatalf("publish the other sender's read: %v", err)
	}
	testwait.Until(t, "the server to refuse the other sender's read", func() (string, bool) {
		log := grant.Log()
		return log, strings.Contains(log, "Publish Violation") && strings.Contains(log, subject)
	})
	grant.Grant(t, ">")
	if conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the connection of the read and the test proves nothing")
	}

	held := proxy.Withhold(subject, `{"seq":1}`)
	type answer struct {
		seq uint64
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		m, err := r.Get(testwait.Context(t), 1)
		answered <- answer{seq: m.Seq, err: err}
	}()
	testwait.Receive(t, "the proxy to hold the reader's read", held.Held())
	proxy.Restore()
	testwait.Until(t, "the client to parse the server's refusal of the other sender's read", func() (error, bool) {
		last := conn.LastError()
		if last == nil {
			return nil, false
		}
		refused, ok := bus.RefusedPublishSubject(last)
		return last, ok && refused == subject
	})
	held.Drop()
	got := testwait.Receive(t, "the reader's read", answered)
	if errors.Is(got.err, nats.ErrPermissionViolation) {
		t.Fatalf("the permitted read ended with %v: the other sender's refusal, which is not its own", got.err)
	}
	if got.err != nil || got.seq != 1 {
		t.Fatalf("the permitted read answered message %d, %v, want message 1 from its second send", got.seq, got.err)
	}
}
