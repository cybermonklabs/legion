//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// inbox is the subscription every user of a rig holds: nats.go's reply inboxes, where its
// requests' replies and its ordered consumers' deliveries arrive.
var inbox = []string{natsgo.InboxPrefix + ">"}

// presenceStream is the stream behind the presence bucket.
const presenceStream = "KV_" + native.PresenceBucket

// rig is a three-server cluster in this process whose members enforce one authorization: an admin
// that may publish and subscribe anything, the no_auth_user a client with no credential connects
// as, and each user startRig was given, held to its grant. The admin made the presence bucket at
// three copies, as the provisioning table does, and writes it through js and kv.
type rig struct {
	cluster *testnats.Cluster
	js      jetstream.JetStream
	kv      jetstream.KeyValue
}

// startRig starts a rig whose authorization holds users beside the admin.
func startRig(t *testing.T, users ...testnats.StaticUser) *rig {
	t.Helper()
	_, adminKey := testnats.User(t)
	admin := testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}}
	authorization := strings.TrimPrefix(testnats.GrantedUsersConfig(append([]testnats.StaticUser{admin}, users...)...), "jetstream {}\n")
	cluster := testnats.StartClusterConfig(t, 3, authorization+fmt.Sprintf("no_auth_user: %q\n", adminKey))
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket, Replicas: 3})
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	kv, err := js.KeyValue(testnats.Context(t), native.PresenceBucket)
	require.NoError(t, err)
	return &rig{cluster: cluster, js: js, kv: kv}
}

// settle waits until every copy of the presence bucket stores what its leader holds now. A
// consumer is placed on any copy, and reads that copy's store, so a read made before a copy
// applied a write could miss it.
func (r *rig) settle(t *testing.T) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	r.cluster.AwaitStreamStored(t, "$G", presenceStream, 3, stream.CachedInfo().State.LastSeq)
}

// awaitNoConsumer fails the test when the presence bucket's stream holds a consumer once every
// member has applied the meta group as far as its leader has committed it: a consumer's delete is
// answered by the consumer's own leader, which can apply it before the meta leader that lists the
// stream's consumers does.
func (r *rig) awaitNoConsumer(t *testing.T) {
	t.Helper()
	r.cluster.AwaitStreamApplied(t, "$G", presenceStream)
	stream, err := r.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	names := stream.ConsumerNames(testnats.Context(t))
	var left []string
	for name := range names.Name() {
		left = append(left, name)
	}
	require.NoError(t, names.Err())
	require.Empty(t, left, "the read left its consumer on %s", presenceStream)
}

// connect connects to the rig as the nkey user whose seed is seed, and returns its JetStream
// client and the asynchronous errors the server sends the connection, a refused publish's among
// them.
func (r *rig) connect(t *testing.T, seed string) (jetstream.JetStream, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, r.cluster.URL(), seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js, errs
}

// refusedRequest runs request on a goroutine of its own with a context under testnats.Context's,
// waits for the server's permissions violation naming what, a fragment of its text such as
// `Publish to "x"`, among errs, then cancels the context and returns request's error. A refused
// publish gets no reply, so the violation, not a timeout of the request's own, is the event that
// ends it; a request the server accepted is sent no violation, so the wait for one fails the test.
// request runs off the test goroutine, so it calls no method of t.
func refusedRequest(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	for {
		err := testwait.Receive(t, "the server's permissions violation naming "+what, errs)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), what) {
			break
		}
	}
	cancel()
	return testwait.Receive(t, "the refused request to return once its context was cancelled", returned)
}

// presenceVector is a valid presence vector of packages/contracts/fixtures/envoy-native/
// presence.json, which listenerwire/native's tests and the TypeScript decoder's run too: the key of
// its record's instance, the exact bytes Go's encoder writes, and the record a decoder reads.
type presenceVector struct {
	Name   string          `json:"name"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Record json.RawMessage `json:"record"`
}

// record is the presence the vector's bytes decode to.
func (v presenceVector) record(t *testing.T) native.Presence {
	t.Helper()
	p, err := native.DecodePresence([]byte(v.Value))
	require.NoError(t, err, "%s: DecodePresence", v.Name)
	return p
}

// presenceVectors are the shared valid presence vectors, at least the four each test relies on:
// two instances of ses_a, ses_a's client with no instance id, and one of another session.
func presenceVectors(t *testing.T) []presenceVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envoy-native", "presence.json"))
	require.NoError(t, err)
	var vectors struct {
		Valid []presenceVector `json:"valid"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.GreaterOrEqual(t, len(vectors.Valid), 4, "the shared presence vectors hold too few rows")
	return vectors.Valid
}

// sessionVectors are the vectors of session sid's records.
func sessionVectors(t *testing.T, sid string) []presenceVector {
	t.Helper()
	var of []presenceVector
	for _, v := range presenceVectors(t) {
		if v.record(t).SessionID == sid {
			of = append(of, v)
		}
	}
	return of
}

// instanceVectors are ses_a's two vectors of named instances and its vector of a client that sent
// no instance id.
func instanceVectors(t *testing.T) (first, second, missing presenceVector) {
	t.Helper()
	var named []presenceVector
	for _, v := range sessionVectors(t, "ses_a") {
		if v.record(t).InstanceMissing() {
			missing = v
		} else {
			named = append(named, v)
		}
	}
	require.Len(t, named, 2, "the shared vectors hold two named instances of ses_a")
	require.NotEmpty(t, missing.Key, "the shared vectors hold ses_a's client with no instance id")
	return named[0], named[1], missing
}
