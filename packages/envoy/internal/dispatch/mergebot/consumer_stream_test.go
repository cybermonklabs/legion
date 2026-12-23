package mergebot_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Two readers of the durable, as Dispatch's two replicas are. The stream is created again; reader B
// binds again, which creates the durable on the new stream. Reader A, still bound with the old
// stream's identity, is then served the new stream's first event by the durable of the same name: it
// sends it back, and B applies it once. Regression test from Review11351Deep's probe.
func TestRunnerConsumerChecksEachMessagesStream(t *testing.T) {
	r := newRunnerConsumerRig(t)
	a := r.consumer(t, "acme/widgets")
	if err := a.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		r.publish(t, "started", fmt.Sprintf("run-old-%d", i))
		if err := a.ReadOne(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	oldStream := streamIdentity(t, r.js)
	bustest.RemoveStream(t, r.js)
	bustest.ProvisionStream(t, []string{r.url}, testnatsstream.Settings{})
	b := r.consumer(t, "acme/widgets")
	if err := b.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	newStream := streamIdentity(t, r.js)
	if ack := r.publish(t, "started", "run-new"); ack.Sequence != 1 {
		t.Fatalf("run-new is at sequence %d of the stream created again, want 1", ack.Sequence)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	readErr := a.ReadOne(ctx)
	cancel()
	if writes, _ := r.counts(t); readErr == nil || writes != 3 {
		t.Fatalf("reader A, bound to stream %s, read run-new of stream %s: %v, writes %d; want it sent back and 3 writes", oldStream, newStream, readErr, writes)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := b.ReadOne(ctx); err != nil {
		t.Fatalf("reader B, bound to the new stream, read run-new: %v", err)
	}
	if writes, identities := r.counts(t); writes != 4 || identities != 4 {
		t.Fatalf("run-new: writes %d, identity rows %d, want 4 each", writes, identities)
	}
	if sequence, stream := r.position(t); sequence != 1 || stream != newStream {
		t.Fatalf("the position is %d in %q, want 1 in %q", sequence, stream, newStream)
	}
}

// The stored position counts in one stream. A stream created again numbers its messages from 1,
// below the position; its first event is still applied once, and the position then names the new
// stream at that event's sequence.
func TestRunnerConsumerAppliesAStreamCreatedAgainFromItsStart(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Messages outside the durable's filters raise the stream's sequence, so run-a's event is the 21st.
	for i := range 20 {
		if _, err := r.js.Publish("notifications.legion.infra.filler", []byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if ack := r.publish(t, "started", "run-a"); ack.Sequence != 21 {
		t.Fatalf("run-a's event is at sequence %d, want 21", ack.Sequence)
	}
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := streamIdentity(t, r.js)
	if sequence, stream := r.position(t); sequence != 21 || stream != first {
		t.Fatalf("the position is %d in %q, want 21 in %q", sequence, stream, first)
	}

	bustest.RemoveStream(t, r.js)
	bustest.ProvisionStream(t, []string{r.url}, testnatsstream.Settings{})
	second := streamIdentity(t, r.js)
	if second == first {
		t.Fatalf("the stream created again kept the identity %q", first)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatalf("bind the durable on the stream created again: %v", err)
	}
	if ack := r.publish(t, "started", "run-b"); ack.Sequence != 1 {
		t.Fatalf("run-b's event is at sequence %d of the stream created again, want 1", ack.Sequence)
	}
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("run-b's event at sequence 1 of the stream created again: handler writes %d, identity rows %d, want 2 each", writes, identities)
	}
	if sequence, stream := r.position(t); sequence != 1 || stream != second {
		t.Fatalf("the position is %d in %q, want 1 in %q", sequence, stream, second)
	}
}

// A stream created again deletes the durable with it. The reader binds again, which creates the
// durable on the new stream and reads its identity, and commits the new stream's first event, which
// is at sequence 1, below the stored position.
func TestRunnerConsumerRunBindsAgainToAStreamCreatedAgain(t *testing.T) {
	_, url := testnats.Start(t)
	r := newReconnectingRunnerConsumerRig(t, []string{url}, url, testnatsstream.Settings{})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	for i := range 5 {
		if _, err := r.js.Publish("notifications.legion.infra.filler", []byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	r.publish(t, "started", "run-a")
	r.awaitWrites(t, 1, running)
	first := streamIdentity(t, r.js)
	bustest.RemoveStream(t, r.js)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	second := streamIdentity(t, r.js)
	if second == first {
		t.Fatalf("the stream created again kept the identity %q", first)
	}
	if ack := r.publish(t, "started", "run-b"); ack.Sequence != 1 {
		t.Fatalf("run-b's event is at sequence %d of the stream created again, want 1", ack.Sequence)
	}
	r.awaitWrites(t, 2, running)
	if sequence, stream := r.position(t); sequence != 1 || stream != second {
		t.Fatalf("the position is %d in %q, want 1 in %q", sequence, stream, second)
	}
}
