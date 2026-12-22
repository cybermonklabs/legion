package boardrank

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// ErrOlderRelease refuses a move between equal neighbours while a live process of an earlier
// release serves beside this one. It changes nothing, and the caller can retry.
var ErrOlderRelease = errors.New("a move between equal neighbours waits for the roll of an earlier release to end")

// ProbeOlderRelease answers ErrOlderRelease while a live process of a release that registers no
// rank lock order serves (processes.EarlierRankLockOrder). A move between equal neighbours reads it
// after its plan and before any lock, so the refusal writes nothing. It is the rollout refusal and
// no lock-safety rule: what keeps such a move from a deadlock with an earlier release's writer is
// that it only tries its rank keys after its owners (TryRankKeys).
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
