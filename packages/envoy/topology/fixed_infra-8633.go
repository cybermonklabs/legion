package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

// The names of fan-out's own stores, which the fixed settings below declare and Declared does not
// provision.
const (
	// FanoutStateBucket holds each partition's owner key owner.<partition> and checkpoint
	// checkpoint.<partition>, each project's authority state on each partition
	// authority.<partition>.<project>, which matches that partition's checkpoint, each context's
	// state context.<sid>.<ctx>, and each re-store's nonce nonce.<partition>.<copy id>, the copy or
	// marker id it re-stores, until the partition's checkpoint settles its source (listenerwire's
	// FanoutOwner, FanoutCheckpoint, FanoutAuthorityState, FanoutContextState and FanoutNonce). A
	// partition owner writes its owner key by compare-and-set on its revision, creates a nonce key
	// by compare-and-set on the key holding no value, and writes the rest, and deletes a nonce key,
	// in atomic batches that the owner key's revision conditions.
	FanoutStateBucket = "envoy_fanout"
	// FanoutLivenessBucket holds one key for each partition, <partition>, whose owner renews it
	// (listenerwire.FanoutLiveness); a readiness report reads every partition's.
	FanoutLivenessBucket = "envoy_fanout_liveness"
)

// fanoutStateMaxValueBytes is FanoutStateBucket's largest value: the largest encoded maximum of the
// records it stores, listenerwire's FanoutOwnerMaxBytes, FanoutCheckpointMaxBytes,
// FanoutNonceMaxBytes and FanoutAuthorityStateMaxBytes, each measured by
// listenerwire/fanout_live_test.go, which is the authority state's. The context state is held with
// the context record, whose redesign replaces its topics: nothing is stored at
// FanoutContextStateMaxBytes, which is past the server's max payload, so it takes no part here.
const fanoutStateMaxValueBytes = max(
	listenerwire.FanoutOwnerMaxBytes,
	listenerwire.FanoutCheckpointMaxBytes,
	listenerwire.FanoutNonceMaxBytes,
	listenerwire.FanoutAuthorityStateMaxBytes,
)

// fanoutLivenessAge is FanoutLivenessBucket's age: twice the five seconds at which an owner renews
// its partition's key, so one late renewal costs nothing and an owner silent for ten seconds no
// longer reads as alive.
const fanoutLivenessAge = 10 * time.Second

// FanoutStateFixedSettings declares FanoutStateBucket without capacity: one version of each key on
// file storage at three replicas, no age limit, values up to the largest record's encoded maximum,
// atomic batch publishes, which a partition owner's state batch is, and per-message TTLs, which the
// purge marker of each settled nonce key carries so that it leaves the bucket rather than stay for
// good under no age limit. It is not a row of Declared: its byte limit is capacity sized from the
// reviewed partition count and the live and absent contexts at fan-out's encoded maxima, inputs not
// yet measured, so production provisions none of it until the provisioning table's owner adds a row
// derived from this value. Each call returns fresh values, which a caller may change.
func FanoutStateFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutStateBucket,
			History:      1,
			MaxValueSize: fanoutStateMaxValueBytes,
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		AllowAtomic: true,
		AllowMsgTTL: true,
		Owner:       "INFRA-8633",
		Source:      "dispatch://INFRA-8633/spec#b-fanout-engine (R5: the owner revision and the state batches of envoy_fanout); dispatch://INFRA-8633/artifact/plan-md, Names (the keys of envoy_fanout) and task f-wire (one history, no age, allow_atomic, max_value_size from the encoded maxima); allow_msg_ttl for the expiring purge markers of settled nonce keys; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}

// FanoutLivenessFixedSettings declares FanoutLivenessBucket without capacity: one version of each
// key on file storage at three replicas, each key gone fanoutLivenessAge after its last write, and
// values up to listenerwire.FanoutLivenessMaxBytes. It is not a row of Declared: its byte limit is
// capacity sized from the reviewed partition count, an input not yet decided, so production
// provisions none of it until the provisioning table's owner adds a row derived from this value.
// Each call returns fresh values, which a caller may change.
func FanoutLivenessFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:       FanoutLivenessBucket,
			History:      1,
			TTL:          fanoutLivenessAge,
			MaxValueSize: listenerwire.FanoutLivenessMaxBytes,
			Storage:      nats.FileStorage,
			Replicas:     3,
		},
		Owner:  "INFRA-8633",
		Source: "dispatch://INFRA-8633/spec#b-fanout-ops-replay (R7: readiness while every partition has an active owner); dispatch://INFRA-8633/artifact/plan-md, Names (the five-second liveness renewal and ten-second age) and task f-wire; capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}
