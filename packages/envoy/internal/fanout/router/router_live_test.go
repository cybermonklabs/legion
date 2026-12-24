//go:build natslive

package router_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

	_, ownersA := w.startOwners(t, 0, w.config("owners-a"))
	_, routerA := w.startRouter(t, 1, w.config("router-a"))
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
	w.awaitCheckpoint(t, listenerwire.RouterSlot, last)
	routerA.drained(t)

	// The second router commits its activation's checkpoint and none after it.
	cfg := w.config("router-b")
	cfg.CheckpointEvery = time.Hour
	_, routerB := w.startRouter(t, 2, cfg)
	first, _ := publish(10)
	for _, box := range boxes {
		w.awaitCopies(t, "under the second router", box.sid, box.ctx, box.want...)
	}
	ownersA.crash(t)
	w.startOwners(t, 0, w.config("owners-b"))
	publish(15)
	for _, box := range boxes {
		w.awaitCopies(t, "after the owners' crash", box.sid, box.ctx, box.want...)
	}
	routerB.crash(t)
	if got := w.checkpointOf(t, listenerwire.RouterSlot); got >= first {
		t.Fatalf("the router's checkpoint is at %d when the second router crashed, want it below the sources from %d that it routed", got, first)
	}
	if got := w.ackFloor(t); got >= first {
		t.Fatalf("the router's durable holds every source through %d acknowledged when the second router crashed, want none from %d", got, first)
	}

	arm, _ := w.startArm(t, 1, w.config("replica-c"))
	testwait.Until(t, "replica C to take the router over once the second router's liveness aged out", func() (bool, bool) {
		return arm.Routing(), arm.Routing()
	})
	_, last = publish(15)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, last)
	for _, box := range boxes {
		w.requireCopies(t, "across the router's crash", box.sid, box.ctx, box.want...)
		fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, box.sid, box.ctx)))
		if got := w.markers(t, box.sid, box.ctx); !slices.Equal(got, []string{native.MarkerRegistration}) {
			t.Fatalf("the mailbox of %s in %s holds the markers %v across the router's crash, want its one registration marker", box.sid, box.ctx, got)
		}
	}
	w.awaitAckFloor(t, last)
}

// decisions are the decisions scan.Config.OnDecided took, from any owner's goroutine.
type decisions struct {
	mu  sync.Mutex
	all []scan.Decision
}

func (d *decisions) take(decision scan.Decision) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.all = append(d.all, decision)
}

// of is each decision taken of the source at seq, in the order taken.
func (d *decisions) of(seq uint64) []scan.Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []scan.Decision
	for _, decision := range d.all {
		if decision.Seq == seq {
			out = append(out, decision)
		}
	}
	return out
}

// An owner the router hands its sources hands scan.Config.OnDecided each source its core decides,
// as the scan arm's owner does, naming the router arm. A context of a session of partition 1
// follows acme/widgets' events and acme/gadgets', and partition 0's passes read acme/widgets in
// the project. An event of acme/widgets is copied, one of acme/gadgets, which no record lists, is
// withheld as not in the project, and direct mail of the session is copied: one decision each.
func TestARoutedOwnerHandsTheDecisionHookEachSourceItsCoreDecides(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_decided", 1)
	var got decisions
	cfg := w.config("replica-a")
	cfg.Authority.CipherURL = startCipher(t, "acme/widgets").url
	cfg.OnDecided = got.take
	w.startArm(t, 0, cfg)
	w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widgets")+".>", contracts.GithubRepositoryPrefix("acme", "gadgets")+".>")
	w.awaitMarker(t, sid, ctxN(1))
	testwait.Until(t, "a pass record after acme/widgets' record", func() ([2]uint64, bool) {
		var record, pass uint64
		for _, msg := range w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>") {
			switch {
			case len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) > 0:
			case msg.Subject == native.AuthorityRecordPrefix+"acme.widgets":
				record = msg.Sequence
			case msg.Subject == native.AuthorityPassSubject:
				pass = msg.Sequence
			}
		}
		return [2]uint64{record, pass}, record > 0 && pass > record
	})
	event := func(repository string) (uint64, string) {
		subject := contracts.GithubSubject("acme", repository, "pr")
		return w.publish(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/"+repository))}), subject
	}
	authorised, authorisedSubject := event("widgets")
	outside, outsideSubject := event("gadgets")
	direct := w.directMail(t, sid)
	w.awaitCopies(t, "once the owner decided the direct mail", sid, ctxN(1), authorised, direct)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, direct)

	ctx := contextOf(t, sid, ctxN(1))
	copied := []protocol.ContextKey{{Session: sid, Context: ctx}}
	want := map[uint64][]scan.Decision{
		authorised: {{Arm: "router", Partition: 1, Seq: authorised, Subject: authorisedSubject, Family: "github", Decision: "copied", Recipients: copied}},
		outside: {{Arm: "router", Partition: 1, Seq: outside, Subject: outsideSubject, Family: "github", Decision: "withheld", Reason: "not_in_project",
			Withheld: []protocol.Withheld{{Source: protocol.Position{StreamID: w.notifications, Seq: outside}, Session: sid, Context: ctx, Reason: "not_in_project"}}}},
		direct: {{Arm: "router", Partition: 1, Seq: direct, Subject: contracts.AgentSubject(project, sid), Family: "direct", Decision: "copied", Recipients: copied}},
	}
	for _, seq := range []uint64{authorised, outside, direct} {
		if taken := got.of(seq); !reflect.DeepEqual(taken, want[seq]) {
			t.Errorf("the hook took the source at %d as\n%+v\nwant\n%+v", seq, taken, want[seq])
		}
	}
}

// A source two partitions' contexts follow is not acknowledged until both owners have confirmed a
// durable copy and a checkpoint that passes it. With partition 1's owner gone, the router routes
// the source, partition 0's owner copies it, and for three checkpoint intervals neither the
// router's checkpoint nor its durable's acknowledgements pass it. Once a new owner takes partition 1
// over, it copies the source and both pass it. Then ENVOY_MAILBOXES is full, so the stream refuses
// every copy: the next such source, and a source no partition concerns after it, are routed, each
// owner confirms its copy step with its copy unstored and keeps its checkpoint before it, and for
// three checkpoint intervals neither the router's checkpoint nor its acknowledgements pass it. Once
// the stream accepts again, both copies are stored, and the router's checkpoint and
// acknowledgements pass both sources. Partition 0's authority writer passes once, as its owner
// takes the partition, and not again in the test: a pass record concerns every partition, and one
// routed while partition 1's owner is gone would wait for it beside the source.
func TestTheRouterAcknowledgesNoSourceBeforeEveryConcernedOwnerConfirms(t *testing.T) {
	const partitions = 2
	w := startWorld(t, partitions, fanouttest.Options{MailboxesMaxBytes: hardLimit})
	s0, s1 := w.sessionIn(t, "ses_ack", 0), w.sessionIn(t, "ses_ack", 1)
	cfg0 := w.config("owner-0")
	cfg0.Authority.PassEvery = time.Hour
	w.startOwners(t, 0, cfg0, 0)
	_, owner1 := w.startOwners(t, 1, w.config("owner-1"), 1)
	w.startRouter(t, 2, w.config("router"))
	testwait.Until(t, "partition 0's first pass record", func() (int, bool) {
		passes := len(w.messagesOn(t, bus.Stream, native.AuthorityPassSubject))
		return passes, passes > 0
	})
	w.register(t, s0, ctxN(1), alpha)
	registered := w.register(t, s1, ctxN(1), alpha)
	w.awaitMarker(t, s0, ctxN(1))
	w.awaitMarker(t, s1, ctxN(1))
	w.awaitCheckpoint(t, listenerwire.RouterSlot, registered)

	owner1.crash(t)
	gone := w.topic(t, alpha)
	w.awaitCopies(t, "with partition 1's owner gone", s0, ctxN(1), gone)
	w.requireUnacknowledged(t, "with partition 1's owner gone", gone)
	w.requireCopies(t, "with partition 1's owner gone", s1, ctxN(1))

	w.startOwners(t, 1, w.config("owner-1-again"), 1)
	w.awaitCopies(t, "once a new owner took partition 1 over", s1, ctxN(1), gone)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, gone)
	w.awaitAckFloor(t, gone)

	w.fillUp(t)
	waiting := w.topic(t, alpha)
	quiet := w.topic(t, gamma)
	w.requireUnacknowledged(t, "with ENVOY_MAILBOXES full", waiting)
	for _, sid := range []string{s0, s1} {
		w.requireCopies(t, "with ENVOY_MAILBOXES full", sid, ctxN(1), gone)
	}
	for p := range uint32(partitions) {
		if got := w.checkpointOf(t, p); got >= waiting {
			t.Fatalf("partition %d's checkpoint is at %d with its copy of %d unstored, want it below", p, got, waiting)
		}
	}

	w.purgeFiller(t)
	for _, sid := range []string{s0, s1} {
		w.awaitCopies(t, "once the stream accepts again", sid, ctxN(1), gone, waiting)
	}
	w.awaitCheckpoint(t, listenerwire.RouterSlot, quiet)
	w.awaitAckFloor(t, quiet)
}

// requireUnacknowledged fails the test unless, through three checkpoint intervals, neither the
// router's checkpoint nor its durable's acknowledgements reach seq.
func (w *world) requireUnacknowledged(t *testing.T, what string, seq uint64) {
	t.Helper()
	deadline := time.Now().Add(3 * store.CheckpointEvery)
	for time.Now().Before(deadline) {
		if got := w.checkpointOf(t, listenerwire.RouterSlot); got >= seq {
			t.Fatalf("%s: the router's checkpoint is at %d, past source %d", what, got, seq)
		}
		if got := w.ackFloor(t); got >= seq {
			t.Fatalf("%s: the router's durable holds every source through %d acknowledged, past source %d", what, got, seq)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A source two partitions concern holds the router's checkpoint and acknowledgements until both
// owners have confirmed its copy step, though each has stored its copy, while the router routes
// later sources of the other partition. With partition 1's owner's confirmations held back on their
// way to the router, the router routes a source on alpha, which a context of each partition
// follows, and then direct mail to partition 0's session: partition 0's owner copies both,
// partition 1's copies the first, and for three checkpoint intervals neither the router's
// checkpoint nor its durable's acknowledgements pass the first. Once the confirmation comes, both
// pass the direct mail.
func TestTheRouterHoldsASourceUntilEveryPartitionConfirmsItsCopyStep(t *testing.T) {
	const partitions = 2
	w := startWorld(t, partitions, fanouttest.Options{})
	s0, s1 := w.sessionIn(t, "ses_confirm", 0), w.sessionIn(t, "ses_confirm", 1)
	cfg := w.config("owner-0")
	// A pass record concerns every partition: only the source the test routes is held.
	cfg.Authority.PassEvery = time.Hour
	w.startOwners(t, 0, cfg, 0)
	_, owner1 := w.startOwners(t, 1, w.config("owner-1"), 1)
	w.startRouter(t, 2, w.config("router"))
	w.register(t, s0, ctxN(1), alpha)
	registered := w.register(t, s1, ctxN(1), alpha)
	w.awaitMarker(t, s0, ctxN(1))
	w.awaitMarker(t, s1, ctxN(1))
	w.awaitCheckpoint(t, listenerwire.RouterSlot, registered)

	held := owner1.proxy.Withhold("", `"status":"`+string(router.StatusCopied)+`"`)
	src := w.topic(t, alpha)
	later := w.directMail(t, s0)
	w.awaitCopies(t, "with partition 1's confirmation held back", s0, ctxN(1), src, later)
	w.awaitCopies(t, "with partition 1's confirmation held back", s1, ctxN(1), src)
	testwait.Receive(t, "partition 1's owner's confirmation of its copy step", held.Held())
	w.requireUnacknowledged(t, "with partition 1's confirmation held back", src)

	held.Release()
	w.awaitCheckpoint(t, listenerwire.RouterSlot, later)
	w.awaitAckFloor(t, later)
}

// The router sends no copy step after another partition's confirmation: the copy steps of the
// sources it takes together go to their partitions at once, and so do a source's copy steps to
// each partition it concerns. Router A routes the registration of a context of a session of each
// of three partitions, each following alpha, commits them and drains. Direct mail to each session
// is stored while no router runs, and router B, its connection traced and 45 ms each round trip
// away from its server (fanouttest.TakeoverRoundTrip), takes the router over and routes the three:
// each copy step is written before the answer to any other is read. Then a source on alpha is
// stored, and its three copy steps go out the same way.
func TestTheRouterSendsTheCopyStepsOfEveryPartitionTogether(t *testing.T) {
	const partitions = 3
	w := startWorld(t, partitions, fanouttest.Options{})
	cfg := w.config("owners")
	// A pass record concerns every partition: only the sources the test stores are routed.
	cfg.Authority.PassEvery = time.Hour
	w.startOwners(t, 0, cfg)
	_, routerA := w.startRouter(t, 1, w.config("router-a"))
	var sessions [partitions]string
	var registered uint64
	for p := range uint32(partitions) {
		sessions[p] = w.sessionIn(t, "ses_together", p)
		registered = w.register(t, sessions[p], ctxN(1), alpha)
	}
	for _, sid := range sessions {
		w.awaitMarker(t, sid, ctxN(1))
	}
	w.awaitCheckpoint(t, listenerwire.RouterSlot, registered)
	routerA.drained(t)

	var mails [partitions]uint64
	for p, sid := range sessions {
		mails[p] = w.directMail(t, sid)
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 2, trace.Dialer())
	routerB, err := router.ActivateRouter(testnats.Context(t), conn, w.config("router-b"))
	if err != nil {
		t.Fatalf("acquire the router as router-b: %v", err)
	}
	t.Cleanup(routerB.Close)
	proxy.SetLatency(fanouttest.TakeoverRoundTrip)
	start(t, "the router of router-b", conn, routerB.Drain, routerB.Run)
	for p, sid := range sessions {
		w.awaitCopies(t, "under router B", sid, ctxN(1), mails[p])
	}
	requireCopyStepsTogether(t, "the direct mail to each partition", trace.Exchanges(),
		copyStep{0, mails[0]}, copyStep{1, mails[1]}, copyStep{2, mails[2]})

	topic := w.topic(t, alpha)
	for p, sid := range sessions {
		w.awaitCopies(t, "under router B", sid, ctxN(1), mails[p], topic)
	}
	requireCopyStepsTogether(t, "a source on alpha", trace.Exchanges(),
		copyStep{0, topic}, copyStep{1, topic}, copyStep{2, topic})
}

// copyStep is a copy step of the source at seq to partition.
type copyStep struct {
	partition uint32
	seq       uint64
}

// requireCopyStepsTogether fails the test unless exchanges, a router's trace of its connection,
// hold a copy step of each of steps, each to a partition of its own, and the first of each went out
// together with the others: each written before any other's first answer was read
// (fanouttest.RequireSentTogether).
func requireCopyStepsTogether(t *testing.T, what string, exchanges []fanouttest.Exchange, steps ...copyStep) {
	t.Helper()
	var sent []fanouttest.Exchange
	var requests []fanouttest.Request
	for _, step := range steps {
		subject := router.RouteSubject(step.partition)
		i := slices.IndexFunc(exchanges, func(e fanouttest.Exchange) bool {
			var route router.Route
			return e.Subject == subject && json.Unmarshal(e.Data, &route) == nil && route.Step == router.StepCopy && route.Seq == step.seq
		})
		if i < 0 {
			t.Fatalf("%s: the router's trace holds no copy step of the source at %d to partition %d:\n%s", what, step.seq, step.partition, fanouttest.Describe(exchanges))
		}
		sent = append(sent, exchanges[i])
		requests = append(requests, fanouttest.Request{Subject: subject})
	}
	slices.SortStableFunc(sent, func(a, b fanouttest.Exchange) int { return a.Wrote - b.Wrote })
	fanouttest.RequireSentTogether(t, what, sent, requests...)
}

// A copy that fits under ENVOY_MAILBOXES' byte limit is stored at once, however full the stream:
// the owner the router routes it to holds no copy back short of the limit. The server counts a
// copy against the limit with the Nats-Request-Info header it adds to a write across accounts, as
// fan-out's storage user's are, and removes before it stores the copy. With the stream's room at
// least the next copy's counted size and short of it plus the smallest filler message, direct
// mail of a session, its partition's next write with no refused write of the partition before it,
// is copied by the time the router's durable has delivered it and two checkpoint intervals have
// passed, and the router's checkpoint passes it.
func TestACopyThatFitsUnderTheByteLimitIsStoredAtOnce(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{MailboxesMaxBytes: hardLimit})
	// Each sequence a copy's header names takes as many digits in the copy of the mail that fits
	// as in the first copy, so both take the same stored size: the sources are past 99 and below
	// 1000, and the mailbox's messages past 9 and below 100.
	for w.topic(t, gamma) < 100 {
	}
	filler := fillerSubject(t)
	for range 10 {
		if _, err := w.writer.Publish(testnats.Context(t), filler, nil); err != nil {
			t.Fatalf("store filler on %s: %v", filler, err)
		}
	}
	fanout, _ := w.rig.ConnectFanout(t, 0)
	bound, probe := fanouttest.RequestInfoBound(t, w.ops, native.MailboxStream, fanout, mailboxOf(t, "ses_probe", ctxN(1)), natsgo.Header{"Probe": []string{"1"}})
	a := w.sessionIn(t, "ses_fits", 0)
	var logs logtest.Recorder
	owners := w.config("owners")
	owners.Logger = slog.New(&logs)
	w.startOwners(t, 0, owners)
	w.startRouter(t, 1, w.config("router"))
	w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))
	first := w.directMail(t, a)
	w.awaitCopies(t, "with the stream's room", a, ctxN(1), first)
	// The second copy names a copy as its predecessor, as the next one does: the server counts the
	// next copy as it counted the second.
	before := fanouttest.MailboxRoom(t, w.ops)
	second := w.directMail(t, a)
	w.awaitCopies(t, "with the stream's room", a, ctxN(1), first, second)
	size := before - fanouttest.MailboxRoom(t, w.ops)

	// The mail that fits is the partition's next write: every source before it is settled, below
	// the partition's checkpoint and the router's, no write of the partition was refused, and the
	// mailbox holds every copy owed before it.
	w.awaitCheckpoint(t, 0, second)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, second)
	room := size + bound
	slack, smallest := bound-probe, fanouttest.SmallestFiller(filler)
	t.Logf("the next copy stores %d bytes, and the server adds at most %d bytes to it (%d to the probe): the room is %d, %d above the probe's count", size, bound, probe, room, slack)
	if slack >= smallest {
		t.Fatalf("the room is %d bytes above the probe's count, not short of the smallest filler message's %d", slack, smallest)
	}
	fanouttest.FillMailboxesTo(t, w.ops, w.writer, filler, room)
	w.requireCopies(t, "with the stream filled to the next copy's size", a, ctxN(1), first, second)
	if n := fanouttest.RefusedWrites(logs.Records()); n != 0 {
		t.Fatalf("partition 0 refused %d writes before the mail that fits, want none", n)
	}
	fits := w.directMail(t, a)
	testwait.Until(t, fmt.Sprintf("the router's durable to deliver %d", fits), func() (uint64, bool) {
		c, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, router.Durable())
		if err != nil {
			t.Fatalf("read the router's durable: %v", err)
		}
		info, err := c.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read the router's durable: %v", err)
		}
		return info.Delivered.Stream, info.Delivered.Stream >= fits
	})
	time.Sleep(2 * store.CheckpointEvery)
	w.requireCopies(t, "once the router's durable delivered the mail that fits", a, ctxN(1), first, second, fits)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, fits)
	if got := fanouttest.MailboxRoom(t, w.ops); got != bound {
		t.Fatalf("%s has room for %d bytes after the copy, want %d: the copy's stored size is not the second copy's %d", native.MailboxStream, got, bound, size)
	}
}

// Partition 0's owner, with a Batch of 4, drains a backlog of four hundred direct mails of a
// session of the partition, stored before the router and the owner start, which the router routes
// to it one by one. Whenever four decided sources sit above its committed checkpoint and the first
// is settled, the owner commits at once, before it takes another route, rather than wait for the
// router's commit step once each second. So the owner never holds a full window half a second after
// its first source settled, and the backlog, a hundred windows, drains in under fifty seconds; an
// owner that waits for the router's commit step drains one window a second at most, a hundred
// seconds. Its checkpoint passes the last mail, and every copy is stored once, in source order.
// The owner's counts name four as its most decided sources above its committed checkpoint at once,
// and at least three commits within one second, past the two an owner that commits once a second
// reaches.
func TestADrainingOwnerCommitsAtOnceWhenBatchSourcesSitAboveItsCheckpoint(t *testing.T) {
	const batch, mails = 4, 400
	w := startWorld(t, 1, fanouttest.Options{})
	a := w.sessionIn(t, "ses_drain", 0)
	w.register(t, a, ctxN(1))
	var sent []uint64
	for range mails {
		sent = append(sent, w.directMail(t, a))
	}

	cfg := w.config("replica-a")
	cfg.Batch = batch
	began := time.Now()
	owners, _ := w.startOwners(t, 0, cfg, 0)
	w.startRouter(t, 1, cfg)
	for w.checkpointOf(t, 0) < sent[mails-1] && time.Since(began) < 100*time.Second {
		time.Sleep(100 * time.Millisecond)
	}
	took := time.Since(began)
	c := owners[0].Counts()
	t.Logf("the drain took %s; partition 0's owner's maxima: %+v", took, c.Maxima)
	if took >= 50*time.Second {
		t.Errorf("the backlog of %d mails, %d windows, took %s to drain, want under 50s", mails, mails/batch, took)
	}
	if got := c.MaxCommitLagMillis[0]; got >= 500 {
		t.Errorf("partition 0's owner held a full window %dms after the window's first source settled before a commit passed it, want under 500ms", got)
	}
	w.requireCopies(t, "once the owner's checkpoint passed the last mail", a, ctxN(1), sent...)
	if got := c.MaxAboveCheckpoint[0]; got != batch {
		t.Fatalf("partition 0's owner held at most %d decided sources above its committed checkpoint, want %d, its Batch", got, batch)
	}
	if got := c.MaxCommitsPerSecond[0]; got < 3 {
		t.Fatalf("partition 0's owner committed at most %d checkpoints within one second, want at least 3, past the two an owner that commits only at the router's one-second commit step reaches", got)
	}
}

// An owner refuses a route whose term is below the router term it last read. The first router
// routes direct mail, and crashes; a second router takes over at a higher term and routes the next
// direct mail, so the owner reads the router's new term. With the second router crashed too, a
// route of the next direct mail at the first router's term is refused, both its copy step and a
// commit step, and the mailbox holds no copy of that source.
func TestAnOwnerRefusesARouteBelowTheRouterTermItLastRead(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_term", 0)
	w.startOwners(t, 0, w.config("owner"))
	routerA, runA := w.startRouter(t, 1, w.config("router-a"))
	w.register(t, sid, ctxN(1))
	w.awaitMarker(t, sid, ctxN(1))
	first := w.directMail(t, sid)
	w.awaitCopies(t, "under the first router", sid, ctxN(1), first)
	termA := routerA.Term()
	runA.crash(t)

	routerB, runB := w.startRouter(t, 2, w.config("router-b"))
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

// An owner's read of the router's term is a leader read whose "no message" answer would be a
// router that never had an owner, so it follows the guard's reader rule: after a "no message", the
// router's owner key is read in envoy_fanout's index and again (bus.ReadSubjectMessage). A key the
// stream's leader lists and does not hand over, which the owners' proxy stands in for by answering
// "no message" to every get of the key's last message, is unavailable (store.ErrKeyUnavailable):
// the owner alerts, an Error naming KV_envoy_fanout and the key, counts it under writer fanout, and
// leaves the router's routes unanswered, neither refused nor copied, and the owner and the router
// go on running. Once the key reads again, the owner takes the router's term and copies the
// registration marker and the mail.
func TestARouterTermReadOverAListedUnreadableOwnerKeyAnswersUnavailable(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unreadable_term", 0)
	var logs logtest.Recorder
	registry := metrics.New()
	cfg := w.config("owner")
	cfg.Logger = slog.New(&logs)
	cfg.Unreadable = bus.RegisterUnreadableSubjects(registry)
	_, owners := w.startOwners(t, 0, cfg)
	key := store.OwnerKey(listenerwire.RouterSlot)
	unreadable := owners.proxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), fanouttest.LastRead(fanouttest.StateSubject(key)), testnats.UntilReleased)
	_, routing := w.startRouter(t, 1, w.config("router"))
	w.register(t, sid, ctxN(1))
	mail := w.directMail(t, sid)

	// The guard's reads get the key twice after a read's "no message", so a fourth get is the read
	// of a route sent again after the owner left the first unanswered.
	testwait.Until(t, "the owner to read the router's owner key for a route sent again", func() (int, bool) {
		n := unreadable.Requests()
		return n, n > 3
	})
	if !fanouttest.UnavailableKeyAlert(logs.Records(), fanouttest.StateStream, key) {
		t.Fatalf("the owner got %s %d times while %s lists it and answers no message for it, and alerted on none",
			key, unreadable.Requests(), fanouttest.StateStream)
	}
	if count := unreadableCount(t, registry, fanouttest.StateStream); count < 1 {
		t.Fatalf("the owner counted %s's unreadable subjects at %d, want the router's owner key counted", fanouttest.StateStream, count)
	}
	owners.requireRunning(t)
	routing.requireRunning(t)
	if got := w.markers(t, sid, ctxN(1)); len(got) != 0 {
		t.Fatalf("the mailbox holds the markers %v while the router's owner key reads as no message, want none", got)
	}
	w.requireCopies(t, "while the router's owner key reads as no message", sid, ctxN(1))

	unreadable.Release()
	w.awaitMarker(t, sid, ctxN(1))
	w.awaitCopies(t, "once the router's owner key reads again", sid, ctxN(1), mail)
}

// unreadableCount is what registry's envoy_unreadable_subject_total holds for stream under
// fan-out's writer label.
func unreadableCount(t *testing.T, registry *metrics.Registry, stream string) int64 {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, "fanout")
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count
		}
	}
	return 0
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
	arm, _ := w.startArm(t, 0, w.config("replica-a"))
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

// With the source check on and the contracts' lane table, an owner the router hands its sources
// withholds a source whose envelope names a publisher the table refuses on its subject, and copies
// one the table allows: direct mail of a session of partition 1 naming github, then direct mail
// naming the session's own claim, agent. The mailbox holds the second alone, and the hook takes the
// first as withheld once under forged_source, naming no context.
func TestARoutedOwnerWithTheSourceCheckOnWithholdsAForgedSource(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_forged", 1)
	var got decisions
	cfg := w.config("replica-a")
	cfg.SourceCheck, cfg.PublisherSourceAllowed = true, native.PublisherSourceAllowed
	cfg.OnDecided = got.take
	w.startArm(t, 0, cfg)
	w.register(t, sid, ctxN(1))
	w.awaitMarker(t, sid, ctxN(1))
	subject := contracts.AgentSubject(project, sid)
	mail := func(source string) uint64 {
		return w.publish(t, &natsgo.Msg{Subject: subject, Data: []byte(`{"source":"` + source + `"}`)})
	}
	forged, sent := mail("github"), mail("agent")
	testwait.Until(t, "the owner to copy the mail naming agent", func() ([]uint64, bool) {
		copied := w.copiedSources(t, sid, ctxN(1))
		return copied, slices.Contains(copied, sent)
	})
	w.requireCopies(t, "once the owner copied the mail naming agent", sid, ctxN(1), sent)
	want := []scan.Decision{{Arm: "router", Partition: 1, Seq: forged, Subject: subject, Family: "direct", Decision: "withheld", Reason: "forged_source",
		Withheld: []protocol.Withheld{{Source: protocol.Position{StreamID: w.notifications, Seq: forged}, Reason: "forged_source"}}}}
	if taken := got.of(forged); !reflect.DeepEqual(taken, want) {
		t.Errorf("the hook took the mail naming github as\n%+v\nwant\n%+v", taken, want)
	}
}

// The router hands a merge-state copy to the partition of the session it names and to no other: a
// session of partition 1 that follows nothing gets acme/widget's merge-state copy for it, which
// partition 0's passes admit for the project, while a session of partition 0 that follows
// acme/widget's events gets none, and only partition 1's owner decides the copy. The session's
// direct mail after it shows the router has passed the copy.
func TestTheRouterSendsAMergeStateCopyOnlyToItsSessionsPartition(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	named, follower := w.sessionIn(t, "ses_merge", 1), w.sessionIn(t, "ses_follow", 0)
	var got decisions
	cfg := w.config("replica-a")
	cfg.Authority.CipherURL = startCipher(t, "acme/widget").url
	cfg.OnDecided = got.take
	w.startArm(t, 0, cfg)
	w.register(t, named, ctxN(1))
	w.register(t, follower, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widget")+".>")
	w.awaitMarker(t, named, ctxN(1))
	w.awaitMarker(t, follower, ctxN(1))
	testwait.Until(t, "a pass record after acme/widget's record", func() ([2]uint64, bool) {
		var record, pass uint64
		for _, msg := range w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>") {
			switch {
			case len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) > 0:
			case msg.Subject == native.AuthorityRecordPrefix+"acme.widget":
				record = msg.Sequence
			case msg.Subject == native.AuthorityPassSubject:
				pass = msg.Sequence
			}
		}
		return [2]uint64{record, pass}, record > 0 && pass > record
	})
	subject, err := native.MergeStateSubject("acme", "widget", "7", named)
	if err != nil {
		t.Fatal(err)
	}
	merged := w.publish(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})
	direct := w.directMail(t, named)
	testwait.Until(t, "the named session's owner to copy its direct mail", func() ([]uint64, bool) {
		copied := w.copiedSources(t, named, ctxN(1))
		return copied, slices.Contains(copied, direct)
	})
	w.requireCopies(t, "once the named session's direct mail is copied", named, ctxN(1), merged, direct)
	w.requireCopies(t, "once the named session's direct mail is copied", follower, ctxN(1))
	want := []scan.Decision{{Arm: "router", Partition: 1, Seq: merged, Subject: subject, Family: "merge_state", Decision: "copied",
		Recipients: []protocol.ContextKey{{Session: named, Context: contextOf(t, named, ctxN(1))}}}}
	if taken := got.of(merged); !reflect.DeepEqual(taken, want) {
		t.Errorf("the hook took the merge-state copy as\n%+v\nwant\n%+v", taken, want)
	}
}
