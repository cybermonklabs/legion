package mergebot

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

var errOutcomeReadBudget = errors.New("the outcome step's GitHub read budget is exhausted")

type outcomeReadBudget struct {
	left     int
	timeouts clock.Timeouts
}

// readOutcome charges one logical GitHub read, including its pages or artifact
// body, and gives only that read a deadline. A slow read cannot cancel another
// group's work.
func readOutcome[T any](ctx context.Context, state *outcomeState, read func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if state.budget.left == 0 {
		return zero, errOutcomeReadBudget
	}
	state.budget.left--
	timeouts := state.budget.timeouts
	if timeouts == nil {
		timeouts = clock.Real()
	}
	readCtx, cancel := timeouts.WithTimeout(ctx, OutcomeReadTimeout)
	defer cancel()
	return read(readCtx)
}

type cachedMemberChange struct {
	change MemberChange
	usedAt time.Time
}
