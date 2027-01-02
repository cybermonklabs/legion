//go:build testhooks

package store

import (
	"context"
	"fmt"
)

// MovedPostsCopyHooks is where a test looks at a run of the copy, or stops it: AfterBatch runs once
// a batch has committed, with the batches of its step so far and the attempts that this one took.
type MovedPostsCopyHooks struct {
	StopAt     MovedPostsCopyStop
	AfterBatch func(ctx context.Context, step MovedPostsCopyStep, batches, attempts int) error
}

// MovedPostsCopyStop is where a run of the copy stops: inside Step, after Batches of its batches,
// or at its end where Batches is zero.
type MovedPostsCopyStop struct {
	Step    MovedPostsCopyStep
	Batches int
}

func (h MovedPostsCopyHooks) standsPastStop(current string) (bool, error) {
	if h.StopAt.Step == "" {
		return false, nil
	}
	if movedPostsCopyIndex(string(h.StopAt.Step)) < 0 {
		return false, fmt.Errorf("the copy of the moved posts has no step %q", h.StopAt.Step)
	}
	return movedPostsCopyIndex(current) > movedPostsCopyIndex(string(h.StopAt.Step)), nil
}

func (h MovedPostsCopyHooks) runAfterBatch(ctx context.Context, step MovedPostsCopyStep, batches, attempts int) error {
	if h.AfterBatch == nil {
		return nil
	}
	return h.AfterBatch(ctx, step, batches, attempts)
}

func (h MovedPostsCopyHooks) stopsAfter(step MovedPostsCopyStep, batches int, ended bool) bool {
	return step == h.StopAt.Step && (ended || (h.StopAt.Batches > 0 && batches >= h.StopAt.Batches))
}

// MovedPostsCopyStepNames is the copy's steps, in order, for a test that names each.
func MovedPostsCopyStepNames() []MovedPostsCopyStep {
	names := make([]MovedPostsCopyStep, len(movedPostsCopySteps))
	for i, step := range movedPostsCopySteps {
		names[i] = step.name
	}
	return names
}
