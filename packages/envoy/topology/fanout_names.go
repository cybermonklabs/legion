package topology

// FanoutLivenessBucket holds fan-out's workers' liveness. Declared holds its row and that of
// native.FanoutBucket, which holds fan-out's rows, places, behind marks, owners, notes of a sign and
// answers to marks.
const FanoutLivenessBucket = "envoy_fanout_liveness"
