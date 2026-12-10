package processor

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/sweep"
)

// openSweeps makes the sweep of each hook planned (sweep.Plan), each under a lease of its own on
// envoy_intake_state, writing envoy_webhook_redelivery through the processor's marked handle so
// the hand-over's reader counts none of its writes, and the hand-over they wait for. With no
// GitHub transport (Config.GitHub) it makes none.
func (p *Processor) openSweeps(planned []hooks.Hook) error {
	if p.config.GitHub == nil || len(planned) == 0 {
		return nil
	}
	gate, err := handover.New(handover.Config{
		Redelivery: p.buckets.redelivery.Legacy(),
		State:      p.buckets.state.Legacy(),
		Clock:      p.config.Clock,
		Logger:     p.config.Logger.Slog(),
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	records := p.buckets.redelivery.MarkedBy(bus.IntakeProcessorMark)
	for _, hook := range planned {
		held, err := lease.New(lease.Config{State: p.buckets.state.Legacy(), Name: sweep.LeaseName(hook), Holder: p.config.Holder, Term: sweep.LeaseTerm, Clock: p.config.Clock})
		if err != nil {
			return fmt.Errorf("intake processor: the lease of %s's sweep: %w", hook, err)
		}
		swept, err := sweep.New(sweep.Config{
			Hook:    hook,
			GitHub:  p.config.GitHub,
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
	p.handover = gate
	return nil
}

// runSweeps waits for the hand-over (handover.Await), then runs each sweep until ctx ends. A
// processor whose hook list names a hook it has no transport to sweep says so, once.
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
	var running sync.WaitGroup
	for _, swept := range p.sweeps {
		running.Go(func() { swept.Run(ctx) })
	}
	running.Wait()
}
