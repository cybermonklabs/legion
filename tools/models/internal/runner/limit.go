package runner

import (
	"context"
	"fmt"
	"maps"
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
		return "", s.runChecks(ctx, model, depth, checks)
	}
	// Tool installation and reading the version pin are outside the checks' budget.
	if checks.lean {
		env := maps.Clone(s.env)
		if err := s.InstallLake(ctx, env); err != nil {
			return "", err
		}
		s.leanEnv = env
		defer func() { s.leanEnv = nil }()
	} else if model.NeedsJava(s.options.Depth) {
		if _, err := s.apalacheVersion(ctx); err != nil {
			return "", err
		}
	}
	limit, _ := time.ParseDuration(depth.Limit) // Manifest validation has checked the duration.
	start := time.Now()
	limited, cancel := context.WithDeadlineCause(ctx, start.Add(limit), &modelLimit{s.options.Depth, depth.Limit})
	defer cancel()
	err := s.runChecks(limited, model, depth, checks)
	if s.results.WallTimes == nil {
		s.results.WallTimes = map[string]report.WallTime{}
	}
	s.results.WallTimes[model.ID] = report.WallTime{Elapsed: time.Since(start), Depth: s.options.Depth, Limit: depth.Limit}
	return limitDetail(limited, ""), err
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
	if out.Incomplete() {
		out.Problem = limitDetail(ctx, out.Problem)
	}
	return out
}
