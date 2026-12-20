//go:build natslive

package router_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// One router reads every source once and routes it to the owners of three partitions, which copy
// every eligible source into its contexts' mailboxes: the topics each context follows and its
// session's direct mail. The router drains, and a second router takes over at once but commits
// nothing past its activation. While it routes, the replica of every owner crashes with copies past
// its committed checkpoint, and a new replica takes every partition over: the router finds each new
// owner behind the last source it routed to it, routes it again each source since its checkpoint,
// and routes on. Then the second router crashes, its connection closed with no drain, with every
// source it routed past its committed checkpoint unacknowledged. A third replica takes the router
// over once the crashed router's liveness ages out, reads from the router checkpoint, routes again
// what the crashed router had routed, and routes on. Once the router's checkpoint has passed the
// last source, every mailbox holds a copy of each eligible source once, in source order, and its
// one registration marker, and the router's durable holds every source acknowledged.
func TestTheRouterCopiesEveryEligibleSourceOnceInOrderAcrossARouterCrash(t *testing.T) {
	const partitions = 3
	w := startWorld(t, partitions, fanouttest.Options{})
	type mailbox struct {
		sid, ctx string
		topics   []string
		want     []uint64
	}
	s0, s1, s2 := w.sessionIn(t, "ses_crash", 0), w.sessionIn(t, "ses_crash", 1), w.sessionIn(t, "ses_crash", 2)
	boxes := []*mailbox{
		{sid: s0, ctx: ctxN(1), topics: []string{alpha}},
		{sid: s0, ctx: ctxN(2), topics: []string{alpha, beta}},
		{sid: s1, ctx: ctxN(1), topics: []string{beta}},
		{sid: s2, ctx: ctxN(1), topics: []string{alpha}},
	}

	_, ownersA := w.startOwners(t, 0, w.config("owners-a", unbounded))
	_, routerA := w.startRouter(t, 1, w.config("router-a", unbounded))
	for _, box := range boxes {
		w.register(t, box.sid, box.ctx, box.topics...)
	}
	for _, box := range boxes {
		w.awaitMarker(t, box.sid, box.ctx)
	}
	// publish stores n sources, a topic each context of one or two partitions follows, direct mail
	// of one session and a topic no context follows in turn, keeps each eligible one in its
	// mailboxes' expected copies, and returns the first one's sequence and the last one's.
	publish := func(n int) (first, last uint64) {
		for i := range n {
			switch i % 5 {
			case 0, 1:
				subject := []string{alpha, beta}[i%5]
				last = w.topic(t, subject)
				for _, box := range boxes {
					if slices.Contains(box.topics, subject) {
						box.want = append(box.want, last)
					}
				}
			case 2, 3:
				sid := []string{s0, s1}[i%5-2]
				last = w.directMail(t, sid)
				for _, box := range boxes {
					if box.sid == sid {
						box.want = append(box.want, last)
					}
				}
			case 4:
				last = w.topic(t, gamma)
			}
			if i == 0 {
				first = last
			}
		}
		return first, last
	}

	_, last := publish(15)
	for _, box := range boxes {
		w.awaitCopies(t, "before the crashes", box.sid, box.ctx, box.want...)
	}
	w.awaitCheckpoint(t, store.RouterSlot, last)
	routerA.drained(t)

	// The second router commits its activation's checkpoint and none after it.
	cfg := w.config("router-b", unbounded)
	cfg.CheckpointEvery = time.Hour
	_, routerB := w.startRouter(t, 2, cfg)
	first, _ := publish(10)
	for _, box := range boxes {
		w.awaitCopies(t, "under the second router", box.sid, box.ctx, box.want...)
	}
	ownersA.crash(t)
	w.startOwners(t, 0, w.config("owners-b", unbounded))
	publish(15)
	for _, box := range boxes {
		w.awaitCopies(t, "after the owners' crash", box.sid, box.ctx, box.want...)
	}
	routerB.crash(t)
	if got := w.checkpointOf(t, store.RouterSlot); got >= first {
		t.Fatalf("the router's checkpoint is at %d when the second router crashed, want it below the sources from %d that it routed", got, first)
	}
	if got := w.ackFloor(t); got >= first {
		t.Fatalf("the router's durable holds every source through %d acknowledged when the second router crashed, want none from %d", got, first)
	}

	arm, _ := w.startArm(t, 1, w.config("replica-c", unbounded))
	testwait.Until(t, "replica C to take the router over once the second router's liveness aged out", func() (bool, bool) {
		return arm.Routing(), arm.Routing()
	})
	_, last = publish(15)
	w.awaitCheckpoint(t, store.RouterSlot, last)
	for _, box := range boxes {
		w.requireCopies(t, "across the router's crash", box.sid, box.ctx, box.want...)
		fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, box.sid, box.ctx)))
		if got := w.markers(t, box.sid, box.ctx); !slices.Equal(got, []string{native.MarkerRegistration}) {
			t.Fatalf("the mailbox of %s in %s holds the markers %v across the router's crash, want its one registration marker", box.sid, box.ctx, got)
		}
	}
	w.awaitAckFloor(t, last)
}

// A source two partitions' contexts follow is not acknowledged until both owners have confirmed a
// durable copy and a checkpoint that passes it. With partition 1's owner gone, the router routes
// the source, partition 0's owner copies it, and for three checkpoint intervals neither the
// router's checkpoint nor its durable's acknowledgements pass it. Once a new owner takes partition 1
// over, it copies the source and both pass it. Then that owner's copies wait at the mailbox soft
// limit: the next such source, and a source no partition concerns after it, are routed, partition
// 0's owner copies the first, partition 1's owner confirms its copy step with the copy unstored
// and keeps its checkpoint before it, and for three checkpoint intervals neither the router's
// checkpoint nor its acknowledgements pass it. Once capacity returns, partition 1's copy is stored,
// and the router's checkpoint and acknowledgements pass both sources. Partition 0's authority
// writer passes once, as its owner takes the partition, and not again in the test: a pass record
// concerns every partition, and the router routes no later source until every owner a source
// concerns has confirmed it, which partition 1's cannot while it is gone.
func TestTheRouterAcknowledgesNoSourceBeforeEveryConcernedOwnerConfirms(t *testing.T) {
	const partitions = 2
	w := startWorld(t, partitions, fanouttest.Options{MailboxesMaxBytes: hardLimit})
	s0, s1 := w.sessionIn(t, "ses_ack", 0), w.sessionIn(t, "ses_ack", 1)
	cfg0 := w.config("owner-0", unbounded)
	cfg0.Authority.PassEvery = time.Hour
	w.startOwners(t, 0, cfg0, 0)
	_, owner1 := w.startOwners(t, 1, w.config("owner-1", unbounded), 1)
	w.startRouter(t, 2, w.config("router", unbounded))
	testwait.Until(t, "partition 0's first pass record", func() (int, bool) {
		passes := len(w.messagesOn(t, bus.Stream, native.AuthorityPassSubject))
		return passes, passes > 0
	})
	w.register(t, s0, ctxN(1), alpha)
	registered := w.register(t, s1, ctxN(1), alpha)
	w.awaitMarker(t, s0, ctxN(1))
	w.awaitMarker(t, s1, ctxN(1))
	w.awaitCheckpoint(t, store.RouterSlot, registered)

	// requireUnacknowledged fails the test unless, through three checkpoint intervals, neither the
	// router's checkpoint nor its durable's acknowledgements reach seq.
	requireUnacknowledged := func(what string, seq uint64) {
		t.Helper()
		deadline := time.Now().Add(3 * store.CheckpointEvery)
		for time.Now().Before(deadline) {
			if got := w.checkpointOf(t, store.RouterSlot); got >= seq {
				t.Fatalf("%s: the router's checkpoint is at %d, past source %d", what, got, seq)
			}
			if got := w.ackFloor(t); got >= seq {
				t.Fatalf("%s: the router's durable holds every source through %d acknowledged, past source %d", what, got, seq)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	owner1.crash(t)
	gone := w.topic(t, alpha)
	w.awaitCopies(t, "with partition 1's owner gone", s0, ctxN(1), gone)
	requireUnacknowledged("with partition 1's owner gone", gone)
	w.requireCopies(t, "with partition 1's owner gone", s1, ctxN(1))

	owners, _ := w.startOwners(t, 1, w.config("owner-1-again", held), 1)
	w.awaitCopies(t, "once a new owner took partition 1 over", s1, ctxN(1), gone)
	w.awaitCheckpoint(t, store.RouterSlot, gone)
	w.awaitAckFloor(t, gone)

	w.fill(t, 96<<10)
	awaitMailboxAlert(t, owners[0])
	waiting := w.topic(t, alpha)
	quiet := w.topic(t, gamma)
	w.awaitCopies(t, "with partition 1's copies at the soft limit", s0, ctxN(1), gone, waiting)
	requireUnacknowledged("with partition 1's copies at the soft limit", waiting)
	w.requireCopies(t, "with partition 1's copies at the soft limit", s1, ctxN(1), gone)
	if got := w.checkpointOf(t, 1); got >= waiting {
		t.Fatalf("partition 1's checkpoint is at %d with its copy of %d unstored, want it below", got, waiting)
	}

	w.purgeFiller(t)
	w.awaitCopies(t, "once capacity returned", s1, ctxN(1), gone, waiting)
	w.awaitCheckpoint(t, store.RouterSlot, quiet)
	w.awaitAckFloor(t, quiet)
}

// An owner refuses a route whose term is below the router term it last read. The first router
// routes direct mail, and crashes; a second router takes over at a higher term and routes the next
// direct mail, so the owner reads the router's new term. With the second router crashed too, a
// route of the next direct mail at the first router's term is refused, both its copy step and a
// commit step, and the mailbox holds no copy of that source.
func TestAnOwnerRefusesARouteBelowTheRouterTermItLastRead(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_term", 0)
	w.startOwners(t, 0, w.config("owner", unbounded))
	routerA, runA := w.startRouter(t, 1, w.config("router-a", unbounded))
	w.register(t, sid, ctxN(1))
	w.awaitMarker(t, sid, ctxN(1))
	first := w.directMail(t, sid)
	w.awaitCopies(t, "under the first router", sid, ctxN(1), first)
	termA := routerA.Term()
	runA.crash(t)

	routerB, runB := w.startRouter(t, 2, w.config("router-b", unbounded))
	if routerB.Term() <= termA {
		t.Fatalf("the second router took term %d, want one above the first router's %d", routerB.Term(), termA)
	}
	second := w.directMail(t, sid)
	w.awaitCopies(t, "under the second router", sid, ctxN(1), first, second)
	runB.crash(t)

	third := w.directMail(t, sid)
	for _, route := range []router.Route{
		{Step: router.StepCopy, Term: termA, StreamID: w.notifications, Seq: third},
		{Step: router.StepCommit, Term: termA, StreamID: w.notifications, Seq: third, After: third},
	} {
		if answer := w.route(t, 0, route); answer.Status != router.StatusRefused {
			t.Fatalf("a %s step of source %d at the first router's term %d was answered %+v, want it refused below the second router's term %d",
				route.Step, third, termA, answer, routerB.Term())
		}
	}
	time.Sleep(3 * store.CheckpointEvery)
	w.requireCopies(t, "after the routes at the first router's term", sid, ctxN(1), first, second)
}

// The router reads through one durable of ENVOY_NOTIFICATIONS and no other consumer of it, keeps
// no consumer of ENVOY_MAILBOXES, and each partition's owner reads the presence and positions
// buckets only through its reader durables, which provisioning made, creating none, whatever the
// sessions: with one session's context registered and with twenty-five sessions' across every
// partition, ENVOY_NOTIFICATIONS' consumers are exactly router.Durable(), ENVOY_MAILBOXES has none,
// and each bucket's consumers are exactly scan.ReaderDurable of each partition.
func TestTheRouterKeepsOneDurableWhateverTheSessions(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	if router.Durable() != "envoy-fanout-router" {
		t.Fatalf("router.Durable() = %q, want envoy-fanout-router", router.Durable())
	}
	var presence, positions []string
	for p := range uint32(partitions) {
		presence = append(presence, scan.ReaderDurable(native.PresenceBucket, p))
		positions = append(positions, scan.ReaderDurable(native.PositionsBucket, p))
	}
	slices.Sort(presence)
	slices.Sort(positions)
	arm, _ := w.startArm(t, 0, w.config("replica-a", unbounded))
	testwait.Until(t, "the replica to run the router and every partition", func() (string, bool) {
		owned := arm.Owned()
		return fmt.Sprintf("routing %t, partitions %v", arm.Routing(), owned), arm.Routing() && len(owned) == partitions
	})
	type objects struct {
		notifications, mailboxes, presence, positions []string
	}
	read := func() objects {
		return objects{
			notifications: w.consumers(t, bus.Stream),
			mailboxes:     w.consumers(t, native.MailboxStream),
			presence:      w.consumers(t, "KV_"+native.PresenceBucket),
			positions:     w.consumers(t, "KV_"+native.PositionsBucket),
		}
	}
	require := func(what string) {
		t.Helper()
		got := read()
		if !slices.Equal(got.notifications, []string{router.Durable()}) || len(got.mailboxes) != 0 || !slices.Equal(got.presence, presence) || !slices.Equal(got.positions, positions) {
			t.Fatalf("with %s: ENVOY_NOTIFICATIONS' consumers are %v, ENVOY_MAILBOXES' %v, and the presence and positions buckets' %v and %v; want exactly [%s], none, %v and %v",
				what, got.notifications, got.mailboxes, got.presence, got.positions, router.Durable(), presence, positions)
		}
	}

	one := w.sessionIn(t, "ses_durables", 0)
	w.register(t, one, ctxN(1), alpha)
	w.awaitMarker(t, one, ctxN(1))
	first := w.topic(t, alpha)
	w.awaitCopies(t, "one session", one, ctxN(1), first)
	require("one session")

	many := []string{one}
	for i := range 24 {
		sid := fmt.Sprintf("ses_many_%d", i)
		w.register(t, sid, ctxN(1), alpha)
		many = append(many, sid)
	}
	second := w.topic(t, alpha)
	for _, sid := range many {
		want := []uint64{second}
		if sid == one {
			want = []uint64{first, second}
		}
		w.awaitCopies(t, "twenty-five sessions", sid, ctxN(1), want...)
	}
	require("twenty-five sessions")
}
