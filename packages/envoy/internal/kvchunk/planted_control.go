package kvchunk

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// plantedLegacyWrite is a control of INFRA-6469, never merged: a legacy bus.KeyValue write, given
// no context, in the function literal handed to bus.Bounded, which bus's give-up census
// (TestEveryGivenUpBucketWritePassesItsCallersContext) must report.
func plantedLegacyWrite(ctx context.Context, kv *bus.KeyValue) error {
	_, _, err := bus.Bounded(ctx, kv.Conn(), func() (uint64, error) { return kv.Put("planted", []byte("x")) })
	return err
}

// plantedConclusionClass is a control of INFRA-6469, never merged: a second table of GitHub's
// conclusion classes outside cievidence, which cievidence's census
// (TestTheConclusionTableIsOneTable) must report.
func plantedConclusionClass(conclusion string) bool {
	switch conclusion {
	case "success", "neutral", "skipped":
		return true
	}
	return false
}
