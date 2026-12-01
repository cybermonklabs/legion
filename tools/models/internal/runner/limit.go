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

func limitDetail(ctx context.Context, fallback string) string {
	if limit, ok := context.Cause(ctx).(*modelLimit); ok {
		return limit.Error()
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
	if depth.Limit == "" {
		return "", s.runTimed(ctx, model, depth, checks, time.Now())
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
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}
	}
	if s.slots != nil {
		n = s.slots.weight(n)
		if err := s.slots.acquire(ctx, n); err != nil {
			return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}
		}
		defer s.slots.release(n)
	}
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
