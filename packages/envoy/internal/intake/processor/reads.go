package processor

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
)

// installationsOf is the installations of the App entry of planned, by account, each id in
// decimal: none where the list names no App or its entry names none.
func installationsOf(planned []hooks.Hook) map[string]string {
	installations := map[string]string{}
	for _, hook := range planned {
		for account, installation := range hook.Installations {
			installations[account] = strconv.FormatInt(installation, 10)
		}
	}
	return installations
}

// openReads makes the reconcile (internal/intake/reconcile) and the reads (internal/intake/reads)
// over the read grants (ReadGrants), or over the stand-in a test gives (Config.ReadGitHub), each
// under its own lease, sharing the process's budget and its record of pull requests, writing the
// fold through the processor's marked handle of envoy_ci_state, and the answerer of Dispatch's
// coverage asks, which reads the reconcile's coverage while this process holds its lease. Without
// a way to GitHub or a covered list it makes none.
func (p *Processor) openReads() error {
	var grant func(repository string) (http.RoundTripper, bool)
	var named func(repository string) bool
	switch {
	case p.readGrants != nil:
		grant, named = p.readGrants.Transport, p.readGrants.Covers
	case p.config.Cipher == nil && p.config.ReadGitHub != nil:
		grant = func(string) (http.RoundTripper, bool) { return p.config.ReadGitHub, true }
	default:
		return nil
	}
	if p.config.Covered == nil {
		return nil
	}
	if err := p.gate(); err != nil {
		return err
	}
	logger := p.config.Logger.Slog()
	budget, err := reads.NewBudget(reads.BudgetConfig{State: p.buckets.state, Installations: p.config.Installations, Clock: p.config.Clock, Logger: logger})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	caller := func(loop reads.Loop, call string) (*reads.Caller, error) {
		return reads.NewCaller(reads.CallerConfig{
			Loop: loop, Call: call, Grants: grant, Recorder: p.recorder, Budget: budget,
			Installations: p.config.Installations, APIBase: p.config.GitHubAPI, Clock: p.config.Clock,
		})
	}
	readCaller, err := caller(reads.LoopReads, github.CallRead)
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	reconcileCaller, err := caller(reads.LoopReconcile, github.CallReconcile)
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	leaseOf := func(name string) (*lease.Lease, error) {
		return lease.New(lease.Config{State: p.buckets.state.Legacy(), Name: name, Holder: p.config.Holder, Term: reads.LeaseTerm, Clock: p.config.Clock})
	}
	readsLease, err := leaseOf(reads.LeaseName)
	if err != nil {
		return fmt.Errorf("intake processor: the reads' lease: %w", err)
	}
	reconcileLease, err := leaseOf(reconcile.LeaseName)
	if err != nil {
		return fmt.Errorf("intake processor: the reconcile's lease: %w", err)
	}
	p.verifyWatch = cistore.NewVerifyWatch(p.config.Logger)
	watch := p.verifyWatch
	marked := p.buckets.ciState.MarkedBy(bus.IntakeProcessorMark)
	open := func() (reads.Writer, error) {
		return cistore.OpenWriter(nil, nil, p.config.Logger, watch, cistore.WithWriterKeyValue(marked),
			cistore.WithWriterClock(p.config.Clock), cistore.WithWriterEvidenceBucket(p.buckets.evidence))
	}
	p.pulls = reads.NewPulls()
	p.answers, err = reads.New(reads.Config{
		Open: open, GitHub: readCaller, Pulls: p.pulls, Covers: p.covers, VerdictAppID: p.config.VerdictAppID,
		Lease: readsLease, Budget: budget, Clock: p.config.Clock, Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	p.reconciler, err = reconcile.New(reconcile.Config{
		Covered: p.config.Covered, Grants: named, GitHub: reconcileCaller, Reads: p.answers, Open: open, Pulls: p.pulls,
		State: p.buckets.state, Lease: reconcileLease, Budget: budget, VerdictAppID: p.config.VerdictAppID,
		Clock: p.config.Clock, Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	p.answerer, err = handover.NewAnswerer(handover.AnswererConfig{
		Conn: p.config.Bus.Connection(), Lease: p.reconciler, Coverage: p.reconciler, Clock: p.config.Clock, Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("intake processor: %w", err)
	}
	return nil
}

// covers reports whether the processor covers owner/repo: the reconcile finished a reconcile of it
// under the live grant that still names it.
func (p *Processor) covers(owner, repo string) bool {
	return p.reconciler != nil && p.reconciler.Covers(owner, repo)
}

// runReads waits for the hand-over (handover.Await), then runs the reconcile, the reads and the
// answerer of Dispatch's coverage asks until ctx ends, and ends the watch of the verify requests;
// none runs where openReads made none.
func (p *Processor) runReads(ctx context.Context) {
	if p.reconciler == nil {
		return
	}
	defer func() {
		ending, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
		defer cancel()
		p.verifyWatch.End(ending)
	}()
	if p.handover.Await(ctx) != nil {
		return
	}
	var running sync.WaitGroup
	running.Go(func() { p.reconciler.Run(ctx) })
	running.Go(func() { p.answers.Run(ctx) })
	running.Go(func() {
		if err := p.answerer.Run(ctx); err != nil && ctx.Err() == nil {
			p.config.Logger.Slog().Error("intake processor: the coverage asks are not answered", "error", err.Error())
		}
	})
	running.Wait()
}

// Reconciler is the processor's reconcile, nil where it runs none (openReads).
func (p *Processor) Reconciler() *reconcile.Reconciler { return p.reconciler }

// Reads is the processor's answers to the CI store's reads, nil where it runs none (openReads).
func (p *Processor) Reads() *reads.Reads { return p.answers }
