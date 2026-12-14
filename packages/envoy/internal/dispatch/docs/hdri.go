package docs

import (
	"log/slog"
	"time"
)

type hdrClock struct {
	start, mark time.Time
	phases      []any
}

func newHDRClock() *hdrClock {
	now := time.Now()
	return &hdrClock{start: now, mark: now}
}

func (c *hdrClock) step(name string) {
	now := time.Now()
	c.phases = append(c.phases, name, now.Sub(c.mark).Milliseconds())
	c.mark = now
}

func (c *hdrClock) log(logger *slog.Logger, msg string, args ...any) {
	args = append(args, "total_ms", time.Since(c.start).Milliseconds())
	logTo(logger).Info(msg, append(args, c.phases...)...)
}
