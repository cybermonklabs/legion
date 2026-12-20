package topology

// The buckets of fan-out's own state: FanoutStateBucket, which holds its checkpoints and its
// readiness, and FanoutLivenessBucket, which holds its workers' liveness. No row of Declared makes
// either yet; the account layout places both (natslayout).
const (
	FanoutStateBucket    = "envoy_fanout"
	FanoutLivenessBucket = "envoy_fanout_liveness"
)
