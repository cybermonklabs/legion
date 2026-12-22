//go:build natslive

package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// holdFor is how long the test's writer hold refuses fan-out's connections: past the liveness
// bucket's age, so every owner's liveness key ages out under it, and past the ten tries one second
// apart of one dial of the pinned client (store.DialPinned), so the pinned client's keeper meets a
// dial that fails and dials again under it.
const holdFor = 20 * time.Second

// holdTopic is the topic each context of the test follows.
const holdTopic = "notifications.team.hold"

// heldArm is a replica's arm as the test runs it: the scan arm or the read-once router arm.
type heldArm interface {
	Run(ctx context.Context) error
	Drain(ctx context.Context) error
	Owned() []uint32
}

// A writer hold longer than the liveness bucket's age leaves fan-out reconnecting, and every
// partition owned again and each source copied once after it, on each arm over two partitions.
// The arm runs on fan-out's storage connection as a deployment dials it (store.DialStorage) and
// keeps its pinned client as a deployment does (store.KeepPinnedClient over store.DialPinned), both
// through one proxy. Once every partition is owned and each session's context holds its
// registration marker and a first source's copy, the hold starts as a writer hold does: the proxy
// ends fan-out's connections, as the hold's census kicks every ordinary writer, and answers each
// CONNECT through it with the server's refusal of the credential for holdFor
// (testnats.Proxy.RefuseConnects), while the test stores a source for each session at the hold's
// start and again past the liveness bucket's age. Through the hold the arm's run does not return,
// the proxy refuses more than two CONNECTs of the storage connection, so it reconnects past
// nats.go's default close after two refusals in a row, and the pinned client's keeper logs a dial
// it could not make. Once the hold is released and the test stores one more source for each
// session, each within fanouttest.ReplicaLossBound of the release: each partition's liveness key
// holds a renewal of the arm's holder stored since the release, and each context holds a copy of
// each of its session's sources once and in order. A registration committed after the release with
// no confirmation of the catch-up service's is then confirmed, on a pinned client the keeper dialled
// through the refusals, and marked in its mailbox within the same bound of its commit.
func TestAWriterHoldLongerThanTheLivenessAgeEndsWithEveryPartitionOwnedAndEachSourceCopiedOnce(t *testing.T) {
	for _, arm := range []struct {
		name      string
		consumers []jetstream.ConsumerConfig
		start     func(*natsgo.Conn, scan.Config) (heldArm, error)
	}{
		{
			name:      "scan",
			consumers: []jetstream.ConsumerConfig{scan.ConsumerConfig(0), scan.ConsumerConfig(1)},
			start: func(conn *natsgo.Conn, cfg scan.Config) (heldArm, error) {
				a, err := scan.New(conn, cfg)
				return a, err
			},
		},
		{
			name:      "router",
			consumers: []jetstream.ConsumerConfig{router.ConsumerConfig()},
			start: func(conn *natsgo.Conn, cfg scan.Config) (heldArm, error) {
				a, err := router.New(conn, router.Config{Config: cfg, RouteWait: time.Second})
				return a, err
			},
		},
	} {
		t.Run(arm.name, func(t *testing.T) {
			var durables []string
			for _, consumer := range arm.consumers {
				durables = append(durables, consumer.Durable)
			}
			w := startWorld(t, durables...)
			for _, consumer := range arm.consumers {
				if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, consumer); err != nil {
					t.Fatalf("create the durable %s: %v", consumer.Durable, err)
				}
			}
			heads := fanouttest.ContextHeads(t, w.ops)
			cipher := startCipher(t, project)
			var sessions []*fanouttest.HeadContext
			for p := range uint32(readerPartitions) {
				c := heads.Context(sessionOf(t, "ses_hold", p, readerPartitions), native.ProjectScopePerson, false, project)
				c.Register(holdTopic)
				sessions = append(sessions, c)
			}

			conn, proxy := w.rig.DialStorage(t, 0)
			var pinnedLogs logtest.Recorder
			a, err := arm.start(conn, scan.Config{
				Partitions:   readerPartitions,
				Holder:       holderA,
				ContextCap:   contextCap,
				ScopePermits: native.ScopePermits,
				Visibility:   privateProjects{},
				Authority: store.AuthorityConfig{
					Projects: []string{project}, CipherURL: cipher.url, CipherAccount: cipher.account, Visibility: privateProjects{},
					PassEvery: 500 * time.Millisecond,
				},
				ContendEvery: 250 * time.Millisecond,
				RetryEvery:   100 * time.Millisecond,
				Pinned:       w.rig.KeepPinnedLogging(t, slog.New(&pinnedLogs), proxy.URL()),
			})
			if err != nil {
				t.Fatalf("the %s arm: %v", arm.name, err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			// ended closes once the arm's run returns, with ran holding what it returned.
			var ran error
			ended := make(chan struct{})
			go func() {
				ran = a.Run(ctx)
				close(ended)
			}()
			// The arm's run, its connection and then its owners end with the test, as a crashed
			// replica's do; the drain on the closed connection only stops the owners' intervals and
			// readers, which would otherwise outlive the subtest.
			t.Cleanup(func() {
				cancel()
				conn.Close()
				testwait.Receive(t, "the arm's run to end", ended)
				_ = a.Drain(context.Background())
			})

			all := []uint32{0, 1}
			testwait.Until(t, "the arm to own every partition", func() ([]uint32, bool) {
				owned := a.Owned()
				return owned, slices.Equal(owned, all)
			})
			sources := make([][]uint64, len(sessions))
			for p, c := range sessions {
				w.awaitRegistrationMarker(t, c)
				sources[p] = append(sources[p], w.directMail(t, c.SID))
			}
			stored := time.Now()
			for p, c := range sessions {
				w.awaitCopies(t, "before the hold", c, sources[p], stored)
			}

			proxy.RefuseConnects()
			held := time.Now()
			for p, c := range sessions {
				sources[p] = append(sources[p], w.directMail(t, c.SID))
			}
			const quiet = "the hold lasts as long as the test holds it, and nothing the arm does under it but its run's return says that it stopped"
			testwait.Quiet(t, "the arm's run to return within the liveness bucket's age of the hold's start", ended, livenessAge, quiet)
			for p, c := range sessions {
				sources[p] = append(sources[p], w.directMail(t, c.SID))
			}
			testwait.Quiet(t, "the arm's run to return within the hold", ended, holdFor-time.Since(held), quiet)
			refused := proxy.RefusedConnects()
			if n := refused[conn.Opts.Name]; n <= 2 {
				t.Fatalf("the proxy refused %d CONNECTs of the storage connection in the hold's %v, want more than the two after which nats.go closes a connection by default: the connection stopped reconnecting", n, holdFor)
			}
			t.Logf("the proxy refused the CONNECTs of each client by its name in the hold's %v: %v", holdFor, refused)
			if !slices.ContainsFunc(pinnedLogs.Records(), func(r slog.Record) bool {
				return strings.Contains(r.Message, "could not dial its pinned connection")
			}) {
				t.Fatalf("the pinned client's keeper logged no dial it could not make in the hold's %v: it dialled no replacement through the refusals", holdFor)
			}

			proxy.Restore()
			released := time.Now()
			for p, c := range sessions {
				sources[p] = append(sources[p], w.directMail(t, c.SID))
			}
			for p := range uint32(readerPartitions) {
				within(t, fmt.Sprintf("a renewal of partition %d's liveness by %s since the release, while the arm owns every partition", p, holderA), released, fanouttest.ReplicaLossBound, func() (string, bool) {
					renewal, renewed := w.renewedSince(t, p, released)
					owned := a.Owned()
					return fmt.Sprintf("%s, owned %v", renewal, owned), renewed && slices.Equal(owned, all)
				})
			}
			t.Logf("every partition was owned again %v after the release", time.Since(released))
			for p, c := range sessions {
				w.awaitCopies(t, "after the hold", c, sources[p], released)
			}
			t.Logf("every source was copied %v after the release", time.Since(released))

			for _, c := range sessions {
				later := heads.Context(c.SID, native.ProjectScopePerson, false, project, "P2")
				later.CommitRegistration(holdTopic)
				committed := time.Now()
				within(t, "the owner's confirmation and marker of "+later.SID+"'s registration committed after the release", committed, fanouttest.ReplicaLossBound, func() ([]string, bool) {
					got := w.registrationMarkers(t, later)
					return got, len(got) == 1
				})
				t.Logf("%s's registration was confirmed and marked %v after its commit", later.SID, time.Since(committed))
			}
			select {
			case <-ended:
				t.Fatalf("the arm's run returned %v", ran)
			default:
			}
		})
	}
}

// livenessAge is the liveness bucket's age, past which a key no renewal followed is gone.
var livenessAge = topology.FanoutLivenessFixedSettings().Bucket.TTL

// within waits until read holds and returns what it read then, and fails the test where bound has
// passed since from with read not holding.
func within[T any](t *testing.T, what string, from time.Time, bound time.Duration, read func() (T, bool)) T {
	t.Helper()
	late := false
	got := testwait.Until(t, what, func() (T, bool) {
		value, holds := read()
		late = !holds && time.Since(from) > bound
		return value, holds || late
	})
	if late {
		t.Fatalf("%s: not within %v; last read %v", what, bound, got)
	}
	return got
}

// directMail stores, as the writer, a source on sid's direct subject under the tests' project,
// which the core copies to each of sid's contexts, and returns its sequence.
func (w *world) directMail(t *testing.T, sid string) uint64 {
	t.Helper()
	return w.publishMsg(t, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Data: []byte(`{"test":"direct"}`)})
}

// copiedSources is the source sequence each copy in c's mailbox names (Envoy-Source-Seq), in the
// mailbox's order; a marker names none and is left out.
func (w *world) copiedSources(t *testing.T, c *fanouttest.HeadContext) []uint64 {
	t.Helper()
	var out []uint64
	for _, msg := range w.mailboxItems(t, mailboxOf(t, c.SID, c.Ctx)) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) != "" {
			continue
		}
		seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
		if err != nil {
			t.Fatalf("the copy at %d in %s/%s names the source %q: %v", msg.Sequence, c.SID, c.Ctx, header.Get(native.HeaderSourceSeq), err)
		}
		out = append(out, seq)
	}
	return out
}

// awaitCopies waits until c's mailbox holds as many copies as want, and fails the test unless it
// does within fanouttest.ReplicaLossBound of from and they are a copy of each source of want, once
// each and in that order.
func (w *world) awaitCopies(t *testing.T, what string, c *fanouttest.HeadContext, want []uint64, from time.Time) {
	t.Helper()
	got := within(t, fmt.Sprintf("%s: %d copies in %s's mailbox in %s", what, len(want), c.SID, c.Ctx), from, fanouttest.ReplicaLossBound, func() ([]uint64, bool) {
		got := w.copiedSources(t, c)
		return got, len(got) >= len(want)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the mailbox of %s in %s holds copies of the sources %v, want %v, each once and in that order", what, c.SID, c.Ctx, got, want)
	}
}

// registrationMarkers is the source sequence each registration marker in c's mailbox names.
func (w *world) registrationMarkers(t *testing.T, c *fanouttest.HeadContext) []string {
	t.Helper()
	var out []string
	for _, msg := range w.mailboxItems(t, mailboxOf(t, c.SID, c.Ctx)) {
		if header := natsgo.Header(msg.Header); header.Get(native.HeaderMarker) == native.MarkerRegistration {
			out = append(out, header.Get(native.HeaderSourceSeq))
		}
	}
	return out
}

// awaitRegistrationMarker waits until c's mailbox holds its registration's marker.
func (w *world) awaitRegistrationMarker(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, "the registration marker in "+c.SID+"'s mailbox in "+c.Ctx, func() ([]string, bool) {
		got := w.registrationMarkers(t, c)
		return got, len(got) == 1
	})
}

// renewedSince describes partition's liveness key at its stream's leader, and reports whether it
// holds a renewal of holderA stored at or after since.
func (w *world) renewedSince(t *testing.T, partition uint32, since time.Time) (string, bool) {
	t.Helper()
	msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return "no renewal", false
	}
	if err != nil {
		t.Fatalf("read partition %d's liveness key at its leader: %v", partition, err)
	}
	liveness, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
	if err != nil {
		return fmt.Sprintf("a message at %d that is no renewal: %v", msg.Sequence, err), false
	}
	return fmt.Sprintf("a renewal of %s at %s", liveness.Holder, msg.Time.Format(time.RFC3339Nano)), liveness.Holder == holderA && !msg.Time.Before(since)
}
