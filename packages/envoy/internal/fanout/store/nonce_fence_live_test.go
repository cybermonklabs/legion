//go:build natslive

package store_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFormerOwnersNonceCreateCommitsNothingAfterOwnerCAS(t *testing.T) {
	w := startWorld(t)
	a, _, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, 0))
	write := copyTo(src, sid(0), ctxN(1))
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	id := copyIDOf(t, digest, write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+id)
	held := proxy.Withhold(fanouttest.StateSubject(store.NonceKey(0, id)), "Nats-Batch-Commit")
	done := make(chan error, 1)
	go func() { _, err := cw.Store(testnats.Context(t), write, src); done <- err }()
	testwait.Receive(t, "A's nonce commit after its first batch message", held.Held())
	b, _, _ := w.contender(t, 1, config(0, holderB))
	defer b.Close()
	takeKey(t, b)
	held.Release()
	if err := testwait.Receive(t, "the stale nonce creation", done); err == nil {
		t.Fatal("former owner created a nonce")
	}
	if msg, err := w.ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(store.NonceKey(0, id))); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("stale nonce batch left %+v, %v; want no partial effects", msg, err)
	}
}
