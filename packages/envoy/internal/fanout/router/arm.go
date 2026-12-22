package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Arm runs the replica's acquired router and partitions. A local damage hold prevents the replica
// from acquiring the router until its damaged record reads whole, is deleted or leaves the
// stream. The damage alert requests operator investigation; the arm starts no restore.
type Arm struct {
	conn *nats.Conn
	cfg  Config
	log  *slog.Logger

	mu sync.Mutex
	// router is the router the arm runs now, nil for none; damaged holds the router after one it
	// ran stopped at a record it cannot load, nil for none; owned is each partition it runs now;
	// acquiring is each slot whose acquisition is under way, store.RouterSlot for the router's;
	// ended counts what the routers and owners it ran before counted.
	router    *Router
	damaged   *store.DamageHold
	owned     map[uint32]*Owner
	acquiring map[uint32]bool
	ended     Counts
	runs      sync.WaitGroup
	// running is whether Run is running.
	running atomic.Bool
}

// New is the read-once arm of cfg on conn, a connection as fan-out's storage user under
// store.InboxPrefix (store.DialStorage), which the replica's router and every owner it runs share,
// as they share the replica's ClockSkew and ValidationClaims.
func New(conn *nats.Conn, cfg Config) (*Arm, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	cfg = cfg.withShared()
	return &Arm{conn: conn, cfg: cfg, log: cfg.logger(), owned: map[uint32]*Owner{}, acquiring: map[uint32]bool{}}, nil
}

// ClockSkew is the replica's reading of its clock against the NATS servers', which its router and
// every owner it runs share (scan.Config.ClockSkew).
func (a *Arm) ClockSkew() *store.ClockSkew { return a.cfg.ClockSkew }

// Owned is each partition the arm runs now, in ascending order.
func (a *Arm) Owned() []uint32 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(func(yield func(uint32) bool) {
		for p := range a.owned {
			if !yield(p) {
				return
			}
		}
	})
}

// Routing reports whether the arm runs the router now.
func (a *Arm) Routing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.router != nil
}

// Counts are what the arm's routers and owners counted, those it runs now and those it ran before.
func (a *Arm) Counts() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	total := a.ended
	if a.router != nil {
		total.add(a.router.Counts())
	}
	for _, o := range a.owned {
		total.addOwner(o.Counts())
	}
	return total
}

// Run starts an acquisition of each eligible slot with none under way each round, concurrently
// and without an initial delay. A round waits for no acquisition, so the next one reads the
// liveness keys one read interval after it, and a slot whose key ages out a read after another's
// is taken while the other's takeover still runs. The round's liveness snapshot only selects
// candidates; each acquisition checks liveness again with its opening reads before attempting the
// owner-key compare-and-set. A local router damage hold is reconsidered before candidate
// selection, and holds no partition back. Cancellation waits for every started acquisition and
// owner loop, leaving acquired slots for Drain.
func (a *Arm) Run(ctx context.Context) error {
	if !a.running.CompareAndSwap(false, true) {
		return errors.New("router: the arm runs already")
	}
	defer a.running.Store(false)
	js, err := jetstream.New(a.conn)
	if err != nil {
		return fmt.Errorf("router: open JetStream: %w", err)
	}
	liveness, err := js.KeyValue(ctx, topology.FanoutLivenessBucket)
	if err != nil {
		return fmt.Errorf("router: open %s: %w", topology.FanoutLivenessBucket, err)
	}
	every := cmp.Or(a.cfg.ContendEvery, store.LivenessReadEvery)
	clk := a.cfg.clock()
	for {
		a.contend(ctx, liveness)
		select {
		case <-ctx.Done():
			a.runs.Wait()
			return nil
		case <-clk.After(every):
		}
	}
}

func (a *Arm) contend(ctx context.Context, liveness jetstream.KeyValue) {
	a.release(ctx)
	live, routed, ok := a.readLiveness(ctx, liveness)
	if !ok {
		return
	}
	if !routed && a.mayRoute() {
		a.acquire(ctx, store.RouterSlot, a.startRouter)
	}
	if len(a.Owned()) < int(a.cfg.Partitions) {
		for _, partition := range a.order() {
			if ctx.Err() != nil {
				break
			}
			if a.free(live, partition) {
				a.acquire(ctx, partition, func(ctx context.Context) { a.startOwner(ctx, partition) })
			}
		}
	}
}

// acquire runs start, slot's acquisition, on a goroutine Run's cancellation waits for, unless one
// of slot's is under way already.
func (a *Arm) acquire(ctx context.Context, slot uint32, start func(context.Context)) {
	a.mu.Lock()
	busy := a.acquiring[slot]
	a.acquiring[slot] = true
	a.mu.Unlock()
	if busy {
		return
	}
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		defer func() {
			a.mu.Lock()
			delete(a.acquiring, slot)
			a.mu.Unlock()
		}()
		start(ctx)
	}()
}

// mayRoute reports whether the arm may take the router: it runs none, and holds none for damage.
func (a *Arm) mayRoute() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.router == nil && a.damaged == nil
}

// release reads again the record a router it ran stopped at, where that read is due
// (store.DamageHold.Release), and lets the arm contend for the router again once the damage has
// ended.
func (a *Arm) release(ctx context.Context) {
	a.mu.Lock()
	hold := a.damaged
	a.mu.Unlock()
	if hold == nil {
		return
	}
	released, err := hold.Release(ctx, a.conn, a.cfg.clock().Now())
	switch {
	case err != nil:
		a.log.Warn("the read of the damaged router's record failed; the replica reads it again later", "holder", a.cfg.Holder, "error", err)
	case released:
		a.log.Info("the damaged router's record reads whole, is deleted or has left the stream; the replica contends for the router again", "holder", a.cfg.Holder)
		a.mu.Lock()
		a.damaged = nil
		a.mu.Unlock()
	}
}

// startRouter acquires the router and runs it until it stops or ctx ends; a router that stops
// while the arm runs is closed, and the arm contends for the router again, once the damage ends
// where it stopped at damage.
func (a *Arm) startRouter(ctx context.Context) {
	r, err := activateRouter(ctx, a.conn, a.cfg, true)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Info("the arm did not acquire the router; it contends again next round", "holder", a.cfg.Holder, "error", err)
		}
		return
	}
	a.mu.Lock()
	a.router = r
	a.ended.RouterTerms++
	a.mu.Unlock()
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		err := r.Run(ctx)
		if ctx.Err() != nil {
			// The arm is stopping: the router stays, for Drain.
			return
		}
		hold, damaged := store.HoldDamage(err, a.cfg.clock().Now())
		if damaged {
			a.log.Warn("the router stopped at a record its stream cannot load; the replica contends for it again only once the damage ends", "holder", a.cfg.Holder, "term", r.Term(), "error", err)
		} else {
			a.log.Warn("the router stopped; the replica contends for it again", "holder", a.cfg.Holder, "term", r.Term(), "error", err)
		}
		r.Close()
		a.mu.Lock()
		a.router = nil
		if damaged {
			a.damaged = hold
		}
		a.ended.add(r.Counts())
		a.mu.Unlock()
	}()
}

// startOwner acquires partition and runs its owner until it stops or ctx ends; an owner that stops
// while the arm runs is closed, and the arm contends for the partition again.
func (a *Arm) startOwner(ctx context.Context, partition uint32) {
	o, err := activateOwner(ctx, a.conn, a.cfg, partition, true)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Info("the arm did not acquire a partition; it contends again next round", "partition", partition, "holder", a.cfg.Holder, "error", err)
		}
		return
	}
	a.mu.Lock()
	a.owned[partition] = o
	a.mu.Unlock()
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		err := o.Run(ctx)
		if ctx.Err() != nil {
			// The arm is stopping: the partition stays owned, for Drain.
			return
		}
		a.log.Warn("a partition's owner stopped; the replica contends for the partition again", "partition", partition, "holder", a.cfg.Holder, "error", err)
		o.Close()
		a.mu.Lock()
		delete(a.owned, partition)
		a.ended.addOwner(o.Counts())
		a.mu.Unlock()
	}()
}

// readLiveness returns the round's candidate-selection snapshot. A missing value is not an
// absence proof; the acquisition checks liveness again before writing the owner key.
func (a *Arm) readLiveness(ctx context.Context, liveness jetstream.KeyValue) (map[uint32]string, bool, bool) {
	type read struct {
		holder   string
		held, ok bool
	}
	reads := make([]read, a.cfg.Partitions+1)
	var readers sync.WaitGroup
	for i := range reads {
		key := store.LivenessKey(store.RouterSlot)
		if i > 0 {
			key = store.LivenessKey(uint32(i - 1))
		}
		readers.Add(1)
		go func() {
			defer readers.Done()
			entry, err := liveness.Get(ctx, key)
			switch {
			case errors.Is(err, jetstream.ErrKeyNotFound):
				reads[i].ok = true
			case err != nil:
			default:
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
				reads[i] = read{holder: value.Holder, held: true, ok: err == nil}
			}
		}()
	}
	readers.Wait()
	live := map[uint32]string{}
	for i, r := range reads {
		if !r.ok {
			return nil, false, false
		}
		if i > 0 && r.held {
			live[uint32(i-1)] = r.holder
		}
	}
	return live, reads[0].held, true
}

// free reports whether partition has no live owner in live, nor is one the arm runs.
func (a *Arm) free(live map[uint32]string, partition uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, mine := a.owned[partition]
	_, owned := live[partition]
	return !mine && !owned
}

// order is every partition, starting from one the holder's name chooses, so replicas that start
// together try different partitions first.
func (a *Arm) order() []uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(a.cfg.Holder))
	start := h.Sum32() % a.cfg.Partitions
	out := make([]uint32, a.cfg.Partitions)
	for i := range out {
		out[i] = (start + uint32(i)) % a.cfg.Partitions
	}
	return out
}

// Drain ends what the arm runs, after Run has returned: each owner commits a checkpoint through its
// last settled source and takes its liveness key out (Owner.Drain), and the router takes its
// liveness key out (Router.Drain), so other replicas take them over at once rather than once the
// keys age out.
func (a *Arm) Drain(ctx context.Context) error {
	if a.running.Load() {
		return errors.New("router: the arm drains only once Run has returned")
	}
	a.mu.Lock()
	router, owned := a.router, a.owned
	a.router, a.owned = nil, map[uint32]*Owner{}
	a.mu.Unlock()
	var errs []error
	for _, partition := range slices.Sorted(func(yield func(uint32) bool) {
		for p := range owned {
			if !yield(p) {
				return
			}
		}
	}) {
		o := owned[partition]
		errs = append(errs, o.Drain(ctx))
		a.mu.Lock()
		a.ended.addOwner(o.Counts())
		a.mu.Unlock()
	}
	if router != nil {
		errs = append(errs, router.Drain(ctx))
		a.mu.Lock()
		a.ended.add(router.Counts())
		a.mu.Unlock()
	}
	return errors.Join(errs...)
}
