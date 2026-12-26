//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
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
// a follower behind W answers: the first chunk's W proves nothing about it. The follower answers
// the checkpoint's key with no message, a short end of batch, or with the checkpoint it held
// before W. Either decides nothing, and the read logs a warning and no Error (requireReadAgain).
func TestOneChunkCannotBorrowAnotherChunksWitness(t *testing.T) {
	for _, row := range []struct {
		name            string
		olderCheckpoint bool
	}{
		{"the checkpoint's key unanswered", false},
		{"the checkpoint before W", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			a, js, proxy := w.acquire(t, 0, config(0, holderA))
			ctx := testnats.Context(t)
			client := &bus.Client{Conn: js.Conn()}
			answer := func(subject string, seq uint64, data []byte) testnats.Answer {
				return testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: %d\r\nNats-Time-Stamp: %s\r\n\r\n", fanouttest.StateStream, subject, seq, time.Now().UTC().Format(time.RFC3339Nano))), Data: data}
			}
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
					stale = append(stale, answer(subject, older, []byte("A")))
				}
				if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: subject, Data: []byte("B")}, "", last); err != nil {
					t.Fatal(err)
				}
			}
			checkpointKey := fanouttest.StateSubject(listenerwire.CheckpointKey(0))
			before := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, checkpointKey)
			_, witness, err := a.WitnessCheckpoint(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if row.olderCheckpoint {
				stale = append(stale, answer(checkpointKey, before.Sequence, before.Data))
			}
			stale = append(stale, testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", witness))})
			behind := proxy.StaleStreamAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, fanouttest.StateSubject("context.0.session.1029"), 1, stale)
			var logs logtest.Recorder
			if values, err := store.ReadState(ctx, client, slog.New(&logs), witness, "context.0."); !errors.Is(err, store.ErrUndecided) || values != nil {
				t.Fatalf("a chunk with no W of its own = %d values, %v; want none and undecided", len(values), err)
			}
			select {
			case <-behind.Replaced():
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			requireReadAgain(t, &logs)
			values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
			if err != nil || len(values) != 1030 || string(values["context.0.session.1029"]) != "B" {
				t.Fatalf("healthy relist = %d values with %q, %v; want 1030 current values", len(values), values["context.0.session.1029"], err)
			}
		})
	}
}

// requireReadAgain fails t unless logs hold a warning that a witnessed state chunk's answer
// decides nothing, the answer of a replica short of the witness, and no Error.
func requireReadAgain(t *testing.T, logs *logtest.Recorder) {
	t.Helper()
	warned := false
	for _, record := range logs.Records() {
		switch {
		case record.Level == slog.LevelError:
			t.Fatalf("the read logged an Error, %q, over a chunk a replica short of the witness answered", record.Message)
		case record.Level == slog.LevelWarn && strings.HasPrefix(record.Message, "a witnessed state chunk's answer decides nothing"):
			warned = true
		}
	}
	if !warned {
		t.Fatal("the read logged no warning that a witnessed state chunk's answer decides nothing")
	}
}
