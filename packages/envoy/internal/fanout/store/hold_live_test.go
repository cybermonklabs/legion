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

// inPlaceRelease is how long after the oldest of its owners' last liveness renewals the in-place
// row releases its hold: past store.LivenessEvery, so the hold covers that owner's next renewal,
// which fails, and 4 s within the liveness bucket's 10 s age.
const inPlaceRelease = 6 * time.Second

// renewalAfterRelease is the bound within which an owner whose renewal failed under the hold renews
// again once the hold is released: the storage connection's wait before its next connect (a second,
// bus.Dial's ReconnectWait, and nats.go's jitter of up to a tenth of one), its handshake and the
// renewal's round trip, with room for a loaded machine. It ends a second before the 4 s that remain
// of the bucket's age at a release inPlaceRelease after the last renewal, so a renewal within it
// never races the key's age, and a renewal made only at the next tick, store.LivenessEvery after the
// failed one and so 4 s after the release, falls outside it.
const renewalAfterRelease = 3 * time.Second

// renewalSpread is the most the in-place row lets its owners' last renewals lie apart when its hold
// starts, so the hold, which starts at the newest and ends inPlaceRelease after the oldest, covers
// the oldest's next renewal. Three owners that renew each store.LivenessEvery always have a newest
// renewal within 3.33 s of an oldest one (alignRenewals).
const renewalSpread = 3500 * time.Millisecond

// holdQuiet is why a hold test holds the arm's run quiet through the hold.
const holdQuiet = "the hold lasts as long as the test holds it, and nothing the arm does under it but its run's return says that it stopped"

// holdTopic is the topic each context of the test follows.
const holdTopic = "notifications.team.hold"

// heldPartitions is every partition of a hold test, in ascending order.
var heldPartitions = []uint32{0, 1}

// heldArm is a replica's arm as the test runs it: the scan arm or the read-once router arm.
type heldArm interface {
	Run(ctx context.Context) error
	Drain(ctx context.Context) error
	Owned() []uint32
}

// heldArmCase is an arm the hold tests run: the durables on ENVOY_NOTIFICATIONS it reads through,
// its start on a storage connection, and the slots its owners hold, each partition and, for the
// read-once arm, the router's (store.RouterSlot).
type heldArmCase struct {
	name      string
	consumers []jetstream.ConsumerConfig
	start     func(*natsgo.Conn, scan.Config) (heldArm, error)
	slots     []uint32
}

// heldArms are the scan arm and the read-once router arm.
var heldArms = []heldArmCase{
	{
		name:      "scan",
		consumers: []jetstream.ConsumerConfig{scan.ConsumerConfig(0), scan.ConsumerConfig(1)},
		start: func(conn *natsgo.Conn, cfg scan.Config) (heldArm, error) {
			a, err := scan.New(conn, cfg)
			return a, err
		},
		slots: heldPartitions,
	},
	{
		name:      "router",
		consumers: []jetstream.ConsumerConfig{router.ConsumerConfig()},
		start: func(conn *natsgo.Conn, cfg scan.Config) (heldArm, error) {
			a, err := router.New(conn, router.Config{Config: cfg, RouteWait: time.Second})
			return a, err
		},
		slots: append(slices.Clone(heldPartitions), store.RouterSlot),
	},
}

// heldRun is an arm of a hold test running as holderA over heldPartitions, on fan-out's storage
// connection as a deployment dials it (store.DialStorage) through proxy, with its pinned client kept
// as a deployment keeps it (store.KeepPinnedClient over store.DialPinned) through the same proxy,
// and a session in each partition whose context follows holdTopic.
type heldRun struct {
	w        *world
	heads    *fanouttest.Heads
	sessions []*fanouttest.HeadContext
	// sources is each source the test stored for each partition's session, in the order stored.
	sources [][]uint64
	conn    *natsgo.Conn
	proxy   *testnats.Proxy
	arm     heldArm
	// ended closes once the arm's run returns, with ran holding what it returned.
	ended chan struct{}
	ran   error
}

// startHeldRun starts arm as heldRun says, its pinned client's keeper logging to pinnedLog, and
// returns once the arm owns every partition and each session's context holds its registration
// marker and the copy of a first source stored for it.
func startHeldRun(t *testing.T, arm heldArmCase, pinnedLog *slog.Logger) *heldRun {
	t.Helper()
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
	h := &heldRun{w: w, heads: fanouttest.ContextHeads(t, w.ops), ended: make(chan struct{})}
	cipher := startCipher(t, project)
	for _, p := range heldPartitions {
		c := h.heads.Context(sessionOf(t, "ses_hold", p, readerPartitions), native.ProjectScopePerson, false, project)
		c.Register(holdTopic)
		h.sessions = append(h.sessions, c)
	}

	h.conn, h.proxy = w.rig.DialStorage(t, 0)
	a, err := arm.start(h.conn, scan.Config{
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
		Pinned:       w.rig.KeepPinnedLogging(t, pinnedLog, h.proxy.URL()),
	})
	if err != nil {
		t.Fatalf("the %s arm: %v", arm.name, err)
	}
	h.arm = a
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		h.ran = a.Run(ctx)
		close(h.ended)
	}()
	// The arm's run, its connection and then its owners end with the test, as a crashed replica's
	// do; the drain on the closed connection only stops the owners' intervals and readers, which
	// would otherwise outlive the subtest.
	t.Cleanup(func() {
		cancel()
		h.conn.Close()
		testwait.Receive(t, "the arm's run to end", h.ended)
		_ = a.Drain(context.Background())
	})

	testwait.Until(t, "the arm to own every partition", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, slices.Equal(owned, heldPartitions)
	})
	h.sources = make([][]uint64, len(h.sessions))
	for _, c := range h.sessions {
		w.awaitRegistrationMarker(t, c)
	}
	h.storeEach(t)
	stored := time.Now()
	for p, c := range h.sessions {
		w.awaitCopies(t, "before the hold", c, h.sources[p], stored)
	}
	return h
}

// storeEach stores, as the writer, one source for each partition's session.
func (h *heldRun) storeEach(t *testing.T) {
	t.Helper()
	for p, c := range h.sessions {
		h.sources[p] = append(h.sources[p], h.w.directMail(t, c.SID))
	}
}

// requireRunning fails the test where the arm's run has returned.
func (h *heldRun) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-h.ended:
		t.Fatalf("the arm's run returned %v", h.ran)
	default:
	}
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
// session: within fanouttest.ReplicaLossBound of the release each partition's liveness key holds a
// renewal of the arm's holder stored since the release; each context holds a copy of each of its
// session's sources once and in order, the mailbox storing each copy of a source stored under the
// hold or after it within the same bound of the later of the release and that source's store
// (requireCopiedInTime); and each partition's owner key then holds a term above the one it held
// before the hold, since its owner, whose last renewal the hold outlasted by more than the bucket's
// age, stopped at its first renewal after the release and a contender took the partition. A
// registration committed after the release with no confirmation of the catch-up service's is then
// confirmed, on a pinned client the keeper dialled through the refusals, and marked in its mailbox
// within the same bound of its commit.
func TestAWriterHoldLongerThanTheLivenessAgeEndsWithEveryPartitionOwnedAndEachSourceCopiedOnce(t *testing.T) {
	for _, arm := range heldArms {
		t.Run(arm.name, func(t *testing.T) {
			var pinnedLogs logtest.Recorder
			h := startHeldRun(t, arm, slog.New(&pinnedLogs))
			w := h.w
			terms := map[uint32]uint64{}
			for _, p := range heldPartitions {
				owner, ok := w.ownerKey(t, p)
				if !ok || owner.Holder != holderA {
					t.Fatalf("partition %d's owner key holds %+v (present %t) once the arm owns it, want an owner of %s", p, owner, ok, holderA)
				}
				terms[p] = owner.Term
			}

			h.proxy.RefuseConnects()
			held := time.Now()
			h.storeEach(t)
			testwait.Quiet(t, "the arm's run to return within the liveness bucket's age of the hold's start", h.ended, livenessAge, holdQuiet)
			h.storeEach(t)
			testwait.Quiet(t, "the arm's run to return within the hold", h.ended, holdFor-time.Since(held), holdQuiet)
			refused := h.proxy.RefusedConnects()
			if n := refused[h.conn.Opts.Name]; n <= 2 {
				t.Fatalf("the proxy refused %d CONNECTs of the storage connection in the hold's %v, want more than the two after which nats.go closes a connection by default: the connection stopped reconnecting", n, holdFor)
			}
			t.Logf("the proxy refused the CONNECTs of each client by its name in the hold's %v: %v", holdFor, refused)
			if !slices.ContainsFunc(pinnedLogs.Records(), func(r slog.Record) bool {
				return strings.Contains(r.Message, "could not dial its pinned connection")
			}) {
				t.Fatalf("the pinned client's keeper logged no dial it could not make in the hold's %v: it dialled no replacement through the refusals", holdFor)
			}

			h.proxy.Restore()
			released := time.Now()
			h.storeEach(t)
			stored := time.Now()
			for _, p := range heldPartitions {
				within(t, fmt.Sprintf("a renewal of partition %d's liveness by %s since the release, while the arm owns every partition", p, holderA), released, fanouttest.ReplicaLossBound, func() (string, bool) {
					renewal, renewed := w.renewedSince(t, p, released)
					owned := h.arm.Owned()
					return fmt.Sprintf("%s, owned %v", renewal, owned), renewed && slices.Equal(owned, heldPartitions)
				})
			}
			t.Logf("every partition was owned again %v after the release", time.Since(released))
			for p, c := range h.sessions {
				w.awaitCopies(t, "after the hold", c, h.sources[p], stored)
				w.requireCopiedInTime(t, c, h.sources[p][1:], released)
			}
			t.Logf("every source was copied %v after the release", time.Since(released))
			for _, p := range heldPartitions {
				if owner, ok := w.ownerKey(t, p); !ok || owner.Holder != holderA || owner.Term <= terms[p] {
					t.Fatalf("partition %d's owner key holds %+v (present %t) once its sources are copied after the release, want %s at a term above the %d it held before the hold: no contender took the partition from the owner the hold outlasted", p, owner, ok, holderA, terms[p])
				}
			}

			for _, c := range h.sessions {
				later := h.heads.Context(c.SID, native.ProjectScopePerson, false, project, "P2")
				later.CommitRegistration(holdTopic)
				committed := time.Now()
				within(t, "the owner's confirmation and marker of "+later.SID+"'s registration committed after the release", committed, fanouttest.ReplicaLossBound, func() ([]string, bool) {
					got := w.registrationMarkers(t, later)
					return got, len(got) == 1
				})
				t.Logf("%s's registration was confirmed and marked %v after its commit", later.SID, time.Since(committed))
			}
			h.requireRunning(t)
		})
	}
}

// A writer hold released within the liveness bucket's age of each owner's last liveness renewal
// leaves each partition, and on the read-once arm the router's slot, with the owner it had, at its
// term, on each arm over two partitions: the in-place path. The arm runs as in the longer hold's row
// (heldRun). Once every partition is owned and each session's context holds its registration
// marker and a first source's copy, the row waits until its owners' last renewals lie within
// renewalSpread of each other (alignRenewals). The hold then starts as a writer hold does
// (testnats.Proxy.RefuseConnects) and is released inPlaceRelease after the oldest of those
// renewals, so it covers that owner's next renewal, and through it the arm's run does not return.
// Just before the release each owner's liveness key, read at its stream's leader, still holds that
// owner's renewal, so the release comes within the bucket's age of it. Once the hold is released:
// within renewalAfterRelease each owner's liveness key holds its renewal at the term it held before
// the hold, stored since the release, while the arm owns every partition; once the test stores one
// more source for each session, each context holds a copy of each of its session's sources once
// and in order within fanouttest.ReplicaLossBound of the release; each owner key still holds that
// owner and term, so no contender took a slot; and the first copy or checkpoint of a partition's
// owner the proxy read since the release follows reads of ENVOY_NOTIFICATIONS', ENVOY_MAILBOXES'
// and envoy_fanout's state, which carry each store's identity and its chain of recovery records
// (requireReadAgainBeforeWriting).
func TestAWriterHoldReleasedWithinTheLivenessAgeOfTheLastRenewalKeepsEachOwnerAtItsTerm(t *testing.T) {
	for _, arm := range heldArms {
		t.Run(arm.name, func(t *testing.T) {
			h := startHeldRun(t, arm, slog.Default())
			w := h.w
			terms := map[uint32]uint64{}
			for _, slot := range arm.slots {
				owner, ok := w.ownerKey(t, slot)
				if !ok || owner.Holder != holderA || owner.Phase != listenerwire.FanoutPhaseActive {
					t.Fatalf("%s's owner key holds %+v (present %t) once the arm runs it, want an active owner of %s", slotWord(slot), owner, ok, holderA)
				}
				terms[slot] = owner.Term
			}
			oldest := w.alignRenewals(t, arm.slots, terms)

			h.proxy.RefuseConnects()
			testwait.Quiet(t, "the arm's run to return within the hold", h.ended, time.Until(oldest.Add(inPlaceRelease)), holdQuiet)
			for _, slot := range arm.slots {
				fanouttest.RequireRenewal(t, w.ops, slot, holderA, terms[slot])
			}
			h.proxy.TakeSubjects(t)
			h.proxy.Restore()
			released := time.Now()
			for _, slot := range arm.slots {
				within(t, fmt.Sprintf("a renewal of %s's liveness by %s at term %d since the release, while the arm owns every partition", slotWord(slot), holderA, terms[slot]), released, renewalAfterRelease, func() (string, bool) {
					read := w.readLiveness(t, slot)
					owned := h.arm.Owned()
					return fmt.Sprintf("%s, owned %v", read.what, owned), read.of(holderA, terms[slot]) && !read.stored.Before(released) && slices.Equal(owned, heldPartitions)
				})
			}
			t.Logf("every owner renewed its liveness at its term %v after the release", time.Since(released))

			h.storeEach(t)
			for p, c := range h.sessions {
				w.awaitCopies(t, "after the hold", c, h.sources[p], released)
			}
			t.Logf("every source was copied %v after the release", time.Since(released))
			for _, slot := range arm.slots {
				if owner, ok := w.ownerKey(t, slot); !ok || owner.Holder != holderA || owner.Term != terms[slot] {
					t.Fatalf("%s's owner key holds %+v (present %t) once the sources are copied, want %s at the term %d it held before the hold: a contender took the slot", slotWord(slot), owner, ok, holderA, terms[slot])
				}
			}
			requireReadAgainBeforeWriting(t, h.proxy.TakeSubjects(t))
			h.requireRunning(t)
		})
	}
}

// alignRenewals waits until each of slots' liveness key holds a renewal of holderA at its term in
// terms stored since the call, and answers the stored time of the oldest of those renewals once the
// newest lies within renewalSpread of it, just after the newest. While they lie further apart it
// waits for the oldest's owner to renew again, which makes it the newest. Each owner renews each
// store.LivenessEvery, so the owners' renewals take a fixed order round the interval, and the rotation
// that starts after the longest gap between two of them spans at most two thirds of it for three
// owners; the waits reach that rotation within one renewal of each owner.
func (w *world) alignRenewals(t *testing.T, slots []uint32, terms map[uint32]uint64) time.Time {
	t.Helper()
	after := map[uint32]time.Time{}
	for _, slot := range slots {
		after[slot] = time.Now()
	}
	for range slots {
		renewed := testwait.Until(t, "a renewal of each owner's liveness", func() (map[uint32]livenessRead, bool) {
			reads := map[uint32]livenessRead{}
			fresh := true
			for _, slot := range slots {
				read := w.readLiveness(t, slot)
				reads[slot] = read
				fresh = fresh && read.of(holderA, terms[slot]) && read.stored.After(after[slot])
			}
			return reads, fresh
		})
		oldest, newest := slots[0], slots[0]
		for _, slot := range slots {
			if renewed[slot].stored.Before(renewed[oldest].stored) {
				oldest = slot
			}
			if renewed[slot].stored.After(renewed[newest].stored) {
				newest = slot
			}
		}
		if spread := renewed[newest].stored.Sub(renewed[oldest].stored); spread <= renewalSpread {
			t.Logf("the owners' last renewals lie %v apart, the oldest %s's", spread, slotWord(oldest))
			return renewed[oldest].stored
		}
		after[oldest] = renewed[oldest].stored
	}
	t.Fatalf("the owners' last renewals never lay within %v of each other in %d renewals of each", renewalSpread, len(slots))
	return time.Time{}
}

// requireReadAgainBeforeWriting fails the test unless subjects, the publishes the storage
// connection's proxy read since the release in the order it read them, hold a write of a
// partition's owner (partitionWrite), and a read of the state of ENVOY_NOTIFICATIONS,
// ENVOY_MAILBOXES and envoy_fanout's stream before the first of them: the reads of each store's
// identity and chain of recovery records an owner makes again after a possible writer hold before
// its next write. The owners share the connection, so the trace shows the reads before the first
// write of any of them.
func requireReadAgainBeforeWriting(t *testing.T, subjects []string) {
	t.Helper()
	read := map[string]bool{}
	for i, subject := range subjects {
		if !partitionWrite(subject) {
			read[subject] = true
			continue
		}
		var unread []string
		for _, stream := range []string{bus.Stream, native.MailboxStream, stateStream} {
			if !read[fanouttest.StreamInfo(stream)] {
				unread = append(unread, stream)
			}
		}
		if len(unread) > 0 {
			t.Fatalf("the first write of a partition's owner the proxy read since the release, %s, at %d, comes before any read of the state of %v; the publishes up to it: %v", subject, i, unread, subjects[:i+1])
		}
		t.Logf("the first write of a partition's owner since the release, %s, follows reads of each store's state", subject)
		return
	}
	t.Fatalf("the proxy read no write of a partition's owner since the release: %v", subjects)
}

// partitionWrite reports whether subject is a write of a partition's owner: a copy or marker into a
// session's mailbox, or a partition's checkpoint.
func partitionWrite(subject string) bool {
	if strings.HasPrefix(subject, native.SessionMailboxPrefix) {
		return true
	}
	for _, p := range heldPartitions {
		if subject == stateSubject(store.CheckpointKey(p)) {
			return true
		}
	}
	return false
}

// slotWord names slot in the tests' messages: a partition by its number, or the router's slot.
func slotWord(slot uint32) string {
	if slot == store.RouterSlot {
		return "the router's slot"
	}
	return fmt.Sprintf("partition %d", slot)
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

// requireCopiedInTime fails the test unless c's mailbox stored its copy of each source of sources
// within fanouttest.ReplicaLossBound of the later of released and that source's store, each time
// read at its stream's leader: an owner whose liveness key is fresh copies a source stored after a
// writer hold's release within that bound of the source's store, and one stored under the hold
// within it of the release.
func (w *world) requireCopiedInTime(t *testing.T, c *fanouttest.HeadContext, sources []uint64, released time.Time) {
	t.Helper()
	mailbox := mailboxOf(t, c.SID, c.Ctx)
	for _, seq := range sources {
		src := w.messageAt(t, bus.Stream, seq)
		if src == nil {
			t.Fatalf("%s holds no source at %d", bus.Stream, seq)
		}
		from := released
		if src.Time.After(from) {
			from = src.Time
		}
		if copied := fanouttest.CopiedAt(t, w.ops.Leader(native.MailboxStream), mailbox, seq); copied.Sub(from) > fanouttest.ReplicaLossBound {
			t.Fatalf("the mailbox of %s in %s stored its copy of the source at %d %v after the later of the release and the source's store, at %s, past %v", c.SID, c.Ctx, seq, copied.Sub(from), from.Format(time.RFC3339Nano), fanouttest.ReplicaLossBound)
		}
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

// livenessRead is a partition's liveness key read at its stream's leader.
type livenessRead struct {
	// renewal is the renewal the key's last message holds, nil where it holds none: no message, or
	// one that is no renewal.
	renewal *listenerwire.FanoutLiveness
	// seq and stored are the sequence and stored time of the key's last message, 0 and the zero
	// time for none.
	seq    uint64
	stored time.Time
	// what describes what the key holds.
	what string
}

// of reports whether the key holds a renewal of holder at term.
func (r livenessRead) of(holder string, term uint64) bool {
	return r.renewal != nil && r.renewal.Holder == holder && r.renewal.Term == term
}

// readLiveness reads partition's liveness key at its stream's leader.
func (w *world) readLiveness(t *testing.T, partition uint32) livenessRead {
	t.Helper()
	msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return livenessRead{what: "no renewal"}
	}
	if err != nil {
		t.Fatalf("read partition %d's liveness key at its leader: %v", partition, err)
	}
	read := livenessRead{seq: msg.Sequence, stored: msg.Time}
	liveness, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
	if err != nil {
		read.what = fmt.Sprintf("a message at %d that is no renewal: %v", msg.Sequence, err)
		return read
	}
	read.renewal = &liveness
	read.what = fmt.Sprintf("a renewal of %s at term %d, at %d, stored %s", liveness.Holder, liveness.Term, msg.Sequence, msg.Time.Format(time.RFC3339Nano))
	return read
}

// renewedSince describes partition's liveness key at its stream's leader, and reports whether it
// holds a renewal of holderA stored at or after since.
func (w *world) renewedSince(t *testing.T, partition uint32, since time.Time) (string, bool) {
	t.Helper()
	read := w.readLiveness(t, partition)
	return read.what, read.renewal != nil && read.renewal.Holder == holderA && !read.stored.Before(since)
}
