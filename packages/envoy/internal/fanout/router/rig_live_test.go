//go:build natslive

// The helpers the router arm's tests share: a rig whose stores fanouttest.Stores made and whose
// durable the operator made as provisioning does, with envoy_context_records and its source into
// ENVOY_NOTIFICATIONS, a stand-in of Cipher, routers and owners each on a connection of its own,
// the sources a test publishes as the test writer, the heads it commits as the catch-up service
// does, and the reads of what a mailbox, a checkpoint and the router's durable hold, each at the
// stream's leader.

package router_test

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
	"github.com/sjawhar/envoy/internal/fanout/router"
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

// contextCap is the context cap the owners' copy writers keep.
const contextCap = 8

// The topics the tests' contexts follow.
const (
	alpha = "notifications.team.alpha"
	beta  = "notifications.team.beta"
	gamma = "notifications.team.gamma"
)

// hardLimit is ENVOY_MAILBOXES' byte limit in a test that fills the stream up.
const hardLimit = 1 << 20

// world is a rig with fan-out's stores and the router's durable, as its operator and its test
// writer reach it, with a stand-in of Cipher.
type world struct {
	rig        *fanouttest.Rig
	partitions uint32
	// ops are the operator's connections, one to each store account, which may ask anything of its
	// JetStream: the reads at each stream's leader, the durable fan-out never creates, and filler's
	// removal; writer stores the test sources and filler.
	ops    fanouttest.Operators
	writer jetstream.JetStream
	// heads writes contexts' heads into envoy_context_records as the catch-up service writes them,
	// which the bucket's source stores in ENVOY_NOTIFICATIONS.
	heads *fanouttest.Heads
	// notifications is ENVOY_NOTIFICATIONS' identity.
	notifications string
	cipher        *cipherStandIn
	// livenessEvery is each owner's renewal interval on the world's liveness bucket
	// (fanouttest.Options.LivenessEvery).
	livenessEvery time.Duration
}

// startWorld starts a rig of options whose fan-out user reads through the router's durable and the
// reader durables of partitions partitions, makes fan-out's stores, envoy_context_records and its
// source, and each durable as provisioning does (router.ConsumerConfig,
// scan.ReaderConsumerConfig), and starts the stand-in of Cipher, answering project with no
// repository.
func startWorld(t *testing.T, partitions uint32, options fanouttest.Options) *world {
	t.Helper()
	return startWorldOf(t, partitions, options, nil)
}

// snapshotWorld is the options of a world whose case's claim rests on a snapshot and restore,
// which keeps its stores on disk (fanouttest.FileStoreSnapshot); every other world runs on memory.
var snapshotWorld = fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot}

// startWorldOf is startWorld from placement, a case's starting state of the stores.
func startWorldOf(t *testing.T, partitions uint32, options fanouttest.Options, placement nativeaccounts.Placement) *world {
	t.Helper()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: []string{router.Durable()}, Partitions: partitions, Placement: placement, StoreRoom: options.RigStoreRoom()})
	ops := rig.ConnectOperators(t, 0)
	options.Partitions = partitions
	fanouttest.Stores(t, ops, options)
	heads := fanouttest.ContextHeads(t, ops)
	w := &world{
		rig:           rig,
		partitions:    partitions,
		ops:           ops,
		writer:        jetStream(t, rig.Connect(t, 2, rig.Writer)),
		heads:         heads,
		cipher:        startCipher(t),
		livenessEvery: options.LivenessEvery(),
	}
	if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, router.ConsumerConfig()); err != nil {
		t.Fatalf("create the router's durable: %v", err)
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
// project from the stand-in of Cipher each second, short contention, retry and route intervals,
// and the renewal interval of the world's liveness age.
func (w *world) config(holder string) router.Config {
	return router.Config{
		Config: scan.Config{
			Partitions:   w.partitions,
			Holder:       holder,
			ContextCap:   contextCap,
			ScopePermits: native.ScopePermits,
			Authority: store.AuthorityConfig{
				Projects: []string{project}, CipherURL: w.cipher.url, CipherAccount: bearer("fanout"), Visibility: privateProjects{},
				PassEvery: time.Second,
			},
			LivenessEvery: w.livenessEvery,
			ContendEvery:  250 * time.Millisecond,
			RetryEvery:    100 * time.Millisecond,
		},
		RouteWait: time.Second,
	}
}

// pinnedThrough keeps both connections behind the same network faults: a pinned connection that
// bypasses the replica's proxy could confirm a registration while the replica is cut off.
func (w *world) pinnedThrough(t *testing.T, proxy *testnats.Proxy, cfg router.Config) router.Config {
	t.Helper()
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	return cfg
}

// running is a router, an owner or an arm running on a connection of its own until the test ends,
// it crashes or it drains; an arm's or owners' connection runs through proxy.
type running struct {
	what   string
	conn   *natsgo.Conn
	proxy  *testnats.Proxy
	cancel context.CancelFunc
	done   chan error
	runs   int
	once   sync.Once
	drain  func(context.Context) error
}

// start runs each of loops on conn until stop, each answering why it ended into done.
func start(t *testing.T, what string, conn *natsgo.Conn, drain func(context.Context) error, loops ...func(context.Context) error) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{what: what, conn: conn, cancel: cancel, done: make(chan error, len(loops)), runs: len(loops), drain: drain}
	for _, loop := range loops {
		go func() { r.done <- loop(ctx) }()
	}
	t.Cleanup(func() { r.crash(t) })
	return r
}

// stop ends each loop and waits for it.
func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	for range r.runs {
		if err := testwait.Receive(t, r.what+" to end its run", r.done); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("%s ended its run with %v", r.what, err)
		}
	}
}

// requireRunning fails the test at once where a loop of r has ended, naming why: a wait for what
// only a running loop does then ends without waiting out its bound.
func (r *running) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.done:
		// stop receives once for each loop.
		r.done <- err
		t.Fatalf("%s ended its run with %v", r.what, err)
	default:
	}
}

// crash closes the connection and ends each loop, as a replica that crashed leaves them: on the
// closed connection it commits and acknowledges nothing more, and its liveness keys age out. It is
// then drained there, which writes nothing and only ends its goroutines, as the crashed process's
// end does: left running, its renewals would go on retrying on the closed connection until the
// test binary ends.
func (r *running) crash(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.conn.Close()
		r.stop(t)
		_ = r.drain(context.Background())
	})
}

// drained ends each loop and drains, as a replica that was told to stop.
func (r *running) drained(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.stop(t)
		if err := r.drain(testnats.Context(t)); err != nil {
			t.Fatalf("drain %s: %v", r.what, err)
		}
		r.conn.Close()
	})
}

func activateOwner(ctx context.Context, conn *natsgo.Conn, cfg router.Config, partition uint32) (*router.Owner, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*router.Owner, error) {
		return router.ActivateOwner(ctx, conn, cfg, partition)
	})
}

func activateRouter(ctx context.Context, conn *natsgo.Conn, cfg router.Config) (*router.Router, error) {
	return fanouttest.Activate(ctx, func(ctx context.Context) (*router.Router, error) {
		return router.ActivateRouter(ctx, conn, cfg)
	})
}

// startRouter acquires the router as cfg's holder on a connection of its own through member and
// runs it.
func (w *world) startRouter(t *testing.T, member int, cfg router.Config) (*router.Router, *running) {
	t.Helper()
	conn, _ := w.rig.ConnectFanout(t, member)
	r, err := activateRouter(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("acquire the router as %s: %v", cfg.Holder, err)
	}
	t.Cleanup(r.Close)
	return r, start(t, "the router of "+cfg.Holder, conn, r.Drain, r.Run)
}

// startOwners activates each of partitions, every partition of the world for none, as cfg's holder
// on one connection of its own through member, and runs each owner.
func (w *world) startOwners(t *testing.T, member int, cfg router.Config, partitions ...uint32) ([]*router.Owner, *running) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	return w.startOwnersOn(t, conn, proxy, cfg, partitions...)
}

// startOwnersOn is startOwners on conn, a connection through proxy.
func (w *world) startOwnersOn(t *testing.T, conn *natsgo.Conn, proxy *testnats.Proxy, cfg router.Config, partitions ...uint32) ([]*router.Owner, *running) {
	t.Helper()
	if len(partitions) == 0 {
		for p := range w.partitions {
			partitions = append(partitions, p)
		}
	}
	cfg = w.pinnedThrough(t, proxy, cfg)
	var owners []*router.Owner
	var loops []func(context.Context) error
	for _, p := range partitions {
		o, err := activateOwner(testnats.Context(t), conn, cfg, p)
		if err != nil {
			t.Fatalf("activate partition %d as %s: %v", p, cfg.Holder, err)
		}
		t.Cleanup(o.Close)
		owners = append(owners, o)
		loops = append(loops, o.Run)
	}
	drain := func(ctx context.Context) error {
		var errs []error
		for _, o := range owners {
			errs = append(errs, o.Drain(ctx))
		}
		return errors.Join(errs...)
	}
	r := start(t, "the owners of "+cfg.Holder, conn, drain, loops...)
	r.proxy = proxy
	return owners, r
}

// startArm runs cfg's arm on a connection of its own through member. Once the test ends and the
// arm has crashed, its router and owners are drained too, which on the closed connection only
// stops their intervals.
func (w *world) startArm(t *testing.T, member int, cfg router.Config) (*router.Arm, *running) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	arm, err := router.New(conn, w.pinnedThrough(t, proxy, cfg))
	if err != nil {
		t.Fatalf("the arm of %s: %v", cfg.Holder, err)
	}
	t.Cleanup(func() { _ = arm.Drain(context.Background()) })
	r := start(t, "the arm of "+cfg.Holder, conn, arm.Drain, arm.Run)
	r.proxy = proxy
	return arm, r
}

// privateProjects is the authority writer's reader of each project's visibility the owners take:
// every project private.
type privateProjects struct{}

func (privateProjects) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// bearer is fan-out's account as the stand-in of Cipher takes it: any token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// cipherStandIn stands in for Cipher's GET /v1/project-repositories, answering each project with
// repositories, none where a test names none, in Cipher's own declaration of the body
// (wire.ProjectRepositoriesResponse).
type cipherStandIn struct{ url string }

func startCipher(t *testing.T, repositories ...string) *cipherStandIn {
	t.Helper()
	answer := append([]string{}, repositories...)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: r.URL.Query().Get("project"), Repositories: answer})
	}))
	t.Cleanup(server.Close)
	return &cipherStandIn{url: server.URL}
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

// publish stores msg in ENVOY_NOTIFICATIONS as the test writer and returns its sequence.
func (w *world) publish(t *testing.T, msg *natsgo.Msg) uint64 {
	t.Helper()
	ack, err := w.writer.PublishMsg(testnats.Context(t), msg)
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

// topic stores a source on subject and returns its sequence.
func (w *world) topic(t *testing.T, subject string) uint64 {
	t.Helper()
	return w.publish(t, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"topic"}`)})
}

// directMail stores a source on sid's direct subject under the tests' project, which the core
// copies to each of sid's contexts, and returns its sequence.
func (w *world) directMail(t *testing.T, sid string) uint64 {
	t.Helper()
	return w.publish(t, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Data: []byte(`{"test":"direct"}`)})
}

// wakeLane is the lane fan-out stores a wake of the tests' project on: its private one, since the
// owners read every project as private (privateProjects).
func wakeLane(t *testing.T) string {
	t.Helper()
	lane, err := listenerwire.ProjectWakeSubject(project, true)
	if err != nil {
		t.Fatalf("the private wake lane of %s: %v", project, err)
	}
	return lane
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

// checkpointOf is the checkpoint of partition, listenerwire.RouterSlot for the router's, read at
// envoy_fanout's leader: its source sequence, 0 before the first.
func (w *world) checkpointOf(t *testing.T, partition uint32) uint64 {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the checkpoint %s at the leader: %v", key, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode the checkpoint %s: %v", key, err)
	}
	return checkpoint.SourceSeq
}

// awaitCheckpoint waits until partition's checkpoint, listenerwire.RouterSlot for the router's, is
// at or past seq.
func (w *world) awaitCheckpoint(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the checkpoint %s to pass %d", listenerwire.CheckpointKey(partition), seq), func() (uint64, bool) {
		got := w.checkpointOf(t, partition)
		return got, got >= seq
	})
}

// ackFloor is the last source of ENVOY_NOTIFICATIONS at and below which the router's durable holds
// every delivery acknowledged.
func (w *world) ackFloor(t *testing.T) uint64 {
	t.Helper()
	c, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, router.Durable())
	if err != nil {
		t.Fatalf("read the router's durable: %v", err)
	}
	info, err := c.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read the router's durable: %v", err)
	}
	return info.AckFloor.Stream
}

// awaitAckFloor waits until the router's durable holds every source through seq acknowledged.
func (w *world) awaitAckFloor(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the router's durable to hold every source through %d acknowledged", seq), func() (uint64, bool) {
		got := w.ackFloor(t)
		return got, got >= seq
	})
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

// route sends route to partition's owner as fan-out's storage user, on a connection of its own,
// and answers the owner's confirmation.
func (w *world) route(t *testing.T, partition uint32, route router.Route) router.Confirmation {
	t.Helper()
	conn, _ := w.rig.ConnectFanout(t, 0)
	body, err := json.Marshal(route)
	if err != nil {
		t.Fatalf("encode the route: %v", err)
	}
	msg, err := conn.RequestWithContext(testnats.Context(t), router.RouteSubject(partition), body)
	if err != nil {
		t.Fatalf("route %+v to partition %d: %v", route, partition, err)
	}
	var answer router.Confirmation
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		t.Fatalf("partition %d's owner answered %q: %v", partition, msg.Data, err)
	}
	return answer
}

// fillerSubject is the subject ENVOY_MAILBOXES' filler takes: a mailbox of a session no context of
// a test registers.
func fillerSubject(t *testing.T) string {
	t.Helper()
	return mailboxOf(t, "ses_filler", ctxN(1))
}

// fillUp stores filler in ENVOY_MAILBOXES as the test writer until the stream refuses one byte more
// of it: messages of 1 KiB, then of 64 B, then of 1 B, each until the stream's byte limit refuses
// one, so the stream holds less room than any copy or marker takes, as other writers' messages fill
// it.
func (w *world) fillUp(t *testing.T) {
	t.Helper()
	subject := fillerSubject(t)
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			ack, err := w.writer.Publish(testnats.Context(t), subject, make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, native.MailboxStream)
				}
				break
			}
			if ack.Stream != native.MailboxStream {
				t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, native.MailboxStream)
			}
		}
	}
}

// purgeFiller takes ENVOY_MAILBOXES' filler away, as the operator, one message at a time by its
// sequence, since the stream refuses a purge: capacity returns.
func (w *world) purgeFiller(t *testing.T) {
	t.Helper()
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	for _, msg := range w.messagesOn(t, native.MailboxStream, fillerSubject(t)) {
		if err := s.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", native.MailboxStream, msg.Sequence, err)
		}
	}
}
