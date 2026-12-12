package topology_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutstore "github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// Every key and record kind fan-out persists has a capacity term (topology.FanoutPersistedKinds):
// how many of it fan-out keeps, the encoded maximum of each or, where no maximum is stated, the
// input it waits for, and where both come from. The walk builds each key and subject through the
// code that names it: store's owner, checkpoint and liveness keys of a partition and of the
// router's slot and its nonce keys of a copy and of a marker, and native's fence, authority and
// pass subjects; and in the form the code writes where no exported builder names it: scan's
// context and authority keys, the router's copy fence and the retirement request's subject. Each
// key built matches exactly one kind of its store, whose term is whole, and each kind matches a key
// built, so the list holds no term for a kind fan-out does not persist. A stated maximum fits its
// store: a bucket's largest value, and for a stream the server's max_payload.
func TestEveryPersistedFanoutKindHasACapacityTerm(t *testing.T) {
	t.Parallel()
	const partition, sid, project = 3, "ses_a", "P01"
	ctx := strings.Repeat("0", 63) + "7"
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session mailbox subject: %v", err)
	}
	digest, err := native.ComputePublicationDigest("ses_b", native.PositionPublicationID("stream-a", 7), "notifications.agent._."+sid)
	if err != nil {
		t.Fatalf("the publication digest: %v", err)
	}
	copyID, err := native.CopyID(digest, mailbox)
	if err != nil {
		t.Fatalf("the copy id: %v", err)
	}
	markerID, err := native.FanoutMarkerID(native.FanoutMarker{Kind: native.MarkerRegistration, MailboxSubject: mailbox, SourceStreamID: "stream-a", SourceSeq: 7})
	if err != nil {
		t.Fatalf("the marker id: %v", err)
	}
	authority, err := native.RepositoryAuthoritySubject("acme", "kinds")
	if err != nil {
		t.Fatalf("the authority subject: %v", err)
	}
	built := []struct{ store, key string }{
		{topology.FanoutStateBucket, fanoutstore.OwnerKey(partition)},
		{topology.FanoutStateBucket, fanoutstore.CheckpointKey(partition)},
		{topology.FanoutStateBucket, fanoutstore.NonceKey(partition, copyID)},
		{topology.FanoutStateBucket, fanoutstore.NonceKey(partition, markerID)},
		{topology.FanoutStateBucket, fanoutstore.OwnerKey(fanoutstore.RouterSlot)},
		{topology.FanoutStateBucket, fanoutstore.CheckpointKey(fanoutstore.RouterSlot)},
		// scan's contextKey and authorityKey, which the scan package does not export.
		{topology.FanoutStateBucket, "context." + sid + "." + ctx},
		{topology.FanoutStateBucket, "authority." + strconv.Itoa(partition) + "." + project},
		{topology.FanoutLivenessBucket, fanoutstore.LivenessKey(partition)},
		{topology.FanoutLivenessBucket, fanoutstore.LivenessKey(fanoutstore.RouterSlot)},
		{bus.Stream, native.CopyFenceSubject(partition)},
		// The router slot's copy fence, which store's copyFenceOf names and does not export.
		{bus.Stream, native.CopyFencePrefix + "router"},
		{native.MailboxStream, native.MailboxFenceSubject(partition)},
		{bus.Stream, authority},
		{bus.Stream, native.AuthorityPassSubject},
		// A retirement request's subject, which no shared builder names on this branch.
		{bus.Stream, "notifications.envoy.retire." + strconv.Itoa(partition)},
	}

	kinds := topology.FanoutPersistedKinds()
	matched := make([]bool, len(kinds))
	for _, b := range built {
		var of []int
		for i, kind := range kinds {
			if kind.Store == b.store && formMatches(kind.Form, b.key) {
				of = append(of, i)
			}
		}
		if len(of) != 1 {
			t.Errorf("%s of %s matches %d persisted kinds, want one: a kind fan-out persists with no capacity term", b.key, b.store, len(of))
			continue
		}
		matched[of[0]] = true
	}
	bounds := map[string]int{
		topology.FanoutStateBucket:    int(topology.FanoutStateFixedSettings().Bucket.MaxValueSize),
		topology.FanoutLivenessBucket: int(topology.FanoutLivenessFixedSettings().Bucket.MaxValueSize),
		bus.Stream:                    natsserver.MAX_PAYLOAD_SIZE,
		native.MailboxStream:          natsserver.MAX_PAYLOAD_SIZE,
	}
	for i, kind := range kinds {
		bound, known := bounds[kind.Store]
		switch {
		case !known:
			t.Errorf("the persisted kind %s names the store %q, none of fan-out's", kind.Form, kind.Store)
		case !matched[i]:
			t.Errorf("the persisted kind %s of %s matches no key fan-out builds", kind.Form, kind.Store)
		case kind.Count == "" || kind.Source == "":
			t.Errorf("the persisted kind %s of %s has no capacity term: count %q, source %q", kind.Form, kind.Store, kind.Count, kind.Source)
		case (kind.MaxBytes > 0) == (kind.Unresolved != ""):
			t.Errorf("the persisted kind %s of %s states the encoded maximum %d and the unresolved input %q, want exactly one", kind.Form, kind.Store, kind.MaxBytes, kind.Unresolved)
		case kind.MaxBytes > bound:
			t.Errorf("the persisted kind %s of %s has the encoded maximum %d, past its store's bound of %d", kind.Form, kind.Store, kind.MaxBytes, bound)
		}
	}
}

// formMatches reports whether key has form: a token of form in angle brackets stands for one
// non-empty token, <partition> for a partition's number, and every other token for itself.
func formMatches(form, key string) bool {
	want, got := strings.Split(form, "."), strings.Split(key, ".")
	if len(want) != len(got) {
		return false
	}
	for i, token := range want {
		switch {
		case token == "<partition>":
			if _, err := strconv.ParseUint(got[i], 10, 32); err != nil {
				return false
			}
		case strings.HasPrefix(token, "<") && strings.HasSuffix(token, ">"):
			if got[i] == "" {
				return false
			}
		case token != got[i]:
			return false
		}
	}
	return true
}
