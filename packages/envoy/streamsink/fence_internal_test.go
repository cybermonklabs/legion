package streamsink

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
)

type batchesSink struct {
	batches []Batch
	// onApply, when set, runs inside the next Apply, before it returns nil.
	onApply func()
}

func (s *batchesSink) Apply(_ context.Context, b Batch) error {
	s.batches = append(s.batches, b)
	if hook := s.onApply; hook != nil {
		s.onApply = nil
		hook()
	}
	return nil
}

func (s *batchesSink) Uncovered(context.Context, Stream, Range) ([]Range, error) { return nil, nil }

// A batch fetched from the old stream whose stream and durable are made again under their names
// before the batch's incarnation is read would be labelled with the new incarnation, whose
// sequences the new stream reuses for other messages. consumeOnce refuses it and applies nothing.
func TestABatchWhoseStreamWasMadeAgainAfterItsFetchIsRefused(t *testing.T) {
	_, uri := testnats.Start(t)
	nc := testnats.Connect(t, uri)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	streamConfig := jetstream.StreamConfig{Name: "FENCE", Subjects: []string{"a.>"}, Storage: jetstream.FileStorage}
	if _, err := js.CreateStream(ctx, streamConfig); err != nil {
		t.Fatal(err)
	}
	c := Config{Stream: "FENCE", Durable: "sink", BatchSize: 8, BatchWait: 200 * time.Millisecond, AckWait: 2 * time.Second, ReconcileEvery: time.Hour, RetryWait: 100 * time.Millisecond}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumer, err := makeConsumer(ctx, js, c, log)
	if err != nil {
		t.Fatal(err)
	}
	sink := &batchesSink{}
	r := &reconciler{js: js, c: c, sink: sink, log: log}
	old, err := r.incarnation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := js.Publish(ctx, "a.old", []byte("old")); err != nil {
			t.Fatal(err)
		}
	}
	r.afterFetch = func() {
		r.afterFetch = nil
		if err := js.DeleteStream(ctx, "FENCE"); err != nil {
			t.Error(err)
		}
		if _, err := js.CreateStream(ctx, streamConfig); err != nil {
			t.Error(err)
		}
	}
	err = r.consumeOnce(ctx, consumer)
	if err == nil || !strings.Contains(err.Error(), "made again") {
		t.Fatalf("consumeOnce: %v, want the refusal of a batch whose stream was made again", err)
	}
	if len(sink.batches) != 0 {
		t.Fatalf("applied %d batches, the first labelled with the incarnation created %s (the old one was created %s), want none", len(sink.batches), sink.batches[0].Stream.Created, old.Created)
	}
}

// A batch whose stream and durable are made again under their names while the batch is applied,
// with a second reader fetching the new stream's message at the same sequence, is not
// acknowledged: an acknowledgement names the stream, the durable and a sequence, so the old
// message's would acknowledge the new one, which the sink never applied. Control, first: the same
// with the stream left alone is acknowledged.
func TestABatchWhoseStreamWasMadeAgainDuringItsApplyIsNotAcknowledged(t *testing.T) {
	_, uri := testnats.Start(t)
	nc := testnats.Connect(t, uri)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	streamConfig := jetstream.StreamConfig{Name: "ACKFENCE", Subjects: []string{"a.>"}, Storage: jetstream.FileStorage}
	c := Config{Stream: "ACKFENCE", Durable: "sink", BatchSize: 8, BatchWait: 200 * time.Millisecond, AckWait: 30 * time.Second, ReconcileEvery: time.Hour, RetryWait: 100 * time.Millisecond}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	floor := func() (uint64, int) {
		t.Helper()
		durable, err := js.Consumer(ctx, c.Stream, c.Durable)
		if err != nil {
			t.Fatal(err)
		}
		info, err := durable.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream, info.NumAckPending
	}
	for _, remake := range []bool{false, true} {
		if err := js.DeleteStream(ctx, c.Stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatal(err)
		}
		if _, err := js.CreateStream(ctx, streamConfig); err != nil {
			t.Fatal(err)
		}
		sink := &batchesSink{}
		consumer, err := makeConsumer(ctx, js, c, log)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(ctx, "a.old", []byte("old")); err != nil {
			t.Fatal(err)
		}
		if remake {
			sink.onApply = func() {
				if err := js.DeleteStream(ctx, c.Stream); err != nil {
					t.Error(err)
				}
				if _, err := js.CreateStream(ctx, streamConfig); err != nil {
					t.Error(err)
				}
				replacement, err := js.CreateOrUpdateConsumer(ctx, c.Stream, c.ConsumerConfig())
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := js.Publish(ctx, "a.new", []byte("new")); err != nil {
					t.Error(err)
				}
				batch, err := replacement.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
				if err != nil {
					t.Error(err)
					return
				}
				for range batch.Messages() {
				}
			}
		}
		r := &reconciler{js: js, c: c, sink: sink, log: log}
		err = r.consumeOnce(ctx, consumer)
		// consumeOnce sends its acknowledgements without waiting for the server's answer, so the
		// floor is read after the server has had time to take any it was sent.
		acked, pending := floor()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && acked == 0; {
			time.Sleep(20 * time.Millisecond)
			acked, pending = floor()
		}
		switch {
		case !remake && (err != nil || acked != 1):
			t.Fatalf("control: with the stream left alone consumeOnce returned %v and the floor is %d, want nil and 1", err, acked)
		case remake && (err == nil || !strings.Contains(err.Error(), "made again") || acked != 0 || pending != 1):
			t.Fatalf("consumeOnce returned %v; the new durable's floor is %d with %d awaiting acknowledgement, want the refusal, 0 and 1", err, acked, pending)
		}
	}
}
