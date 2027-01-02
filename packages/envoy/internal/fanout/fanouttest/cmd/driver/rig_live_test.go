//go:build natslive

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

type servers struct {
	t     *testing.T
	urls  []string
	token string
	conn  *nats.Conn
	js    nats.JetStreamContext

	// native holds a connection for each store that stands on a second set of servers, and is nil where one set has all.
	native map[string]*nats.Conn

	recordsID string
	login     []string

	readServices int
}

func startServers(t *testing.T, mailboxBytes int64) *servers {
	t.Helper()
	s, keys := startHub(t, mailboxBytes, ">")
	s.givesToken("e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, time.Now().Add(24*time.Hour).Unix())) + ".c2ln")
	s.admits(s.urls[0], keys)
	return s
}

func startHub(t *testing.T, mailboxBytes int64, withoutLogin ...string) (*servers, testnats.CalloutKeys) {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	s, _ := startServersFor(t, testnats.StartClusterConfigWithSeed, keys, withoutLogin...)
	s.makesStores(mailboxBytes)
	return s, keys
}

func startServersFor(t *testing.T, start func(testing.TB, int, string, string) *testnats.Cluster, keys testnats.CalloutKeys, withoutLogin ...string) (*servers, *testnats.Cluster) {
	t.Helper()
	seed, admin := testnats.User(t)
	_, nameless := testnats.User(t)
	cluster := start(t, 3, testnats.CalloutAuthorization(keys,
		testnats.StaticUser{NKey: admin, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: nameless, Publish: withoutLogin, Subscribe: []string{">"}},
	)+fmt.Sprintf("\nno_auth_user: %s\n", nameless), seed)
	s := &servers{t: t, urls: cluster.URLs(), token: filepath.Join(t.TempDir(), "token")}
	s.conn = testnats.Connect(t, cluster.URL(), comesBack)
	t.Cleanup(s.conn.Close)
	s.js = s.streams(s.conn)
	return s, cluster
}

func comesBack(o *nats.Options) error {
	o.AllowReconnect, o.MaxReconnect, o.ReconnectWait, o.ReconnectJitter = true, -1, 100*time.Millisecond, 0
	return nil
}

func (s *servers) streams(conn *nats.Conn) nats.JetStreamContext {
	s.t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(s.t))
	if err != nil {
		s.t.Fatal(err)
	}
	return js
}

func (s *servers) of(stream string) *nats.Conn { return cmp.Or(s.native[stream], s.conn) }

func (s *servers) givesToken(token string) {
	s.t.Helper()
	if err := os.WriteFile(s.token, []byte(token), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *servers) makesStores(mailboxBytes int64) {
	s.t.Helper()
	ctx := testwait.Context(s.t)
	if s.native == nil {
		at := &fanouttest.Rig{URLs: s.urls}
		if err := (&fanouttest.Sets{Log: at, Mailboxes: at}).MakeStores(ctx, mailboxBytes); err != nil {
			s.t.Fatal(err)
		}
	} else {
		s.makesTheLog()
		for _, config := range []nats.StreamConfig{fanouttest.MailboxStream(mailboxBytes, id.New()), fanouttest.FanoutBucket(id.New())} {
			testnats.CreateStreamOn(s.t, s.of(config.Name), config)
		}
	}
	wanted := map[string]bool{
		"KV_" + topology.SessionRecordsBucket: true, "KV_" + topology.PrivateProjectsBucket: true, "KV_" + topology.PresenceBucket: true,
		"KV_" + topology.FanoutLivenessBucket: true, "KV_" + native.TransfersBucket: true,
	}
	transfers := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}
	for _, store := range append(topology.Declared(), transfers) {
		config := store.Config()
		if !wanted[store.Name()] {
			continue
		}
		delete(wanted, store.Name())
		config.Replicas, config.Metadata = 3, maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[bus.StreamIDMetadataKey] = id.New()
		if store.Name() == "KV_"+topology.SessionRecordsBucket {
			s.recordsID = config.Metadata[bus.StreamIDMetadataKey]
		}
		testnats.CreateStreamOn(s.t, s.of(config.Name), config)
	}
	if len(wanted) != 0 {
		s.t.Fatalf("the topology does not declare %v", wanted)
	}
	for _, reader := range topology.FanoutReaders() {
		if _, err := s.streams(s.of(reader.Stream)).AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(ctx)); err != nil {
			s.t.Fatalf("make the reader %s: %v", reader.Consumer.Config.Durable, err)
		}
	}
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		s.t.Fatal(err)
	}
	s.puts(native.PresenceBucket, native.ReadServiceKey, record)
	s.puts(topology.PrivateProjectsBucket, "SECRET", []byte("1 committed"))
	s.puts(topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(now.UTC().Format(time.RFC3339)))
}

func (s *servers) makesTheLog() {
	s.t.Helper()
	client, err := bus.ConnectOwningStream(s.urls, bus.WithReplicas(3), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		s.t.Fatal(err)
	}
	client.Close()
	info, err := s.js.StreamInfo(bus.Stream)
	if err != nil {
		s.t.Fatal(err)
	}
	config := fanouttest.LogStream(info.Config)
	if _, err := s.js.UpdateStream(&config); err != nil {
		s.t.Fatal(err)
	}
}

func (s *servers) puts(bucket, key string, value []byte) {
	s.t.Helper()
	if _, err := kvpublish.Update(testwait.Context(s.t), s.of("KV_"+bucket), "$KV."+bucket+"."+key, value, 0); err != nil {
		s.t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

// comparesTheLists writes the record of a duty that has compared the lists, without which no slice of fan-out begins.
// It returns once each slice has its first place. A session that comes before that is told by the read service to ask
// again after 5 to 30 seconds.
func (s *servers) comparesTheLists() {
	s.t.Helper()
	js := s.streams(s.of("KV_" + native.FanoutBucket))
	stored := func(what, key string, err error) *nats.RawStreamMsg {
		s.t.Helper()
		if err != nil {
			s.t.Fatal(err)
		}
		return testwait.Until(s.t, what, func() (*nats.RawStreamMsg, bool) {
			stored, err := js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key, nats.Context(testwait.Context(s.t)))
			return stored, err == nil
		})
	}
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	loss, err := native.DecodeFanoutLoss(stored("fan-out to draw the identity of the log", key, err).Data)
	if err != nil {
		s.t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String(), RecordsID: s.recordsID})
	if err != nil {
		s.t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		s.t.Fatal(err)
	}
	s.puts(topology.SessionRecordsBucket, "duty."+stores.DutyLists, duty)
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		stored(fmt.Sprintf("slice %d to have its first place", slice), key, err)
	}
}

func (s *servers) admits(address string, keys testnats.CalloutKeys) {
	s.t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		s.t.Fatal(err)
	}
	curve, err := nkeys.FromCurveSeed([]byte(keys.XKeySeed))
	if err != nil {
		s.t.Fatal(err)
	}
	conn, err := testnats.ConnectSeed(s.t, address, keys.ServiceSeed)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(conn.Close)
	grants := map[string]natsgrant.Permissions{
		natscred.FanoutUser: natsgrant.Fanout(), natscred.FanoutAnswerUser: natsgrant.FanoutAnswer(),
		natscred.CatchupStoreUser: natsgrant.CatchupStore(), natscred.CatchupAnswerUser: natsgrant.CatchupAnswer(),
	}
	admit := func(m *nats.Msg) error {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			return err
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			return err
		}
		grant, isKnown := grants[claims.ConnectOptions.Username]
		if !isKnown {
			return fmt.Errorf("nobody here is called %q", claims.ConnectOptions.Username)
		}
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience, user.Name, user.Expires = "$G", claims.ConnectOptions.Username, time.Now().Add(natsgrant.MailLoginLife).Unix()
		user.Pub.Allow, user.Pub.Deny, user.Sub.Allow, user.Sub.Deny = grant.Publish, grant.PublishDeny, grant.Subscribe, grant.SubscribeDeny
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return err
		}
		token, err := response.Encode(issuer)
		if err != nil {
			return err
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil {
			return err
		}
		return m.Respond(sealed)
	}
	if _, err = conn.Subscribe("$SYS.REQ.USER.AUTH", func(m *nats.Msg) {
		if err := admit(m); err != nil {
			s.t.Errorf("admit a login: %v", err)
		}
	}); err != nil {
		s.t.Fatal(err)
	}
	if err = conn.FlushWithContext(testnats.Context(s.t)); err != nil {
		s.t.Fatal(err)
	}
}

type program interface {
	Run(context.Context) error
	Handler() http.Handler
}

func (s *servers) keepsLog(name string) io.WriteCloser {
	s.t.Helper()
	out := cmp.Or(os.Getenv(outSetting), s.t.TempDir())
	if err := os.MkdirAll(out, 0o755); err != nil {
		s.t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(out, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		s.t.Fatal(err)
	}
	return file
}

func (s *servers) starts(name, log string, of func(*slog.Logger) program) (stop func()) {
	s.t.Helper()
	logs, kept := &logtest.Buffer{}, s.keepsLog(log)
	p := of(slog.New(slog.NewJSONHandler(io.MultiWriter(logs, kept), nil)))
	ctx, cancel := context.WithCancel(context.Background())
	ended, over := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(over)
		ended <- p.Run(ctx)
	}()
	s.t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(s.t, name+" to stop", over)
		if err := kept.Close(); err != nil {
			s.t.Errorf("close the log of %s: %v", name, err)
		}
		if s.t.Failed() {
			said := logs.String()
			s.t.Logf("%s said at last:\n%s", name, said[max(0, len(said)-20_000):])
		}
	})
	testwait.Until(s.t, name+" to be ready", func() (string, bool) {
		select {
		case err := <-ended:
			s.t.Fatalf("%s has stopped: %v", name, err)
		default:
		}
		answer := httptest.NewRecorder()
		p.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return answer.Body.String(), answer.Code == http.StatusOK
	})
	return func() {
		cancel()
		testwait.Receive(s.t, name+" to stop", over)
	}
}

func (s *servers) asListed(address string) string {
	s.t.Helper()
	target, err := url.Parse(address)
	if err != nil {
		s.t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = listener.Close() })
	build := natsversion.CurrentHubRule().Patched[0]
	relay := func(client net.Conn) {
		defer client.Close()
		server, err := net.Dial("tcp", target.Host)
		if err != nil {
			return
		}
		defer server.Close()
		from := bufio.NewReader(server)
		first, err := from.ReadBytes('\n')
		info := map[string]any{}
		if err != nil || json.Unmarshal(bytes.TrimPrefix(first, []byte("INFO ")), &info) != nil {
			return
		}
		info["version"], info["git_commit"] = build.Version, build.GitCommit
		delete(info, "connect_urls")
		named, err := json.Marshal(info)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(client, "INFO %s\r\n", named); err != nil {
			return
		}
		go func() {
			defer server.Close()
			_, _ = io.Copy(server, client)
		}()
		_, _ = io.Copy(client, from)
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go relay(client)
		}
	}()
	return "nats://" + listener.Addr().String()
}

func (s *servers) startsFanout() {
	s.t.Helper()
	values := service.Values{TokenFile: s.token, QuietCopies: 1}
	for _, address := range s.urls {
		values.LogURLs = append(values.LogURLs, s.asListed(address))
	}
	s.starts("fan-out", "fanout.jsonl", func(logger *slog.Logger) program {
		return service.New(values, logger, clock.Real(), service.Copying(values))
	})
	s.comparesTheLists()
}

func (s *servers) startsReadService() (stop func()) {
	s.t.Helper()
	values := catchup.Values{NATSURLs: s.urls, TokenFile: s.token}
	log := fmt.Sprintf("read-service-%d.jsonl", s.readServices)
	s.readServices++
	return s.starts("the read service", log, func(logger *slog.Logger) program { return catchup.New(values, logger, clock.Real()) })
}

func (s *servers) comments(project string) uint64 {
	s.t.Helper()
	name, key := id.New(), project+"-1"
	topic := contracts.DispatchIssueSubject(project, key, "comment.created")
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: name, Source: "dispatch", SourceEventID: name, Topic: topic, DedupeKey: name, IssuedAt: time.Now().UnixMilli(), PayloadSummary: name, TraceID: name,
		Payload: fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":%q,"project":%q,"actor":{"kind":"user","id":"alex"},"payload":{}}`, key, project),
	})
	if err != nil {
		s.t.Fatal(err)
	}
	stored, err := s.js.Publish(topic, body, nats.Context(testwait.Context(s.t)))
	if err != nil {
		s.t.Fatalf("publish on %s: %v", topic, err)
	}
	return stored.Sequence
}

func (s *servers) listOf(session string) (listentry.Entry, bool) {
	s.t.Helper()
	stored, err := s.js.GetLastMsg(bus.Stream, native.SessionListPrefix+session, nats.Context(testwait.Context(s.t)))
	if err != nil {
		return listentry.Entry{}, false
	}
	entry, err := listentry.Decode(stored.Header, stored.Data)
	if err != nil {
		s.t.Fatalf("read the list of %s: %v", session, err)
	}
	return entry, true
}
