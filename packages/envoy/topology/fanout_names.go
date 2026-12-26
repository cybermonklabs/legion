package topology

import "github.com/sjawhar/envoy/listenerwire/native"

// The buckets of fan-out's own state: FanoutStateBucket, which holds its checkpoints and its
// readiness, and FanoutLivenessBucket, which holds its workers' liveness. No row of Declared makes
// either; the account layout places both (natslayout).
const (
	FanoutStateBucket    = native.FanoutBucket
	FanoutLivenessBucket = "envoy_fanout_liveness"
)
