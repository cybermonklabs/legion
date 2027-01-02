// Package livetest gives the tests of a move a hub that holds what a move reads, and a login for it.
package livetest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Session is the session that moves, Topic one that it follows, and Token the tool's token. Words
// are the text of each message in the log, which no output may hold. Machine is the listener that the
// row of FollowsToo names, so the caller's listener takes that name.
const (
	Session = "ses_moved"
	Topic   = "notifications.example.mail"
	Token   = "the-token-of-the-tool"
	Words   = "words-of-a-message-6e811ef5"
	Machine = "moves-a"
)

// Hub is a server with the log and the buckets that a move reads or writes. Its methods act for the
// session ID, which follows Follows.
type Hub struct {
	URL         string
	Admin       *nats.Conn
	JS          nats.JetStreamContext
	ID, Follows string
}

// Start serves the log under the identity log-one and every bucket that a move reads or writes, for
// Session, which follows Topic. The tool logs in as Config says.
func Start(t testing.TB, without string, also ...string) *Hub {
	t.Helper()
	_, url := testnats.StartConfig(t, "jetstream {}\n"+Config(t, without, also...), []string{"-js"}, true)
	return serve(t, url, 1)
}

// StartThree serves the same as Start on three servers, each of which has a copy.
func StartThree(t testing.TB) *Hub {
	t.Helper()
	return serve(t, testnats.StartClusterConfig(t, 3, Config(t, "")).URL(), 3)
}

// StartOnDisk serves the same as Start from files. The limit on the log's size has the server begin a new
// block of it after about 50,000 bytes.
func StartOnDisk(t testing.TB) (*Hub, *testnats.Server) {
	t.Helper()
	server, url := testnats.StartConfig(t, "jetstream {}\n"+Config(t, ""), []string{"-js"}, true)
	return serveLog(t, url, func(log *nats.StreamConfig) { log.Storage, log.MaxBytes = nats.FileStorage, 100_000 }), server
}

func serve(t testing.TB, url string, copies int) *Hub {
	t.Helper()
	return serveLog(t, url, func(log *nats.StreamConfig) { log.Replicas = copies })
}

func serveLog(t testing.TB, url string, set func(log *nats.StreamConfig)) *Hub {
	t.Helper()
	s := Open(t, url)
	log := s.LogConfig("log-one")
	set(log)
	copies := max(log.Replicas, 1)
	if _, err := s.JS.AddStream(log); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{native.TransfersBucket, consumernames.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		if _, err := s.JS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: log.Storage, Replicas: copies}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// Fanout serves fan-out's bucket, which Start leaves out.
func (s *Hub) Fanout(t testing.TB) {
	t.Helper()
	s.newStore(t, nats.StreamConfig{
		Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1,
	})
}

// SessionRecords serves the read service's bucket, with as many copies as the log has.
func (s *Hub) SessionRecords(t testing.TB) {
	t.Helper()
	log, err := s.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := *topology.SessionRecords().Stream
	config.MaxBytes, config.Replicas = -1, log.Config.Replicas
	s.newStore(t, config)
}

// KeepsLists has the log take the lists of sessions, as it does once the new path is offered.
func (s *Hub) KeepsLists(t testing.TB) {
	t.Helper()
	log, err := s.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	log.Config.Subjects = append(log.Config.Subjects, native.SessionListPrefix+"*")
	if _, err := s.JS.UpdateStream(&log.Config); err != nil {
		t.Fatal(err)
	}
}

func (s *Hub) newStore(t testing.TB, config nats.StreamConfig) {
	t.Helper()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "the-one"}
	if _, err := s.JS.AddStream(&config); err != nil {
		t.Fatal(err)
	}
}

// Config is a server with two users. The administrator is also who connects without a name, and the
// tool has the grant that natsgrant gives it, less what without names, and with what also adds.
func Config(t testing.TB, without string, also ...string) string {
	t.Helper()
	granted := natsgrant.SessionMove()
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: slices.Concat(granted.Publish, also)},
		Subscribe: testnats.GrantRules{Allow: granted.Subscribe},
	}
	switch {
	case without == "":
	case slices.Contains(granted.Subscribe, without):
		grant.Subscribe.Deny = []string{without}
	case slices.Contains(granted.Publish, without):
		grant.Publish.Deny = []string{without}
	default:
		t.Fatalf("the grant holds no %s", without)
	}
	return fmt.Sprintf("max_payload: %d\nno_auth_user: %s\nauthorization { users = [ { user: %[2]s, password: %[2]s }, { user: %[3]q, password: %[4]q, permissions: %[5]s } ] }\n",
		kvchunktest.MaxPayload, administrator, natscred.ServiceUser, Token, grant.Config())
}

const administrator = "admin"

// Open reaches the server at url as its administrator, for Session.
func Open(t testing.TB, url string) *Hub {
	t.Helper()
	admin, err := nats.Connect(url, nats.UserInfo(administrator, administrator), nats.Timeout(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return &Hub{URL: url, Admin: admin, JS: js, ID: Session, Follows: Topic}
}

// Of is the same server for the session id, which follows a topic of its own.
func (s *Hub) Of(id string) *Hub {
	other := *s
	other.ID, other.Follows = id, "notifications.team."+id
	return &other
}

// LogConfig is the log under identity.
func (s *Hub) LogConfig(identity string) *nats.StreamConfig {
	return &nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: identity}}
}

// Bucket is the bucket of the name.
func (s *Hub) Bucket(t testing.TB, name string) nats.KeyValue {
	t.Helper()
	kv, err := s.JS.KeyValue(name)
	if err != nil {
		t.Fatal(err)
	}
	return kv
}

// Put stores value, or its JSON, under the session's key.
func (s *Hub) Put(t testing.TB, bucket string, value any) uint64 {
	t.Helper()
	raw, isRaw := value.([]byte)
	if !isRaw {
		var err error
		if raw, err = json.Marshal(value); err != nil {
			t.Fatal(err)
		}
	}
	revision, err := s.Bucket(t, bucket).Put(s.ID, raw)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// FollowsToo has the session follow topic beside Follows. stands is its consumer.
func (s *Hub) FollowsToo(t testing.TB, stands *nats.ConsumerInfo, topic string) {
	t.Helper()
	if stands == nil {
		t.Fatalf("%s has no consumer that can follow %s", s.ID, topic)
	}
	config := stands.Config
	config.FilterSubjects = bus.SessionConsumerFilters(bus.SessionOwnSubjects(s.ID), append(contracts.GithubSessionTopics(topic), s.Follows))
	if _, err := s.JS.UpdateConsumer(bus.Stream, &config); err != nil {
		t.Fatal(err)
	}
	s.Put(t, bus.InterestBucket, store.Interest{SessionID: s.ID, MachineID: Machine, UpdatedAt: 1, Topics: []string{s.Follows, topic}})
}

// PutInPieces stores value as the listener stores one that is longer than a message, and gives the
// keys of its pieces.
func (s *Hub) PutInPieces(t testing.TB, bucket string, value any) []string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), s.Admin, s.JS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	written, err := kvchunk.Write(testwait.Context(t), kv, s.ID, raw, nil, kvchunk.Layout{}, func(ctx context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
		return kv.PutWithin(ctx, s.ID, head)
	}, time.Now, slog.Default(), "record", nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("store a value in pieces: %+v, %v", written, err)
	}
	return written.Layout.Keys()
}

// Mail stores a message on each of subjects.
func (s *Hub) Mail(t testing.TB, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		if _, err := s.JS.Publish(subject, []byte(Words)); err != nil {
			t.Fatal(err)
		}
	}
}

// Consumer makes the session's consumer under name with the topics also beside the session's own, delivers
// what it gets and confirms the first confirmed of it.
func (s *Hub) Consumer(t testing.TB, name string, delivered, confirmed int, also ...string) {
	t.Helper()
	if _, err := s.JS.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: name, FilterSubjects: append([]string{s.Follows, s.Follows + ".too"}, also...), AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true, Metadata: consumernames.SessionNaming().Metadata(s.ID)}); err != nil {
		t.Fatal(err)
	}
	if delivered == 0 {
		return
	}
	reader, err := s.JS.PullSubscribe("", name, nats.Bind(bus.Stream, name))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := reader.Fetch(delivered, nats.Context(testwait.Context(t)))
	if err != nil || len(messages) != delivered {
		t.Fatalf("got %d messages, %v", len(messages), err)
	}
	for _, message := range messages[:confirmed] {
		if err := message.AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
}

// FixedName is the name of Session's consumer where no record gives another.
func FixedName(t testing.TB) string { return (&Hub{ID: Session}).FixedName(t) }

// FixedName is the name of the session's consumer where no record gives another.
func (s *Hub) FixedName(t testing.TB) string {
	t.Helper()
	name, valid := bus.SessionConsumerName(s.ID)
	if !valid {
		t.Fatal("the session's id names no consumer")
	}
	return name
}

// Seen stores that the listener last saw the session so long ago.
func (s *Hub) Seen(t testing.TB, ago time.Duration) {
	t.Helper()
	s.Put(t, bus.KnownSessionBucket, session.KnownSession{SessionID: s.ID, LastSeen: time.Now().Add(-ago).UnixMilli()})
}

// Note stores the listener's note of the session's place.
func (s *Hub) Note(t testing.TB, note bus.SessionResumeRecord) {
	t.Helper()
	raw, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.JS.Publish(bus.SessionResumeSubject(s.ID), raw); err != nil {
		t.Fatal(err)
	}
}
