package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// stateStream is envoy_fanout's stream.
const stateStream = "KV_" + topology.FanoutStateBucket

// stateSubject is key's subject in envoy_fanout.
func stateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// Router is the read-once arm's router at one term: the store's owner of the router slot, its
// durable, its index of follows and the sources it routed since its last checkpoint. Its steps
// (CopyStep, CommitStep, Run) run on one goroutine at a time; while Run routes, its lanes send the
// copy steps beside it, sharing with it only what mu guards.
type Router struct {
	cfg   Config
	log   *slog.Logger
	clock clock.Clock
	conn  *nats.Conn
	js    jetstream.JetStream
	// client makes the leader-answered reads of single subjects on conn (bus.Client.LastBySubject,
	// NextBySubject).
	client *bus.Client

	owner   *store.Owner
	durable jetstream.Consumer
	// identity is ENVOY_NOTIFICATIONS' identity, every source's StreamID; mailboxes is
	// ENVOY_MAILBOXES', which the router's checkpoint names as every checkpoint does.
	identity, mailboxes string
	reconnects          uint64
	violation           error

	// running ends the router's intervals; halted is closed once they have ended.
	running  context.Context
	halt     context.CancelFunc
	halted   chan struct{}
	haltOnce sync.Once

	// heads is the head-record adapter, reading envoy_context_records through client, of the epoch
	// readAfterHold read last, and contexts each context's state as the router's index holds it, by
	// the rule in force.
	heads         *store.HeadRecords
	bucketRestore uint64
	contexts      map[protocol.ContextKey]protocol.ContextState
	viewChanges   []routingChange

	// incoming are the sources taken from deliveries, or read from the stream where a delivery
	// skipped them, in stream order, that the router has not routed yet; seen is the last sequence
	// among them or routed, or that a read of skipped sources decided.
	incoming []protocol.Source
	seen     uint64
	// behind are the delivered sources past the next one the router has not taken whose skipped
	// sources a read has not decided yet, in stream order, and readAt when the router reads them
	// again (takeBehind).
	behind []protocol.Source
	readAt time.Time
	// deliveries are the durable's deliveries since the last CommitStep, each held by the router's
	// owner there until a committed checkpoint covers it.
	deliveries []delivery
	// window are the sources routed since the last checkpoint that concern a partition, in stream
	// order, confirmed or not; last is the last source routed to each partition in this term;
	// copied is the last source at and below which every source routed, a source no partition
	// concerns among them, is confirmed by each owner it concerns. The lanes read window under mu,
	// and the router's goroutine changes it under mu while they run.
	window []routedSource
	last   map[uint32]uint64
	copied uint64
	// aboveCheckpoint is len(window), and the most it held in the current timed window.
	aboveCheckpoint scan.WindowMax
	// mu guards window while lanes run, and pending and the lanes' copy steps. lanes are Run's lanes
	// while it runs, nil otherwise, and pending the sources Run routed that some owner they concern
	// has not confirmed yet, in stream order, each with how many have not (advance).
	mu      sync.Mutex
	lanes   *lanes
	pending []pendingSource
	// committed is the router's last committed checkpoint, and once whether this term has
	// committed one.
	committed uint64
	once      bool

	stored, routes atomic.Uint64
}

// delivery is one delivery of the router's durable: its source's sequence and how it is
// acknowledged or handed back.
type delivery struct {
	seq      uint64
	delivery store.Delivery
}

// routedSource is a source the router routed, and the partitions it concerns.
type routedSource struct {
	seq        uint64
	partitions []uint32
}

// ActivateRouter acquires the router slot of cfg on conn, a connection as fan-out's storage user,
// and returns the router ready for its first source. It acquires the slot in every step
// (store.Acquire) and keeps the slot's intervals from then on, its liveness among them; holds a
// slot its takeover took in the phase damaged, routing nothing, until the damage ends and the
// slot's owner writes its owner key active (store.Owner.HoldDamaged); reads both streams'
// identities, its checkpoint, witnessed by an unchanged rewrite, and the follows of every context
// the owners committed, up to that witness (recoverRouter); opens its durable; and commits its
// first checkpoint, the one it recovered, so its later batches accept it.
func ActivateRouter(ctx context.Context, conn *nats.Conn, cfg Config) (*Router, error) {
	return activateRouter(ctx, conn, cfg, false)
}

// activateRouter is ActivateRouter; ifFree, it acquires the slot with store.AcquireIfFree, whose
// first step checks the slot's liveness key again with its first reads, as the arm's acquisition
// does.
func activateRouter(ctx context.Context, conn *nats.Conn, cfg Config, ifFree bool) (*Router, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	cfg = cfg.withShared()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("router: open JetStream: %w", err)
	}
	running, halt := context.WithCancel(context.Background())
	r := &Router{
		cfg: cfg, log: cfg.logger().With("router", cfg.Holder), clock: cfg.clock(), conn: conn, js: js, client: store.StorageClient(conn),
		running: running, halt: halt, halted: make(chan struct{}),
		contexts: map[protocol.ContextKey]protocol.ContextState{}, last: map[uint32]uint64{},
	}
	var runs sync.WaitGroup
	go func() {
		<-running.Done()
		runs.Wait()
		close(r.halted)
	}()
	ok := false
	defer func() {
		if !ok {
			r.Close()
		}
	}()
	acquire := store.Acquire
	if ifFree {
		acquire = store.AcquireIfFree
	}
	owner, err := acquire(ctx, conn, store.Config{
		Partition: listenerwire.RouterSlot, Partitions: cfg.Partitions, Holder: cfg.Holder,
		CheckpointEvery: cfg.CheckpointEvery, LivenessEvery: cfg.LivenessEvery, FenceRefreshEvery: cfg.FenceRefreshEvery,
		Clock: cfg.Clock, Logger: cfg.Logger, ClockSkew: cfg.ClockSkew, ValidationClaims: cfg.ValidationClaims, Unreadable: cfg.Unreadable,
		AfterOwnerKey: cfg.AfterOwnerKey,
	})
	if err != nil {
		return nil, err
	}
	r.owner = owner
	r.log = r.log.With("term", owner.Term())
	runs.Add(1)
	go func() {
		defer runs.Done()
		if err := owner.Run(running); err != nil && running.Err() == nil {
			r.log.Warn("the router's slot owner stopped", "error", err)
		}
	}()
	if err := owner.HoldDamaged(ctx); err != nil {
		return nil, err
	}
	if err := r.readAfterHold(ctx); err != nil {
		return nil, err
	}
	for {
		err := r.recoverRouter(ctx)
		if err == nil {
			break
		}
		if err := r.undecided(ctx, "the takeover's read of its checkpoint and follows", err); err != nil {
			return nil, err
		}
	}
	open, cancel := context.WithTimeout(ctx, store.OpenRequestWait)
	r.durable, err = js.Consumer(open, bus.Stream, Durable())
	cancel()
	if err != nil {
		return nil, fmt.Errorf("router: open its durable %s: %w", Durable(), err)
	}
	if err := r.commit(ctx, r.committed); err != nil {
		return nil, err
	}
	ok = true
	r.log.Info("the router took its term", "checkpoint", r.committed)
	return r, nil
}

// readAfterHold reads what a writer hold may have changed. It stops the router, which routes
// nothing more, where a restore of envoy_fanout took the router's owner key back
// (store.Owner.HoldsOwnerKey); it refreshes the source identity and recovery chain, since positions
// above a restored tail name lost sources, not the new sources that reuse their sequences; it reads
<<<<<<< ours
// the epoch of the bucket's source again (store.ReadContextEpoch), since a restore may have attached
// the next epoch's consumer; and it takes the router back to a checkpoint a restore of envoy_fanout
// put back (rewind). A read of those streams that fails, with no answer within its wait or answered
// by a copy that names no leader, decides nothing (store.ErrUndecided): it takes nothing, and the
// next call reads them all again.
=======
// the epoch of the bucket's source again (store.ReadHeadEpochs), since a restore may have attached
// the next epoch's consumer, and where writers resumed after a restore of the bucket newer than the
// one it last read, it reads every head key and routes nothing until each value it read has landed
// (awaitHeads); and it takes the router back to a checkpoint a restore of envoy_fanout put back
// (rewind).
>>>>>>> theirs
func (r *Router) readAfterHold(ctx context.Context) error {
	reconnects, violation := r.conn.Stats().Reconnects, r.conn.LastError()
	if !errors.Is(violation, nats.ErrPermissionViolation) {
		violation = nil
	}
	if r.identity != "" && reconnects == r.reconnects && violation == r.violation {
		return nil
	}
	if r.identity != "" {
		if err := r.owner.HoldsOwnerKey(ctx); err != nil {
			return err
		}
	}
	if r.lanes != nil {
		// What follows maps or takes back what the router routed: it waits for every copy step in
		// flight, as it waits between two sources outside Run.
		if err := r.lanes.drain(ctx); err != nil {
			return err
		}
	}
	records := r.cfg.Records
	if records == nil {
		records = store.StreamRecords(r.client)
	}
	chain, err := records.Read(ctx, bus.Stream)
	if err != nil {
		return fmt.Errorf("%w: %w", store.ErrUndecided, err)
	}
	mailboxes, err := records.Read(ctx, native.MailboxStream)
	if err != nil {
		return fmt.Errorf("%w: %w", store.ErrUndecided, err)
	}
	epochs, err := store.ReadHeadEpochs(ctx, r.client)
	if err != nil {
		return fmt.Errorf("%w: %w", store.ErrUndecided, err)
	}
	r.heads = store.NewHeadRecords(store.LeaderBucket{Client: r.client, Log: r.log, Unreadable: r.cfg.Unreadable}, epochs.Last)
	restore := r.bucketRestore
	r.bucketRestore = 0
	if epochs.Restored {
		r.bucketRestore = epochs.First
	}
	if r.identity != "" && r.bucketRestore > restore {
		heads, err := r.owner.ReadStartHeads(ctx, r.cfg.Partitions)
		if err != nil {
			r.bucketRestore = restore
			return err
		}
		if err := r.awaitHeads(ctx, heads); err != nil {
			r.bucketRestore = restore
			return err
		}
	}
	if r.identity != "" && chain.Identity != r.identity {
		mapPosition := func(seq uint64) uint64 {
			mapped, _ := chain.Map(r.identity, seq)
			return mapped
		}
		r.committed, r.copied = mapPosition(r.committed), mapPosition(r.copied)
		r.incoming = slices.DeleteFunc(r.incoming, func(src protocol.Source) bool {
			return mapPosition(src.Seq) != src.Seq
		})
		r.behind = slices.DeleteFunc(r.behind, func(src protocol.Source) bool {
			return mapPosition(src.Seq) != src.Seq
		})
		for i := range r.incoming {
			r.incoming[i].StreamID = chain.Identity
		}
		for i := range r.behind {
			r.behind[i].StreamID = chain.Identity
		}
		r.seen = r.copied
		if n := len(r.incoming); n > 0 {
			r.seen = r.incoming[n-1].Seq
		}
		r.window = slices.DeleteFunc(r.window, func(w routedSource) bool { return mapPosition(w.seq) != w.seq })
		r.aboveCheckpoint.Set(len(r.window))
		r.viewChanges = slices.DeleteFunc(r.viewChanges, func(change routingChange) bool { return mapPosition(change.seq) != change.seq })
		for p, seq := range r.last {
			r.last[p] = mapPosition(seq)
		}
		r.once = false
		// The deliveries since the last CommitStep are the replaced stream's, which the owner
		// drops unacknowledged (store.Owner.ObserveNotifications).
		r.deliveries = nil
	}
	r.identity, r.mailboxes = chain.Identity, mailboxes.Identity
	if err := r.rewind(ctx); err != nil {
		return err
	}
	r.reconnects, r.violation = reconnects, violation
	r.owner.ObserveNotifications(chain)
	return nil
}

// rewind takes the router back to its checkpoint where a restore of envoy_fanout put back one
// below the last it committed, under the stream identity it routes: each owner's checkpoint went
// back with it, so the router routes again every source after it, in stream order, read from the
// stream, since its durable acknowledged them and delivers none of them again
// (store.Owner.ReadSkipped): where that read does not decide each of them, the router routes none
// of them yet, and the caller takes the whole step again. It reads the checkpoint witnessed by an
// unchanged rewrite (store.Owner.WitnessCheckpoint), as at its takeover: a deposed leader's older
// checkpoint, or none, would take it back too far or not at all. Before its first commit there is
// nothing to take back.
func (r *Router) rewind(ctx context.Context) error {
	if r.committed == 0 {
		return nil
	}
	checkpoint, witness, err := r.owner.WitnessCheckpoint(ctx)
	if err != nil || checkpoint.SourceStreamID != r.identity || checkpoint.SourceSeq >= r.committed {
		return err
	}
	if err := r.owner.Rewind(*checkpoint); err != nil {
		return err
	}
	view, err := store.ReadState(ctx, r.client, r.log, witness, store.RoutingPrefix)
	if err != nil {
		return err
	}
	if err := r.restoreView(ctx, view); err != nil {
		return err
	}
	r.viewChanges = nil
	again, _, err := r.owner.ReadSkipped(ctx, ">", checkpoint.SourceSeq, r.copied+1)
	if err != nil {
		return err
	}
	sources := make([]protocol.Source, 0, len(again)+len(r.incoming))
	for _, raw := range again {
		sources = append(sources, r.sourceOf(raw.Sequence, raw.Subject, raw.Time, raw.Header, raw.Data))
	}
	r.log.Warn("a restore of envoy_fanout took the router's checkpoint back; it routes each source after it again",
		"checkpoint", checkpoint.SourceSeq, "committed", r.committed, "routed", r.copied)
	r.incoming = append(sources, r.incoming...)
	r.committed, r.copied, r.once = checkpoint.SourceSeq, checkpoint.SourceSeq, false
	r.window, r.last = nil, map[uint32]uint64{}
	r.aboveCheckpoint.Set(len(r.window))
	return nil
}

// recoverRouter recovers only the router's private checkpointed view. Where its checkpoint lies
// below the sequence before ENVOY_NOTIFICATIONS' first, read at the stream's leader, every source
// between them left the stream before any router routed it, and the router routes on from that
// sequence: each route of its term names it as the last source routed to a partition until a
// source is (Route.After), and the window holds it as a source of every partition, so the router's
// checkpoint passes it only once each owner's has (CommitStep). Then, as each owner does at its
// activation (scan.Acquisition.Activate), it reads every head key after such a restart and after a
// restore of envoy_context_records whose epoch no context of its view names, waits until each
// value has landed (awaitHeads), and after such a restart sets its view of each context at the
// first retained source (store.HeadRecords.StartState), stored with its next commit past it.
func (r *Router) recoverRouter(ctx context.Context) error {
	checkpoint, _, err := r.owner.TakeoverCheckpoint()
	if err != nil {
		return err
	}
	r.committed = checkpoint.SourceSeq
	if checkpoint.SourceStreamID != r.identity {
		r.log.Warn("the router's checkpoint names another identity of its stream; it routes from the stream's first source",
			"checkpoint_identity", checkpoint.SourceStreamID, "identity", r.identity)
		r.committed = 0
	}
	r.seen, r.copied = r.committed, r.committed
	r.window, r.last = nil, map[uint32]uint64{}
	r.aboveCheckpoint.Set(len(r.window))
	status, err := r.cfg.ClockSkew.Read(ctx, r.client, bus.Stream, "")
	if err != nil {
		return fmt.Errorf("router: read %s's first sequence: %w", bus.Stream, err)
	}
	floor := max(status.FirstSequence, 1) - 1
	below := r.committed < floor
	if below {
		r.log.Warn("the router's checkpoint lies below its stream's first source; it routes on from the sequence before that source",
			"checkpoint", r.committed, "first", status.FirstSequence)
		r.seen, r.copied = floor, floor
		all := make([]uint32, r.cfg.Partitions)
		for p := range all {
			all[p] = uint32(p)
			r.last[uint32(p)] = floor
		}
		r.window = []routedSource{{seq: floor, partitions: all}}
		r.aboveCheckpoint.Set(len(r.window))
	}
	states, err := r.owner.RecoveredState()
	if err != nil {
		return err
	}
	if err := r.restoreView(ctx, states); err != nil {
		return err
	}
	return r.startHeads(ctx, below, floor)
}

func (r *Router) startHeads(ctx context.Context, below bool, at uint64) error {
	var newest uint64
	for _, st := range r.contexts {
		newest = max(newest, st.Epoch)
	}
	if !below && r.bucketRestore <= newest {
		return nil
	}
	heads, err := r.owner.ReadStartHeads(ctx, r.cfg.Partitions)
	if err != nil {
		return err
	}
	if err := r.awaitHeads(ctx, heads); err != nil || !below {
		return err
	}
	for _, key := range heads.Keys {
		ck := protocol.ContextKey{Session: key.Session, Context: key.Context}
		st, ok, err := r.heads.StartState(ctx, r.client, r.identity, key, at)
		if err != nil {
			return err
		}
		if !ok {
			delete(r.contexts, ck)
			continue
		}
		r.contexts[ck] = st
		value, ok := store.ContextStateValue(st, time.Time{})
		if !ok {
			continue
		}
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return err
		}
		r.viewChanges = append(r.viewChanges, routingChange{seq: at, key: store.RoutingPrefix + key.Session + "." + key.Context, value: encoded})
	}
	return nil
}

func (r *Router) awaitHeads(ctx context.Context, heads *store.StartHeads) error {
	for {
		err := heads.Landed(ctx)
		if !errors.Is(err, store.ErrUndecided) {
			return err
		}
		if stop := r.stopped(ctx); stop != nil {
			return stop
		}
		if err := r.clock.Sleep(ctx, r.cfg.retryEvery()); err != nil {
			return err
		}
	}
}

func (r *Router) restoreView(ctx context.Context, states map[string][]byte) error {
	const prefix = store.RoutingPrefix
	clear(r.contexts)
	for _, name := range slices.Sorted(maps.Keys(states)) {
		sid, ctxID, ok := strings.Cut(strings.TrimPrefix(name, prefix), ".")
		if !ok {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](states[name])
		if err != nil {
			return fmt.Errorf("router: the context state of %s/%s: %w", sid, ctxID, err)
		}
		st, err := r.heads.Resume(ctx, sid, ctxID, value)
		if err != nil {
			return fmt.Errorf("router: the context %s/%s: %w", sid, ctxID, err)
		}
		if hydrated, err := r.heads.HydrateTopics(ctx, sid, ctxID, st); err == nil {
			st = hydrated
		}
		r.contexts[protocol.ContextKey{Session: sid, Context: ctxID}] = st
	}
	return nil
}

// undecided answers err, the error of what, unless it is a read that decides nothing
// (store.ErrUndecided), or one the storage connection refused while nats.go reconnects it
// (bus.ErrReconnecting), and answers the slot owner's stop where the owner has stopped. A read that
// decides nothing it reports and waits a retry interval for, and one refused while the connection
// reconnects it reports and waits for the connection to be back (store.AwaitReconnection), for the
// caller to read again: after a reconnect the router's next read after a writer hold
// (readAfterHold) reads everything a hold may have changed again. It answers nil then, ctx's error
// once ctx ends, and err where the connection closed, since nothing reconnects it.
func (r *Router) undecided(ctx context.Context, what string, err error) error {
	reconnecting := errors.Is(err, bus.ErrReconnecting)
	if !reconnecting && !errors.Is(err, store.ErrUndecided) {
		return err
	}
	if stop := r.owner.Err(); stop != nil {
		return stop
	}
	if !reconnecting {
		r.log.Warn("a read decides nothing yet; the router reads again", "what", what, "error", err)
		return r.clock.Sleep(ctx, r.cfg.retryEvery())
	}
	r.log.Warn("a read was refused while the storage connection reconnects; the router writes nothing and reads again once the connection is back", "what", what, "error", err)
	if store.AwaitReconnection(ctx, r.conn) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Term is the router's term.
func (r *Router) Term() uint64 { return r.owner.Term() }

// Counts are what the router counted: each source it took, once, and each route it sent.
func (r *Router) Counts() Counts {
	return Counts{Stored: r.stored.Load(), Routes: r.routes.Load()}
}

// TakeWindowMaxAboveCheckpoint ends the router's current timed window and answers the most sources
// it held above its committed checkpoint at once in it (window, scan.WindowMax.Take).
func (r *Router) TakeWindowMaxAboveCheckpoint() int { return r.aboveCheckpoint.Take() }

// CopyStep is the first of a source's two steps. It takes the router's next source (receive) and
// routes it to the owner of each partition it concerns, which takes it after every source routed
// to it before, decides it, stores every copy and marker the stream accepts and confirms; it
// returns once each has (routeAndWait). Neither any checkpoint nor any acknowledgement moves:
// CommitStep moves them. It returns once it has routed one source, or once ctx ends.
func (r *Router) CopyStep(ctx context.Context) error {
	for {
		if err := r.stopped(ctx); err != nil {
			return err
		}
		if err := r.readAfterHold(ctx); err != nil {
			if err := r.undecided(ctx, "the read after a writer hold", err); err != nil {
				return err
			}
			continue
		}
		if len(r.incoming) > 0 {
			src := r.incoming[0]
			r.incoming = r.incoming[1:]
			if err := r.routeAndWait(ctx, src); err != nil {
				if stop := r.stopped(ctx); stop != nil {
					return stop
				}
				return err
			}
			return nil
		}
		if err := r.receive(ctx, 1, r.cfg.checkpointEvery()); err != nil {
			return err
		}
	}
}

// CommitStep is the second of a source's two steps. It asks the owner of each partition a routed
// source concerns for a checkpoint through copied, the last source below the first one some owner
// it concerns has not confirmed, naming the last source the owner confirmed, and waits for each:
// an owner answers once its copies and a checkpoint that passes every source it confirmed are
// durable, or, where a source waits unsettled because a full stream refuses its copies, with the
// checkpoint before it. An owner no source since the router's last checkpoint through copied
// concerns is asked once, and not again where it does not answer within the route bound, so its
// checkpoint keeps beside the router's, which does not wait on its answer. The router then commits
// its own checkpoint through the last source below the first one an owner has not checkpointed, a
// source no partition concerns included, and holds each delivery since the last CommitStep,
// acknowledging each the committed checkpoint covers (store.Owner.Hold), and the rest at the
// commit that covers them. A step with nothing routed since the last commits nothing, and still
// holds the deliveries. Copy steps Run's lanes have in flight go on meanwhile.
func (r *Router) CommitStep(ctx context.Context) error {
	if err := r.stopped(ctx); err != nil {
		return err
	}
	if err := r.readAfterHold(ctx); err != nil {
		return err
	}
	after := make([]uint64, r.cfg.Partitions)
	r.mu.Lock()
	r.advance()
	for p := range after {
		after[p] = r.confirmedLast(uint32(p))
	}
	r.mu.Unlock()
	through := r.copied
	if !r.once || through != r.committed || len(r.window) > 0 {
		need := map[uint32]uint64{}
		for _, w := range r.window {
			if w.seq > through {
				break
			}
			for _, p := range w.partitions {
				need[p] = w.seq
			}
		}
		checkpoints := make([]uint64, r.cfg.Partitions)
		all := make([]uint32, r.cfg.Partitions)
		for p := range all {
			all[p] = uint32(p)
		}
		target := through
		err := r.each(ctx, all, func(ctx context.Context, p uint32) error {
			if need[p] == 0 {
				r.commitOnce(ctx, p, target, after[p])
				return nil
			}
			c, err := r.commitTo(ctx, p, target, after[p])
			checkpoints[p] = c
			return err
		})
		if err != nil {
			return err
		}
		for p, seq := range need {
			if checkpoints[p] < seq {
				through = min(through, r.firstAbove(p, checkpoints[p])-1)
			}
		}
		through = max(through, r.committed)
		if !r.once || through != r.committed {
			if err := r.commit(ctx, through); err != nil {
				return err
			}
		}
		r.mu.Lock()
		r.window = slices.DeleteFunc(r.window, func(w routedSource) bool { return w.seq <= through })
		r.aboveCheckpoint.Set(len(r.window))
		r.mu.Unlock()
	}
	for len(r.deliveries) > 0 {
		d := r.deliveries[0]
		if err := r.owner.Hold(d.seq, d.delivery); err != nil {
			r.release()
			return err
		}
		r.deliveries[0] = delivery{}
		r.deliveries = r.deliveries[1:]
	}
	r.deliveries = nil
	return nil
}

// commit commits the router's checkpoint through through, conditional on the router's owner key
// (store.Owner.Advance, store.Owner.Checkpoint), which acknowledges each held delivery it covers.
func (r *Router) commit(ctx context.Context, through uint64) error {
	partitions := uint64(r.cfg.Partitions)
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: r.identity, SourceSeq: through, MailboxStreamID: r.mailboxes, Partitions: &partitions}
	if err := r.commitView(ctx, through, checkpoint); err != nil {
		return err
	}
	if err := r.owner.Checkpoint(ctx); err != nil {
		return err
	}
	r.committed, r.once = through, true
	return nil
}

// firstAbove is the first source of the window routed to partition above seq.
func (r *Router) firstAbove(partition uint32, seq uint64) uint64 {
	for _, w := range r.window {
		if w.seq > seq && slices.Contains(w.partitions, partition) {
			return w.seq
		}
	}
	return r.copied + 1
}

// Run takes the router's steps until ctx ends or its slot's owner stops, and answers why: it routes
// each source its last pull delivered on its lanes (route) while each lane has room, and takes
// CommitStep once each checkpoint interval, whatever copy steps the lanes have in flight. A pull
// waits at most until the next checkpoint is due; with sources taken and a lane with no room, the
// router waits as long for a confirmation instead. Where a read of the sources a delivery skipped
// found damage, the router routes nothing more and commits nothing until the damage ends
// (store.Owner.HoldDamaged), and then reads them again; the copy steps its lanes have in flight go
// on meanwhile. Where it ends with another error while ctx runs, the slot's owner stops
// (store.Owner.Abandon): nothing runs the router after it, so its liveness must age out for another
// replica to take the router.
func (r *Router) Run(ctx context.Context) error {
	err := r.run(ctx)
	if err != nil && ctx.Err() == nil && r.owner.Err() == nil {
		r.log.Warn("the router's run ended; its slot's owner stops, and another replica takes the router once its liveness ages out", "error", err)
		_ = r.owner.Abandon(err)
	}
	return err
}

func (r *Router) run(ctx context.Context) error {
	lanes := r.startLanes(ctx)
	defer lanes.stop()
	every := r.cfg.checkpointEvery()
	commitAt := r.clock.Now().Add(every)
	for {
		if err := r.stopped(ctx); err != nil {
			return err
		}
		if err := r.owner.HoldDamaged(ctx); err != nil {
			return err
		}
		if err := lanes.failed(); err != nil {
			return err
		}
		if err := r.readAfterHold(ctx); err != nil {
			if err := r.undecided(ctx, "the read after a writer hold", err); err != nil {
				return err
			}
			continue
		}
		wait := max(commitAt.Sub(r.clock.Now()), 10*time.Millisecond)
		switch {
		case len(r.incoming) == 0:
			if err := r.receive(ctx, r.cfg.batch(), wait); err != nil {
				return err
			}
		case !lanes.room():
			if err := lanes.await(ctx, wait); err != nil {
				return err
			}
		}
		for len(r.incoming) > 0 && r.clock.Now().Before(commitAt) && lanes.room() {
			src := r.incoming[0]
			r.incoming = r.incoming[1:]
			if err := r.route(ctx, src); err != nil {
				return err
			}
		}
		if now := r.clock.Now(); !now.Before(commitAt) {
			if err := r.CommitStep(ctx); err != nil {
				if stop := r.stopped(ctx); stop != nil {
					return stop
				}
				r.log.Warn("the router could not commit its checkpoint; it commits at its next interval", "error", err)
			}
			commitAt = now.Add(every)
		}
	}
}

// Drain ends the router's term in order: it stops its intervals, hands back every delivery it has
// not acknowledged (release, store.Owner.Release), so the next router receives each at once, and
// takes its liveness key out where it still names this term, so another replica takes the router
// over at once. It commits nothing more: the owners a commit step asks may be draining beside it,
// and the next router routes again each source routed since this one's last checkpoint, which
// every owner past it answers at once.
func (r *Router) Drain(ctx context.Context) error {
	r.Close()
	<-r.halted
	r.release()
	r.owner.Release()
	request := func() (context.Context, context.CancelFunc) {
		return r.clock.WithTimeout(ctx, store.LivenessRequestWait(r.cfg.LivenessEvery))
	}
	open, cancel := request()
	liveness, err := r.js.KeyValue(open, topology.FanoutLivenessBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("router: open %s: %w", topology.FanoutLivenessBucket, err)
	}
	key := store.LivenessKey(listenerwire.RouterSlot)
	get, cancel := request()
	entry, err := liveness.Get(get, key)
	cancel()
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("router: read its liveness: %w", err)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
	if err != nil || value.Holder != r.cfg.Holder || value.Term != r.owner.Term() {
		return nil
	}
	del, cancel := request()
	defer cancel()
	if err := liveness.Delete(del, key, jetstream.LastRevision(entry.Revision())); err != nil && !errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return fmt.Errorf("router: take its liveness out: %w", err)
	}
	return nil
}

// Close stops the router's intervals. The router then renews nothing, and its liveness key ages
// out.
func (r *Router) Close() {
	r.haltOnce.Do(r.halt)
}

// stopped is the slot owner's stop, or ctx's error once ctx ended. At the owner's stop it hands
// back the deliveries since the last CommitStep (release); the owner's own stop hands back those
// it holds.
func (r *Router) stopped(ctx context.Context) error {
	if r.owner != nil {
		if err := r.owner.Err(); err != nil {
			r.release()
			return err
		}
	}
	return ctx.Err()
}

// ended is the slot owner's stop, or ctx's error once ctx ended, as stopped answers it, but it
// hands back no delivery: the goroutines that send copy and commit steps (each, lanes) read it
// beside the router's own, which alone holds the deliveries.
func (r *Router) ended(ctx context.Context) error {
	if err := r.owner.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

// release hands back each delivery since the last CommitStep, with no acknowledgement
// (store.Delivery.Nak), so the next router receives it at once rather than after the durable's
// acknowledgement wait.
func (r *Router) release() {
	for _, d := range r.deliveries {
		if err := d.delivery.Nak(); err != nil {
			r.log.Warn("a delivery could not be handed back; the durable delivers it again after its acknowledgement wait", "seq", d.seq, "error", err)
		}
	}
	r.deliveries = nil
}

// receive takes the router's next sources. Where sources wait behind a gap whose read decided
// nothing, it pulls nothing: it waits until readAt, at most wait, and then reads the gap again
// (takeBehind). Otherwise it pulls up to batch deliveries of the router's durable, waiting at most
// wait for the first and taking the rest it has ready at once, and takes each (take); a pull whose
// delivery leaves sources behind a gap takes no more. A pull that ends with no delivery is no
// error.
func (r *Router) receive(ctx context.Context, batch int, wait time.Duration) error {
	if len(r.behind) > 0 {
		if err := r.clock.Sleep(ctx, min(r.readAt.Sub(r.clock.Now()), wait)); err != nil {
			return err
		}
		if r.clock.Now().Before(r.readAt) {
			return nil
		}
		return r.takeBehind(ctx)
	}
	first, err := r.durable.Next(jetstream.FetchMaxWait(wait))
	switch {
	case errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoMessages):
		return nil
	case err != nil:
		if stop := r.stopped(ctx); stop != nil {
			return stop
		}
		r.log.Warn("a pull of the router's durable failed; it pulls again", "error", err)
		return r.clock.Sleep(ctx, r.cfg.retryEvery())
	}
	if err := r.take(ctx, first); err != nil || batch <= 1 || len(r.behind) > 0 {
		return err
	}
	rest, err := r.durable.FetchNoWait(batch - 1)
	if err != nil {
		if stop := r.stopped(ctx); stop != nil {
			return stop
		}
		r.log.Warn("a pull of the router's durable failed; it pulls again", "error", err)
		return nil
	}
	for msg := range rest.Messages() {
		if err := r.take(ctx, msg); err != nil {
			return err
		}
	}
	if err := rest.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
		if stop := r.stopped(ctx); stop != nil {
			return stop
		}
		r.log.Warn("a pull of the router's durable ended in an error; it pulls again", "error", err)
	}
	return nil
}

// take keeps msg, a delivery of the router's durable, for the next CommitStep to hold, and takes
// its source after those a former router's deliveries hold before it (takeBehind). A delivery of a
// source the router has taken already, or keeps behind a gap, is a delivery again, and adds
// nothing else.
func (r *Router) take(ctx context.Context, msg jetstream.Msg) error {
	meta, err := msg.Metadata()
	if err != nil {
		r.log.Warn("a delivery of the router's durable carried no metadata", "subject", msg.Subject(), "error", err)
		return nil
	}
	seq := meta.Sequence.Stream
	r.deliveries = append(r.deliveries, delivery{seq: seq, delivery: store.Delivery{Ack: msg.Ack, Nak: msg.Nak}})
	if n := len(r.behind); seq <= r.seen || n > 0 && seq <= r.behind[n-1].Seq {
		return nil
	}
	if len(r.behind) == 0 && seq == r.seen+1 {
		r.incoming = append(r.incoming, r.sourceOf(seq, msg.Subject(), meta.Timestamp, msg.Headers(), msg.Data()))
		r.seen = seq
		return nil
	}
	r.behind = append(r.behind, r.sourceOf(seq, msg.Subject(), meta.Timestamp, msg.Headers(), msg.Data()))
	if len(r.behind) > 1 {
		return nil
	}
	return r.takeBehind(ctx)
}

// takeBehind takes each source behind, in order, each after the sources it skipped past the last
// sequence the router took, which it reads from the stream directly (store.Owner.ReadSkipped). A
// read that decides nothing, or fails, takes the sources it read before the first sequence it could
// not decide, and leaves that source and those after it behind, to be read again a retry interval
// later (receive): the router takes no later source meanwhile.
func (r *Router) takeBehind(ctx context.Context) error {
	for len(r.behind) > 0 {
		src := r.behind[0]
		if src.Seq > r.seen+1 {
			skipped, through, err := r.owner.ReadSkipped(ctx, ">", r.seen, src.Seq)
			for _, raw := range skipped {
				r.incoming = append(r.incoming, r.sourceOf(raw.Sequence, raw.Subject, raw.Time, raw.Header, raw.Data))
			}
			r.seen = through
			if err != nil {
				if stop := r.stopped(ctx); stop != nil {
					return stop
				}
				r.log.Warn("the router could not read the sources a delivery skipped; it reads them again a retry interval later", "after", r.seen, "before", src.Seq, "error", err)
				r.readAt = r.clock.Now().Add(r.cfg.retryEvery())
				return nil
			}
		}
		r.incoming = append(r.incoming, src)
		r.seen = src.Seq
		r.behind = r.behind[1:]
	}
	r.behind = nil
	return nil
}

// sourceOf is a stored message of ENVOY_NOTIFICATIONS as the router takes it.
func (r *Router) sourceOf(seq uint64, subject string, storedAt time.Time, header nats.Header, data []byte) protocol.Source {
	return protocol.Source{StreamID: r.identity, Seq: seq, Subject: subject, StoredAt: storedAt, Header: header, Data: data}
}

// route puts src's copy step on the lane of each partition it concerns (concerns), after every
// source routed to it before, and returns: the lanes send them (lanes), and advance moves copied
// past src once each owner has confirmed its own.
func (r *Router) route(ctx context.Context, src protocol.Source) error {
	partitions, err := r.concerns(ctx, src)
	if err != nil {
		return err
	}
	r.countStored(src)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, pendingSource{seq: src.Seq, left: len(partitions)})
	for _, p := range partitions {
		r.lanes.add(p, copyStep{seq: src.Seq, after: r.last[p]})
	}
	r.routed(src.Seq, partitions)
	return nil
}

// routeAndWait routes src to the owner of each partition it concerns (concerns), to each at once,
// and returns once each has confirmed its copy step.
func (r *Router) routeAndWait(ctx context.Context, src protocol.Source) error {
	partitions, err := r.concerns(ctx, src)
	if err != nil {
		return err
	}
	r.countStored(src)
	err = r.each(ctx, partitions, func(ctx context.Context, p uint32) error {
		return r.copyTo(ctx, p, src.Seq, r.last[p])
	})
	if err != nil {
		return err
	}
	r.routed(src.Seq, partitions)
	r.copied = src.Seq
	return nil
}

// countStored counts src in the stored series, unless Config.Omit selects it: the owner its route
// reaches skips that source, which no series counts.
func (r *Router) countStored(src protocol.Source) {
	if r.cfg.Omit == nil || !r.cfg.Omit(src.Subject, src.Seq) {
		r.stored.Add(1)
	}
}

// routed takes seq as the last source routed to each of partitions, the partitions it concerns,
// and keeps it in the window where it concerns any.
func (r *Router) routed(seq uint64, partitions []uint32) {
	for _, p := range partitions {
		r.last[p] = seq
	}
	if len(partitions) > 0 {
		r.window = append(r.window, routedSource{seq: seq, partitions: partitions})
		r.aboveCheckpoint.Set(len(r.window))
	}
}

// concerns are the partitions src concerns, in ascending order: a context head's session's,
// which the index of contexts takes first; every partition for an authority change or pass record;
// the session's for direct mail, an agent input, a sender notice or a merge-state copy; each
// partition with a registered context whose topics hold a topic's or a repository event's subject
// (protocol.TopicHolds); and none for any other source. Whether a context's scope permits a copy,
// or a cut or the authority withholds it, the owner's core decides.
func (r *Router) concerns(ctx context.Context, src protocol.Source) ([]uint32, error) {
	cls := protocol.Classify(src.Subject)
	switch cls.Class {
	case protocol.ClassContextRecord:
		if err := r.follow(ctx, src, cls); err != nil {
			return nil, err
		}
		return []uint32{native.FanoutPartition(cls.Session, r.cfg.Partitions)}, nil
	case protocol.ClassAuthorityChange, protocol.ClassAuthorityPass:
		all := make([]uint32, r.cfg.Partitions)
		for p := range all {
			all[p] = uint32(p)
		}
		return all, nil
	case protocol.ClassDirect, protocol.ClassProjectlessDirect, protocol.ClassAgentInput, protocol.ClassSenderNotice, protocol.ClassMergeState:
		return []uint32{native.FanoutPartition(cls.Session, r.cfg.Partitions)}, nil
	case protocol.ClassTopic, protocol.ClassGitHub:
		var out []uint32
		for key, st := range r.contexts {
			if st.Status != listenerwire.FanoutContextStatusRegistered {
				continue
			}
			if len(st.Topics) != len(st.Follows) || slices.ContainsFunc(st.Topics, func(topic string) bool { return protocol.TopicHolds(topic, src.Subject) }) {
				out = append(out, native.FanoutPartition(key.Session, r.cfg.Partitions))
			}
		}
		slices.Sort(out)
		return slices.Compact(out), nil
	}
	return nil, nil
}

// follow applies src, a message on a context's head subject, to the index of contexts by the
// rule in force (protocol.ApplyHead), read through the head-record adapter. A message that is no
// record, and a head the adapter refuses, change nothing, as the owner's core applies nothing of
// them. An unavailable topic text leaves its partition a conservative candidate, without copy
// authority; only source authentication waits for a read that can decide it.
func (r *Router) follow(ctx context.Context, src protocol.Source, cls protocol.Classification) error {
	key := protocol.ContextKey{Session: cls.Session, Context: cls.Context}
	before, known := r.contexts[key]
	for {
		rec, err := r.heads.Head(ctx, src)
		switch {
		case errors.Is(err, store.ErrHeadRefused):
			r.log.Warn("the head-record adapter refused a sourced head; the index applies nothing of it", "seq", src.Seq, "subject", src.Subject, "error", err)
			return nil
		case err != nil:
			if stop := r.stopped(ctx); stop != nil {
				return stop
			}
			r.log.Warn("the head source metadata could not be authenticated; the router reads it again", "seq", src.Seq, "subject", src.Subject, "error", err)
			if err := r.clock.Sleep(ctx, r.cfg.retryEvery()); err != nil {
				return err
			}
			continue
		case rec == nil:
			return nil
		}
		if st, applied := protocol.ApplyHead(before, known, *rec, src.Seq); known || applied {
			if hydrated, err := r.heads.HydrateTopics(ctx, cls.Session, cls.Context, st); err == nil {
				st = hydrated
			}
			r.contexts[key] = st
			if value, ok := store.ContextStateValue(st, time.Time{}); ok {
				encoded, err := listenerwire.EncodeFanout(value)
				if err != nil {
					return err
				}
				r.viewChanges = append(r.viewChanges, routingChange{seq: src.Seq, key: store.RoutingPrefix + key.Session + "." + key.Context, value: encoded})
			}
		}
		return nil
	}
}

// each runs f for each partition, each in a goroutine of its own, and waits for all; the first
// error ends the context the others run under, and each error is answered.
func (r *Router) each(ctx context.Context, partitions []uint32, f func(context.Context, uint32) error) error {
	if len(partitions) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(partitions))
	var wg sync.WaitGroup
	for i, p := range partitions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if errs[i] = f(ctx, p); errs[i] != nil {
				cancel()
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// errRefused wraps an owner's refusal of a route: the router's term is below the one the owner last
// read, so a higher term holds the router.
var errRefused = errors.New("router: an owner refused a route")

// copyTo routes source seq to partition's owner, naming after, the last source routed to it
// before, and sends the route again until the owner confirms its copy step. An owner behind after
// is routed again each source since the router's last checkpoint that concerns its partition, in
// order (reroute), before seq.
func (r *Router) copyTo(ctx context.Context, partition uint32, seq, after uint64) error {
	for {
		answer, err := r.ask(ctx, partition, Route{Step: StepCopy, Term: r.owner.Term(), StreamID: r.identity, Seq: seq, After: after})
		if err != nil {
			if stop := r.ended(ctx); stop != nil {
				return stop
			}
			continue
		}
		switch answer.Status {
		case StatusCopied:
			return nil
		case StatusBehind:
			if err := r.reroute(ctx, partition, answer.Seq, seq); err != nil {
				return err
			}
		case StatusRefused:
			return fmt.Errorf("%w: partition %d's owner at term %d refused source %d at router term %d: %s", errRefused, partition, answer.Term, seq, r.owner.Term(), answer.Reason)
		default:
			r.log.Warn("an owner answered a copy step with no status the router knows", "partition", partition, "seq", seq, "status", answer.Status)
			if err := r.clock.Sleep(ctx, r.cfg.retryEvery()); err != nil {
				return err
			}
		}
	}
}

// commitTo asks partition's owner for a checkpoint through through, naming after, the last source
// the owner confirmed, until it answers with the checkpoint it committed; an owner behind after is
// routed again each source since the router's last checkpoint through after that concerns its
// partition first.
func (r *Router) commitTo(ctx context.Context, partition uint32, through, after uint64) (uint64, error) {
	for {
		answer, err := r.ask(ctx, partition, Route{Step: StepCommit, Term: r.owner.Term(), StreamID: r.identity, Seq: through, After: after})
		if err != nil {
			if stop := r.ended(ctx); stop != nil {
				return 0, stop
			}
			continue
		}
		switch answer.Status {
		case StatusCommitted:
			return answer.Seq, nil
		case StatusBehind:
			if err := r.reroute(ctx, partition, answer.Seq, after+1); err != nil {
				return 0, err
			}
		case StatusRefused:
			return 0, fmt.Errorf("%w: partition %d's owner at term %d refused a checkpoint through %d at router term %d: %s", errRefused, partition, answer.Term, through, r.owner.Term(), answer.Reason)
		default:
			r.log.Warn("an owner answered a commit step with no status the router knows", "partition", partition, "status", answer.Status)
			if err := r.clock.Sleep(ctx, r.cfg.retryEvery()); err != nil {
				return 0, err
			}
		}
	}
}

// commitOnce asks partition's owner once for a checkpoint through through, naming after, the last
// source the owner confirmed, where no source since the router's last checkpoint through through
// concerns the partition, and waits for no answer it does not get.
func (r *Router) commitOnce(ctx context.Context, partition uint32, through, after uint64) {
	if _, err := r.ask(ctx, partition, Route{Step: StepCommit, Term: r.owner.Term(), StreamID: r.identity, Seq: through, After: after}); err != nil && ctx.Err() == nil {
		r.log.Debug("an owner no routed source concerned did not answer a commit step", "partition", partition, "error", err)
	}
}

// reroute routes partition's owner, which answered that it has nothing after from, each source of
// the window above from and below before that concerns the partition, in order, each naming the
// one before it.
func (r *Router) reroute(ctx context.Context, partition uint32, from, before uint64) error {
	var again []uint64
	r.mu.Lock()
	for _, w := range r.window {
		if w.seq > from && w.seq < before && slices.Contains(w.partitions, partition) {
			again = append(again, w.seq)
		}
	}
	r.mu.Unlock()
	prev := from
	for _, seq := range again {
		if err := r.copyTo(ctx, partition, seq, prev); err != nil {
			return err
		}
		prev = seq
	}
	if prev == from {
		// Nothing of the window was routed again: wait a turn before the route that found the owner
		// behind is sent again.
		return r.clock.Sleep(ctx, r.cfg.retryEvery())
	}
	return nil
}

// ask sends route to partition's owner and answers its confirmation, waiting at most the route
// bound. With no owner subscribed, it waits a retry interval before it answers the error.
func (r *Router) ask(ctx context.Context, partition uint32, route Route) (Confirmation, error) {
	body, err := json.Marshal(route)
	if err != nil {
		return Confirmation{}, err
	}
	wait, cancel := r.clock.WithTimeout(ctx, r.cfg.routeWait())
	defer cancel()
	r.routes.Add(1)
	msg, err := r.conn.RequestWithContext(wait, RouteSubject(partition), body)
	if err != nil {
		if errors.Is(err, nats.ErrNoResponders) {
			_ = r.clock.Sleep(ctx, r.cfg.retryEvery())
		}
		return Confirmation{}, err
	}
	var answer Confirmation
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return Confirmation{}, fmt.Errorf("router: partition %d's owner answered %q: %w", partition, msg.Data, err)
	}
	return answer, nil
}
