package routing

import (
	"context"
	"encoding/json"
	"fmt"
)

// Recovery answers the repeat of a write that was committed under the same Idempotency-Key, from the point
// that the write kept with its rows. Recover makes one.
type Recovery struct {
	Replays Replays
	Answer  func(ctx context.Context, request *Request, point []byte) (answer any, err error)
}

// Replays says which repeats a Recovery answers, and what becomes of the first answer where the server
// still keeps it.
type Replays int

const (
	// ReplaysLost is a repeat whose first answer was lost. A kept answer goes back as it was kept.
	ReplaysLost Replays = iota + 1
	// ReplaysEach is each repeat. The Recovery's answer takes the place of a kept one.
	ReplaysEach
	// ReplaysMerged is each repeat, and the server adds two things to the Recovery's answer: the members
	// that only the kept answer has, such as its advice, and the recipients of the comment or the message
	// that the answer is.
	ReplaysMerged
)

// Recover is the Recovery of an operation whose write keeps a P (core.RecoveryHandle). replay reads what the
// write made and answers it as the write did, and the server sends that at the status that the operation
// declares. It writes nothing again, and its error refuses the repeat. Huma does not read the repeat: it is
// the request that the first one was, and request holds what the chain read of it.
func Recover[P any](replay func(ctx context.Context, request *Request, point P) (answer any, err error), replays Replays) *Recovery {
	return &Recovery{Replays: replays, Answer: func(ctx context.Context, request *Request, kept []byte) (any, error) {
		var point P
		if err := json.Unmarshal(kept, &point); err != nil {
			return nil, fmt.Errorf("read a recovery point: %w", err)
		}
		return replay(ctx, request, point)
	}}
}
