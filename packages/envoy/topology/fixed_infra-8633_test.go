package topology_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Declared, the table production provisions, names neither of fan-out's stores, so production
// provisions none of them until their capacity rows exist; each is a bucket of fan-out's own, with
// a source that names where its settings come from and no sized limit.
func TestFanoutFixedSettingsStayOutsideTheProvisionedTable(t *testing.T) {
	t.Parallel()
	fixed := map[string]bool{}
	for _, store := range []topology.Store{topology.FanoutStateFixedSettings(), topology.FanoutLivenessFixedSettings()} {
		if store.Bucket == nil || store.Stream != nil || store.Owner != "INFRA-8633" || !strings.HasPrefix(store.Source, "dispatch://") || store.Limit != nil {
			t.Errorf("the fixed declaration of %s has bucket %v, stream %v, owner %q, source %q and limit %v; want a bucket owned by INFRA-8633 with a dispatch:// source and no sized limit",
				store.Name(), store.Bucket, store.Stream, store.Owner, store.Source, store.Limit)
		}
		fixed[store.Name()] = true
	}
	for _, name := range []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness"} {
		if !fixed[name] {
			t.Fatalf("the fixed declarations name %v, want %s among them", fixed, name)
		}
	}
	declared := topology.Declared()
	if len(declared) == 0 {
		t.Fatal("the provisioned table is empty, so it names none of the fixed stores for no reason")
	}
	for _, store := range declared {
		if fixed[store.Name()] {
			t.Errorf("the provisioned table holds %s, which stays a fixed declaration until its capacity row exists", store.Name())
		}
	}
}

// envoy_fanout is a three-copy bucket on file storage keeping one version of each key with no age
// limit, taking atomic batch publishes and per-message TTLs, whose largest value is the largest
// encoded maximum of the records it stores, the owner, the checkpoint, the nonce and the authority
// state; the context state is held and stores nothing. It is made as nats.go makes such a bucket,
// with per-message TTLs allowed.
func TestFanoutStateFixedSettingsContract(t *testing.T) {
	t.Parallel()
	largest := max(listenerwire.FanoutOwnerMaxBytes, listenerwire.FanoutCheckpointMaxBytes, listenerwire.FanoutNonceMaxBytes, listenerwire.FanoutAuthorityStateMaxBytes)
	store := topology.FanoutStateFixedSettings()
	bucket := nats.KeyValueConfig{Bucket: "envoy_fanout", History: 1, MaxValueSize: int32(largest), Storage: nats.FileStorage, Replicas: 3}
	if store.Bucket == nil || !reflect.DeepEqual(*store.Bucket, bucket) || len(store.Consumers) != 0 || !store.AllowAtomic || !store.AllowMsgTTL {
		t.Fatalf("the state bucket's fixed settings are %+v with consumers %+v, atomic publishes %t and per-message TTLs %t, want %+v, none, true and true",
			store.Bucket, store.Consumers, store.AllowAtomic, store.AllowMsgTTL, bucket)
	}
	want := nats.StreamConfig{
		Name:              "KV_envoy_fanout",
		Subjects:          []string{"$KV.envoy_fanout.>"},
		MaxMsgsPerSubject: 1,
		MaxBytes:          -1,
		MaxMsgSize:        int32(largest),
		Storage:           nats.FileStorage,
		Replicas:          3,
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        2 * time.Minute,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
		AllowMsgTTL:       true,
	}
	if got := store.Config(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the state bucket's stream is %+v, want %+v", got, want)
	}
}

// Each fan-out bucket's largest value fits one message of the hub: nats-server's default
// max_payload of 1 MiB (server.MAX_PAYLOAD_SIZE), the bound the listener states for the largest
// message the hub carries (cmd/listener/relay_socket.go, relayFrameMaxBytes).
func TestFanoutBucketValuesFitTheServersMaxPayload(t *testing.T) {
	t.Parallel()
	for _, store := range []topology.Store{topology.FanoutStateFixedSettings(), topology.FanoutLivenessFixedSettings()} {
		if size := store.Bucket.MaxValueSize; size < 1 || size > natsserver.MAX_PAYLOAD_SIZE {
			t.Errorf("%s takes values of up to %d bytes, want from 1 to the server's max_payload of %d", store.Name(), size, natsserver.MAX_PAYLOAD_SIZE)
		}
	}
}

// The liveness bucket is a three-copy bucket on file storage keeping one version of each key for ten
// seconds after its last write, whose largest value is the liveness record's encoded maximum.
func TestFanoutLivenessFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.FanoutLivenessFixedSettings()
	bucket := nats.KeyValueConfig{
		Bucket:       "envoy_fanout_liveness",
		History:      1,
		TTL:          10 * time.Second,
		MaxValueSize: listenerwire.FanoutLivenessMaxBytes,
		Storage:      nats.FileStorage,
		Replicas:     3,
	}
	if store.Bucket == nil || !reflect.DeepEqual(*store.Bucket, bucket) || len(store.Consumers) != 0 || store.AllowAtomic {
		t.Fatalf("the liveness bucket's fixed settings are %+v with consumers %+v and atomic publishes %t, want %+v, none and false",
			store.Bucket, store.Consumers, store.AllowAtomic, bucket)
	}
	if got := store.Config(); got.MaxAge != 10*time.Second || got.Duplicates != 10*time.Second || got.MaxMsgSize != listenerwire.FanoutLivenessMaxBytes {
		t.Fatalf("the liveness bucket's stream is %+v, want an age and a duplicate window of 10s and values of at most %d bytes", got, listenerwire.FanoutLivenessMaxBytes)
	}
}

