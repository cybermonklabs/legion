package owner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const turnLooks = 3

type view struct {
	revision  uint64
	claims    [native.FanoutSlices]*claim
	was, read [native.FanoutSlices]state.Owner
	busy      [native.FanoutSlices]bool
	yielding  bool
	ended     uint64
}

type try struct {
	due, answered bool
	refused       error
}

type standing struct {
	seen, told    bool
	free, untried time.Duration
	cause         error
}

func (p *Process) rounds(run context.Context) (slice int, idle bool) {
	defer close(p.looksDone)
	failing := false
	var free [native.FanoutSlices]standing
	told := p.told.Done()
	last := time.Now()
	for {
		wait := p.look
		if p.quick {
			wait /= 4
		}
		select {
		case <-p.looks.Done():
			return 0, false
		case <-told:
			told = nil
			p.leavers = append(p.leavers, p.id)
		case <-time.After(time.Until(last.Add(wait))):
		}
		p.quick = false
		began := time.Now()
		tries, err := p.round(run)
		failing = changed(p.looks, "fanout: a look at the slices' owners was not answered whole", failing, err)
		for slice, try := range tries {
			if p.stands(&free[slice], slice, try, began.Sub(last)) {
				return slice, true
			}
		}
		last = began
	}
}

func (p *Process) stands(s *standing, slice int, t try, passed time.Duration) (idle bool) {
	if !t.due {
		if s.told {
			p.work.Untaken(slice, nil)
		}
		*s = standing{}
		return false
	}
	if s.seen {
		s.free += passed
		s.untried += passed
	}
	s.seen = true
	if t.answered {
		s.untried = 0
	}
	if t.refused != nil {
		s.cause = t.refused
	}
	if s.cause != nil && s.free >= p.idle && !s.told {
		s.told = true
		p.work.Untaken(slice, s.cause)
	}
	return s.untried >= p.idle
}

func (p *Process) round(run context.Context) (map[int]try, error) {
	ctx, cancel := context.WithTimeout(p.looks, p.beat)
	defer cancel()
	seen := p.view()
	if seen.revision == 0 {
		return nil, nil
	}
	errs := make([]error, native.FanoutSlices, native.FanoutSlices+1)
	each(native.FanoutSlices, func(slice int) { seen.read[slice], errs[slice] = p.readOwner(ctx, slice) })
	var slots [native.FanoutSlices]slot
	for slice, err := range errs {
		if err != nil {
			continue
		}
		slots[slice] = slot{process: seen.read[slice].Process, read: true}
		if c := seen.claims[slice]; c != nil {
			p.judge(c, seen.was[slice], seen.read[slice])
		}
	}
	live, leaving, err := p.readLive(ctx, seen.revision)
	if err != nil {
		return nil, errors.Join(append(errs, err)...)
	}
	if !slices.Contains(live, p.id) {
		p.gone()
		return nil, errors.Join(errs...)
	}
	take, over, quick := plan(p.id, live, leaving, slots)
	p.quick = quick
	if slices.Contains(leaving, p.id) && p.turnsEnd(len(leaving) < len(live), slots, over) {
		p.stopLooks()
		return nil, errors.Join(errs...)
	}
	tries, err := p.move(run, seen, take, over)
	for slice, unread := range errs {
		if unread != nil {
			tries[slice] = try{due: true, answered: true, refused: unread}
		}
	}
	return tries, errors.Join(append(errs, err)...)
}

func (p *Process) turnsEnd(othersStay bool, slots [native.FanoutSlices]slot, over int) bool {
	p.waited++
	if over > 0 && over != p.turn {
		p.turn, p.waited = over, 0
	}
	holds := slices.ContainsFunc(slots[:], func(s slot) bool { return s.process == p.id })
	return !othersStay || !holds || p.waited == turnLooks
}

func (p *Process) view() view {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := view{revision: p.revision, claims: p.claims, busy: p.deleting, ended: p.ended}
	for slice, c := range seen.claims {
		if c != nil {
			seen.was[slice], seen.busy[slice] = c.owner, true
		}
		seen.yielding = seen.yielding || p.deleting[slice] || c != nil && c.yielding
	}
	return seen
}

func (p *Process) readLive(ctx context.Context, through uint64) (live, leaving []string, err error) {
	listed, err := p.liveness.StoredKeys(ctx, "*", through)
	if err != nil {
		return nil, nil, err
	}
	left := make([]bool, len(listed))
	gone := make([]bool, len(listed))
	each(len(listed), func(i int) {
		entry, err := p.liveness.ReadFromLeader(ctx, listed[i])
		gone[i] = err == nil && entry.Kind == bus.LeaderMarker
		left[i] = err == nil && leaves(entry.Value)
	})
	for i, process := range listed {
		if gone[i] {
			continue
		}
		live = append(live, process)
		if left[i] || slices.Contains(p.leavers, process) {
			leaving = append(leaving, process)
		}
	}
	p.leavers = leaving
	return live, leaving, nil
}

func (p *Process) gone() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endAll(LivenessGone)
	p.provenUntil = time.Time{}
	p.beatSoon()
}

func (p *Process) move(run context.Context, seen view, free []int, over int) (map[int]try, error) {
	ctx, cancel := context.WithTimeout(p.looks, p.beat)
	defer cancel()
	var take, release []int
	tries := make(map[int]try, native.FanoutSlices)
	p.mu.Lock()
	for slice, owner := range seen.read {
		mine := owner.Process == p.id
		tries[slice] = try{}
		switch {
		case p.active(slice) != nil || !mine && !slices.Contains(free, slice):
		case seen.busy[slice] || p.claims[slice] != nil:
			tries[slice] = try{due: true}
		case mine && over > 0:
			release = append(release, slice)
			over--
		case mine && slices.Contains(p.leavers, p.id):
		default:
			take = append(take, slice)
		}
	}
	if !seen.yielding && len(release) == 0 {
		for _, c := range p.yielding(min(over, 1)) {
			p.running.Go(func() { p.yield(run, c) })
		}
	}
	p.mu.Unlock()
	errs := make([]error, len(take)+len(release))
	tried := make([]try, len(take))
	each(len(errs), func(i int) {
		if i < len(take) {
			tried[i], errs[i] = p.take(ctx, run, take[i], seen)
			return
		}
		slice := release[i-len(take)]
		errs[i] = p.releaseKey(ctx, slice, seen.read[slice])
	})
	for i, slice := range take {
		tries[slice] = tried[i]
	}
	return tries, errors.Join(errs...)
}

func (p *Process) take(ctx, run context.Context, slice int, seen view) (try, error) {
	revision := seen.read[slice].Revision
	owner, answer, err := p.owners.TakeOwner(ctx, slice, p.id, revision)
	if answer.Outcome == state.Stored {
		p.begin(run, slice, owner, seen.ended)
		return try{}, err
	}
	t := try{due: true, answered: ctx.Err() == nil && !unanswered.Is(err)}
	if t.answered {
		t.refused = errors.Join(fmt.Errorf("owner: the bucket refused the take of slice %d at revision %d", slice, revision), err)
	}
	return t, err
}

func (p *Process) yielding(n int) []*claim {
	var yields []*claim
	for slice := native.FanoutSlices - 1; slice >= 0 && len(yields) < n; slice-- {
		if c := p.active(slice); c != nil {
			c.yielding = true
			yields = append(yields, c)
		}
	}
	return yields
}

func (p *Process) yield(run context.Context, c *claim) {
	err := p.storePlace(run, c)
	if err == nil {
		ctx, cancel := context.WithTimeout(run, p.beat)
		defer cancel()
		err = p.deleteOwner(ctx, c)
	} else {
		p.mu.Lock()
		c.yielding = false
		p.mu.Unlock()
	}
	if err != nil && run.Err() == nil {
		slog.WarnContext(run, "fanout: a slice above this process's share was not released", "slice", c.slice, "error", err)
	}
}
