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

func AwaitWrite(t testing.TB, what string, write func(context.Context) error) error {
	t.Helper()
	var last error
	sends := 0
	return AwaitReply(t, what, func(wait time.Duration) error {
		sends++
		if sends > 1 {
			t.Logf("testnats: sending %s again (send %d) after the one before it ended: %v", what, sends, last)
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
				last = fmt.Errorf("%w; the last send was answered: %w", ctx.Err(), err)
				return last
			}
		}
	})
}

func noStreamTook(err error) bool {
	return errors.Is(err, natsgo.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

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
