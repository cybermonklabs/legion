package runner

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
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
	if s.java && model.NeedsJava(s.options.Depth) {
		if _, err := s.apalacheVersion(ctx); err != nil {
			return "", err
		}
	}
	limit, _ := time.ParseDuration(depth.Limit)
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

func (s *session) capture(ctx context.Context, command checker.Command) checker.Output {
	return s.captureSlots(ctx, command, 1)
}

func (s *session) captureSlots(ctx context.Context, command checker.Command, n int) checker.Output {
	if s.options.Concurrent {
		n = configuredWorkers(command, n)
	}
	release, out := s.holdSlots(ctx, n, false)
	if release == nil {
		return out
	}
	defer release()
	return s.captureHeld(ctx, command)
}

func (s *session) holdSlots(ctx context.Context, n int, java bool) (func(), checker.Output) {
	if ctx.Err() != nil {
		return nil, checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
	}
	if s.slots == nil {
		return func() {}, checker.Output{}
	}
	n = s.slots.weight(n)
	exclusive := java && s.isolateJava
	if err := s.slots.acquire(ctx, n, exclusive); err != nil {
		return nil, checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
	}
	if deadline, ok := ctx.Deadline(); ctx.Err() != nil || ok && !time.Now().Before(deadline) {
		s.slots.release(n, exclusive)
		if ctx.Err() == nil {
			<-ctx.Done()
		}
		return nil, checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
	}
	return func() { s.slots.release(n, exclusive) }, checker.Output{}
}

func (s *session) retained(command checker.Command) checker.Command {
	if s.options.Report != "" {
		command.RetainDir = filepath.Join(filepath.Dir(s.options.Report), "checker-output")
		command.SourceRoot = s.Root
		if s.clock != nil {
			command.Model = s.clock.model
		}
	}
	return command
}

func (s *session) captureHeld(ctx context.Context, command checker.Command) checker.Output {
	out := s.Capture(ctx, s.retained(command))
	addCPU(ctx, out.CPU)
	if out.Incomplete() {
		out.Problem = limitDetail(ctx, out.Problem)
	}
	return out
}

func limitBeforeStart(ctx context.Context, out checker.Output) bool {
	return out.Elapsed == nil && out.Problem != "" && out.Problem == limitDetail(ctx, "")
}
