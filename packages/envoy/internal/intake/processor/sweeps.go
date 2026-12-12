package processor

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/sweep"
)

// openSweeps makes the sweep of each hook planned (sweep.Plan), each under a lease of its own on
// envoy_intake_state, writing envoy_webhook_redelivery through the processor's marked handle so
// the hand-over's reader counts none of its writes, and the hand-over they wait for (gate), each
// calling GitHub through transport (openGitHub). With no transport it makes none.
func (p *Processor) openSweeps(planned []hooks.Hook, transport http.RoundTripper) error {
	if transport == nil || len(planned) == 0 {
		return nil
	}
	if err := p.gate(); err != nil {
		return err
	}
	records := p.buckets.redelivery.MarkedBy(bus.IntakeProcessorMark)
	for _, hook := range planned {
		held, err := lease.New(lease.Config{State: p.buckets.state.Legacy(), Name: sweep.LeaseName(hook), Holder: p.config.Holder, Term: sweep.LeaseTerm, Clock: p.config.Clock})
		if err != nil {
			return fmt.Errorf("intake processor: the lease of %s's sweep: %w", hook, err)
		}
		swept, err := sweep.New(sweep.Config{
			Hook:    hook,
			GitHub:  &pacedSweepTransport{base: transport, clock: p.config.Clock},
			APIBase: p.config.GitHubAPI,
			Lease:   held,
			State:   p.buckets.state,
			Records: records,
			Clock:   p.config.Clock,
			Logger:  p.config.Logger.Slog(),
		})
		if err != nil {
			return fmt.Errorf("intake processor: %w", err)
		}
		p.sweeps = append(p.sweeps, swept)
	}
	return nil
}

// sweepRequestPace counts listing GETs as well as redelivery POSTs in the
// sweep's one request a second: with ten reads and two reconcile calls this
// keeps the processor within thirteen, including the first second of a pass.
const sweepRequestPace = time.Second

type pacedSweepTransport struct {
	base  http.RoundTripper
	clock clock.Clock
	mu    sync.Mutex
	next  time.Time
}

func (p *pacedSweepTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	for {
		p.mu.Lock()
		now := p.clock.Now()
		wait := p.next.Sub(now)
		if wait <= 0 {
			p.next = now.Add(sweepRequestPace)
			p.mu.Unlock()
			return p.base.RoundTrip(r)
		}
		p.mu.Unlock()
		if err := p.clock.Sleep(r.Context(), wait); err != nil {
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, err
		}
	}
}

// gate makes the hand-over the sweeps, the reconcile and the reads wait for (handover.Await),
// once, with its reader (handover.Reader), counting on the processor's registry, whose first
// cursors the hand-over writes with its record (handover.Config.Cursors).
func (p *Processor) gate() error {
	if p.handover != nil {
		return nil
	}
	reader, err := handover.NewReader(handover.ReaderConfig{
		Streams: p.config.Bus.JS(),
		State:   p.buckets.state.Legacy(),
		Clock:   p.config.Clock,
		Logger:  p.config.Logger.Slog(),
		Metrics: p.config.Metrics,
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	gate, err := handover.New(handover.Config{
		Redelivery: p.buckets.redelivery.Legacy(),
		State:      p.buckets.state.Legacy(),
		Clock:      p.config.Clock,
		Logger:     p.config.Logger.Slog(),
		Cursors:    reader.FirstCursors,
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	p.handover, p.reader = gate, reader
	return nil
}

// runReader waits for the hand-over (handover.Await), then runs its reader until ctx ends, so each
// run of changes of the CI state and redelivery buckets that neither the processor nor a Dispatch
// fallback marked is logged at ERROR and counted; none runs where the processor has no hand-over
// (gate).
func (p *Processor) runReader(ctx context.Context) {
	if p.reader == nil || p.handover.Await(ctx) != nil {
		return
	}
	p.reader.Run(ctx)
}

// Stalled is why the hand-over's reader could not read at its last read, nil once it reads and
// where the processor runs no reader: the program's readiness names it (Server.Ready).
func (p *Processor) Stalled() error {
	if p.reader == nil {
		return nil
	}
	return p.reader.Stalled()
}

// runSweeps waits for the hand-over (handover.Await) and for the grant of the App's profile entry
// where the processor asks Cipher for it (github.Keeper.Served), then runs each sweep until ctx
// ends. A processor whose hook list names a hook it has no transport to sweep says so, once.
func (p *Processor) runSweeps(ctx context.Context) {
	if len(p.sweeps) == 0 {
		if len(p.config.Hooks) > 0 {
			p.config.Logger.Warn("intake sweep: no GitHub transport, so no hook of the hook list is swept", slog.Int("hooks", len(p.config.Hooks)))
		}
		return
	}
	if p.handover.Await(ctx) != nil {
		return
	}
	if p.appGrant != nil && p.appGrant.Served(ctx) != nil {
		return
	}
	var running sync.WaitGroup
	for _, swept := range p.sweeps {
		running.Go(func() { swept.Run(ctx) })
	}
	running.Wait()
}
