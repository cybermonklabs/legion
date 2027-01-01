package state

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrOwnerNumberLowered means that a refusal named a lower number for a slice's owner key than the
// claim's own, which no intact store does. The handle writes no place, mark or mark end under that claim
// again, and only an answered TakeOwner gives one that can.
var ErrOwnerNumberLowered = errors.New("state: a refusal named a lower number for the owner key than the claim's own")

// ErrOwnerRenewalNeeded means that a mark write or mark end of the slice got no answer under this claim
// and can still land. RenewOwner has to be answered as stored before the slice's next one, so that the
// server refuses the late one.
var ErrOwnerRenewalNeeded = errors.New("state: a mark write or end got no answer, so the claim must be renewed first")

// Owner identifies a process's answered claim on a slice.
type Owner struct {
	Process  string
	Revision uint64
}

// ReadOwner reads the slice's owning process from the bucket leader. A released key answers
// nats.ErrKeyNotFound beside the revision of its delete marker, on which TakeOwner takes the slice; a key
// that never held a value answers it beside revision zero.
func (s *State) ReadOwner(ctx context.Context, slice int) (Owner, error) {
	key, err := native.FanoutOwnerKey(slice)
	if err != nil {
		return Owner{}, err
	}
	latest, err := unanswered.Ask(ctx, s.limit(), func(ctx context.Context) (bus.LatestEntry, error) { return s.kv.GetLatestFromLeader(ctx, key) })
	owner := Owner{Revision: latest.Revision}
	if err != nil {
		return owner, err
	}
	body, err := native.DecodeFanoutOwner(latest.Entry.Value())
	if err != nil {
		return owner, err
	}
	owner.Process = body.Process
	return owner, nil
}

// TakeOwner replaces a slice's owning process on the owner's own revision.
func (s *State) TakeOwner(ctx context.Context, slice int, process string, revision uint64) (Owner, Answer, error) {
	owner := Owner{Process: process}
	w, err := ownerWrite(write{revision: revision}, slice, process)
	if err != nil {
		return owner, Answer{Outcome: Unknown}, err
	}
	answer, err := s.write(ctx, w)
	if answer.Outcome == Stored {
		owner.Revision = answer.Seq
	}
	return owner, answer, err
}

// RenewOwner writes the claim's own process anew on the claim's revision, so that the server refuses what
// was sent under the old revision and lands late. It returns the renewed claim once the write is stored,
// and the claim it was given in every other case.
func (s *State) RenewOwner(ctx context.Context, slice int, owner Owner) (Owner, Answer, error) {
	w, err := underClaim(write{}, slice, owner)
	if err != nil {
		return owner, Answer{Outcome: Unknown}, err
	}
	w, err = ownerWrite(w, slice, owner.Process)
	if err != nil {
		return owner, Answer{Outcome: Unknown}, err
	}
	answer, err := s.writeStanding(ctx, w)
	if answer.Outcome == Stored {
		owner.Revision = answer.Seq
	}
	return owner, answer, err
}

// ReleaseOwner ends the claim with a delete marker on the claim's own revision.
func (s *State) ReleaseOwner(ctx context.Context, slice int, owner Owner) (Answer, error) {
	w, err := underClaim(write{ended: true}, slice, owner)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	w.key = w.condition
	return s.write(ctx, w)
}

func ownerWrite(w write, slice int, process string) (write, error) {
	key, err := native.FanoutOwnerKey(slice)
	if err != nil {
		return w, err
	}
	w.key, w.condition = key, key
	w.body, err = (native.FanoutOwner{Process: process}).Encode()
	return w, err
}

func underClaim(w write, slice int, owner Owner) (write, error) {
	if owner.Revision == 0 || owner.Process == "" {
		return w, errors.New("state: a write under the owner condition requires an answered owner claim")
	}
	condition, err := native.FanoutOwnerKey(slice)
	w.condition, w.revision, w.claimed = condition, owner.Revision, true
	return w, err
}

func (s *State) writeStanding(ctx context.Context, w write) (Answer, error) {
	defer s.lock(w)()
	if err := s.standing(w); err != nil {
		return Answer{Outcome: Unknown}, err
	}
	return s.writeLocked(ctx, w)
}

func (s *State) standing(w write) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.lowered[w.condition] == w.revision:
		return ErrOwnerNumberLowered
	case w.mark && s.unanswered[w.condition] == w.revision:
		return ErrOwnerRenewalNeeded
	}
	return nil
}

func (s *State) lower(ctx context.Context, w write, named uint64) {
	s.mu.Lock()
	known := s.lowered[w.condition] == w.revision
	s.lowered[w.condition] = w.revision
	s.mu.Unlock()
	if !known {
		slog.ErrorContext(ctx, "fanout: a refusal named a lower number for a slice's owner key than the owner's own, so the slice's place and marks stand still",
			"key", w.condition, "claim", w.revision, "named", named)
	}
}

type turn struct {
	mu    sync.Mutex
	freed *sync.Cond
	taken bool
	first int
}

func (t *turn) take(yields bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !yields {
		t.first++
		defer func() { t.first-- }()
	}
	for t.taken || (yields && t.first > 0) {
		t.freed.Wait()
	}
	t.taken = true
}

func (t *turn) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.taken = false
	t.freed.Broadcast()
}

func (s *State) turn(key string) *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turns[key]
	if t == nil {
		t = new(turn)
		t.freed = sync.NewCond(&t.mu)
		s.turns[key] = t
	}
	return t
}

func (s *State) lock(w write) func() {
	own := s.turn(w.key)
	own.take(false)
	if w.condition == w.key {
		return own.give
	}
	owners := s.turn(w.condition)
	owners.take(w.mark)
	return func() {
		owners.give()
		own.give()
	}
}
