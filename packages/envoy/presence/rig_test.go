//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

// inbox is the subscription every user of a rig holds: nats.go's reply inboxes, where its
// requests' replies arrive.
var inbox = []string{natsgo.InboxPrefix + ">"}

// presenceStream is the stream behind the presence bucket.
const presenceStream = "KV_" + native.PresenceBucket

// subjectsPerPage is the most subjects one page of a stream info answers, which the server linked
// here sets on every page whatever the request asks.
const subjectsPerPage = natsserver.JSMaxSubjectDetails

// markerBatch is how many delete markers deleteMarkers publishes before it awaits their
// acknowledgements, below the 4,000 nats.go's JetStream client keeps in flight by default.
const markerBatch = 2000

// rig is a three-server cluster in this process whose members enforce one authorization: an admin
// that may publish and subscribe anything, the no_auth_user a client with no credential connects
// as, and each user startRig was given, held to its grant. The admin made the presence bucket at
// three copies, as the provisioning table does, writes presence through conn (presence.Write),
// and reads and writes the bucket otherwise through js and kv.
type rig struct {
	cluster *testnats.Cluster
	conn    *natsgo.Conn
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
	return &rig{cluster: cluster, conn: conn, js: js, kv: kv}
}

// settle waits until every copy of the presence bucket stores what its leader holds now, for a
// test's own read through a direct get, which any copy close to the leader may answer.
func (r *rig) settle(t *testing.T) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	r.cluster.AwaitStreamStored(t, "$G", presenceStream, 3, stream.CachedInfo().State.LastSeq)
}

// deleteMarkers stores n delete markers in the presence bucket, one under each key(i) for i below
// n, as nats.go's KV delete writes one: a header-only message under KV-Operation: DEL. It publishes
// them through the admin asynchronously, markerBatch at a time, and awaits each batch's
// acknowledgements before the next.
func (r *rig) deleteMarkers(t *testing.T, n int, key func(int) string) {
	t.Helper()
	ctx := testnats.Context(t)
	for start := 0; start < n; start += markerBatch {
		futures := make([]jetstream.PubAckFuture, 0, markerBatch)
		for i := start; i < min(start+markerBatch, n); i++ {
			marker := &natsgo.Msg{Subject: "$KV." + native.PresenceBucket + "." + key(i), Header: natsgo.Header{"KV-Operation": []string{"DEL"}}}
			future, err := r.js.PublishMsgAsync(marker)
			require.NoError(t, err)
			futures = append(futures, future)
		}
		select {
		case <-r.js.PublishAsyncComplete():
		case <-ctx.Done():
			t.Fatalf("the acknowledgements of the delete markers from %d: %v", start, ctx.Err())
		}
		for _, future := range futures {
			select {
			case <-future.Ok():
			case err := <-future.Err():
				require.NoError(t, err, "a delete marker under %s", future.Msg().Subject)
			}
		}
	}
}

// readGranted is ReadSession of sid on js, the connection whose asynchronous errors are errs, and
// its answer. A permissions violation the read draws fails the test at once naming it (granted).
func readGranted(t *testing.T, js jetstream.JetStream, errs <-chan error, sid string) (presence.SessionPresence, error) {
	t.Helper()
	var session presence.SessionPresence
	err := granted(t, errs, "the read of "+sid, func(ctx context.Context) error {
		var err error
		session, err = presence.ReadSession(ctx, js, sid)
		return err
	})
	return session, err
}

// granted runs request, what, on a goroutine of its own with a context under testnats.Context's,
// and returns its error. A permissions violation among errs, the asynchronous errors of the
// connection request uses, fails the test at once naming it, since a refused request draws no
// answer and would otherwise end only as its context does. request runs off the test goroutine,
// so it calls no method of t.
func granted(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- request(ctx) }()
	for {
		select {
		case err := <-answered:
			return err
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				cancel()
				<-answered
				t.Fatalf("%s drew %v", what, err)
			}
		}
	}
}

// standIn is a stand-in of the presence stream's JetStream API on a real NATS transport: a server
// in this process with no JetStream, on which api, the connection of its no_auth_user, who may
// publish and subscribe anything, answers the requests the stream's leader answers on a cluster.
// client is the Legion daemon's JetStream client there, a user granted
// natsgrant.KVRead("envoy_presence") and the publish of the bucket's keys, as
// TestStopIfOutcomesUnderTheKVReadGrant's daemon is, and errs its connection's asynchronous errors.
// A cluster cannot be made to drop one page's request, or to send a leaderless, short or shifted
// page, on demand; the stand-in sends each exactly, and the read meets it through the same requests
// a cluster answers.
type standIn struct {
	api    *natsgo.Conn
	client jetstream.JetStream
	errs   <-chan error
}

// startStandIn starts the server of a standIn and makes its connections.
func startStandIn(t *testing.T) *standIn {
	t.Helper()
	_, apiKey := testnats.User(t)
	clientSeed, clientKey := testnats.User(t)
	daemon := append(slices.Clone(natsgrant.KVRead(native.PresenceBucket)), "$KV."+native.PresenceBucket+".>")
	authorization := strings.TrimPrefix(testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: apiKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: clientKey, Publish: daemon, Subscribe: inbox},
	), "jetstream {}\n")
	_, url := testnats.StartConfig(t, authorization+fmt.Sprintf("no_auth_user: %q\n", apiKey), nil, true)
	api, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(api.Close)
	conn, errs := connectSeed(t, url, clientSeed)
	client, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return &standIn{api: api, client: client, errs: errs}
}

// serve answers the i-th stream info request with pages[i] and serves no more, since its
// subscription ends after len(pages) requests and the server then answers a request "no
// responders", and answers every stream message get with a put of the subject it names at
// revision 7, stored now.
func (s *standIn) serve(t *testing.T, pages ...string) {
	t.Helper()
	served := 0
	info, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(m *natsgo.Msg) {
		_ = m.Respond([]byte(pages[served]))
		served++
	})
	require.NoError(t, err)
	require.NoError(t, info.AutoUnsubscribe(len(pages)))
	_, err = s.api.Subscribe("$JS.API.STREAM.MSG.GET."+presenceStream, func(m *natsgo.Msg) {
		var request struct {
			LastBySubject string `json:"last_by_subj"`
		}
		_ = json.Unmarshal(m.Data, &request)
		answer, _ := json.Marshal(map[string]any{
			"type":    "io.nats.jetstream.api.v1.stream_msg_get_response",
			"message": map[string]any{"subject": request.LastBySubject, "seq": 7, "data": []byte(`{}`), "time": time.Now().UTC()},
		})
		_ = m.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
}

// standInRead is ReadSession of sid on the client of a standIn that serves pages.
func standInRead(t *testing.T, sid string, pages ...string) (presence.SessionPresence, error) {
	t.Helper()
	s := startStandIn(t)
	s.serve(t, pages...)
	return presence.ReadSession(testnats.Context(t), s.client, sid)
}

// streamState is the part of a stream info answer's state that each message the stream stores or
// removes changes: how many messages it holds and the sequence of its last.
type streamState struct {
	Messages uint64
	LastSeq  uint64
}

// infoPage is one page of a stream info answer of the presence stream, as nats-server sets one for
// a subjects filter: the total the filter matches, the offset and limit of the page, the leader the
// page names ("" for none) and the subjects on it, each the key of keys under $KV.envoy_presence.
func infoPage(total, offset, limit int, leader string, keys ...string) string {
	return infoPageIn(streamState{}, total, offset, limit, leader, keys...)
}

// infoPageIn is infoPage of a stream whose state is state.
func infoPageIn(state streamState, total, offset, limit int, leader string, keys ...string) string {
	subjects := make(map[string]uint64, len(keys))
	for _, key := range keys {
		subjects["$KV."+native.PresenceBucket+"."+key] = 1
	}
	page, _ := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   total,
		"offset":  offset,
		"limit":   limit,
		"cluster": map[string]any{"leader": leader},
		"state":   map[string]any{"subjects": subjects, "messages": state.Messages, "last_seq": state.LastSeq},
	})
	return string(page)
}

// connect connects to the rig as the nkey user whose seed is seed, and returns its JetStream
// client and the asynchronous errors the server sends the connection, a refused publish's among
// them.
func (r *rig) connect(t *testing.T, seed string) (jetstream.JetStream, <-chan error) {
	t.Helper()
	conn, errs := connectSeed(t, r.cluster.URL(), seed)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js, errs
}

// connectSeed connects to the server at url as the nkey user whose seed is seed, closed when the
// test ends, and returns the connection and the asynchronous errors the server sends it, a
// refused publish's among them.
func connectSeed(t *testing.T, url, seed string) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, url, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// refusedRequest runs request on a goroutine of its own with a context under testnats.Context's,
// waits for the server's permissions violation naming what, a fragment of its text such as
// `Publish to "x"`, among errs, and returns request's error. A request that confirms its publish
// (bus.RequestConfirmedMsgOnConn and RequestConfirmedOnConn, through which Write, StopIf's delete
// and the stream info go) answers the server's refusal itself, as that violation, and can return
// before the violation reaches errs, so such an answer is kept and the wait goes on for the
// violation. A refused publish with no
// confirmation gets no reply, so the violation, not a timeout of the request's own, is the event
// that ends it: the context is cancelled once the violation is in. A request the server accepted
// is sent no violation and returns on its own, and one the server refused on another subject draws
// a violation naming that subject: each fails the test at once, naming what it returned or drew.
// request runs off the test goroutine, so it calls no method of t.
func refusedRequest(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	var answer error
	answered := false
	testwait.Until(t, "the server's permissions violation naming "+what, func() (error, bool) {
		select {
		case err := <-returned:
			if !errors.Is(err, natsgo.ErrPermissionViolation) {
				t.Fatalf("the request returned %v before any permissions violation naming %s", err, what)
			}
			answer, answered = err, true
		case err := <-errs:
			violation := errors.Is(err, natsgo.ErrPermissionViolation)
			if violation && !strings.Contains(err.Error(), what) {
				t.Fatalf("the request drew %v, a permissions violation that does not name %s", err, what)
			}
			return err, violation
		default:
		}
		return nil, false
	})
	if answered {
		return answer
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
