package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Arm is one replica's read-once arm: it contends for the router while no live router holds it,
// and for each partition no live owner holds, and runs each it acquires until it stops or the arm
// is stopped. Once its router stopped at a record of ENVOY_NOTIFICATIONS that the stream cannot
// load (store.ErrDamaged), it holds the router (store.DamageHold), and contends for it again only
// once a read of the record each store.DamageRelease finds the damage ended: the router's alert is
// only a candidate for INFRA-7052's stream-damage entry, which confirms it under a writer hold
// before any restore, and fan-out starts no restore of its own.
type Arm struct {
	conn *nats.Conn
	cfg  Config
	log  *slog.Logger

	mu sync.Mutex
	// router is the router the arm runs now, nil for none; damaged holds the router after one it
	// ran stopped at a record it cannot load, nil for none; owned is each partition it runs now;
	// ended counts what the routers and owners it ran before counted.
	router  *Router
	damaged *store.DamageHold
	owned   map[uint32]*Owner
	ended   Counts
	runs    sync.WaitGroup
	// running is whether Run is running.
	running atomic.Bool
}

// New is the read-once arm of cfg on conn, a connection as fan-out's storage user under
// InboxPrefix, which the replica's router and every owner it runs share.
func New(conn *nats.Conn, cfg Config) (*Arm, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	return &Arm{conn: conn, cfg: cfg, log: cfg.logger(), owned: map[uint32]*Owner{}}, nil
}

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

// Run contends, at once and each ContendEvery after, for the router and for partitions, and runs
// each it acquires in a goroutine of its own, until ctx ends; then it waits for each loop to end,
// leaving what it runs for Drain, and returns. A round reads the liveness bucket: where the router's
// key holds no value no live router holds it, and the arm acquires it, after a random part of the
// round and a second read, so replicas that start together take it once; a partition whose key
// holds no value it acquires as the scan arm does, while it runs fewer than its share, the
// partition count over the replicas the bucket names live with this one, rounded up.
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
		a.contend(ctx, liveness, every)
		select {
		case <-ctx.Done():
			a.runs.Wait()
			return nil
		case <-clk.After(every):
		}
	}
}

// contend is one round of Run's contention, after the read of a damaged record that is due
// (release).
func (a *Arm) contend(ctx context.Context, liveness jetstream.KeyValue, every time.Duration) {
	a.release(ctx)
	live, routed, ok := a.readLiveness(ctx, liveness)
	if !ok {
		return
	}
	if !routed && a.mayRoute() {
		if a.cfg.clock().Sleep(ctx, rand.N(every/4+1)) != nil {
			return
		}
		if live, routed, ok = a.readLiveness(ctx, liveness); !ok {
			return
		}
		if !routed {
			a.startRouter(ctx)
		}
	}
	if len(a.Owned()) == int(a.cfg.Partitions) {
		return
	}
	for _, partition := range a.order() {
		if ctx.Err() != nil {
			return
		}
		if !a.free(live, partition) {
			continue
		}
		// A replica that started beside this one may be acquiring too: wait a random part of the
		// round, then read again.
		if a.cfg.clock().Sleep(ctx, rand.N(every/4+1)) != nil {
			return
		}
		if live, _, ok = a.readLiveness(ctx, liveness); !ok || !a.free(live, partition) {
			continue
		}
		a.startOwner(ctx, partition)
		live[partition] = a.cfg.Holder
	}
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
	r, err := ActivateRouter(ctx, a.conn, a.cfg)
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
	o, err := ActivateOwner(ctx, a.conn, a.cfg, partition)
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

// readLiveness is the holder of each partition whose liveness key holds a value, and whether the
// router's does, read one key at a time; false where a key cannot be read, so the arm acquires
// nothing it cannot see is free.
func (a *Arm) readLiveness(ctx context.Context, liveness jetstream.KeyValue) (map[uint32]string, bool, bool) {
	held := func(key string) (string, bool, bool) {
		entry, err := liveness.Get(ctx, key)
		switch {
		case errors.Is(err, jetstream.ErrKeyNotFound):
			return "", false, true
		case err != nil:
			return "", false, false
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
		if err != nil {
			return "", false, false
		}
		return value.Holder, true, true
	}
	_, routed, ok := held(store.LivenessKey(store.RouterSlot))
	if !ok {
		return nil, false, false
	}
	live := map[uint32]string{}
	for p := range a.cfg.Partitions {
		holder, isHeld, ok := held(store.LivenessKey(p))
		if !ok {
			return nil, false, false
		}
		if isHeld {
			live[p] = holder
		}
	}
	return live, routed, true
}

// free reports whether partition has no live owner in live, nor is one the arm runs, while the arm
// runs fewer partitions than its share: the partition count over the live holders live names,
// this replica among them, rounded up.
func (a *Arm) free(live map[uint32]string, partition uint32) bool {
	holders := map[string]bool{a.cfg.Holder: true}
	for _, holder := range live {
		holders[holder] = true
	}
	share := (int(a.cfg.Partitions) + len(holders) - 1) / len(holders)
	a.mu.Lock()
	defer a.mu.Unlock()
	_, mine := a.owned[partition]
	_, owned := live[partition]
	return !mine && !owned && len(a.owned) < share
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
