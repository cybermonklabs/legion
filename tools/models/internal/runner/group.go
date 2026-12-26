package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func concurrentWorkers(models []selection.Model, options Options) error {
	for _, model := range models {
		depth := model.Depths[options.Depth]
		workers := 1
		if model.NeedsJava(options.Depth) && depth.Exhaustive != nil {
			workers, _ = strconv.Atoi(depth.Exhaustive.Workers.String())
		}
		for _, test := range model.GoTests {
			if !slices.ContainsFunc(model.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
				continue
			}
			if slices.Contains(model.Stages, "go-tests") {
				workers = max(workers, test.Parallel)
			}
			if slices.Contains(model.Stages, "fuzz") && selection.FuzzApplies(test, depth.Fuzz) {
				workers = max(workers, CPUs)
			}
		}
		if workers > options.Jobs {
			return &selection.Error{Message: fmt.Sprintf("run: concurrent model %s configures %d checker workers, exceeding --jobs %d", model.ID, workers, options.Jobs)}
		}
	}
	return nil
}

type lockedWriter struct {
	mu sync.Mutex
	io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(p)
}

type laneWriter struct{ lane *lane }

func (w laneWriter) Write(p []byte) (int, error) {
	text := string(p)
	w.lane.write(func(parent *session) { parent.output(text) })
	return len(p), nil
}

func (s *session) group(ctx context.Context, models []selection.Model, toolsErr error) {
	began := time.Now()
	s.slots = newSlots(s.options.Jobs)
	var limit time.Duration
	for _, model := range models {
		profile := s.options.Depth
		bound, _ := time.ParseDuration(model.Depths[profile].Limit)
		limit = max(limit, bound)
	}
	if s.options.EnforceLimit && limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, began.Add(limit), &modelLimit{s.options.Depth, limit.String()})
		defer cancel()
	}
	template := *s
	stages := make([]func(*session) error, len(models))
	for i, model := range models {
		stages[i] = func(laneSession *session) error {
			child := template
			child.results = report.Run{}
			child.lane = nil
			child.groupBegan = began
			child.Stdout = laneWriter{laneSession.lane}
			work, err := os.MkdirTemp(s.work, "model-")
			if err != nil {
				child.record(report.Row{Model: model.ID, Stage: "setup", Verdict: noResult(manifest.OneLine(err.Error())), Backend: report.Pipeline})
			} else {
				child.work = work
				prepare := child.PrepareLean
				child.PrepareLean = func(ctx context.Context, env checker.Env, dir string) error {
					release, out := child.holdSlots(ctx, 1, false)
					if release == nil {
						return fmt.Errorf("%s", out.Problem)
					}
					defer release()
					return prepare(ctx, env, dir)
				}
				packages := child.Packages
				child.Packages = func(ctx context.Context, test manifest.GoTest) (map[string][]string, error) {
					release, out := child.holdSlots(ctx, 1, false)
					if release == nil {
						return nil, fmt.Errorf("%s", out.Problem)
					}
					defer release()
					return packages(ctx, test)
				}
				child.model(ctx, model, toolsErr)
			}
			laneSession.lane.write(func(parent *session) { parent.adopt(child.results) })
			return nil
		}
	}
	_ = s.overlap(stages...)
}

func (s *session) adopt(child report.Run) {
	s.results.Rows = append(s.results.Rows, child.Rows...)
	s.results.GoEvents = append(s.results.GoEvents, child.GoEvents...)
	if s.results.Timings == nil {
		s.results.Timings = map[string][]report.Timing{}
		s.results.WallTimes = map[string]report.WallTime{}
		s.results.Began = map[string]time.Time{}
		s.results.Stages = map[string][]report.Stage{}
	}
	for id, timings := range child.Timings {
		s.results.Timings[id] = timings
	}
	for id, wall := range child.WallTimes {
		s.results.WallTimes[id] = wall
	}
	for id, began := range child.Began {
		s.results.Began[id] = began
		s.results.Stages[id] = child.Stages[id]
	}
}

func configuredWorkers(command checker.Command, n int) int {
	for i, arg := range command.Args {
		if arg == "-parallel" && i+1 < len(command.Args) {
			workers, _ := strconv.Atoi(command.Args[i+1])
			n = max(n, workers)
		}
		if value, ok := strings.CutPrefix(arg, "-test.parallel="); ok {
			workers, _ := strconv.Atoi(value)
			n = max(n, workers)
		}
	}
	return n
}
