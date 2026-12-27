package rolestore

import (
	"context"
	"time"
)

// leaderTry is how long one read waits for a stream's leader before it asks again.
const leaderTry = time.Second

// atLeader asks a stream's leader until it answers or ctx ends. A stream without a leader gives no
// answer at all, so one lost answer would otherwise use up the whole act. It is for reads alone: a write
// whose answer is lost may have landed.
func atLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	for {
		try, cancel := context.WithTimeout(ctx, leaderTry)
		value, err := ask(try)
		silent := err != nil && try.Err() != nil
		cancel()
		if !silent || ctx.Err() != nil {
			return value, err
		}
	}
}
