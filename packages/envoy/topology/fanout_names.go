package topology

import (
	"hash/fnv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// FanoutLivenessBucket holds fan-out's workers' liveness.
<<<<<<< d76b4db13ac733b86c60caef812d2b9aa00948b3
// No row of Declared makes it or native.FanoutBucket, which holds checkpoints and readiness;
// the account layout places both.
=======
>>>>>>> b8c0cced0fa0344b8420f8cf21f02fde68fd84da
const FanoutLivenessBucket = "envoy_fanout_liveness"

// FanoutSliceOf assigns a session to its fixed FNV-1a 64 slice of native.FanoutSlices.
func FanoutSliceOf(session string) int {
	hash := fnv.New64a()
	hash.Write([]byte(session))
	return int(hash.Sum64() % native.FanoutSlices)
}
