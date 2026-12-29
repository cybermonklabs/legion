package boardrank

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
)

var ErrOlderRelease = errors.New("a move between equal neighbours waits for the roll of an earlier release to end")

func ProbeOlderRelease(ctx context.Context, q Queryer) error {
	earlier, err := processes.EarlierRankLockOrder(ctx, q)
	if err != nil {
		return err
	}
	if earlier {
		return ErrOlderRelease
	}
	return nil
}
