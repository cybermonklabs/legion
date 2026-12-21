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

func TestOldAAndUnloadableCurrentBPlusWNeverAuthenticateEachOther(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	key := fanouttest.StateSubject("context.0.s.c")
	old, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: key, Data: []byte("A")}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: key, Data: []byte("B")}, "", old); err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	header := []byte(fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: %d\r\nNats-Time-Stamp: %s\r\n\r\n", fanouttest.StateStream, key, old, time.Now().UTC().Format(time.RFC3339Nano)))
	for _, row := range []struct {
		name    string
		answers []testnats.Answer
	}{
		{"old A with EOB echo but no W", []testnats.Answer{{Header: header, Data: []byte("A")}, {Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", witness))}}},
		{"current B unloadable after partial data", []testnats.Answer{{Header: header, Data: []byte("A")}, {Header: []byte("NATS/1.0 404 Message Not Found\r\n\r\n")}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			bad := proxy.StaleStreamAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, key, 1, row.answers)
			values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
			if !errors.Is(err, store.ErrUndecided) || values != nil {
				t.Fatalf("mixed result = %+v, %v; want rejection", values, err)
			}
			testnatsContext := bad.Replaced()
			select {
			case <-testnatsContext:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
	values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
	if err != nil || string(values["context.0.s.c"]) != "B" {
		t.Fatalf("healthy retry = %+v, %v; want B", values, err)
	}
}
