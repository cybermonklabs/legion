//go:build natslive

package router_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A routed owner's rebuild read that returns no message decides nothing, and the owner's
// activation reads again a retry interval later rather than ending. Replica A's owner of partition
// 1 copies m1 and checkpoints it, ENVOY_MAILBOXES is snapshotted, A copies m2, checkpoints it and
// drains, and the stream is restored from the snapshot, which lacks m2's copy. B's activation of
// partition 1 rebuilds from m1 on: while the proxy answers each of its reads of
// ENVOY_NOTIFICATIONS by ">" no message, which the leader's index contradicts
// (bus.ErrUnreadableSubject), the activation goes on, reading once each retry interval; once the
// reads are answered, B activates and the mailbox holds m1's copy and m2's rebuilt copy. It keeps
// its stores on disk: its claim rests on a snapshot and restore.
func TestARoutedRebuildReadThatReturnsNoMessageIsReadAgainEachRetryInterval(t *testing.T) {
	w := startWorld(t, 2, snapshotWorld)
	sid := w.sessionIn(t, "ses_rebuild", 1)
	a := w.mailboxRouter(t, 0, "replica-a", 0, nil)
	a.copyThrough(t, w.register(t, sid, ctxN(1), alpha))
	m1 := w.directMail(t, sid)
	a.copyThrough(t, m1)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	m2 := w.directMail(t, sid)
	a.copyThrough(t, m2)
	a.drain(t)
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "routed-rebuild-wait-restored")

	conn, proxy := w.rig.ConnectFanout(t, 1, reconnecting()...)
	cfg := w.config("replica-b")
	cfg.CheckpointEvery, cfg.FenceRefreshEvery = time.Second, time.Hour
	reads := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), `"next_by_subj":"\u003e"`, testnats.UntilReleased)
	activated := make(chan error, 1)
	var b *router.Owner
	go func() {
		var err error
		b, err = router.ActivateOwner(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 1)
		activated <- err
	}()
	ended := func() bool { return len(activated) > 0 }
	if !fanouttest.AwaitNextRereads(t, "B's rebuild reads", reads, cfg.RetryEvery, ended) {
		t.Fatalf("B's activation ended with %v while its rebuild's reads returned no message", <-activated)
	}
	reads.Release()
	if err := testwait.Receive(t, "B's activation", activated); err != nil {
		t.Fatalf("B's activation once its rebuild's reads are answered: %v", err)
	}
	run := start(t, "B's mailbox owner", conn, b.Drain, b.Run)
	t.Cleanup(func() {
		b.Close()
		run.crash(t)
	})
	w.awaitCopies(t, "after B's rebuild", sid, ctxN(1), m1, m2)
}
