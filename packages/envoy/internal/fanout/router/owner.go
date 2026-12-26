package router

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// Owner is one partition's owner as the read-once arm runs it: a scan arm owner with no durable on
// ENVOY_NOTIFICATIONS (scan.ActivateRouted), which takes its sources from the router's routes on
// RouteSubject(partition) and answers each on the router's inbox, and reads envoy_presence and
// envoy_session_positions through its partition's reader durables as the scan arm's owner does. Its
// route steps run on one goroutine (Run), its core's.
type Owner struct {
	p         *scan.Partition
	cfg       Config
	partition uint32
	log       *slog.Logger
	clock     clock.Clock
	conn      *nats.Conn
	// client makes the leader-answered reads of single subjects on conn (bus.Client.LastBySubject,
	// NextBySubject).
	client *bus.Client

	sub *nats.Subscription
	// routes are the copy and commit steps the subscription received, for Run's goroutine; done is
	// closed once the owner takes no more.
	routes    chan *nats.Msg
	done      chan struct{}
	closeOnce sync.Once

	// routerTerm is the router term the owner last read from the router's owner key; a route of a
	// lower term is refused.
	routerTerm uint64
	// waiting are the copy steps answered once the owner has decided their source; held back are
	// the copy steps of sources the owner has not taken, kept while its window is full
	// (scan.Partition.Full) and served in order once a commit makes room in it.
	waiting, heldBack []waiter
}

// waiter is a copy step of source seq, answered once the owner has decided it.
type waiter struct {
	seq uint64
	msg *nats.Msg
}

// ActivateOwner acquires partition of cfg on conn, a connection as fan-out's storage user, and
// recovers it as the scan arm's owner does, with no durable on ENVOY_NOTIFICATIONS
// (scan.ActivateRouted), and subscribes to the routes of its partition, which Run serves: it takes
// every step of an acquisition in order (ContendOwner, the acquisition's TakeOwnerKey,
// InstallCopyFence, InstallMailboxFence, InstallControlFence and Activate), starts the scan arm's
// owner (scan.Partition.Start), finishes the rebuild with the owner's commits between its steps
// (scan.Partition.FinishRebuild), and subscribes to the routes.
func ActivateOwner(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*Owner, error) {
	return activateOwner(ctx, conn, cfg, partition, false)
}

// activateOwner is ActivateOwner; ifFree, its first step checks the partition's liveness key again
// with its first reads (scan.Acquisition.CheckLiveness), as the arm's acquisition does.
func activateOwner(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32, ifFree bool) (*Owner, error) {
	a, err := ContendOwner(ctx, conn, cfg, partition)
	if err != nil {
		return nil, err
	}
	if ifFree {
		a.CheckLiveness()
	}
	o, err := a.activate(ctx)
	if err != nil {
		a.Close()
		return nil, err
	}
	return o, nil
}

// OwnerAcquisition is one partition's acquisition by an owner of this arm: the scan arm's
// acquisition of a routed owner (scan.ContendRouted), whose TakeOwnerKey, InstallCopyFence,
// InstallMailboxFence and InstallControlFence it takes as they are, and whose Activate makes this
// arm's Owner.
type OwnerAcquisition struct {
	*scan.Acquisition
	cfg       Config
	conn      *nats.Conn
	partition uint32
}

// ContendOwner begins an acquisition of partition of cfg on conn, a connection as fan-out's
// storage user, as scan.ContendRouted does. It writes nothing.
func ContendOwner(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*OwnerAcquisition, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	a, err := scan.ContendRouted(ctx, conn, cfg.Config, partition)
	if err != nil {
		return nil, err
	}
	return &OwnerAcquisition{Acquisition: a, cfg: cfg, conn: conn, partition: partition}, nil
}

// activate takes the acquisition's every step, then starts the scan arm's owner, finishes its
// rebuild with commits between the steps, and only then subscribes to the routes, so no route
// reaches the owner while it rebuilds.
func (a *OwnerAcquisition) activate(ctx context.Context) (*Owner, error) {
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	o, err := a.Activate(ctx)
	if err != nil {
		return nil, err
	}
	if err := o.p.Start(ctx); err != nil {
		o.Close()
		return nil, err
	}
	if err := o.p.FinishRebuild(ctx); err != nil {
		o.Close()
		return nil, err
	}
	if err := o.subscribe(ctx); err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

// Activate is the acquisition's last step (scan.Acquisition.Activate): it answers the partition's
// owner, whose rebuild RebuildStep goes on with.
func (a *OwnerAcquisition) Activate(ctx context.Context) (*Owner, error) {
	p, err := a.Acquisition.Activate(ctx)
	if err != nil {
		return nil, err
	}
	return &Owner{
		p: p, cfg: a.cfg, partition: a.partition, conn: a.conn, client: store.StorageClient(a.conn), clock: a.cfg.clock(),
		log:    a.cfg.logger().With("partition", a.partition, "holder", a.cfg.Holder, "term", p.Term()),
		routes: make(chan *nats.Msg, 64), done: make(chan struct{}),
	}, nil
}

// RebuildStep takes the rebuild's next step, and reports whether the rebuild has ended
// (scan.Partition.RebuildStep).
func (o *Owner) RebuildStep(ctx context.Context) (bool, error) { return o.p.RebuildStep(ctx) }

// AwaitRebuildBoundary fixes the native boundary without consuming sources. Run must be
// quiescent and joined because the caller owns the partition's rebuild steps.
func (o *Owner) AwaitRebuildBoundary(ctx context.Context) error {
	return o.p.AwaitRebuildBoundary(ctx)
}

// Start starts the scan arm's owner (scan.Partition.Start), which commits its first checkpoint, and
// subscribes to the routes of its partition, which Run serves. A caller that takes the rebuild's
// steps itself (RebuildStep) starts the owner once they have ended.
func (o *Owner) Start(ctx context.Context) error {
	if err := o.p.Start(ctx); err != nil {
		return err
	}
	return o.subscribe(ctx)
}

func (o *Owner) subscribe(ctx context.Context) error {
	if err := o.cfg.mayServe(ctx); err != nil {
		return err
	}
	var err error
	if o.sub, err = o.conn.Subscribe(RouteSubject(o.partition), o.handle); err != nil {
		return fmt.Errorf("router: subscribe to partition %d's routes: %w", o.partition, err)
	}
	flush, cancel := o.clock.WithTimeout(ctx, o.cfg.routeWait())
	defer cancel()
	if err := o.conn.FlushWithContext(flush); err != nil {
		return fmt.Errorf("router: subscribe to partition %d's routes: %w", o.partition, err)
	}
	return nil
}

// Partition is the owner's partition.
func (o *Owner) Partition() uint32 { return o.partition }

// Term is the owner's term.
func (o *Owner) Term() uint64 { return o.p.Term() }

// Err is the owner's StopError once its partition's owner stopped, and nil before.
func (o *Owner) Err() error { return o.p.Err() }

// Counts are what the owner counted (scan.Partition.Counts).
func (o *Owner) Counts() scan.Counts { return o.p.Counts() }

// handle takes a route the subscription received to Run's goroutine.
func (o *Owner) handle(msg *nats.Msg) {
	var route Route
	if err := json.Unmarshal(msg.Data, &route); err != nil {
		o.respond(msg, Confirmation{Status: StatusRefused, Reason: "not a route"})
		return
	}
	select {
	case o.routes <- msg:
	case <-o.done:
	}
}

// Run serves the routes of the owner's partition until ctx ends or the owner stops, and answers
// why: each copy and commit step in the order received, and between them a turn of the owner's
// work (scan.Partition.Turn), so a held source is read for again and an unsettled one stored again,
// a commit at once where its window is full and a commit makes room in it
// (scan.Partition.CommitIfFull), then each copy step held back at a full window, while there is
// room; once each checkpoint interval it checks absence (scan.Partition.CheckAbsence). Where it
// ends with another error while ctx runs, the owner stops (scan.Partition.Abandon).
func (o *Owner) Run(ctx context.Context) error {
	err := o.run(ctx)
	o.p.Abandon(ctx, err)
	return err
}

func (o *Owner) run(ctx context.Context) error {
	every := o.cfg.checkpointEvery()
	absenceAt := o.clock.Now().Add(every)
	for {
		if err := o.stopped(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-o.routes:
			o.serve(ctx, msg)
		case <-o.clock.After(o.cfg.retryEvery()):
		}
		if err := o.p.Turn(ctx); err != nil {
			return err
		}
		if err := o.p.CommitIfFull(ctx); err != nil && o.p.Err() == nil {
			o.log.Warn("the owner could not commit its checkpoint at a full window; it commits again at its next turn", "error", err)
		}
		o.answer()
		for len(o.heldBack) > 0 && !o.p.Full() {
			next := o.heldBack[0]
			o.heldBack = o.heldBack[1:]
			o.serve(ctx, next.msg)
		}
		if now := o.clock.Now(); !now.Before(absenceAt) {
			if err := o.p.CheckAbsence(ctx, now); err != nil {
				return err
			}
			absenceAt = now.Add(every)
		}
	}
}

// serve serves one copy or commit step: it refuses a route whose term is below the router term it
// last read (admit) or that names another stream identity than the owner's.
func (o *Owner) serve(ctx context.Context, msg *nats.Msg) {
	var route Route
	if err := json.Unmarshal(msg.Data, &route); err != nil {
		return
	}
	if route.StreamID != o.p.Identity() {
		if err := o.p.Turn(ctx); err != nil {
			return
		}
	}
	refusal, ok := o.admit(ctx, route.Term)
	switch {
	case refusal != "":
		o.respond(msg, o.confirmation(StatusRefused, 0, refusal))
		return
	case !ok:
		return
	case route.StreamID != o.p.Identity():
		o.respond(msg, o.confirmation(StatusRefused, 0, fmt.Sprintf("the route names stream identity %q, not the owner's %q", route.StreamID, o.p.Identity())))
		return
	}
	switch route.Step {
	case StepCopy:
		o.copy(ctx, msg, route)
	case StepCommit:
		o.commit(ctx, msg, route)
	default:
		o.respond(msg, o.confirmation(StatusRefused, 0, fmt.Sprintf("no step %q", route.Step)))
	}
}

// admit weighs a route of the router's term against the router term the owner last read: a lower
// term is refused, with why; a higher one has the owner read the router's owner key again first,
// and a route of a term the key does not hold yet is left unanswered (false), as is one whose read
// failed, so the router sends it again.
func (o *Owner) admit(ctx context.Context, term uint64) (string, bool) {
	if term > o.routerTerm {
		read, err := o.readRouterTerm(ctx)
		if err != nil {
			o.log.Warn("the owner could not read the router's term; it answers the route once it can", "route_term", term, "error", err)
			return "", false
		}
		o.routerTerm = max(o.routerTerm, read)
	}
	switch {
	case term < o.routerTerm:
		return fmt.Sprintf("the route's router term %d is below the router term %d the owner last read", term, o.routerTerm), false
	case term > o.routerTerm:
		return "", false
	}
	return "", true
}

// readRouterTerm is the term the router's owner key holds, read at envoy_fanout's leader by the
// guard's reader rule (store.ReadLast); 0 where the router never had an owner or the key holds a
// delete or purge marker. A key the leader lists and cannot read is store.ErrKeyUnavailable.
func (o *Owner) readRouterTerm(ctx context.Context) (uint64, error) {
	key := store.OwnerKey(listenerwire.RouterSlot)
	msg, found, err := store.ReadLast(ctx, o.client, o.log, o.cfg.Unreadable, stateStream, stateSubject(key), key)
	switch {
	case err != nil:
		return 0, err
	case !found || nats.Header(msg.Header).Get("KV-Operation") != "":
		return 0, nil
	}
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil {
		return 0, err
	}
	return owner.Term, nil
}

// copy serves a copy step of route.Seq: a source the owner has already is answered once it is
// decided; a route naming as After a source the owner has not taken is answered as taken says; a
// source past those while the owner's window is full (scan.Partition.Full) is held back
// unanswered, its newest copy step kept, so the router routes nothing past it until a commit makes
// room; any other source is read at ENVOY_NOTIFICATIONS' leader and handed to the owner in turn,
// and answered once decided. A source the stream no longer holds, which a read shows by answering
// a message above it, is answered once the owner has taken it behind a retention marker
// (scan.Partition.TakeGone). A read that fails, or that answers no message, and a gone source the
// owner cannot take yet, are left unanswered, for the router to send again.
func (o *Owner) copy(ctx context.Context, msg *nats.Msg, route Route) {
	switch {
	case route.Seq <= o.p.Seen():
		o.waiting = append(o.waiting, waiter{seq: route.Seq, msg: msg})
	case !o.taken(ctx, msg, route.After):
		// taken answered the route, or left it for the router to send again.
	case o.p.Full():
		if i := slices.IndexFunc(o.heldBack, func(w waiter) bool { return w.seq == route.Seq }); i >= 0 {
			o.heldBack[i].msg = msg
		} else {
			o.heldBack = append(o.heldBack, waiter{seq: route.Seq, msg: msg})
		}
	default:
		src, held, err := o.read(ctx, route.Seq)
		switch {
		case err != nil:
			o.log.Warn("the owner could not read a routed source; it answers when the router routes it again", "seq", route.Seq, "error", err)
		case !held:
			if err := o.p.TakeGone(ctx, route.Seq); err != nil {
				o.log.Warn("the owner could not take a routed source the stream no longer holds behind a retention marker; it answers when the router routes it again", "seq", route.Seq, "error", err)
				return
			}
			o.log.Warn("the stream no longer holds a routed source; the owner took it behind a retention marker", "seq", route.Seq, "through", o.p.Seen())
			o.respond(msg, o.confirmation(StatusCopied, o.p.Settled(), ""))
		default:
			if err := o.p.Offer(src); err != nil {
				o.log.Warn("the owner did not take a routed source", "seq", route.Seq, "error", err)
				return
			}
			o.waiting = append(o.waiting, waiter{seq: route.Seq, msg: msg})
		}
	}
}

// commit serves a commit step through route.Seq: an owner that has not taken route.After answers
// as taken says; one with a source routed to it still undecided answers nothing yet; otherwise it
// commits its checkpoint (scan.Partition.CommitThrough) and answers it.
func (o *Owner) commit(ctx context.Context, msg *nats.Msg, route Route) {
	if !o.taken(ctx, msg, route.After) {
		return
	}
	if err := o.p.Turn(ctx); err != nil {
		return
	}
	o.answer()
	if o.p.DecidedThrough() < route.After {
		return
	}
	if err := o.p.CommitThrough(ctx, route.Seq); err != nil {
		if o.p.Err() == nil {
			o.log.Warn("the owner could not commit its checkpoint; it commits when the router asks again", "error", err)
		}
		return
	}
	o.respond(msg, o.confirmation(StatusCommitted, o.p.Committed(), ""))
}

// taken reports whether the owner has taken after, the last source routed to it before a route,
// and answers the route behind where it has not. Where the stream no longer holds after, as the
// first route of a router whose checkpoint lay below ENVOY_NOTIFICATIONS' first sequence names the
// sequence before that first, the owner takes the sources after its last through after as gone,
// behind a retention marker (scan.Partition.TakeRetentionGap); a gap it cannot take yet leaves the
// route unanswered, for the router to send again.
func (o *Owner) taken(ctx context.Context, msg *nats.Msg, after uint64) bool {
	gone, err := o.p.TakeRetentionGap(ctx, after)
	switch {
	case err != nil:
		o.log.Warn("the owner could not take the sources before a route as gone; it answers when the router routes it again", "after", after, "seen", o.p.Seen(), "error", err)
	case !gone:
		o.respond(msg, o.confirmation(StatusBehind, o.p.Seen(), ""))
	}
	return gone
}

// answer answers each waiting copy step whose source the owner has decided.
func (o *Owner) answer() {
	through := o.p.DecidedThrough()
	kept := o.waiting[:0]
	for _, w := range o.waiting {
		if w.seq > through {
			kept = append(kept, w)
			continue
		}
		o.respond(w.msg, o.confirmation(StatusCopied, o.p.Settled(), ""))
	}
	clear(o.waiting[len(kept):])
	o.waiting = kept
}

// read is the source at seq of ENVOY_NOTIFICATIONS, read at the stream's leader, and false where
// the stream no longer holds it: a read from seq that answers a message above it, which is exact
// for every sequence below that message. The router routed seq from a delivery, so the stream
// committed it, and a read that returns no message (store.ReadNoMessage) decides nothing
// (store.ErrUndecided): a deposed leader's older prefix or a failed load answers so.
func (o *Owner) read(ctx context.Context, seq uint64) (protocol.Source, bool, error) {
	msg, err := o.client.NextBySubject(ctx, bus.Stream, ">", seq)
	err = store.CountUnreadable(o.cfg.Unreadable, bus.Stream, err)
	if store.ReadNoMessage(err) {
		return protocol.Source{}, false, fmt.Errorf("%w: the read of the routed source at %d returned no message: %w", store.ErrUndecided, seq, err)
	}
	if err != nil {
		return protocol.Source{}, false, err
	}
	if msg.Sequence != seq {
		return protocol.Source{}, false, nil
	}
	return protocol.Source{StreamID: o.p.Identity(), Seq: seq, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}, true, nil
}

// confirmation is the owner's answer of status with seq and reason.
func (o *Owner) confirmation(status Status, seq uint64, reason string) Confirmation {
	return Confirmation{Status: status, Partition: o.partition, Term: o.p.Term(), Seq: seq, Reason: reason}
}

// respond answers msg with answer, reporting a failure.
func (o *Owner) respond(msg *nats.Msg, answer Confirmation) {
	body, err := json.Marshal(answer)
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		o.log.Warn("the owner could not answer a route", "status", answer.Status, "error", err)
	}
}

// stopped is the owner's stop, or ctx's error once ctx ended.
func (o *Owner) stopped(ctx context.Context) error {
	if err := o.p.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

// Drain ends the owner's activation: it takes no more routes, then drains its partition
// (scan.Partition.Drain), committing a checkpoint through its last settled source and taking its
// liveness key out.
func (o *Owner) Drain(ctx context.Context) error {
	o.unsubscribe()
	return o.p.Drain(ctx)
}

// Close takes no more routes and stops the owner's intervals (scan.Partition.Close).
func (o *Owner) Close() {
	o.unsubscribe()
	o.p.Close()
}

func (o *Owner) unsubscribe() {
	o.closeOnce.Do(func() {
		if o.sub != nil {
			_ = o.sub.Unsubscribe()
		}
		close(o.done)
	})
}
