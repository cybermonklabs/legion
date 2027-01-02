package roleservice

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

const followPace = 5 * time.Second

type seenStop struct {
	number uint64
	since  time.Time
}

// follow reads the groups' records also while no call needs them. A stop whose mover has died then ends in any case,
// and the next call finds a record that is a few seconds old at most. A move that died without a stop leaves the record
// in the same way.
func (e *Engine) follow(ctx context.Context) {
	stops, pace := map[contracts.CutoffGroup]seenStop{}, followPace
	for ctx.Err() == nil {
		if groups, err := e.groups.atLeader(ctx); err == nil {
			pace = followPace
			for _, name := range [...]contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
				group := groups.named(name)
				if group.Side == SideMoving || !group.StartedAt.IsZero() {
					pace = notePace
				}
				e.endStop(ctx, stops, group)
				e.endDeadMove(ctx, group, groups.StoreTime)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(pace):
		}
	}
}

func (e *Engine) endStop(ctx context.Context, stops map[contracts.CutoffGroup]seenStop, group Group) {
	if group.Side != SideMoving {
		delete(stops, group.name)
		return
	}
	stop, seen := stops[group.name]
	if !seen || stop.number != group.Number {
		stops[group.name] = seenStop{group.Number, time.Now()}
		return
	}
	if err := e.stores.GiveUpStop(ctx, group.name, group.Number, time.Since(stop.since)); err != nil && ctx.Err() == nil {
		e.logger.WarnContext(ctx, "a stop could not be given up, and is tried again", "group", group.name, "number", group.Number, "error", err)
	}
}

func (e *Engine) endDeadMove(ctx context.Context, group Group, now time.Time) {
	if !rolelease.MoveDied(ruleSides[group.Side], ruleSides[group.Goal], group.StartedAt, now) {
		return
	}
	if err := e.stores.EndDeadMove(ctx, group.name); err != nil && ctx.Err() == nil {
		e.logger.WarnContext(ctx, "the start time of a dead move could not be taken out, and is tried again", "group", group.name, "number", group.Number, "error", err)
	}
}
