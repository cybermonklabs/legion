//go:build unix

package testnats

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// AwaitWrite sends a test fixture's write to a stream - a put or a delete of a bucket's key, a
// publish to a stream's subject, or a call that makes such writes - until a stream takes it, and
// returns the write's answer: nil once a stream took it, or the stream's refusal, as it came.
// write makes one send under the context it is given, which ends readWait after the send began.
// A send that drew no answer by then is sent again, as is one a member answered with no leader
// (AwaitReply). Within a send, a write answered "no response from stream"
// (natsgo.ErrNoStreamResponse, jetstream.ErrNoStreamResponse) is sent again until the send's
// context ends, after the half second nats.go's own two sends again take: no stream took the
// write, so it stored nothing.
//
// On a stream of more than one copy a write meets both answers around a change of the stream's
// leader, and a move of the leader (Cluster.MoveStreamLeader) or an election on a loaded machine
// is such a change. A stream subscribes to its subjects only once its new leader has taken the
// lead, after the stream reports that leader, so a write sent in between finds no subscriber and
// is answered "no response from stream". And nats-server v2.15.4 answers nothing at all to a
// write that reaches a copy whose stream still holds its subscription after its lead ended
// (processClusteredInboundMsg returns NewJSClusterNotLeaderError, and the stream's internalLoop
// drops it, stream.go:8767), nor to one whose proposal fails or is dropped as the lead ends (raft
// drains its proposal queue at every change to follower). A fixture's single send whose wait is
// the test's give-up (MaxWait) waits that whole span for an answer that never comes, as
// internal/store's role reaper row waited 44 minutes on a loaded machine before it failed with
// "nats: timeout".
//
// So write must be one whose second landing leaves what its first did: a put of the same value,
// a delete, a write that reads what it writes over. The wait's one bound is the test's deadline
// (until), whose failure names what was written and the last answer. Each send after the first
// is logged with the answer of the one before it, so a test's log shows a write sent again.
func AwaitWrite(t testing.TB, what string, write func(context.Context) error) error {
	t.Helper()
	var last error
	sends := 0
	return AwaitReply(t, what, func(wait time.Duration) error {
		sends++
		if sends > 1 {
			t.Logf("testnats: sending %s again (send %d): the one before it drew no answer within %s: %v", what, sends, wait, last)
		}
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		for {
			err := write(ctx)
			if !noStreamTook(err) {
				last = err
				return err
			}
			if ctx.Err() != nil {
				// No stream took the write within this send's wait: a send with no answer, which
				// keeps the answer it last drew, so a wait that gives up names it.
				last = fmt.Errorf("%w; the last send was answered: %w", ctx.Err(), err)
				return last
			}
		}
	})
}

// noStreamTook reports whether err is nats.go's "no response from stream", from either of its
// JetStream packages.
func noStreamTook(err error) bool {
	return errors.Is(err, natsgo.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

// PutFixture puts value under key in kv's bucket, a record a test lays down before the call it
// tests, through the bucket's jetstream handle, sent until a stream takes it (AwaitWrite), and
// returns its revision. A send again puts the same value, so one that landed unanswered changes
// nothing a test reads but the revision, and the revision returned is that of the send answered.
// A refusal fails t, naming what.
func PutFixture(t testing.TB, what string, kv jetstream.KeyValue, key string, value []byte) uint64 {
	t.Helper()
	var revision uint64
	if err := AwaitWrite(t, "the put of "+what, func(ctx context.Context) (err error) {
		revision, err = kv.Put(ctx, key, value)
		return err
	}); err != nil {
		t.Fatalf("put %s: %v", what, err)
	}
	return revision
}
