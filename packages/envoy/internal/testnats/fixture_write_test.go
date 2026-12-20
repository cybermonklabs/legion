//go:build unix

package testnats

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// AwaitWrite gives each send a context of readWait, sends a write again within that send while it
// is answered "no response from stream", and in a new send once the send drew no answer or its
// context ended with no stream taking it, and returns every other answer unchanged, a refusal
// among them.
func TestAwaitWriteSendsAgainOnlyAWriteNoStreamTookOrNobodyAnswered(t *testing.T) {
	t.Parallel()
	refused := &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence}
	for _, row := range []struct {
		name string
		// answer is what the n'th call of write answers under ctx.
		answer func(ctx context.Context, n int) error
		want   error
		// calls and sends are how many times write is called and in how many contexts.
		calls, sends int
	}{
		{"stored", func(context.Context, int) error { return nil }, nil, 1, 1},
		{"refused", func(context.Context, int) error { return refused }, refused, 1, 1},
		{"no answer", func(_ context.Context, n int) error {
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		}, nil, 2, 2},
		{"no stream, legacy", func(_ context.Context, n int) error {
			if n == 1 {
				return natsgo.ErrNoStreamResponse
			}
			return nil
		}, nil, 2, 1},
		{"no stream, jetstream", func(_ context.Context, n int) error {
			if n < 3 {
				return jetstream.ErrNoStreamResponse
			}
			return nil
		}, nil, 3, 1},
		{"no stream until the send's wait ends", func(ctx context.Context, n int) error {
			if n == 1 {
				<-ctx.Done()
				return jetstream.ErrNoStreamResponse
			}
			return nil
		}, nil, 2, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls []context.Context
			got := AwaitWrite(t, "the fixture write", func(ctx context.Context) error {
				calls = append(calls, ctx)
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > readWait {
					t.Fatalf("call %d was given a context with deadline %v (%t), want one at most readWait %s away", len(calls), deadline, ok, readWait)
				}
				return row.answer(ctx, len(calls))
			})
			sends := 0
			for i, ctx := range calls {
				if i == 0 || ctx != calls[i-1] {
					sends++
				}
			}
			if got != row.want || len(calls) != row.calls || sends != row.sends {
				t.Fatalf("AwaitWrite returned %v after %d calls in %d sends, want %v after %d calls in %d sends", got, len(calls), sends, row.want, row.calls, row.sends)
			}
		})
	}
}
