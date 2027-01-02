package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/followers"
	fanoutmetrics "github.com/cybermonklabs/legion/packages/envoy/internal/fanout/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/owner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Take starts the slice that taken names and returns at once. The slice ends with ctx, which ends with
// the claim.
type Take func(ctx context.Context, taken Taken) Slice

// Taken is what a slice starts with. Claim is the present claim, to ask right before each write, and
// Renew writes it anew, after which a delayed write under the old one is refused. Drop ends it as lost, for a
// reason that only the slice can see. Values serves what the slices owe and have stored.
type Taken struct {
	Slice  int
	Stores *Stores
	Claim  func() (state.Owner, bool)
	Renew  func(ctx context.Context) (state.Owner, error)
	Drop   func(reason owner.Reason)
	Values *fanoutmetrics.Values
}

// Slice is one running slice. Its methods can come at any time and, but for Settle and StorePlace,
// return at once.
//
// Move gives the slice the next connections. It writes on them alone from then on, and renews its claim
// first, since a write on the old ones that has no answer yet can still be stored.
//
// Stand ends the copying until the next Move. The slice stores its place with stop and moves neither
// position for it.
//
// Settle ends the reads and returns once every open write has its answer or ctx ends. StorePlace then
// stores both positions in one write. Where it may not store them yet, it leaves the older place, from which
// the next owner reads more. After nil the slice stores nothing more, and after an error it goes on.
//
// Listed says that the slice's lists stand at a place of the log, and Followers reads them.
type Slice interface {
	Move(on *Stores)
	Stand(stop native.FanoutStop)
	Settle(ctx context.Context)
	StorePlace(ctx context.Context) error
	Listed() bool
	Followers(topic string) followers.Reading
}

// AnswerLimit is how long a slice that is given back waits at most for the answers of its open writes.
const AnswerLimit = 20 * time.Second

const placeLimit = 3 * time.Second

var errNotStoring = fmt.Errorf("fan-out has no storing connection that it may use: %w", nats.ErrDisconnected)

type holding struct {
	ctx   context.Context
	taken Taken
	slice Slice
}

type admitting struct{}

type keys struct{ service *Service }

func (k keys) stores(ctx context.Context) (*Stores, error) {
	if on, ok := ctx.Value(admitting{}).(*Stores); ok {
		return on, nil
	}
	s := k.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.storing == nil || !s.storing.Valid() {
		return nil, errNotStoring
	}
	return s.storing, nil
}

func (k keys) ReadOwner(ctx context.Context, slice int) (state.Owner, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return state.Owner{}, err
	}
	return on.State.ReadOwner(ctx, slice)
}

func (k keys) TakeOwner(ctx context.Context, slice int, process string, revision uint64) (state.Owner, state.Answer, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return state.Owner{}, state.Answer{}, err
	}
	return on.State.TakeOwner(ctx, slice, process, revision)
}

func (k keys) RenewOwner(ctx context.Context, slice int, claim state.Owner) (state.Owner, state.Answer, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return state.Owner{}, state.Answer{}, err
	}
	return on.State.RenewOwner(ctx, slice, claim)
}

func (k keys) ReleaseOwner(ctx context.Context, slice int, claim state.Owner) (state.Answer, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return state.Answer{}, err
	}
	return on.State.ReleaseOwner(ctx, slice, claim)
}

func (k keys) Bucket() string { return topology.FanoutLivenessBucket }

func (k keys) ReadStreamState(ctx context.Context) (bus.StreamState, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return bus.StreamState{}, err
	}
	return on.liveness.ReadStreamState(ctx)
}

func (k keys) StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return nil, err
	}
	return on.liveness.StoredKeys(ctx, keys, through)
}

func (k keys) ReadFromLeader(ctx context.Context, key string) (bus.LeaderEntry, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return bus.LeaderEntry{}, err
	}
	return on.liveness.ReadFromLeader(ctx, key)
}

func (k keys) PutWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	on, err := k.stores(ctx)
	if err != nil {
		return 0, err
	}
	return on.liveness.PutWithin(ctx, key, value)
}

func (k keys) DeleteWithin(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	on, err := k.stores(ctx)
	if err != nil {
		return err
	}
	return on.liveness.DeleteWithin(ctx, key, opts...)
}

func (s *Service) admit(on *Stores) error {
	ctx := context.WithValue(on.ctx, admitting{}, on)
	process, first := s.present(), false
	if process == nil {
		var err error
		if process, err = owner.Open(ctx, keys{s}, keys{s}, work{s}, s.pace); err != nil {
			return fmt.Errorf("read the bucket of the liveness keys: %w", err)
		}
		first = true
	}
	for slice := range native.FanoutSlices {
		if _, err := process.Verify(ctx, slice); err != nil {
			return fmt.Errorf("verify the ownership of slice %d: %w", slice, err)
		}
	}
	s.slices.Lock()
	defer s.slices.Unlock()
	if err := s.goOnWith(on); err != nil {
		return err
	}
	if first {
		s.mu.Lock()
		s.process = process
		s.mu.Unlock()
		s.running.Go(func() { process.Run(s.work) })
	}
	for _, h := range s.held {
		s.give(h, on)
	}
	lead := min(standLead, on.until.Sub(on.renew)/2)
	timer := s.clock.AfterFunc(on.until.Add(-lead).Sub(s.clock.Now()), func() { s.standStill(on) })
	context.AfterFunc(on.standing, func() { timer.Stop() })
	return nil
}

func (s *Service) present() *owner.Process {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.process
}

func (s *Service) goOnWith(on *Stores) error {
	if s.stopping.Load() {
		return errors.New("fan-out stops")
	}
	s.mu.Lock()
	last := s.storing
	s.storing = on
	s.mu.Unlock()
	s.series.quiet.Store(int64(on.QuietCopies))
	if last != nil {
		last.replace()
	}
	return nil
}

func (s *Service) give(h *holding, on *Stores) {
	switch {
	case h.ctx.Err() != nil:
	case h.slice != nil:
		h.slice.Move(on)
	default:
		h.taken.Stores = on
		h.slice = s.take(h.ctx, h.taken)
	}
}

func (s *Service) standStill(on *Stores) {
	if !errors.Is(s.refusal(natscred.FanoutUser), natsversion.ErrHubNotFixed) {
		return
	}
	s.slices.Lock()
	defer s.slices.Unlock()
	if on.standing.Err() != nil {
		return
	}
	stop := native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: s.clock.Now().UnixNano()}
	s.logger.Error("fan-out stands still", "cause", stop.Cause, "since", time.Unix(0, stop.Since).UTC())
	for _, h := range s.held {
		if h.ctx.Err() == nil && h.slice != nil {
			h.slice.Stand(stop)
		}
	}
}

func (s *Service) unlisted() error {
	s.slices.Lock()
	defer s.slices.Unlock()
	for slice := range native.FanoutSlices {
		if h := s.held[slice]; h != nil && h.ctx.Err() == nil && (h.slice == nil || !h.slice.Listed()) {
			return fmt.Errorf("the lists of slice %d do not stand yet", slice)
		}
	}
	return nil
}

type work struct{ service *Service }

func (w work) Taken(ctx context.Context, slice int, _ state.Owner) {
	s := w.service
	s.slices.Lock()
	defer s.slices.Unlock()
	process := s.present()
	h := &holding{ctx: ctx, taken: Taken{
		Slice: slice,
		Claim: func() (state.Owner, bool) { return process.Claim(slice) },
		Renew: func(ctx context.Context) (state.Owner, error) { return process.Renew(ctx, slice) },
		Drop:  func(reason owner.Reason) { process.Drop(slice, reason) },

		Values: s.values,
	}}
	s.held[slice] = h
	if on, err := (keys{s}).stores(ctx); err == nil {
		s.give(h, on)
	}
}

func (w work) StorePlace(ctx context.Context, slice int) error {
	s := w.service
	var running Slice
	s.slices.Lock()
	if h := s.held[slice]; h != nil {
		running = h.slice
	}
	s.slices.Unlock()
	if running == nil {
		return nil
	}
	answered, end := s.clock.WithTimeout(ctx, AnswerLimit)
	running.Settle(answered)
	end()
	placed, cancel := s.clock.WithTimeout(ctx, placeLimit)
	defer cancel()
	return running.StorePlace(placed)
}

func (w work) Lost(slice int, reason owner.Reason) {
	w.service.series.lost.Inc(strconv.Itoa(slice), string(reason))
	w.service.logger.Warn("fan-out lost its claim on a slice", "slice", slice, "reason", string(reason))
}

func (w work) Untaken(slice int, cause error) {
	if cause == nil {
		w.service.series.untaken.Set(0, strconv.Itoa(slice))
		return
	}
	w.service.series.untaken.Set(1, strconv.Itoa(slice))
	w.service.logger.Error("no process can take a slice of fan-out", "slice", slice, "error", cause)
}

func (w work) Idle(slice int) {
	w.service.idle <- fmt.Errorf("slice %d stood free, and no try of this process to take it was answered", slice)
}

type memory struct {
	service *Service
	life    *Life
	on      *Stores
}

func (m memory) running(slice int) Slice {
	m.service.slices.Lock()
	defer m.service.slices.Unlock()
	h := m.service.held[slice]
	if h == nil || h.ctx.Err() != nil {
		return nil
	}
	return h.slice
}

func (m memory) Slices() []int {
	var listed []int
	for slice := range native.FanoutSlices {
		if running := m.running(slice); m.Owned(slice) && running != nil && running.Listed() {
			listed = append(listed, slice)
		}
	}
	return listed
}

func (m memory) Owned(slice int) bool {
	process := m.service.present()
	if process == nil || !m.life.Valid() {
		return false
	}
	_, held := process.Claim(slice)
	return held
}

func (m memory) Read(slice int, topic string) followers.Reading {
	running := m.running(slice)
	if running == nil {
		return followers.Reading{}
	}
	return running.Followers(topic)
}

func (m memory) PrivateList() visible.PrivateList { return m.on.private.Now() }
