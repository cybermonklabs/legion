package topology

// FanoutLivenessBucket holds fan-out's workers' liveness.
// No row of Declared makes it or native.FanoutBucket, which holds checkpoints, readiness and mark records;
// the account layout places both.
const FanoutLivenessBucket = "envoy_fanout_liveness"
