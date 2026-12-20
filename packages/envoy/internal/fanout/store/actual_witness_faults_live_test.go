//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnEndOfBatchEchoWithoutWProvesNoState(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	key := fanouttest.StateSubject("context.0.s.c")
	if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: key, Data: []byte("current")}, "", 0); err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A direct-serving follower can echo W even though its local store lacks W.
	lie := testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", witness))}
	bad := proxy.StaleAnswers("$JS.API.DIRECT.GET."+fanouttest.StateStream, key, 1, lie)
	if values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0."); !errors.Is(err, store.ErrUndecided) || values != nil {
		t.Fatalf("EOB echo = %+v, %v; want no state", values, err)
	}
	fanouttest.RequireReplaced(t, "a stale follower's EOB echo", bad)
	values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
	if err != nil || string(values["context.0.s.c"]) != "current" {
		t.Fatalf("healthy retry = %+v, %v", values, err)
	}
}

func TestAnExpiredNonceMarkerRejectsThenRelistsTheSnapshot(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(fanouttest.StateStream).KeyValue(ctx, "envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	key := store.NonceKey(0, "expired")
	if err := bucket.Purge(ctx, key, jetstream.PurgeTTL(time.Second)); err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, fanouttest.StateSubject(key))
	done := make(chan error, 1)
	go func() {
		_, err := store.ReadState(ctx, &bus.Client{Conn: js.Conn()}, slog.Default(), witness, "nonce.0.")
		done <- err
	}()
	testwait.Receive(t, "a chunk whose listing includes a purge marker", held.Held())
	testwait.Until(t, "the marker to expire before its chunk", func() (uint64, bool) {
		status, err := w.ops.Leader(fanouttest.StateStream).StreamStatus(ctx, fanouttest.StateStream, fanouttest.StateSubject(key))
		return status.Subjects[fanouttest.StateSubject(key)], err == nil && len(status.Subjects) == 0
	})
	held.Release()
	if err := testwait.Receive(t, "the incomplete chunk", done); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("expired marker = %v", err)
	}
	values, err := store.ReadState(ctx, &bus.Client{Conn: js.Conn()}, slog.Default(), witness, "nonce.0.")
	if err != nil || len(values) != 0 {
		t.Fatalf("healthy relist = %+v, %v", values, err)
	}
}

func TestRawStateReadAndFenceInstallsOverlapAndJoin(t *testing.T) {
	w := startWorld(t)
	w.acquire(t, 0, config(0, holderA))
	b, _, proxy := w.contender(t, 1, config(0, holderB))
	defer b.Close()
	held := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, `"multi_last"`)
	takeKey(t, b)
	testwait.Receive(t, "raw state chunk after owner CAS", held.Held())
	installBoth(t, b)
	done := make(chan error, 1)
	go func() { _, err := b.Activate(testnats.Context(t)); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("activation passed unfinished state: %v", err)
	default:
	}
	held.Release()
	if err := testwait.Receive(t, "activation after both branches joined", done); err != nil {
		t.Fatal(err)
	}
}
