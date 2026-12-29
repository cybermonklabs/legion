package topology

import "github.com/sjawhar/envoy/listenerwire/native"

// FanoutLivenessBucket holds fan-out's workers' liveness.
// No row of Declared makes it or native.FanoutBucket, which holds checkpoints, readiness and fan-out's answers to marks;
// the account layout places both.
const FanoutLivenessBucket = "envoy_fanout_liveness"

// FanoutSlices is the number of independently owned fan-out slices.
const FanoutSlices = native.FanoutSlices

// FanoutSliceOf assigns a session to its fixed FNV-1a 64 slice.
func FanoutSliceOf(session string) int {
	const offset64 = uint64(14695981039346656037)
	const prime64 = uint64(1099511628211)
	hash := offset64
	for i := range len(session) {
		hash = (hash ^ uint64(session[i])) * prime64
	}
	return int(hash % FanoutSlices)
}
