package intake // want `allowlist entry intake sequenceAt names no function of the package's non-test files`

import (
	"context"
	"time"
)

type message struct {
	Sequence uint64
}

func readAbove(ctx context.Context, after uint64, filter string) (message, error) { // want `allowlist entry intake readAbove holds no read by subject`
	return message{Sequence: after + 1}, nil
}

func sequenceAtTime(since time.Time) uint64 {
	return uint64(since.Unix())
}
