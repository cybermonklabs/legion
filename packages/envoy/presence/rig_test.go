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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

var inbox = []string{natsgo.InboxPrefix + ">"}

const presenceStream = "KV_" + native.PresenceBucket

const subjectsPerPage = natsserver.JSMaxSubjectDetails

const markerBatch = 2000

type rig struct {
	url     string
	cluster *testnats.Cluster
	conn    *natsgo.Conn
	js      jetstream.JetStream
	kv      jetstream.KeyValue
}

func startRig(t *testing.T, users ...testnats.StaticUser) *rig {
	t.Helper()
	cluster := testnats.StartClusterConfig(t, 3, strings.TrimPrefix(rigConfig(t, users...), "jetstream {}\n"))
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket, Replicas: 3})
	r := openRig(t, conn, cluster.URL())
	r.cluster = cluster
	return r
}

func startRigOnOneServer(t *testing.T, users ...testnats.StaticUser) *rig {
	t.Helper()
	_, url := testnats.StartConfig(t, rigConfig(t, users...), nil, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	return openRig(t, conn, url)
}

func rigConfig(t *testing.T, users ...testnats.StaticUser) string {
	t.Helper()
	_, adminKey := testnats.User(t)
	admin := testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}}
	return testnats.GrantedUsersConfig(append([]testnats.StaticUser{admin}, users...)...) + fmt.Sprintf("no_auth_user: %q\n", adminKey)
}

func openRig(t *testing.T, conn *natsgo.Conn, url string) *rig {
	t.Helper()
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	kv, err := js.KeyValue(testnats.Context(t), native.PresenceBucket)
	require.NoError(t, err)
	return &rig{url: url, conn: conn, js: js, kv: kv}
}

func (r *rig) settle(t *testing.T) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	r.cluster.AwaitStreamStored(t, "$G", presenceStream, 3, stream.CachedInfo().State.LastSeq)
}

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

type standIn struct {
	api    *natsgo.Conn
	client jetstream.JetStream
	errs   <-chan error
}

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

func standInRead(t *testing.T, sid string, pages ...string) (presence.SessionPresence, error) {
	t.Helper()
	s := startStandIn(t)
	s.serve(t, pages...)
	return presence.ReadSession(testnats.Context(t), s.client, sid)
}

type streamState struct {
	Messages uint64
	LastSeq  uint64
}

func infoPage(total, offset, limit int, leader string, keys ...string) string {
	return infoPageIn(streamState{}, total, offset, limit, leader, keys...)
}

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

func (r *rig) connect(t *testing.T, seed string) (jetstream.JetStream, <-chan error) {
	t.Helper()
	conn, errs := connectSeed(t, r.url, seed)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js, errs
}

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

func refusedRequest(t *testing.T, errs <-chan error, what string, request func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	testwait.Until(t, "the server's permissions violation naming "+what, func() (error, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the request returned %v before any permissions violation naming %s", err, what)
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
	cancel()
	return testwait.Receive(t, "the refused request to return once its context was cancelled", returned)
}

type presenceVector struct {
	Name   string          `json:"name"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Record json.RawMessage `json:"record"`
}

func (v presenceVector) record(t *testing.T) native.Presence {
	t.Helper()
	p, err := native.DecodePresence([]byte(v.Value))
	require.NoError(t, err, "%s: DecodePresence", v.Name)
	return p
}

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
