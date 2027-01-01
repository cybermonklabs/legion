//go:build natslive

package copywrite

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestRefusalDiscardsBothWaitingCopiesWithoutPublishingAgain(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	for _, seq := range []uint64{1, 2} {
		c, m := copyFor("session", contextID, seq)
		if got := send(t, old, c, m); got.Answer.Outcome != Stored {
			t.Fatal(got)
		}
	}
	closeWriter(t, old)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var publishes atomic.Int32
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		publishes.Add(1)
		once.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	done := make(chan Result, 2)
	for _, seq := range []uint64{1, 2} {
		c, m := copyFor("session", contextID, seq)
		w.Send(c, m, func(got Result) { done <- got })
		if seq == 1 {
			<-entered
		}
	}
	close(release)
	for range 2 {
		if got := result(t, done); got.Answer.Outcome != Stored || got.Err != nil {
			t.Errorf("covered waiting copy: %+v", got)
		}
	}
	closeWriter(t, w)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if publishes.Load() != 1 || info.State.Msgs != 2 {
		t.Fatalf("refusal did not discard both waiting copies: publishes=%d copies=%d, want 1 and 2", publishes.Load(), info.State.Msgs)
	}
}
