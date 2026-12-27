//go:build natslive

// The helpers the scan arm's tests share: a rig whose stores fanouttest.Stores made and whose
// durables the operator made as provisioning does, with envoy_context_records and its source into
// ENVOY_NOTIFICATIONS, a stand-in of Cipher, the sources a test publishes as the test writer and
// the role-service stand-in, the heads it commits as the catch-up service does, and the reads of
// what a mailbox and a checkpoint hold, each at the stream's leader.

package scan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// project is the project of every test source and context.
const project = "INFRA"

// contextCap is the context cap the arms' copy writers keep.
const contextCap = 8

// world is a rig with fan-out's stores and the durables of partitions partitions, as its
// operator, its test writer and the role-service stand-in reach it, with a stand-in of Cipher.
type world struct {
	rig        *fanouttest.Rig
	partitions uint32
	// ops are the operator's connections, one to each store account, which may ask anything of its
	// JetStream: the reads at each stream's leader, the durables fan-out never creates, and filler's
	// removal.
	ops fanouttest.Operators
	// writer stores the test sources and filler; role is the role-service stand-in, which
	// publishes sender notices; heads writes contexts' heads into envoy_context_records as the
	// catch-up service writes them, which the bucket's source stores in ENVOY_NOTIFICATIONS.
	writer, role jetstream.JetStream
	heads        *fanouttest.Heads
	// notifications is ENVOY_NOTIFICATIONS' identity.
	notifications string
	cipher        *cipherStandIn
}

// startWorld starts a rig of options whose fan-out user reads through the durables of partitions
// partitions, on ENVOY_NOTIFICATIONS and on both buckets, makes fan-out's stores,
// envoy_context_records and its source, and each durable as provisioning does
// (scan.ConsumerConfig, scan.ReaderConsumerConfig), and starts the stand-in of Cipher, answering
// project with no repository.
func startWorld(t *testing.T, partitions uint32, options fanouttest.Options) *world {
	t.Helper()
	return startWorldOf(t, partitions, options, nil, fanouttest.ContextHeads)
}

// snapshotWorld is the options of a world whose case's claim rests on a snapshot and restore,
// which keeps its stores on disk (fanouttest.FileStoreSnapshot); every other world runs on memory.
var snapshotWorld = fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot}

// startWorldOf is startWorld from placement, a case's starting state of the stores, with
// envoy_context_records and its source made by heads.
func startWorldOf(t *testing.T, partitions uint32, options fanouttest.Options, placement nativeaccounts.Placement, heads func(testing.TB, fanouttest.Operators) *fanouttest.Heads) *world {
	t.Helper()
	var durables []string
	for p := range partitions {
		durables = append(durables, scan.Durable(p))
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: partitions, Placement: placement, StoreRoom: options.RigStoreRoom()})
	ops := rig.ConnectOperators(t, 0)
	options.Partitions = partitions
	fanouttest.Stores(t, ops, options)
	w := &world{
		rig:        rig,
		partitions: partitions,
		ops:        ops,
		writer:     jetStream(t, rig.Connect(t, 2, rig.Writer)),
		role:       jetStream(t, rig.Connect(t, 1, rig.RoleService)),
		cipher:     startCipher(t),
		heads:      heads(t, ops),
	}
	for p := range partitions {
		if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(p)); err != nil {
			t.Fatalf("create partition %d's durable: %v", p, err)
		}
	}
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	w.notifications = s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	return w
}

func jetStream(t *testing.T, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// config is holder's arm configuration on the world, with partition 0's authority writer reading
// project from the stand-in of Cipher each half second, and short contention and retry intervals.
func (w *world) config(holder string) scan.Config {
	return scan.Config{
		Partitions:   w.partitions,
		Holder:       holder,
		ContextCap:   contextCap,
		ScopePermits: native.ScopePermits,
		Authority: store.AuthorityConfig{
			Projects: []string{project}, CipherURL: w.cipher.url, CipherAccount: bearer("fanout"), Visibility: privateProjects{},
			PassEvery: 500 * time.Millisecond,
		},
		ContendEvery: 250 * time.Millisecond,
		RetryEvery:   100 * time.Millisecond,
	}
}

// pinnedThrough keeps both connections behind the same network faults: a pinned connection that
// bypasses the replica's proxy could confirm a registration while the replica is cut off.
func (w *world) pinnedThrough(t *testing.T, proxy *testnats.Proxy, cfg scan.Config) scan.Config {
	t.Helper()
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	return cfg
}

// replica is a running arm, on a connection of its own through proxy.
type replica struct {
	*scan.Arm
	holder string
	conn   *natsgo.Conn
	proxy  *testnats.Proxy
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
}

// startArm runs cfg's arm on a connection of its own through member, made with opts, until the
// test ends, it crashes or it drains.
func (w *world) startArm(t *testing.T, member int, cfg scan.Config, opts ...natsgo.Option) *replica {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member, opts...)
	arm, err := scan.New(conn, w.pinnedThrough(t, proxy, cfg))
	if err != nil {
		t.Fatalf("the arm of %s: %v", cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &replica{Arm: arm, holder: cfg.Holder, conn: conn, proxy: proxy, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- arm.Run(ctx) }()
	t.Cleanup(func() { r.crash(t) })
	return r
}

// stop ends the arm's run and waits for it.
func (r *replica) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	if err := testwait.Receive(t, "the arm of "+r.holder+" to end its run", r.done); err != nil {
		t.Errorf("the arm of %s ended its run with %v", r.holder, err)
	}
}

// crash ends the arm's run and closes its connection with no drain, as a replica that crashed
// leaves them: its owners commit nothing more, acknowledge nothing more, and their liveness keys
// age out. Its partitions are then drained on the closed connection, which writes nothing and only
// ends their intervals and readers, as the crashed process's end does: left running, each would
// retry its renewals and reader reads on the closed connection until the test binary ends.
func (r *replica) crash(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.conn.Close()
		r.stop(t)
		_ = r.Drain(context.Background())
	})
}

// drain ends the arm's run and drains it (scan.Arm.Drain), as a replica that was told to stop.
func (r *replica) drain(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.stop(t)
		if err := r.Drain(testnats.Context(t)); err != nil {
			t.Fatalf("drain the arm of %s: %v", r.holder, err)
		}
		r.conn.Close()
	})
}

func activatePartition(ctx context.Context, conn *natsgo.Conn, cfg scan.Config, partition uint32) (*scan.Partition, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*scan.Partition, error) {
		return scan.Activate(ctx, conn, cfg, partition)
	})
}

// startPartition activates partition of cfg on a connection of its own through member and runs
// it until the test ends, and returns it.
func (w *world) startPartition(t *testing.T, member int, cfg scan.Config, partition uint32) *scan.Partition {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), partition)
	if err != nil {
		t.Fatalf("activate partition %d as %s: %v", partition, cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "partition "+strconv.Itoa(int(partition))+"'s run to end", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("partition %d's run ended with %v", partition, err)
		}
		p.Close()
	})
	return p
}

// awaitOwned waits until arm runs every partition of the world.
func (w *world) awaitOwned(t *testing.T, arm *scan.Arm, what string) {
	t.Helper()
	want := make([]uint32, w.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, what, func() ([]uint32, bool) {
		owned := arm.Owned()
		return owned, slices.Equal(owned, want)
	})
}

// privateProjects is the authority writer's reader of each project's visibility the arms take:
// every project private.
type privateProjects struct{}

func (privateProjects) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// bearer is fan-out's account as the stand-in of Cipher takes it: any token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// cipherStandIn stands in for Cipher's GET /v1/project-repositories, answering each project's
// repositories in Cipher's own declaration of the body (wire.ProjectRepositoriesResponse), and
// counting the reads of each project.
type cipherStandIn struct {
	url string

	mu           sync.Mutex
	repositories map[string][]string
	reads        map[string]int
}

func startCipher(t *testing.T) *cipherStandIn {
	t.Helper()
	c := &cipherStandIn{repositories: map[string][]string{}, reads: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		project := r.URL.Query().Get("project")
		c.mu.Lock()
		repositories := slices.Clone(c.repositories[project])
		c.reads[project]++
		c.mu.Unlock()
		if repositories == nil {
			repositories = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: project, Repositories: repositories})
	}))
	t.Cleanup(server.Close)
	c.url = server.URL
	return c
}

// answer has the stand-in answer project's repositories from now on, and returns how often it has
// read project so far.
func (c *cipherStandIn) answer(project string, repositories ...string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.repositories[project] = repositories
	return c.reads[project]
}

// awaitReads waits until the stand-in has read project at least n times.
func (c *cipherStandIn) awaitReads(t *testing.T, project string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Cipher's stand-in to read %s %d times", project, n), func() (int, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.reads[project], c.reads[project] >= n
	})
}

// ctxN names a session's n-th context. A context's id is the hash of its scope
// (native.ContextID), so the rig gives a session's n-th context the scope person of the project
// and, past the first, a project of its own (contextProjects), and the helpers that take a context
// read its id from its number (contextOf).
func ctxN(n int) string {
	return strconv.Itoa(n)
}

// contextProjects are the projects of the scope of a session's context named n: the project,
// and past the first a project of n's own, so the scope permits every test source.
func contextProjects(t *testing.T, n string) []string {
	t.Helper()
	if n == ctxN(1) {
		return []string{project}
	}
	if _, err := strconv.Atoi(n); err != nil {
		t.Fatalf("%q names no context of a session", n)
	}
	return []string{project, "P" + n}
}

// contextOf is the id of session sid's context named n.
func contextOf(t *testing.T, sid, n string) string {
	t.Helper()
	ctx, err := native.ContextID(sid, native.ProjectScopePerson, false, contextProjects(t, n))
	if err != nil {
		t.Fatalf("the id of %s's context %s: %v", sid, n, err)
	}
	return ctx
}

// mailboxOf is session sid's mailbox in its context named n.
func mailboxOf(t *testing.T, sid, n string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatalf("the mailbox subject of %s/%s: %v", sid, n, err)
	}
	return subject
}

// sessionIn is a session id of the given prefix that native.FanoutPartition puts in partition of
// the world's partitions.
func (w *world) sessionIn(t *testing.T, prefix string, partition uint32) string {
	t.Helper()
	for n := range 10000 {
		sid := prefix + "_" + strconv.Itoa(n)
		if native.FanoutPartition(sid, w.partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session id of prefix %s falls in partition %d of %d", prefix, partition, w.partitions)
	return ""
}

// publish stores msg in ENVOY_NOTIFICATIONS as js and returns its sequence.
func (w *world) publish(t *testing.T, js jetstream.JetStream, msg *natsgo.Msg) uint64 {
	t.Helper()
	ack, err := js.PublishMsg(testnats.Context(t), msg)
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a source on %s: %+v, %v; want it in %s", msg.Subject, ack, err, bus.Stream)
	}
	return ack.Sequence
}

// register commits, as the catch-up service does, a registration of sid's context named n
// following topics, and returns the sequence at which the bucket's source stored its commit.
func (w *world) register(t *testing.T, sid, n string, topics ...string) uint64 {
	t.Helper()
	return w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, n)...).Register(topics...)
}

// topic stores, as the test writer, a source on subject and returns its sequence.
func (w *world) topic(t *testing.T, subject string) uint64 {
	t.Helper()
	return w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"topic"}`)})
}

// directMail stores, as the test writer, a source on sid's direct subject under the tests'
// project, which the core copies to each of sid's contexts, and returns its sequence.
func (w *world) directMail(t *testing.T, sid string) uint64 {
	t.Helper()
	return w.publish(t, w.writer, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Data: []byte(`{"test":"direct"}`)})
}

// wakeLane is the lane fan-out stores a wake of the tests' project on: its private one, since the
// arms read every project as private (privateProjects).
func wakeLane(t *testing.T) string {
	t.Helper()
	lane, err := listenerwire.ProjectWakeSubject(project, true)
	if err != nil {
		t.Fatalf("the private wake lane of %s: %v", project, err)
	}
	return lane
}

// notice publishes as the role-service stand-in so the fixture crosses its real account grant.
func (w *world) notice(t *testing.T, sid string) uint64 {
	t.Helper()
	return w.publish(t, w.role, &natsgo.Msg{Subject: contracts.KeptSessionSubjectPrefix + project + "." + sid, Data: fanouttest.SenderNotice(t, sid)})
}

// messagesOn is every message stream holds on subject, oldest first, read at the stream's leader.
func (w *world) messagesOn(t *testing.T, stream, subject string) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// copiedSources is the source sequence each copy in sid's mailbox in ctx names
// (Envoy-Source-Seq), in the mailbox's order; a marker names none and is left out.
func (w *world) copiedSources(t *testing.T, sid, ctx string) []uint64 {
	t.Helper()
	var out []uint64
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctx)) {
		header := natsgo.Header(msg.Header)
		seq := header.Get(native.HeaderSourceSeq)
		if seq == "" || header.Get(native.HeaderMarker) != "" {
			continue
		}
		n, err := strconv.ParseUint(seq, 10, 64)
		if err != nil {
			t.Fatalf("a copy in %s/%s names the source %q: %v", sid, ctx, seq, err)
		}
		out = append(out, n)
	}
	return out
}

// Content-free term markers are checked separately from the application's markers.
func (w *world) markers(t *testing.T, sid, ctx string) []string {
	t.Helper()
	var out []string
	for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctx))) {
		if kind := natsgo.Header(msg.Header).Get(native.HeaderMarker); kind != "" {
			out = append(out, kind)
		}
	}
	return out
}

// awaitCopies waits until sid's mailbox in ctx holds a copy of each source of want, once each and
// in that order, and nothing else.
func (w *world) awaitCopies(t *testing.T, what, sid, ctx string, want ...uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: the copies %v in %s's mailbox in its context %s", what, want, sid, ctx), func() ([]uint64, bool) {
		got := w.copiedSources(t, sid, ctx)
		return got, slices.Equal(got, want)
	})
}

// requireCopies fails the test unless sid's mailbox in ctx holds a copy of each source of want
// alone, once each and in that order.
func (w *world) requireCopies(t *testing.T, what, sid, ctx string, want ...uint64) {
	t.Helper()
	if got := w.copiedSources(t, sid, ctx); !slices.Equal(got, want) {
		t.Fatalf("%s: the mailbox of %s in %s holds copies of the sources %v, want %v", what, sid, ctx, got, want)
	}
}

// awaitMarker waits until sid's mailbox in ctx holds its registration marker.
func (w *world) awaitMarker(t *testing.T, sid, ctx string) {
	t.Helper()
	testwait.Until(t, "the registration marker in "+sid+"'s mailbox", func() ([]string, bool) {
		got := w.markers(t, sid, ctx)
		return got, slices.Equal(got, []string{native.MarkerRegistration})
	})
}

// checkpoint is partition's committed checkpoint, read at envoy_fanout's leader: its source
// sequence, 0 before the first.
func (w *world) checkpoint(t *testing.T, partition uint32) uint64 {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint.SourceSeq
}

// awaitCheckpoint waits until partition's checkpoint is at or past seq.
func (w *world) awaitCheckpoint(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("partition %d's checkpoint to pass %d", partition, seq), func() (uint64, bool) {
		got := w.checkpoint(t, partition)
		return got, got >= seq
	})
}

// requireCheckpoint fails the test unless partition's checkpoint is at want.
func (w *world) requireCheckpoint(t *testing.T, partition uint32, what string, want uint64) {
	t.Helper()
	if got := w.checkpoint(t, partition); got != want {
		t.Fatalf("%s: partition %d's checkpoint is at %d, want %d", what, partition, got, want)
	}
}

// consumers is the name of each consumer stream holds, in ascending order.
func (w *world) consumers(t *testing.T, stream string) []string {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	lister := s.ConsumerNames(testnats.Context(t))
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list %s's consumers: %v", stream, err)
	}
	slices.Sort(names)
	return names
}

// fillerSubject is the subject the filler of stream takes: a mailbox of a session no context of a
// test registers, or that session's direct subject.
func fillerSubject(t *testing.T, stream string) string {
	t.Helper()
	if stream == bus.Stream {
		return contracts.AgentSubject(project, "ses_filler")
	}
	return mailboxOf(t, "ses_filler", ctxN(1))
}

// fillUp stores filler in stream as the test writer until the stream refuses one byte more of it:
// messages of 1 KiB, then of 64 B, then of 1 B, each until the stream's byte limit refuses one, so
// the stream holds less room than any copy or marker takes, as other writers' messages fill it.
func (w *world) fillUp(t *testing.T, stream string) {
	t.Helper()
	subject := fillerSubject(t, stream)
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			ack, err := w.writer.Publish(testnats.Context(t), subject, make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, stream)
				}
				break
			}
			if ack.Stream != stream {
				t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, stream)
			}
		}
	}
}

// purgeFiller takes stream's filler away, as the operator, one message at a time by its sequence,
// since ENVOY_MAILBOXES refuses a purge: capacity returns.
func (w *world) purgeFiller(t *testing.T, stream string) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	for _, msg := range w.messagesOn(t, stream, fillerSubject(t, stream)) {
		if err := s.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", stream, msg.Sequence, err)
		}
	}
}
