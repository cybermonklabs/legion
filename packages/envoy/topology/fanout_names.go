package topology

// FanoutLivenessBucket holds fan-out's workers' liveness.
// No row of Declared makes it or native.FanoutBucket, which holds checkpoints, readiness and fan-out's answers to marks;
// the account layout places both.
const FanoutLivenessBucket = "envoy_fanout_liveness"
