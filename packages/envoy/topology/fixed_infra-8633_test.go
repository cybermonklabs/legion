package topology_test

import (
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Declared, the table production provisions, names none of fan-out's stores, so production
// provisions none of them until their capacity rows exist; each is a store of fan-out's own, with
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
	control := topology.ControlFixedSettings()
	if control.Stream == nil || control.Bucket != nil || control.Owner != "INFRA-8633" || !strings.HasPrefix(control.Source, "dispatch://") || control.Limit != nil {
		t.Errorf("ENVOY_CONTROL's fixed declaration has bucket %v, stream %v, owner %q, source %q and limit %v; want a stream owned by INFRA-8633 with a dispatch:// source and no sized limit",
			control.Bucket, control.Stream, control.Owner, control.Source, control.Limit)
	} else {
		fixed[control.Name()] = true
	}
	for _, name := range []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "ENVOY_CONTROL"} {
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
// limit, taking atomic batch publishes and per-message TTLs, whose value limit is the largest
// encoded maximum of the records it stores, the owner, the checkpoint, the nonce and the authority
// state, plus the header block FanoutStateBatchHeader states with the commit, which a batch of
// authority states can end on, as native.EncodeHeaderBlock encodes its lines; the context state is
// held and stores nothing. It is made as nats.go makes such a bucket, with per-message TTLs
// allowed.
func TestFanoutStateFixedSettingsContract(t *testing.T) {
	t.Parallel()
	largest := max(listenerwire.FanoutOwnerMaxBytes, listenerwire.FanoutCheckpointMaxBytes, listenerwire.FanoutNonceMaxBytes, listenerwire.FanoutAuthorityStateMaxBytes) +
		headerBlockLen(t, stateBatchHeader(t, true, nil))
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

// ENVOY_CONTROL captures notifications.envoy.control.> alone, keeps each message 48 hours, below
// ENVOY_NOTIFICATIONS' 72, refuses deletes, purges and per-message TTLs, so only age takes a
// message from it, and discards new, so a write refused for room is made again once room returns;
// it is a three-copy stream on file storage with no byte limit of its own, which the provisioning
// table's row gives it, and no consumer.
func TestControlFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.ControlFixedSettings()
	want := nats.StreamConfig{
		Name:       "ENVOY_CONTROL",
		Subjects:   []string{"notifications.envoy.control.>"},
		Retention:  nats.LimitsPolicy,
		MaxAge:     48 * time.Hour,
		Duplicates: 2 * time.Minute,
		Discard:    nats.DiscardNew,
		DenyDelete: true,
		DenyPurge:  true,
		Storage:    nats.FileStorage,
		Replicas:   3,
	}
	if store.Stream == nil || len(store.Consumers) != 0 || store.AllowAtomic || store.AllowMsgTTL {
		t.Fatalf("ENVOY_CONTROL's fixed settings are %+v with consumers %+v, atomic publishes %t and per-message TTLs %t, want a stream, no consumer, false and false",
			store.Stream, store.Consumers, store.AllowAtomic, store.AllowMsgTTL)
	}
	if got := store.Config(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ENVOY_CONTROL's stream is %+v, want %+v", got, want)
	}
	if notifications := contracts.DeliveryDuplicateWindow; store.Config().MaxAge >= notifications {
		t.Fatalf("ENVOY_CONTROL keeps a message %v, want less than ENVOY_NOTIFICATIONS' %v", store.Config().MaxAge, notifications)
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

// FanoutStateBatchHeader's owner key subject takes the longest slot token this line's own sources
// give, the longer of listenerwire.PartitionToken of the router slot and of the largest partition
// below listenerwire.FanoutMaxPartitions, the bound the service's settings hold, so the bound the
// header reads is the same one.
func TestFanoutStateBatchHeaderTakesTheLongestSlotToken(t *testing.T) {
	t.Parallel()
	token := listenerwire.PartitionToken(listenerwire.RouterSlot)
	if largest := listenerwire.PartitionToken(listenerwire.FanoutMaxPartitions - 1); len(largest) > len(token) {
		token = largest
	}
	want := "$KV." + topology.FanoutStateBucket + ".owner." + token
	if got := headerValue(t, stateBatchHeader(t, true, nil), jetstream.ExpectedLastSubjSeqSubjHeader); got != want {
		t.Errorf("FanoutStateBatchHeader names the owner key %q, want %q", got, want)
	}
}

// The liveness bucket is a three-copy bucket on file storage keeping one version of each key for
// seven seconds after its last write, whose value limit is the liveness record's encoded maximum
// plus the header block of the compare-and-set that writes it at a revision of 20 digits.
func TestFanoutLivenessFixedSettingsContract(t *testing.T) {
	t.Parallel()
	largest := listenerwire.FanoutLivenessMaxBytes + headerBlockLen(t, compareAndSetHeader(math.MaxUint64))
	store := topology.FanoutLivenessFixedSettings()
	bucket := nats.KeyValueConfig{
		Bucket:       "envoy_fanout_liveness",
		History:      1,
		TTL:          7 * time.Second,
		MaxValueSize: int32(largest),
		Storage:      nats.FileStorage,
		Replicas:     3,
	}
	if store.Bucket == nil || !reflect.DeepEqual(*store.Bucket, bucket) || len(store.Consumers) != 0 || store.AllowAtomic {
		t.Fatalf("the liveness bucket's fixed settings are %+v with consumers %+v and atomic publishes %t, want %+v, none and false",
			store.Bucket, store.Consumers, store.AllowAtomic, bucket)
	}
	if got := store.Config(); got.MaxAge != 7*time.Second || got.Duplicates != 7*time.Second || got.MaxMsgSize != int32(largest) {
		t.Fatalf("the liveness bucket's stream is %+v, want an age and a duplicate window of 7s and messages of at most %d bytes", got, largest)
	}
}

func stateBatchHeader(t *testing.T, commit bool, chosen map[string]string) native.Headers {
	t.Helper()
	var headers native.Headers
	used := 0
	for _, line := range topology.FanoutStateBatchHeader(topology.FanoutStateBucket, commit) {
		name, longest, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("FanoutStateBatchHeader's line %q holds no name and value", line)
		}
		value, set := chosen[name]
		switch {
		case !set:
			value = longest
		case len(value) > len(longest):
			t.Fatalf("the write's %s is %q, past FanoutStateBatchHeader's longest, %q", name, value, longest)
		default:
			used++
		}
		headers = append(headers, native.HeaderField{Name: name, Value: value})
	}
	if used != len(chosen) {
		t.Fatalf("the write chooses %v, %d of which name no line of FanoutStateBatchHeader", chosen, len(chosen)-used)
	}
	return headers
}

func headerValue(t *testing.T, headers native.Headers, name string) string {
	t.Helper()
	for _, field := range headers {
		if field.Name == name {
			return field.Value
		}
	}
	t.Fatalf("the header %v holds no %s", headers, name)
	return ""
}

func compareAndSetHeader(revision uint64) native.Headers {
	return native.Headers{{Name: jetstream.ExpectedLastSubjSeqHeader, Value: strconv.FormatUint(revision, 10)}}
}

func headerBlockLen(t *testing.T, headers native.Headers) int {
	t.Helper()
	block, err := native.EncodeHeaderBlock(headers)
	if err != nil {
		t.Fatalf("encode the header block %v: %v", headers, err)
	}
	return len(block)
}
