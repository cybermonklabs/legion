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
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Arm runs the replica's acquired router and partitions. A slot whose owner stopped at a skipped
// sequence stays stopped in its owner key, in the phase damaged: its owner holds it there while
// this replica lives, and a replica that takes it after a loss of this one holds it too, until the
// damage ends (store.Owner.HoldDamaged). The damage alert requests operator investigation; the arm
// starts no restore.
type Arm struct {
	conn *nats.Conn
	cfg  Config
	log  *slog.Logger

	mu sync.Mutex
	// router is the router the arm runs now, nil for none; owned is each partition it runs now;
	// acquiring is each slot whose acquisition is under way, listenerwire.RouterSlot for the
	// router's; ended counts what the routers and owners it ran before counted.
	router    *Router
	owned     map[uint32]*Owner
	acquiring map[uint32]time.Time
	ended     Counts
	retries   scan.AcquisitionRetries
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
	return &Arm{conn: conn, cfg: cfg, log: cfg.logger(), owned: map[uint32]*Owner{}, acquiring: map[uint32]time.Time{}}, nil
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

// TakeWindowMaxAboveCheckpoint ends the current timed window of each partition the arm runs and of
// its router, and answers, by partition, the most decided sources above the partition's committed
// checkpoint at once in that window (scan.Partition.TakeWindowMaxAboveCheckpoint), and under the
// router's slot (listenerwire.RouterSlot) the most sources the router held above its own at once
// (Router.TakeWindowMaxAboveCheckpoint); none where the arm runs nothing.
func (a *Arm) TakeWindowMaxAboveCheckpoint() map[uint32]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	// An owner that ended inside the window, a router among them, contributes nothing to it.
	taken := make(map[uint32]int, len(a.owned)+1)
	for partition, o := range a.owned {
		taken[partition] = o.p.TakeWindowMaxAboveCheckpoint()
	}
	if a.router != nil {
		taken[listenerwire.RouterSlot] = a.router.TakeWindowMaxAboveCheckpoint()
	}
	return taken
}

// Run starts an acquisition of each eligible slot with none under way each round, concurrently
// and without an initial delay. A round waits for no acquisition, so the next one reads the
// liveness keys one read interval after it, and a slot whose key ages out a read after another's
// is taken while the other's takeover still runs. The round's liveness snapshot only selects
// candidates; each acquisition checks liveness again with its opening reads before attempting the
// owner-key compare-and-set. Cancellation waits for every started acquisition and owner loop,
// leaving acquired slots for Drain.
func (a *Arm) Run(ctx context.Context) error {
	if !a.running.CompareAndSwap(false, true) {
		return errors.New("router: the arm runs already")
	}
	defer a.running.Store(false)
	js, err := jetstream.New(a.conn)
	if err != nil {
		return fmt.Errorf("router: open JetStream: %w", err)
	}
	every := cmp.Or(a.cfg.ContendEvery, store.LivenessReadEvery)
	clk := a.cfg.clock()
	next := clk.NewTimer(every)
	defer next.Stop()
	var liveness jetstream.KeyValue
	for {
		if liveness == nil {
			liveness = a.openLiveness(ctx, js)
		}
		if liveness != nil {
			a.contend(ctx, liveness)
		}
		select {
		case <-ctx.Done():
			a.runs.Wait()
			return nil
		case <-next.C():
		}
		next.Reset(every)
	}
}

func (a *Arm) openLiveness(ctx context.Context, js jetstream.JetStream) jetstream.KeyValue {
	open, cancel := context.WithTimeout(ctx, store.OpenRequestWait)
	defer cancel()
	liveness, err := js.KeyValue(open, topology.FanoutLivenessBucket)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("the router arm could not open the liveness bucket; it opens it again next round",
				"bucket", topology.FanoutLivenessBucket, "holder", a.cfg.Holder, "error", err)
		}
		return nil
	}
	return liveness
}

func (a *Arm) contend(ctx context.Context, liveness jetstream.KeyValue) {
	if err := a.cfg.mayServe(ctx); err != nil {
		return
	}
	live, routed, ok := a.readLiveness(ctx, liveness)
	if !ok {
		return
	}
	if !routed && a.mayRoute() {
		a.acquire(ctx, listenerwire.RouterSlot, a.startRouter)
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
	_, busy := a.acquiring[slot]
	if !busy {
		a.acquiring[slot] = a.cfg.clock().Now()
	}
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

// mayRoute reports whether the arm may take the router: it runs none.
func (a *Arm) mayRoute() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.router == nil && a.retries.Due(listenerwire.RouterSlot, a.cfg.clock().Now())
}

// startRouter acquires the router and runs it until it stops or ctx ends; a router that stops
// while the arm runs is closed, and the arm contends for the router again.
func (a *Arm) startRouter(ctx context.Context) {
	r, err := activateRouter(ctx, a.conn, a.cfg, true)
	if err != nil {
		if ctx.Err() == nil {
			a.failed(listenerwire.RouterSlot, err)
		}
		return
	}
	acquired := a.cfg.clock().Now()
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
		a.log.Warn("the router stopped; the replica contends for it again", "holder", a.cfg.Holder, "term", r.Term(), "error", err)
		r.Close()
		a.mu.Lock()
		a.router = nil
		a.ended.add(r.Counts())
		a.retries.OwnerEnded(listenerwire.RouterSlot, acquired, a.cfg.clock().Now())
		a.mu.Unlock()
	}()
}

// startOwner acquires partition and runs its owner until it stops or ctx ends; an owner that stops
// while the arm runs is closed, and the arm contends for the partition again.
func (a *Arm) startOwner(ctx context.Context, partition uint32) {
	o, err := activateOwner(ctx, a.conn, a.cfg, partition, true)
	if err != nil {
		if ctx.Err() == nil {
			a.failed(partition, err)
		}
		return
	}
	acquired := a.cfg.clock().Now()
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
		a.retries.OwnerEnded(partition, acquired, a.cfg.clock().Now())
		a.mu.Unlock()
	}()
}

func (a *Arm) failed(slot uint32, err error) {
	counted := errors.Is(err, store.ErrCopyFenceStored)
	var attempted, next time.Time
	if counted {
		a.mu.Lock()
		attempted = a.acquiring[slot]
		next = a.retries.Failed(slot, attempted)
		a.mu.Unlock()
	}
	switch {
	case slot == listenerwire.RouterSlot && counted:
		a.log.Info("the arm did not acquire the router once it had stored its copy fence; it contends for the router again once its wait ends",
			"holder", a.cfg.Holder, "attempted", attempted, "next", next, "error", err)
	case slot == listenerwire.RouterSlot:
		a.log.Info("the arm did not acquire the router; it contends again next round", "holder", a.cfg.Holder, "error", err)
	case counted:
		a.log.Info("the arm did not acquire a partition once it had stored its copy fence; it contends for the partition again once its wait ends",
			"partition", slot, "holder", a.cfg.Holder, "attempted", attempted, "next", next, "error", err)
	default:
		a.log.Info("the arm did not acquire a partition; it contends again next round", "partition", slot, "holder", a.cfg.Holder, "error", err)
	}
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
		key := store.LivenessKey(listenerwire.RouterSlot)
		if i > 0 {
			key = store.LivenessKey(uint32(i - 1))
		}
		readers.Add(1)
		go func() {
			defer readers.Done()
			get, cancel := a.cfg.clock().WithTimeout(ctx, store.LivenessRequestWait(a.cfg.LivenessEvery))
			defer cancel()
			entry, err := liveness.Get(get, key)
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
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, r := range reads {
		if !r.ok {
			return nil, false, false
		}
		slot := listenerwire.RouterSlot
		if i > 0 {
			slot = uint32(i - 1)
		}
		if r.held && r.holder != a.cfg.Holder {
			a.retries.Reset(slot)
		}
		if i > 0 && r.held {
			live[slot] = r.holder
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
	return !mine && !owned && a.retries.Due(partition, a.cfg.clock().Now())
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
