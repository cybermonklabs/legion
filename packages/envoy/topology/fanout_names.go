package topology

import (
	"hash/fnv"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// FanoutLivenessBucket holds fan-out's workers' liveness.
// No row of Declared makes it or native.FanoutBucket, which holds checkpoints, readiness and fan-out's answers to marks;
// the account layout places both.
const FanoutLivenessBucket = "envoy_fanout_liveness"

// FanoutSliceOf assigns a session to its fixed FNV-1a 64 slice of native.FanoutSlices.
func FanoutSliceOf(session string) int {
	hash := fnv.New64a()
	hash.Write([]byte(session))
	return int(hash.Sum64() % native.FanoutSlices)
}
