package owner

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type view struct {
	revision  uint64
	claims    [native.FanoutSlices]*claim
	was, read [native.FanoutSlices]state.Owner
	busy      [native.FanoutSlices]bool
	yielding  bool
}

func (p *Process) rounds(run context.Context) {
	defer close(p.looksDone)
	ticker := time.NewTicker(p.look)
	defer ticker.Stop()
	failing := false
	for {
		select {
		case <-p.looks.Done():
			return
		case <-ticker.C:
		}
		failing = changed(p.looks, "fanout: a look at the slices' owners was not answered whole", failing, p.round(run))
	}
}

func (p *Process) round(run context.Context) error {
	ctx, cancel := context.WithTimeout(p.looks, p.beat)
	defer cancel()
	seen := p.view()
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
	live, err := p.readLive(ctx, seen.revision)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if !slices.Contains(live, p.id) {
		if seen.revision != 0 {
			p.gone()
		}
		return errors.Join(errs...)
	}
	take, over := plan(p.id, live, slots)
	return errors.Join(append(errs, p.move(run, seen, take, over))...)
}

func (p *Process) view() view {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := view{revision: p.revision, claims: p.claims, busy: p.deleting}
	for slice, c := range seen.claims {
		if c != nil {
			seen.was[slice], seen.busy[slice] = c.owner, true
		}
		seen.yielding = seen.yielding || p.deleting[slice] || c != nil && c.yielding
	}
	return seen
}

func (p *Process) readLive(ctx context.Context, through uint64) ([]string, error) {
	listed, err := p.liveness.StoredKeys(ctx, "*", through)
	if err != nil {
		return nil, err
	}
	gone := make([]bool, len(listed))
	each(len(listed), func(i int) {
		entry, err := p.liveness.ReadFromLeader(ctx, listed[i])
		gone[i] = err == nil && entry.Kind == bus.LeaderMarker
	})
	var live []string
	for i, process := range listed {
		if !gone[i] {
			live = append(live, process)
		}
	}
	return live, nil
}

func (p *Process) gone() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endAll(LivenessGone)
	p.provenUntil = time.Time{}
	select {
	case p.beatNow <- struct{}{}:
	default:
	}
}

func (p *Process) move(run context.Context, seen view, free []int, over int) error {
	ctx, cancel := context.WithTimeout(p.looks, p.beat)
	defer cancel()
	var take, release []int
	p.mu.Lock()
	for slice, owner := range seen.read {
		mine := owner.Process == p.id
		switch {
		case seen.busy[slice] || p.claims[slice] != nil || !mine && !slices.Contains(free, slice):
		case mine && over > 0:
			release = append(release, slice)
			over--
		default:
			take = append(take, slice)
		}
	}
	if !seen.yielding {
		for _, c := range p.yielding(min(over, 1)) {
			p.running.Go(func() { p.yield(run, c) })
		}
	}
	p.mu.Unlock()
	errs := make([]error, len(take)+len(release))
	each(len(errs), func(i int) {
		if i < len(take) {
			errs[i] = p.take(ctx, run, take[i], seen.read[take[i]].Revision)
			return
		}
		slice := release[i-len(take)]
		errs[i] = p.releaseKey(ctx, slice, seen.read[slice])
	})
	return errors.Join(errs...)
}

func (p *Process) take(ctx, run context.Context, slice int, revision uint64) error {
	owner, answer, err := p.owners.TakeOwner(ctx, slice, p.id, revision)
	if answer.Outcome == state.Stored && owner.Revision == revision {
		owner, answer, err = p.owners.TakeOwner(ctx, slice, p.id, revision)
	}
	if answer.Outcome == state.Stored {
		p.begin(run, slice, owner)
	}
	return err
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
