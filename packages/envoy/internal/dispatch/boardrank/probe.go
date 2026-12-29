package boardrank

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// ErrOlderRelease refuses a move that gives other issues new ranks (Plan.Renumber) while a process
// of an earlier release serves.
var ErrOlderRelease = errors.New("a move that gives other issues new ranks waits for the roll of an earlier release to end")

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
