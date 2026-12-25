package store

import (
	"cmp"
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The start guard's retries of a refused probe: from startGuardFirstRetry, doubling up to
// startGuardLastRetry, so a probe refused at a start is retried within seconds.
const (
	startGuardFirstRetry = time.Second
	startGuardLastRetry  = time.Minute
)

// StartGuard is fan-out's start guard of the mark rows' grants: while ENVOY_FANOUT_MARKS is on it
// probes them by fan-out's leader STREAM.INFO of KV_envoy_session_marks, a call only those rows
// import, until a probe answers, and marks may apply only once one has (Answered). The context head
// read is no probe, since fan-out's registration grant already holds it. While the setting is off
// it sends nothing, and its series (Refusing) reads 0. Probed closes once the first probe has
// answered or been refused, or at once where the setting is off.
type StartGuard struct {
	client  *bus.Client
	setting bool
	clock   clock.Clock
	log     *slog.Logger

	answered, refusing atomic.Bool
	probed             chan struct{}
	probedOnce         sync.Once
}

// NewStartGuard is the start guard of setting, ENVOY_FANOUT_MARKS, probing on client, fan-out's
// storage connection, on clk; Run sends its probes.
func NewStartGuard(client *bus.Client, setting bool, clk clock.Clock, log *slog.Logger) *StartGuard {
	return &StartGuard{client: client, setting: setting, clock: cmp.Or[clock.Clock](clk, clock.Real()), log: cmp.Or(log, slog.Default()), probed: make(chan struct{})}
}

// Run probes until a probe answers or ctx ends, each refused probe tried again a backoff later;
// with the setting off it returns at once and sends nothing.
func (g *StartGuard) Run(ctx context.Context) {
	if !g.setting {
		g.markProbed()
		return
	}
	stream := "KV_" + native.MarksBucket
	for wait := startGuardFirstRetry; ; wait = min(2*wait, startGuardLastRetry) {
		if _, err := g.client.StreamStatus(ctx, stream, ""); err == nil {
			g.answered.Store(true)
			g.refusing.Store(false)
			g.markProbed()
			return
		} else if ctx.Err() == nil {
			g.refusing.Store(true)
			g.markProbed()
			g.log.Warn("the start guard's probe of the mark rows' grants was refused; marks stay off until it answers", "stream", stream, "retry", wait, "error", err)
		}
		if g.clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

// Answered reports whether a probe of the guard has answered, which no later read takes back.
func (g *StartGuard) Answered() bool { return g.answered.Load() }

// Probed is closed once the guard's first probe has answered or been refused.
func (g *StartGuard) Probed() <-chan struct{} { return g.probed }

func (g *StartGuard) markProbed() { g.probedOnce.Do(func() { close(g.probed) }) }

// Refusing is the guard's series: 1 while the setting is on and its last probe was refused, 0
// otherwise.
func (g *StartGuard) Refusing() int {
	if g.refusing.Load() {
		return 1
	}
	return 0
}
