package runner

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/report"
)

type clock struct {
	mu        sync.Mutex
	model     string
	began     time.Time
	log       io.Writer
	stages    []report.Stage
	treeCount int
	treeWall  time.Duration
}

func (s *session) stage(name string, run func() error) error {
	c := s.clock
	if c == nil {
		return run()
	}
	c.mu.Lock()
	start := time.Now()
	i := len(c.stages)
	c.stages = append(c.stages, report.Stage{Name: name, At: report.Span{Start: start}})
	logf(c.log, "models: %s: stage %s started at %s (+%.1fs)\n", c.model, name, stamp(start), start.Sub(c.began).Seconds())
	c.mu.Unlock()
	err := run()
	c.mu.Lock()
	defer c.mu.Unlock()
	end := time.Now()
	c.stages[i].At.End = end
	logf(c.log, "models: %s: stage %s ended at %s (+%.1fs, %.1fs wall)\n", c.model, name, stamp(end), end.Sub(c.began).Seconds(), end.Sub(start).Seconds())
	return err
}

func (c *clock) preparedTree(start time.Time) {
	elapsed := time.Since(start)
	c.mu.Lock()
	c.treeCount++
	c.treeWall += elapsed
	c.mu.Unlock()
}

func (c *clock) logTrees() {
	if c.treeCount != 0 {
		logf(c.log, "models: %s: scratch-tree preparation: %d attempts, %.3fs total wall time (includes waits; attempts can overlap)\n", c.model, c.treeCount, c.treeWall.Seconds())
	}
}

func stamp(t time.Time) string { return t.UTC().Format("15:04:05.000Z") }

var logMu sync.Mutex

func logf(w io.Writer, format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	fmt.Fprintf(w, format, args...)
}

func since(start time.Time) report.Span { return report.Span{Start: start, End: time.Now()} }
