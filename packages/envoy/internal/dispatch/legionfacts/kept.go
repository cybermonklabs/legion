package legionfacts

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const keptBudget = 4_000_000

type keptInputs struct {
	inputs   *metrics.Kept
	wrote    *feedCursors
	standing *pageStanding
	taken    events.Taken
}

type pageStanding struct {
	stamped  []string
	settings settingsMark
	rollAt   time.Time
	settled  bool
}

func newKeptInputs() *keptInputs {
	return &keptInputs{inputs: metrics.NewKept(keptBudget)}
}

func (k *keptInputs) judge(cursors feedCursors, committed bool) {
	if k.wrote == nil || !committed || !sameCursors(*k.wrote, cursors) {
		k.forgetAll()
	}
}

func (k *keptInputs) forgetTakenOfAResetLog(ctx context.Context, q store.Queryer) error {
	if len(k.taken.IDs()) == 0 {
		return nil
	}
	reset, err := k.taken.LogWasReset(ctx, q)
	if reset {
		k.taken = events.Taken{}
	}
	return err
}

func (k *keptInputs) take(read []readEvent, position int64) {
	for _, event := range read {
		k.taken.Take(event.id, event.at)
	}
	k.taken.PassedBy(position)
}

func (k *keptInputs) committed(cursors feedCursors) {
	stored := func(at time.Time) time.Time { return at.Truncate(time.Microsecond) }
	cursors.observations.aheadAt, cursors.observations.stamped = stored(cursors.observations.aheadAt), stored(cursors.observations.stamped)
	cursors.changes.ReadAt, cursors.rollAt = stored(cursors.changes.ReadAt), stored(cursors.rollAt)
	if cursors.changes.At != nil {
		at := stored(*cursors.changes.At)
		cursors.changes.At = &at
	}
	k.wrote = &cursors
}

func (k *keptInputs) forgetAll() {
	k.inputs.Clear()
	k.wrote = nil
}
