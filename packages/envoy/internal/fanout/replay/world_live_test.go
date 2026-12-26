//go:build natslive

package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The model's names, as the replay gives them to the arms. Contexts O and N are session s1's,
// R is session s2's; N's scope is wider than O's. Topic A and B are plain topics, D is direct mail
// to s1, and G is a repository's events, whose authority in force maps the repository to project
// P, R's scope.
const (
	project  = "INFRA"
	projectN = "INFRAN"
	projectP = "PROJP"
	topicA   = "notifications.team.alpha"
	topicB   = "notifications.team.beta"
	// subjectG is the subject of the repository acme/widget's events, which G names.
	subjectG = "notifications.github.acme.widget.push"
	topicG   = "notifications.github.acme.widget.>"
	repoG    = "acme/widget"
)

// sessionOf is the session of each model context.
var sessionOf = map[string]string{"O": "ses_s1", "N": "ses_s1", "R": "ses_s2"}

// projectsOf are the projects of each model context's scope: N's names one more than O's.
var projectsOf = map[string][]string{"O": {project}, "N": {project, projectN}, "R": {projectP}}

// modelContexts are the model's contexts in its COPY_ORDER.
var modelContexts = []string{"O", "N", "R"}

// subjectOf is the arm's subject of a model topic, and topicOf the topic a context follows for it.
func subjectOf(topic string) string {
	switch topic {
	case "A":
		return topicA
	case "B":
		return topicB
	case "G":
		return subjectG
	case "D":
		return contracts.AgentSubject(project, sessionOf["O"])
	}
	return ""
}

func topicOf(topic string) string {
	if topic == "G" {
		return topicG
	}
	return subjectOf(topic)
}

// contextID is the id of model context c.
func contextID(t testing.TB, c string) string {
	t.Helper()
	ctx, err := native.ContextID(sessionOf[c], native.ProjectScopePerson, false, projectsOf[c])
	if err != nil {
		t.Fatalf("the id of context %s: %v", c, err)
	}
	return ctx
}

// mailboxOf is model context c's session mailbox subject.
func mailboxOf(t testing.TB, c string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sessionOf[c], contextID(t, c))
	if err != nil {
		t.Fatalf("the mailbox of context %s: %v", c, err)
	}
	return subject
}

// world is one trace's world on its rig: fan-out's stores, envoy_context_records and its source,
// the arm's durable as provisioning makes it, the catch-up stand-in that writes contexts' heads,
// the test writer of sources and a stand-in of Cipher.
type world struct {
	t   *testing.T
	rig *fanouttest.Rig
	// ops are the operator's connections, one to each store account, which may ask anything of its
	// JetStream and make the reads at each stream's leader.
	ops    fanouttest.Operators
	writer jetstream.JetStream
	heads  *fanouttest.Heads
	// contexts are the catch-up stand-in's writers of each model context's head, made at its first
	// registration.
	contexts map[string]*fanouttest.HeadContext
	cipher   *cipherStandIn
	// durable is the arm's durable on ENVOY_NOTIFICATIONS, which a restore of the stream brings
	// back as provisioning made it.
	durable jetstream.ConsumerConfig
	// fault arms a row's fault on a model term's storage proxy as the term's acquisition connects,
	// before its first read through it; nil where the row has none.
	fault      func(term int, proxy *testnats.Proxy)
	logs       logtest.Recorder
	clockFloor time.Time
	retained   *retainedRouterDiagnostic
}

// startWorld makes a trace's world on r, which holds no stream, for an arm whose durable is
// durable, with the reader durables of its one partition on envoy_presence and
// envoy_session_positions.
func startWorld(t *testing.T, r *rig, durable jetstream.ConsumerConfig) *world {
	t.Helper()
	ops := r.ConnectOperators(t, 0)
	r.streams = []string{store.ContextRecordsStream}
	for _, s := range fanouttest.Stores(t, ops, fanouttest.Options{Partitions: 1}) {
		r.streams = append(r.streams, s.Name())
	}
	w := &world{
		t: t, rig: r.Rig, ops: ops, writer: jetStream(t, r.Connect(t, 2, r.Writer)),
		heads: fanouttest.ContextHeads(t, ops), contexts: map[string]*fanouttest.HeadContext{},
		cipher: startCipher(t), durable: durable,
	}
	if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, durable); err != nil {
		t.Fatalf("create the arm's durable %s: %v", durable.Durable, err)
	}
	return w
}

// rig is a cluster that replays one trace at a time (rigs.take).
type rig struct {
	*fanouttest.Rig
	// streams are the streams the last world on the rig made (startWorld): fan-out's stores and
	// envoy_context_records, every stream a trace writes, the restores' included, so their
	// accounts are each account a trace can leave a stream in.
	streams []string
}

// Startup failures belong to the trace; pooled resources must survive until the arm ends.
type rigLifetime struct {
	*testing.T
	owner *testing.T
}

func (l *rigLifetime) Cleanup(clean func()) {
	l.owner.Cleanup(func() {
		l.T = l.owner
		clean()
	})
}

// rigs are the rigs of an arm's test. A cluster's start is most of a short trace's time, so the
// rig of a trace that passed serves a later one, emptied (rig.empty) to hold what a new rig holds.
type rigs struct {
	// A pooled cluster must outlive every trace, including the trace that starts it.
	owner   *testing.T
	durable string
	mu      sync.Mutex
	idle    []*rig
}

// newRigs are rigs that end with owner, for an arm whose durable is durable.
func newRigs(owner *testing.T, durable jetstream.ConsumerConfig) *rigs {
	return &rigs{owner: owner, durable: durable.Durable}
}

// take hands t a rig no other trace holds, emptied, and takes it back once t has ended, unless t
// failed, which can leave a rig in any state.
func (p *rigs) take(t *testing.T) *rig {
	t.Helper()
	p.mu.Lock()
	var r *rig
	if n := len(p.idle); n > 0 {
		r, p.idle = p.idle[n-1], p.idle[:n-1]
	}
	p.mu.Unlock()
	if r == nil {
		lifetime := &rigLifetime{T: t, owner: p.owner}
		r = &rig{Rig: fanouttest.StartRig(lifetime, fanouttest.RigConfig{Durables: []string{p.durable}, Partitions: 1})}
	} else {
		r.empty(t)
	}
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.idle = append(p.idle, r)
	})
	return r
}

// empty deletes every stream of each account the last world made a stream in, with the
// consumers, sources and recovery records each held. It fails t unless r then holds what a new rig
// holds before its stores: no client connection on any member, so no owner, router, watcher or
// proxy of an earlier trace is left to act, and, once every member has applied the deletes, no
// stream in those accounts.
func (r *rig) empty(t *testing.T) {
	t.Helper()
	for i, server := range r.Servers {
		testwait.Until(t, fmt.Sprintf("member %d to hold no client connection of the trace before", i), func() (int, bool) {
			connz, err := server.Connz()
			if err != nil {
				t.Fatalf("list member %d's client connections: %v", i, err)
			}
			return connz.Total, connz.Total == 0
		})
	}
	ops := r.ConnectOperators(t, 0)
	ctx := testnats.Context(t)
	accounts := r.accounts(ops)
	for _, js := range accounts {
		for _, stream := range streamNames(t, js) {
			if err := js.DeleteStream(ctx, stream); err != nil {
				t.Fatalf("delete %s, which the trace before left: %v", stream, err)
			}
		}
	}
	r.AwaitMetaApplied(t)
	for _, js := range accounts {
		if left := streamNames(t, js); len(left) > 0 {
			t.Fatalf("a store account still holds %v once every member applied their deletes", left)
		}
	}
}

// accounts are the JetStream of ops in each account a stream of r's last world is in.
func (r *rig) accounts(ops fanouttest.Operators) []jetstream.JetStream {
	var out []jetstream.JetStream
	for _, stream := range r.streams {
		if js := ops.JetStream(stream); !slices.Contains(out, js) {
			out = append(out, js)
		}
	}
	return out
}

// streamNames are the names of the streams of js's account, in name order.
func streamNames(t *testing.T, js jetstream.JetStream) []string {
	t.Helper()
	names := js.StreamNames(testnats.Context(t))
	var out []string
	for name := range names.Name() {
		out = append(out, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the streams of a store account: %v", err)
	}
	slices.Sort(out)
	return out
}

// inventory is every stream of each account a stream of w is in, on r, and each stream's
// consumers, each with its configuration and state, in name order: what w holds when it starts.
// Each world draws its stream identities anew, so each reads as <identity>.
func inventory(t *testing.T, w *world, r *rig) string {
	t.Helper()
	ctx := testnats.Context(t)
	var b strings.Builder
	for _, js := range r.accounts(w.ops) {
		for _, name := range streamNames(t, js) {
			s, err := js.Stream(ctx, name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			info := s.CachedInfo()
			cfg := info.Config
			cfg.Metadata = maps.Clone(cfg.Metadata)
			if _, ok := cfg.Metadata[bus.StreamIDMetadataKey]; ok {
				cfg.Metadata[bus.StreamIDMetadataKey] = "<identity>"
			}
			config, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			st := info.State
			fmt.Fprintf(&b, "stream %s %s\n  messages %d, first %d, last %d, deleted %d, subjects %d, consumers %d\n",
				name, config, st.Msgs, st.FirstSeq, st.LastSeq, st.NumDeleted, st.NumSubjects, st.Consumers)
			consumers := s.ListConsumers(ctx)
			var lines []string
			for c := range consumers.Info() {
				config, err := json.Marshal(c.Config)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, fmt.Sprintf("  consumer %s %s\n    delivered %d/%d, acknowledged %d/%d, pending %d, waiting %d, unacknowledged %d, redelivered %d\n",
					c.Name, config, c.Delivered.Consumer, c.Delivered.Stream, c.AckFloor.Consumer, c.AckFloor.Stream,
					c.NumPending, c.NumWaiting, c.NumAckPending, c.NumRedelivered))
			}
			if err := consumers.Err(); err != nil {
				t.Fatalf("list %s's consumers: %v", name, err)
			}
			slices.Sort(lines)
			b.WriteString(strings.Join(lines, ""))
		}
	}
	return b.String()
}

// A rig a trace used starts the next trace's world as a new rig does: after a trace that restored
// both streams, restarted the owner and held its connections, the world made on the emptied rig
// holds the streams and consumers, each configured and in the state, of a world on a new rig.
func TestARigATraceUsedStartsTheNextWorldAsANewRigDoes(t *testing.T) {
	trace := traces(t, "restartTrace")[0]
	for _, kind := range []string{"scan", "router"} {
		t.Run(kind, func(t *testing.T) {
			rigs := newRigs(t, durableOf(kind))
			var used *rig
			if !t.Run("trace", func(t *testing.T) {
				used = rigs.take(t)
				replayStates(t, kind, trace.Name, traceStates(t, trace), used, nil)
			}) {
				return
			}
			again := rigs.take(t)
			if again != used {
				t.Fatal("the trace's rig did not serve again once the trace passed")
			}
			reused := inventory(t, startWorld(t, again, durableOf(kind)), again)
			other := newRigs(t, durableOf(kind)).take(t)
			fresh := inventory(t, startWorld(t, other, durableOf(kind)), other)
			if reused != fresh {
				t.Fatalf("the world on the rig the trace used starts as\n%s\nand on a new rig as\n%s", reused, fresh)
			}
		})
	}
}

func TestARigOutlivesItsFirstTraceAndIsolatesParallelTraces(t *testing.T) {
	var left, right *rig
	t.Run("owner", func(t *testing.T) {
		rigs := newRigs(t, durableOf("scan"))
		var first *rig
		if !t.Run("first", func(t *testing.T) {
			first = rigs.take(t)
			startWorld(t, first, durableOf("scan")).publish("A")
		}) {
			return
		}
		t.Run("consumers", func(t *testing.T) {
			left = rigs.take(t)
			w := startWorld(t, left, durableOf("scan"))
			w.publish("A")
			t.Cleanup(func() {
				if got := len(w.messagesOn(bus.Stream, topicA)); got != 1 {
					t.Errorf("the first consumer's source stream holds %d messages, want 1", got)
				}
			})
			t.Run("parallel", func(t *testing.T) {
				t.Parallel()
				right = rigs.take(t)
				if left == right {
					t.Fatal("active traces acquired the same rig")
				}
				w := startWorld(t, right, durableOf("scan"))
				w.publish("A")
				w.publish("A")
				if got := len(w.messagesOn(bus.Stream, topicA)); got != 2 {
					t.Fatalf("the parallel trace's source stream holds %d messages, want 2", got)
				}
			})
		})
		if left == nil || right == nil {
			t.Fatal("a parallel trace acquired no rig")
		}
		if left != first && right != first {
			t.Fatal("neither later trace reused the first trace's rig")
		}
		for _, r := range []*rig{left, right} {
			for i, server := range r.Servers {
				if _, err := os.Stat(server.StoreDir()); err != nil {
					t.Fatalf("member %d's store did not outlive its traces: %v", i, err)
				}
				testwait.Until(t, fmt.Sprintf("member %d's trace connections to close before owner cleanup", i), func() (int, bool) {
					connz, err := server.Connz()
					if err != nil {
						t.Fatalf("member %d stopped before its owner's cleanup: %v", i, err)
					}
					return connz.Total, connz.Total == 0
				})
			}
		}
	})
	for _, r := range []*rig{left, right} {
		if r != nil {
			requireRigCleaned(t, r)
		}
	}
}

func TestARigStartupFailureEndsOnlyItsTrace(t *testing.T) {
	const childEnv = "ENVOY_REPLAY_RIG_STARTUP_FAILURE"
	if os.Getenv(childEnv) != "1" {
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], time.Minute, "^"+t.Name()+"$", childEnv+"=1")
		output := stdout + stderr
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("the child did not report a normal test failure: %v\n%s", err, output)
		}
		for _, want := range []string{
			"make the server's directory:",
			"--- FAIL: " + t.Name() + "/owner/traces/startup ",
			"--- PASS: " + t.Name() + "/owner/survivor ",
			"the pooled rig was cleaned after its owner exited",
		} {
			if !strings.Contains(output, want) {
				t.Errorf("the child output lacks %q:\n%s", want, output)
			}
		}
		if strings.Contains(output, "panic:") || strings.Contains(output, "subtest may have called FailNow on a parent test") {
			t.Fatalf("the startup failure escaped its trace:\n%s", output)
		}
		return
	}
	badParent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badParent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var seeded *rig
	t.Run("owner", func(t *testing.T) {
		rigs := newRigs(t, durableOf("scan"))
		seeded = rigs.take(t)
		conn := seeded.Connect(t, 0, seeded.Writer)
		previous, present := os.LookupEnv("TEST_TMPDIR")
		if err := os.Setenv("TEST_TMPDIR", badParent); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			var err error
			if present {
				err = os.Setenv("TEST_TMPDIR", previous)
			} else {
				err = os.Unsetenv("TEST_TMPDIR")
			}
			if err != nil {
				t.Errorf("restore TEST_TMPDIR: %v", err)
			}
		})
		t.Run("traces", func(t *testing.T) {
			t.Run("startup", func(t *testing.T) {
				t.Parallel()
				rigs.take(t)
				t.Fatal("rig startup accepted a file as its temporary directory's parent")
			})
		})
		t.Run("survivor", func(t *testing.T) {
			if err := conn.Flush(); err != nil {
				t.Fatalf("the failed startup closed the active consumer's connection: %v", err)
			}
			for i, server := range seeded.Servers {
				if _, err := server.Connz(); err != nil {
					t.Fatalf("the failed startup stopped member %d of the active consumer's rig: %v", i, err)
				}
			}
		})
	})
	if seeded == nil {
		t.Fatal("the seed trace acquired no rig")
	}
	requireRigCleaned(t, seeded)
	t.Log("the pooled rig was cleaned after its owner exited")
}

func requireRigCleaned(t *testing.T, r *rig) {
	t.Helper()
	for i, server := range r.Servers {
		if _, err := server.Connz(); err == nil {
			t.Errorf("member %d is still running after its owner's cleanup", i)
		}
		if _, err := os.Stat(server.StoreDir()); !os.IsNotExist(err) {
			t.Errorf("member %d's store remains after its owner's cleanup: %v", i, err)
		}
	}
}

func jetStream(t testing.TB, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// headsOf is the catch-up stand-in's writer of context c's head.
func (w *world) headsOf(c string) *fanouttest.HeadContext {
	if h, ok := w.contexts[c]; ok {
		return h
	}
	h := w.heads.Context(sessionOf[c], native.ProjectScopePerson, false, projectsOf[c]...)
	w.contexts[c] = h
	return h
}

// register commits, as catch-up does, a registration of context c following the model's topics,
// and returns the sequence at which the bucket's source stored the commit.
func (w *world) register(c string, topics []string) uint64 {
	var follows []string
	for _, topic := range topics {
		follows = append(follows, topicOf(topic))
	}
	return w.headsOf(c).Register(follows...)
}

// publish stores, as the test writer, a source of model topic on its subject and returns its
// sequence. A source of G is a GitHub event that names repoG, the repository whose set in force
// fan-out decides it by.
func (w *world) publish(topic string) uint64 {
	w.t.Helper()
	subject := subjectOf(topic)
	data := []byte(`{"test":"replay"}`)
	if topic == "G" {
		data = fanouttest.GitHubEvent(w.t, subject, fanouttest.RepositoryPayload(repoG))
	}
	ack, err := w.writer.Publish(testnats.Context(w.t), subject, data)
	if err != nil || ack.Stream != bus.Stream {
		w.t.Fatalf("store a source on %s: %+v, %v; want it in %s", subject, ack, err, bus.Stream)
	}
	return ack.Sequence
}

// messagesOn is every message stream holds on subject, oldest first, read at the stream's leader.
func (w *world) messagesOn(stream, subject string) []bus.SubjectMessage {
	w.t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(w.t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			w.t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// last is the newest message stream holds on subject, read at the stream's leader; false with none.
func (w *world) last(stream, subject string) (bus.SubjectMessage, bool) {
	w.t.Helper()
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(w.t), stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		w.t.Fatalf("read the newest message of %s on %s at the leader: %v", stream, subject, err)
	}
	return msg, true
}

// stateStream is envoy_fanout's stream.
const stateStream = "KV_" + topology.FanoutStateBucket

// stateKey is the newest value of key of envoy_fanout and its revision, read at the leader; false
// where the key holds none.
func (w *world) stateKey(key string) ([]byte, uint64, bool) {
	msg, ok := w.last(stateStream, "$KV."+topology.FanoutStateBucket+"."+key)
	if !ok || natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return nil, 0, false
	}
	return msg.Data, msg.Sequence, true
}

func (w *world) checkpoint() (listenerwire.FanoutCheckpoint, uint64) {
	w.t.Helper()
	data, revision, ok := w.stateKey(listenerwire.CheckpointKey(0))
	if !ok {
		w.t.Fatal("partition 0 has no checkpoint")
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
	if err != nil {
		w.t.Fatalf("decode partition 0's checkpoint: %v", err)
	}
	return checkpoint, revision
}

func (w *world) points() map[string]bus.SubjectMessage {
	w.t.Helper()
	prefix := "$KV." + topology.FanoutStateBucket + "."
	status, err := w.ops.Leader(stateStream).StreamStatus(testnats.Context(w.t), stateStream, prefix+"point.0.>")
	if err != nil {
		w.t.Fatalf("list partition 0's recovery points: %v", err)
	}
	points := make(map[string]bus.SubjectMessage, len(status.Subjects))
	for subject := range status.Subjects {
		msg, ok := w.last(stateStream, subject)
		if !ok {
			w.t.Fatalf("the listed recovery point %s is absent", subject)
		}
		points[strings.TrimPrefix(subject, prefix)] = msg
	}
	return points
}

// streamInfo is stream's information, read at its leader.
func (w *world) streamInfo(stream string) *jetstream.StreamInfo {
	w.t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(w.t), stream)
	if err != nil {
		w.t.Fatalf("read %s: %v", stream, err)
	}
	return s.CachedInfo()
}

// identity is stream's identity, from its metadata.
func (w *world) identity(stream string) string {
	return w.streamInfo(stream).Config.Metadata[bus.StreamIDMetadataKey]
}

// ackFloor is the stream sequence of the arm's durable's acknowledgement floor.
func (w *world) ackFloor() uint64 {
	w.t.Helper()
	c, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(w.t), bus.Stream, w.durable.Durable)
	if err != nil {
		w.t.Fatalf("read the arm's durable %s: %v", w.durable.Durable, err)
	}
	info, err := c.Info(testnats.Context(w.t))
	if err != nil {
		w.t.Fatalf("read the arm's durable %s: %v", w.durable.Durable, err)
	}
	return info.AckFloor.Stream
}

// expire deletes the mailbox message at seq, as its Nats-TTL expires it.
func (w *world) expire(seq uint64) {
	w.t.Helper()
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(w.t), native.MailboxStream)
	if err != nil {
		w.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	if err := s.DeleteMsg(testnats.Context(w.t), seq); err != nil {
		w.t.Fatalf("expire the mailbox message at %d: %v", seq, err)
	}
}

// commitRetirement is catch-up's answer to the owner's retirement request at seq: it commits the
// retirement of the request's context only while the context's head key still holds the
// revision the request names, and returns the sequence its sourced head landed at, or false where
// the head key moved.
func (w *world) commitRetirement(seq uint64, c string) (uint64, bool) {
	w.t.Helper()
	msg, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(w.t), bus.Stream, seq)
	if err != nil {
		w.t.Fatalf("read the retirement request at %d: %v", seq, err)
	}
	request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
	if err != nil {
		w.t.Fatalf("decode the retirement request at %d: %v", seq, err)
	}
	subject, err := native.ContextHeadKeySubject(request.SessionID, request.ContextID)
	if err != nil {
		w.t.Fatal(err)
	}
	head, ok := w.last(store.ContextRecordsStream, subject)
	if !ok || head.Sequence != request.Revision || request.SessionID != sessionOf[c] || request.ContextID != contextID(w.t, c) {
		return 0, false
	}
	return w.headsOf(c).Retire(), true
}

// snapshot is a snapshot of stream, taken as the operator.
func (w *world) snapshot(stream string) testnats.StreamSnapshot {
	w.t.Helper()
	snap, err := testnats.SnapshotStream(testnats.Context(w.t), w.ops.Conn(stream), stream)
	if err != nil {
		w.t.Fatalf("snapshot %s: %v", stream, err)
	}
	return snap
}

// restore deletes stream and restores snap in its place with JetStream's stream restore, which
// keeps the snapshot's messages at their sequences and its configuration, then, before any writer
// resumes, writes the restore's recovery record into the restored stream's configuration with a
// new identity, as a restore does, in the shared form (listenerwire.CatchupRecoveryRecord). The
// restore of ENVOY_NOTIFICATIONS makes the arm's durable again as provisioning makes it. It
// returns the record as a link of the stream's chain (listenerwire.RecoveryLink).
func (w *world) restore(stream string, snap testnats.StreamSnapshot, recoveryID string) listenerwire.RecoveryLink {
	return w.restoreWith(stream, snap, recoveryID, func() {})
}

// restoreWith is restore, with trim run on the restored stream before its recovery record is
// written.
func (w *world) restoreWith(stream string, snap testnats.StreamSnapshot, recoveryID string, trim func()) listenerwire.RecoveryLink {
	w.t.Helper()
	ctx := testnats.Context(w.t)
	if err := w.ops.JetStream(stream).DeleteStream(ctx, stream); err != nil {
		w.t.Fatalf("delete %s before its restore: %v", stream, err)
	}
	if err := testnats.RestoreStream(ctx, w.ops.Conn(stream), stream, snap); err != nil {
		w.t.Fatalf("restore %s: %v", stream, err)
	}
	legacy, err := w.ops.Conn(stream).JetStream(testnats.MaxWait(w.t))
	if err != nil {
		w.t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(w.t, legacy, stream, 3)
	trim()
	info := w.streamInfo(stream)
	link := listenerwire.RecoveryLink{
		RecoveryID: recoveryID, From: info.Config.Metadata[bus.StreamIDMetadataKey],
		To: id.New(), RestoredThrough: info.State.LastSeq,
	}
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID: link.RecoveryID, PreviousStreamID: link.From, StreamID: link.To, RestoredThrough: link.RestoredThrough,
	})
	if err != nil {
		w.t.Fatalf("encode the recovery record: %v", err)
	}
	cfg := info.Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		metadata[key] = value
	}
	metadata[bus.StreamIDMetadataKey] = link.To
	metadata[listenerwire.CatchupRecoveryMetadataPrefix+link.To] = string(record)
	cfg.Metadata = metadata
	if _, err := w.ops.JetStream(cfg.Name).UpdateStream(ctx, cfg); err != nil {
		w.t.Fatalf("write the recovery record into %s's configuration: %v", stream, err)
	}
	if _, err := listenerwire.DecodeRecoveryChain(stream, link.To, metadata); err != nil {
		w.t.Fatalf("the restored %s's recovery records do not read as a chain: %v", stream, err)
	}
	if stream == bus.Stream {
		if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(ctx, bus.Stream, w.durable); err != nil {
			w.t.Fatalf("make the arm's durable again after the restore: %v", err)
		}
	}
	return link
}

// cipherStandIn stands in for Cipher's GET /v1/project-repositories, answering project P's
// repositories, G's alone, while its reads succeed, and refusing every read while they fail, so a
// pass names P read or failed as the model's writerPass does.
type cipherStandIn struct {
	url string
	mu  sync.Mutex
	ok  bool
}

func startCipher(t *testing.T) *cipherStandIn {
	t.Helper()
	c := &cipherStandIn{ok: true}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		ok := c.ok
		c.mu.Unlock()
		if r.URL.Path != "/v1/project-repositories" || !ok {
			http.Error(rw, "the stand-in refuses the read", http.StatusServiceUnavailable)
			return
		}
		project := r.URL.Query().Get("project")
		repositories := []string{}
		if project == projectP {
			repositories = []string{repoG}
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(wire.ProjectRepositoriesResponse{Project: project, Repositories: repositories})
	}))
	t.Cleanup(server.Close)
	c.url = server.URL
	return c
}

// answer has the stand-in's reads succeed where ok, and fail otherwise.
func (c *cipherStandIn) answer(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ok = ok
}

// bearer is fan-out's account as the stand-in of Cipher takes it: any token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// privateProjects is the authority writer's reader of each project's visibility the arms take:
// every project private.
type privateProjects struct{}

func (privateProjects) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// mailboxMessage is one message of a model context's mailbox as the comparison reads it.
type mailboxMessage struct {
	seq  uint64
	kind string
	// source is a copy's source position, or a registration or repository_withheld marker's.
	sourceStream string
	sourceSeq    uint64
	// msgID is its Nats-Msg-Id, from which a repository_withheld marker's source is read.
	msgID string
	// writer names who wrote a message other than a term marker: the mailbox fence its write
	// expects, which names the owner's term, and the ENVOY_MAILBOXES identity it names.
	writer string
}

// mailbox is every message of model context c's mailbox, oldest first, at the leader.
func (w *world) mailbox(c string) []mailboxMessage {
	var out []mailboxMessage
	for _, msg := range w.messagesOn(native.MailboxStream, mailboxOf(w.t, c)) {
		header := natsgo.Header(msg.Header)
		m := mailboxMessage{seq: msg.Sequence, kind: "copy", sourceStream: header.Get(native.HeaderSourceStreamID), msgID: header.Get(native.HeaderNatsMsgID)}
		switch marker := header.Get(native.HeaderMarker); {
		case marker == native.MarkerTerm:
			m.kind = native.MarkerTerm
		case marker == native.MarkerRegistration:
			m.kind = "register"
		case marker == native.MarkerRebuildComplete:
			m.kind = "rebuild_complete"
		case marker != "":
			m.kind = header.Get(native.HeaderGapKind)
		}
		if m.kind != native.MarkerTerm {
			m.writer = header.Get(native.HeaderNatsExpectedLastSubjectSequence) + "@" + header.Get(native.HeaderMailboxStreamID)
		}
		if seq := header.Get(native.HeaderSourceSeq); seq != "" {
			n, err := strconv.ParseUint(seq, 10, 64)
			if err != nil {
				w.t.Fatalf("a message of %s's mailbox names the source %q: %v", c, seq, err)
			}
			m.sourceSeq = n
		}
		out = append(out, m)
	}
	return out
}

// awaitStored waits until stream holds a message on subject past after, and returns the first.
func (w *world) awaitStored(what, stream, subject string, after uint64) bus.SubjectMessage {
	w.t.Helper()
	return testwait.Until(w.t, what, func() (bus.SubjectMessage, bool) {
		for _, msg := range w.messagesOn(stream, subject) {
			if msg.Sequence > after {
				return msg, true
			}
		}
		return bus.SubjectMessage{}, false
	})
}

// passAfter is the first pass record ENVOY_NOTIFICATIONS holds past after, read at the leader,
// past each validation record of the pass subject, which is no pass; false with none.
func (w *world) passAfter(after uint64) (bus.SubjectMessage, bool) {
	return w.recordAfter(bus.Stream, native.AuthorityPassSubject, after)
}

// copyAfter is the first pass copy ENVOY_CONTROL holds past after, as passAfter reads a pass.
func (w *world) copyAfter(after uint64) (bus.SubjectMessage, bool) {
	return w.recordAfter(topology.ControlStream, store.ControlPassSubject, after)
}

// recordAfter is the first message of stream on subject past after that is no validation record.
func (w *world) recordAfter(stream, subject string, after uint64) (bus.SubjectMessage, bool) {
	for _, msg := range w.messagesOn(stream, subject) {
		if msg.Sequence > after && len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) == 0 {
			return msg, true
		}
	}
	return bus.SubjectMessage{}, false
}

// awaitPass waits until ENVOY_NOTIFICATIONS holds a pass record past after (passAfter), and returns
// the first.
func (w *world) awaitPass(what string, after uint64) bus.SubjectMessage {
	w.t.Helper()
	return testwait.Until(w.t, what, func() (bus.SubjectMessage, bool) { return w.passAfter(after) })
}

// waitPast sleeps on the wall clock until window has passed since at, so a record stored after it
// is outside the freshness window of every record stored by at.
func waitPast(at time.Time, window time.Duration) {
	if d := time.Until(at.Add(window)); d > 0 {
		time.Sleep(d)
	}
}

// storedAt is the stored time of the message of ENVOY_NOTIFICATIONS at seq.
func (w *world) storedAt(seq uint64) time.Time {
	w.t.Helper()
	msg, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(w.t), bus.Stream, seq)
	if err != nil {
		w.t.Fatalf("read the source at %d: %v", seq, err)
	}
	return msg.Time
}

// streamLast is stream's last sequence.
func (w *world) streamLast(stream string) uint64 { return w.streamInfo(stream).State.LastSeq }
