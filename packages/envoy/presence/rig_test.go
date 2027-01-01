//go:build natslive

package presence_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

var inbox = []string{natsgo.InboxPrefix + ">"}

const presenceStream = "KV_" + native.PresenceBucket

const directGet = "$JS.API.DIRECT.GET." + presenceStream

const subjectsPerPage = natsserver.JSMaxSubjectDetails

const publishBatch = 2000

type rig struct {
	url     string
	cluster *testnats.Cluster
	conn    *natsgo.Conn
	js      jetstream.JetStream
	kv      jetstream.KeyValue
}

func startRig(t *testing.T, users ...testnats.StaticUser) *rig {
	t.Helper()
	purgeable := bucketStream()
	purgeable.AllowRollup = true
	return startRigOn(t, purgeable, users...)
}

func startRigOn(t *testing.T, bucket natsgo.StreamConfig, users ...testnats.StaticUser) *rig {
	t.Helper()
	cluster := testnats.StartClusterConfig(t, 3, strings.TrimPrefix(rigConfig(t, users...), "jetstream {}\n"))
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateStream(t, bucket)
	cluster.AwaitBucket(t, native.PresenceBucket)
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

func bucketStream() natsgo.StreamConfig {
	return natsgo.StreamConfig{
		Name: presenceStream, Subjects: []string{"$KV." + native.PresenceBucket + ".>"}, Storage: natsgo.FileStorage, Replicas: 3,
		MaxMsgsPerSubject: 1, MaxAge: time.Hour, Discard: natsgo.DiscardNew, DenyDelete: true, AllowDirect: true,
	}
}

func (r *rig) settle(t *testing.T) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	r.cluster.AwaitStreamStored(t, "$G", presenceStream, 3, stream.CachedInfo().State.LastSeq)
}

func (r *rig) deleteMarkers(t *testing.T, n int, key func(int) string) {
	t.Helper()
	r.publishAll(t, n, func(i int) *natsgo.Msg {
		return &natsgo.Msg{Subject: "$KV." + native.PresenceBucket + "." + key(i), Header: natsgo.Header{"KV-Operation": []string{"DEL"}}}
	})
}

func (r *rig) publishAll(t *testing.T, n int, message func(int) *natsgo.Msg) {
	t.Helper()
	ctx := testnats.Context(t)
	for start := 0; start < n; start += publishBatch {
		futures := make([]jetstream.PubAckFuture, 0, publishBatch)
		for i := start; i < min(start+publishBatch, n); i++ {
			future, err := r.js.PublishMsgAsync(message(i))
			require.NoError(t, err)
			futures = append(futures, future)
		}
		select {
		case <-r.js.PublishAsyncComplete():
		case <-ctx.Done():
			t.Fatalf("the acknowledgements of the messages from %d: %v", start, ctx.Err())
		}
		for _, future := range futures {
			select {
			case <-future.Ok():
			case err := <-future.Err():
				require.NoError(t, err, "a message under %s", future.Msg().Subject)
			}
		}
	}
}

type dispatchRig struct {
	rig
	seed     string
	dispatch jetstream.JetStream
	errs     <-chan error
}

func startDispatch(t *testing.T, others ...testnats.GrantedUser) *dispatchRig {
	t.Helper()
	seed, key := testnats.User(t)
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, append(others, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	dispatch, errs := connectJetStream(t, server.URL(), seed)
	return &dispatchRig{rig: rig{url: server.URL(), conn: admin, js: js}, seed: seed, dispatch: dispatch, errs: errs}
}

func startDispatchWithBucket(t *testing.T, others ...testnats.GrantedUser) *dispatchRig {
	t.Helper()
	r := startDispatch(t, others...)
	testnats.CreateKeyValueOn(t, r.conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	return r
}

func (r *dispatchRig) readSessions(t *testing.T, sids ...string) (map[string]presence.SessionPresence, error) {
	t.Helper()
	var sessions map[string]presence.SessionPresence
	err := granted(t, r.errs, "Dispatch's read of sessions", func(ctx context.Context) error {
		var err error
		sessions, err = presence.ReadSessions(ctx, r.dispatch, sids)
		return err
	})
	return sessions, err
}

func (r *dispatchRig) listSessions(t *testing.T, now time.Time) ([]presence.SessionPresence, error) {
	t.Helper()
	var sessions []presence.SessionPresence
	err := granted(t, r.errs, "Dispatch's list of sessions", func(ctx context.Context) error {
		var err error
		sessions, err = presence.ListSessions(ctx, r.dispatch, now)
		return err
	})
	return sessions, err
}

func sessionIDs(sessions []presence.SessionPresence) []string {
	ids := make([]string, len(sessions))
	for i, session := range sessions {
		ids[i] = session.SessionID
	}
	return ids
}

func processRecord(sid, clientInstanceID string) native.Presence {
	return native.Presence{
		SessionID: sid, ClientInstanceID: clientInstanceID, Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0",
		Host: "devbox", Dir: "/work", Title: "a title", Capabilities: []string{},
	}
}

func processMessage(t *testing.T, sid, clientInstanceID string) *natsgo.Msg {
	t.Helper()
	subject, err := native.PresenceKeySubject(sid, clientInstanceID)
	require.NoError(t, err)
	value, err := native.EncodePresence(processRecord(sid, clientInstanceID))
	require.NoError(t, err)
	return &natsgo.Msg{Subject: subject, Data: value}
}

func (r *rig) write(t *testing.T, sid, clientInstanceID string) presence.PresenceEntry {
	t.Helper()
	record := processRecord(sid, clientInstanceID)
	revision, err := presence.Write(testnats.Context(t), r.conn, sid, record)
	require.NoError(t, err)
	return presence.PresenceEntry{ClientInstanceID: clientInstanceID, InstanceMissing: clientInstanceID == "", Revision: revision, Record: &record}
}

func (r *rig) stop(t *testing.T, sid, clientInstanceID string) {
	t.Helper()
	ctx := testnats.Context(t)
	held, err := presence.ReadSession(ctx, r.js, sid)
	require.NoError(t, err)
	own := slices.IndexFunc(held.Entries, func(entry presence.PresenceEntry) bool { return entry.ClientInstanceID == clientInstanceID })
	require.GreaterOrEqual(t, own, 0, "%s holds no record of %q", sid, clientInstanceID)
	entry := held.Entries[own]
	outcome, err := presence.StopIf(ctx, r.js, sid, presence.StopConditions{
		ClientInstanceID: entry.ClientInstanceID, InstanceMissing: entry.InstanceMissing, Revision: entry.Revision, EndedAt: entry.StoredAt,
	})
	require.NoError(t, err)
	require.Equal(t, presence.StopOutcome{Result: presence.Stopped}, outcome)
}

type readRequest struct {
	subject        string
	SubjectsFilter string   `json:"subjects_filter"`
	LastBySubject  string   `json:"last_by_subj"`
	MultiLast      []string `json:"multi_last"`
}

func (r *dispatchRig) watchRequests(t *testing.T) (made func() []readRequest) {
	t.Helper()
	const last = "$JS.API.INFO"
	sub, err := r.conn.SubscribeSync("$JS.API.>")
	require.NoError(t, err)
	require.NoError(t, r.conn.FlushWithContext(testnats.Context(t)))
	return func() []readRequest {
		t.Helper()
		require.NoError(t, r.dispatch.Conn().Publish(last, nil))
		var seen []readRequest
		for {
			message, err := sub.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err, "Dispatch's request on %s did not arrive after %d others", last, len(seen))
			if message.Subject == last {
				require.NoError(t, sub.Unsubscribe())
				return seen
			}
			request := readRequest{subject: message.Subject}
			require.NoError(t, json.Unmarshal(message.Data, &request), "%s: %s", message.Subject, message.Data)
			seen = append(seen, request)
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
	url        string
	seed       string
	api        *natsgo.Conn
	client     jetstream.JetStream
	errs       <-chan error
	unreadable []string
	served     atomic.Int64
}

func startStandIn(t *testing.T) *standIn {
	t.Helper()
	_, apiKey := testnats.User(t)
	clientSeed, clientKey := testnats.User(t)
	reads := append(slices.Clone(natsgrant.KVRead(native.PresenceBucket)), directGet, "$KV."+native.PresenceBucket+".>")
	authorization := strings.TrimPrefix(testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: apiKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: clientKey, Publish: reads, Subscribe: inbox},
	), "jetstream {}\n")
	_, url := testnats.StartConfig(t, authorization+fmt.Sprintf("no_auth_user: %q\n", apiKey), nil, true)
	api, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(api.Close)
	client, errs := connectJetStream(t, url, clientSeed)
	return &standIn{url: url, seed: clientSeed, api: api, client: client, errs: errs}
}

func (s *standIn) serve(t *testing.T, pages ...string) {
	t.Helper()
	s.servePages(t, pages...)
	s.serveLeaderGets(t, func(string) storedMessage { return storedMessage{sequence: 7} })
}

func (s *standIn) servePages(t *testing.T, pages ...string) {
	t.Helper()
	info, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(m *natsgo.Msg) {
		_ = m.Respond([]byte(pages[s.served.Add(1)-1]))
	})
	require.NoError(t, err)
	require.NoError(t, info.AutoUnsubscribe(len(pages)))
	require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
}

type storedMessage struct {
	subject  string
	sequence int
	marker   bool
}

func (s *standIn) serveLeaderGets(t *testing.T, stored func(subject string) storedMessage) {
	t.Helper()
	_, err := s.api.Subscribe("$JS.API.STREAM.MSG.GET."+presenceStream, func(m *natsgo.Msg) {
		var request readRequest
		_ = json.Unmarshal(m.Data, &request)
		if slices.Contains(s.unreadable, request.LastBySubject) {
			_ = m.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`))
			return
		}
		held := stored(request.LastBySubject)
		subject := cmp.Or(held.subject, request.LastBySubject)
		message := map[string]any{"subject": subject, "seq": held.sequence, "data": []byte(`{}`), "time": time.Now().UTC()}
		if held.marker {
			message["hdrs"] = []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")
		}
		answer, _ := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.stream_msg_get_response", "message": message})
		_ = m.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
}

func directAnswerOf(upTo int, stored func(subject string) storedMessage) directAnswer {
	return func(subjects []string) []*natsgo.Msg {
		subjects = slices.SortedFunc(slices.Values(subjects), func(a, b string) int { return stored(a).sequence - stored(b).sequence })
		var messages []*natsgo.Msg
		last := 0
		for _, subject := range subjects {
			held := stored(subject)
			message := directMessage(subject, held.sequence)
			message.Header["Nats-Last-Sequence"] = []string{strconv.Itoa(last)}
			if held.marker {
				message.Header["KV-Operation"] = []string{"DEL"}
			}
			messages, last = append(messages, message), held.sequence
		}
		return append(messages, endOfBatch(0, last, upTo))
	}
}

type directAnswer func(subjects []string) []*natsgo.Msg

func (s *standIn) serveDirectGets(t *testing.T, answers ...directAnswer) (sent <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	asked := 0
	_, err := s.api.Subscribe(directGet, func(m *natsgo.Msg) {
		var request readRequest
		_ = json.Unmarshal(m.Data, &request)
		for _, message := range answers[min(asked, len(answers)-1)](request.MultiLast) {
			_ = m.RespondMsg(message)
		}
		if asked++; asked == len(answers) {
			_ = s.api.Flush()
			close(done)
		}
	})
	require.NoError(t, err)
	require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
	return done
}

func directStatus(code, description string, more natsgo.Header) *natsgo.Msg {
	header := natsgo.Header{"Status": []string{code}, "Description": []string{description}}
	for name, values := range more {
		header[name] = values
	}
	return &natsgo.Msg{Header: header}
}

func endOfBatch(unread, last, upTo int) *natsgo.Msg {
	return directStatus("204", "EOB", natsgo.Header{
		"Nats-Num-Pending":   []string{strconv.Itoa(unread)},
		"Nats-Last-Sequence": []string{strconv.Itoa(last)},
		"Nats-UpTo-Sequence": []string{strconv.Itoa(upTo)},
	})
}

func directMessage(subject string, sequence int) *natsgo.Msg {
	return &natsgo.Msg{Data: []byte(`{}`), Header: natsgo.Header{
		"Nats-Stream":        []string{presenceStream},
		"Nats-Subject":       []string{subject},
		"Nats-Sequence":      []string{strconv.Itoa(sequence)},
		"Nats-Time-Stamp":    []string{time.Now().UTC().Format(time.RFC3339Nano)},
		"Nats-Last-Sequence": []string{strconv.Itoa(sequence - 1)},
	}}
}

func everyMessage(subjects []string) []*natsgo.Msg { return everyMessageUpTo(len(subjects))(subjects) }

func everyMessageUpTo(upTo int) directAnswer {
	return func(subjects []string) []*natsgo.Msg {
		messages := make([]*natsgo.Msg, 0, len(subjects)+1)
		for i, subject := range subjects {
			messages = append(messages, directMessage(subject, i+1))
		}
		return append(messages, endOfBatch(0, len(subjects), upTo))
	}
}

func standInRead(t *testing.T, sid string, pages ...string) (presence.SessionPresence, error) {
	t.Helper()
	s := startStandIn(t)
	s.serve(t, pages...)
	return presence.ReadSession(testnats.Context(t), s.client, sid)
}

func atEachAsk(page string) []string { return slices.Repeat([]string{page}, 64) }

type streamState struct {
	Messages uint64
	LastSeq  uint64
}

func infoPage(total, offset, limit int, leader string, keys ...string) string {
	return infoPageIn(streamState{}, total, offset, limit, leader, keys...)
}

func infoPageIn(state streamState, total, offset, limit int, leader string, keys ...string) string {
	return infoPageOf(presenceStream, state, total, offset, limit, leader, keys...)
}

func infoPageOf(stream string, state streamState, total, offset, limit int, leader string, keys ...string) string {
	subjects := make(map[string]uint64, len(keys))
	for _, key := range keys {
		subjects["$KV."+native.PresenceBucket+"."+key] = 1
	}
	page, _ := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"config":  map[string]any{"name": stream},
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
	return connectJetStream(t, r.url, seed)
}

func connectJetStream(t *testing.T, url, seed string, options ...natsgo.Option) (jetstream.JetStream, <-chan error) {
	t.Helper()
	conn, errs := connectSeed(t, url, seed, options...)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js, errs
}

func connectSeed(t *testing.T, url, seed string, options ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, url, seed, append(options, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))...)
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
