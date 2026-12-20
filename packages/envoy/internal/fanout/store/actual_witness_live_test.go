//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestEveryStateChunkRequiresItsActualCheckpoint(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	for i := range 1030 {
		key := fmt.Sprintf("context.0.session.%04d", i)
		if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: fanouttest.StateSubject(key), Data: []byte("current")}, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	direct := "$JS.API.DIRECT.GET." + fanouttest.StateStream
	bad := proxy.NoMessageAnswers(t, direct, `"multi_last"`, 1)
	if values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0."); !errors.Is(err, store.ErrUndecided) || values != nil {
		t.Fatalf("partial read = %v, %v; want no values and undecided", values, err)
	}
	fanouttest.RequireReplaced(t, "one exact-subject chunk", bad)
	values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
	if err != nil || len(values) != 1030 {
		t.Fatalf("healthy relist = %d values, %v; want 1030", len(values), err)
	}
}

// The second chunk answers its keys' older values with a successful terminator but without W, as
// a follower behind W answers: the first chunk's W proves nothing about it.
func TestOneChunkCannotBorrowAnotherChunksWitness(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	var stale []testnats.Answer
	for i := range 1030 {
		subject := fanouttest.StateSubject(fmt.Sprintf("context.0.session.%04d", i))
		var last uint64
		if i >= 1023 {
			older, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: subject, Data: []byte("A")}, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			last = older
			stale = append(stale, testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: %d\r\nNats-Time-Stamp: %s\r\n\r\n", fanouttest.StateStream, subject, older, time.Now().UTC().Format(time.RFC3339Nano))), Data: []byte("A")})
		}
		if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: subject, Data: []byte("B")}, "", last); err != nil {
			t.Fatal(err)
		}
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale = append(stale, testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", witness))})
	behind := proxy.StaleStreamAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, fanouttest.StateSubject("context.0.session.1029"), 1, stale)
	if values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0."); !errors.Is(err, store.ErrUndecided) || values != nil {
		t.Fatalf("a chunk with no W of its own = %d values, %v; want none and undecided", len(values), err)
	}
	select {
	case <-behind.Replaced():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
	if err != nil || len(values) != 1030 || string(values["context.0.session.1029"]) != "B" {
		t.Fatalf("healthy relist = %d values with %q, %v; want 1030 current values", len(values), values["context.0.session.1029"], err)
	}
}
