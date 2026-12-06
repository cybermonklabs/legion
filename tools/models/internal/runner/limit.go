package runner

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

type modelLimit struct{ depth, duration string }

func (l *modelLimit) Error() string {
	return fmt.Sprintf("reached the %s limit of %s", l.depth, l.duration)
}

// limitDetail names what stopped the run's checkers short of an interrupt: the model's limit, or
// the build Job's own time, after which the row continues in its next Job.
func limitDetail(ctx context.Context, fallback string) string {
	switch cause := context.Cause(ctx).(type) {
	case *modelLimit:
		return cause.Error()
	case jobTime:
		return cause.Error()
	}
	return fallback
}

// A model limit stops checkers too, but the stages still enumerate their unfinished rows.
func interruptErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil && limitDetail(ctx, "") == "" {
		return err
	}
	return nil
}

func (s *session) runModelChecks(ctx context.Context, model selection.Model, depth manifest.Depth, checks modelChecks) (string, error) {
	if ck := s.options.Checkpoints; ck != nil && !ck.Deadline.IsZero() {
		var stop context.CancelCauseFunc
		ctx, stop = context.WithCancelCause(ctx)
		defer stop(nil)
		go ck.stopAt(ctx, stop)
	}
	if depth.Limit == "" {
		err := s.runTimed(ctx, model, depth, checks, time.Now())
		return limitDetail(ctx, ""), err
	}
	// Reading the Apalache version pin is outside the checks' budget.
	if model.NeedsJava(s.options.Depth) {
		if _, err := s.apalacheVersion(ctx); err != nil {
			return "", err
		}
	}
	limit, _ := time.ParseDuration(depth.Limit) // Manifest validation has checked the duration.
	start := time.Now()
	if s.options.EnforceLimit {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, start.Add(limit), &modelLimit{s.options.Depth, depth.Limit})
		defer cancel()
	}
	err := s.runTimed(ctx, model, depth, checks, start)
	elapsed := time.Since(start)
	if s.results.WallTimes == nil {
		s.results.WallTimes = map[string]report.WallTime{}
	}
	s.results.WallTimes[model.ID] = report.WallTime{
		Elapsed: elapsed, Depth: s.options.Depth, Limit: depth.Limit,
		OverLimit: !s.options.EnforceLimit && elapsed > limit,
	}
	return limitDetail(ctx, ""), err
}

// runTimed runs the model's checks on a clock that began at start, and records when they began
// and when each of their stages ran.
func (s *session) runTimed(ctx context.Context, model selection.Model, depth manifest.Depth, checks modelChecks, start time.Time) error {
	var log io.Writer = io.Discard
	if s.Stderr != nil {
		log = s.Stderr
	}
	s.clock = &clock{model: model.ID, began: start, log: log}
	defer func() {
		if s.results.Began == nil {
			s.results.Began, s.results.Stages = map[string]time.Time{}, map[string][]report.Stage{}
		}
		s.results.Began[model.ID], s.results.Stages[model.ID] = start, s.clock.stages
		s.clock = nil
	}()
	return s.runChecks(ctx, model, depth, checks)
}

// capture also checks the deadline before calling an injected checker.
func (s *session) capture(ctx context.Context, command checker.Command) checker.Output {
	return s.captureSlots(ctx, command, 1)
}

// captureSlots runs a checker once the model's --jobs pool has n slots for it.
func (s *session) captureSlots(ctx context.Context, command checker.Command, n int) checker.Output {
	release, out := s.holdSlots(ctx, n)
	if release == nil {
		return out
	}
	defer release()
	return s.captureHeld(ctx, command)
}

// holdSlots waits for n slots of the model's --jobs pool and returns what frees them; where ctx
// ends first it returns nil and the output of a checker that never started.
func (s *session) holdSlots(ctx context.Context, n int) (func(), checker.Output) {
	return s.holdSlotsFor(ctx, n, slotOther, nil)
}

// holdSlotsFor is holdSlots for a checker of kind, which places it in line (slots.next). then,
// where set, frees the slots the caller still holds for the check's checker before this one, once
// this one is in line, whatever comes of the wait.
func (s *session) holdSlotsFor(ctx context.Context, n int, kind slotKind, then func()) (func(), checker.Output) {
	if then == nil {
		then = func() {}
	}
	if ctx.Err() != nil {
		then()
		return nil, checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
	}
	if s.slots == nil {
		then()
		return func() {}, checker.Output{}
	}
	n = s.slots.weight(n)
	if err := s.slots.request(ctx, n, kind, then); err != nil {
		return nil, checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
	}
	return func() { s.slots.release(n) }, checker.Output{}
}

// captureTLC runs a TLC run once the pool has n slots for it, in line as a TLC run, which goes
// before a transpile that has not started. held, where set, frees the slot of the check's own
// transpile once the run is in line, so that slot serves this run, or a TLC run ahead of it, and
// no transpile that asked while the check's own ran.
func (s *session) captureTLC(ctx context.Context, command checker.Command, n int, held func()) checker.Output {
	release, out := s.holdSlotsFor(ctx, n, slotTLC, held)
	if release == nil {
		return out
	}
	defer release()
	return s.captureHeld(ctx, command)
}

// holdAllSlots waits for every slot of the model's --jobs pool in one request, as holdSlots waits
// for n: it takes none until all are free, and the checkers that ask after it wait behind it.
func (s *session) holdAllSlots(ctx context.Context) (func(), checker.Output) {
	if s.slots == nil {
		return s.holdSlots(ctx, 1)
	}
	return s.holdSlots(ctx, s.slots.size)
}

// captureHeld runs a checker in slots its caller holds.
func (s *session) captureHeld(ctx context.Context, command checker.Command) checker.Output {
	out := s.Capture(ctx, command)
	addCPU(ctx, out.CPU)
	if out.Incomplete() {
		out.Problem = limitDetail(ctx, out.Problem)
	}
	return out
}

// A checker that never started has no elapsed time or seed to report.
func limitBeforeStart(ctx context.Context, out checker.Output) bool {
	return out.Elapsed == nil && out.Problem != "" && out.Problem == limitDetail(ctx, "")
}
