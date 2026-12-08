package runner

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/report"
)

// A clock times one model's checks from the moment they begin. Each stage logs a stamped line to
// stderr as it starts and as it ends, straight away and not through the lanes, so a job log shows
// where the wall time goes while the stages still run; the summary gets every stage's span.
type clock struct {
	mu     sync.Mutex
	model  string
	began  time.Time
	log    io.Writer
	stages []report.Stage
}

// stage runs one of the model's stages, logging and recording when it starts and ends.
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

func stamp(t time.Time) string { return t.UTC().Format("15:04:05.000Z") }

// The stages and the run's Apalache server log from goroutines of their own; one lock keeps each
// line whole on any writer.
var logMu sync.Mutex

func logf(w io.Writer, format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	fmt.Fprintf(w, format, args...)
}

// since is the span of a check that began at start and has just ended.
func since(start time.Time) report.Span { return report.Span{Start: start, End: time.Now()} }
