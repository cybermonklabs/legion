// Package sweep is the processor's sweep of each hook on its hook list (R12): at this head the one
// sweep of an App's webhook, that of the one App the installation configures, which lists the
// hook's deliveries, page by page, and asks GitHub again for each failed one within GitHub's 3-day
// keep, a delivery the receiver refused at a full store among them, until GitHub records an OK
// attempt for it. One process at a time runs a hook's sweep, under a lease of
// internal/intake/lease. A rate limit any caller of the App's token meets holds every such caller
// through backoff.app of envoy_intake_state (AppBackoffKey), which the sweep writes at a
// Retry-After, a secondary limit, a 403 or 429 that names a rate limit, or an answer that leaves no
// request before its X-RateLimit-Reset, and reads before each call. Its redelivery requests go out
// at most one a second (RedeliveryPace).
//
// It keeps its records, its index of them and its cursor in envoy_webhook_redelivery in the format
// Dispatch's sweep keeps them (internal/dispatch/redeliver, read as data with no Dispatch import):
// a record of each delivery under guid.<GUID>, an index entry pending.<YYYYMMDD>.<HH>.<MM>.<GUID>
// of each open record at the minute it next needs a pass, and the cursor under cursor. So a pass
// reads what is due rather than three days of records, and the bucket stays one Dispatch's sweep
// reads should the hand-over be undone. Every write goes through the handle it is given, the
// processor's marked handle in production, so the hand-over's reader counts none of them. A GUID
// over 36 bytes writes no record or index key and is logged at ERROR with its GUID, hook and
// delivery id. A stored index key over that GUID cap is skipped with an ERROR naming its key
// and GUID. The stopped marker, the key stopped, is no key of these families, so the sweep
// never reads it as a record.
//
// Each pass writes one PassLine, and each delivery it gives up at the keep one GaveUpLine. It
// calls GitHub only through the transport it is given, Cipher's proxy under the App's profile
// entry in production, which holds the App's token, and writes no Dispatch table.
package sweep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/redirects"
)

// Keep is how long GitHub keeps a hook's deliveries, past which a failed one is given up: a
// delivery still failing Keep after its first failed attempt the sweep saw.
const Keep = 72 * time.Hour

// The lines a sweep writes.
const (
	// GaveUpLine is the line written at ERROR once for each delivery a sweep gives up, with the
	// hook (HookLabel), the sender's id (sender_id, X-GitHub-Delivery) and the time of the
	// delivery's first failed attempt (delivered_at).
	GaveUpLine = "intake gave up"
	// PassLine is the line each pass under the lease writes once: its start, the hook, the
	// failed attempts it listed, each delivery it asked again with the next_attempt_at it was due
	// at, each redelivery refused with its status and code, each delivery left for a later pass
	// with that pass's due time, how many it gave up, whether it decided every delivery owed, and
	// the moment a rate limit holds it until.
	PassLine = "intake sweep pass"
	// RefusedLine is the line written at ERROR for each redelivery request refused, by GitHub or
	// by Cipher's proxy (its Cipher-Proxy-Code as code): the delivery keeps its record and is asked
	// again at its next_attempt_at.
	RefusedLine = "intake sweep redelivery refused"
)

// Interval is how long Run waits after a pass before the next, unless a rate limit holds it
// longer.
const Interval = 2 * time.Minute

// RedeliveryPace is the least time between two redelivery requests of one sweep: one a second,
// the sweep's share of the processor's 13 GitHub requests a second (R10).
const RedeliveryPace = time.Second

// AppBackoffKey is the App's backoff in envoy_intake_state: {"until": <RFC 3339 time>}, the
// moment before which no call made with the App's token goes to GitHub. The sweep writes it at a
// rate limit and reads it before each call; every other caller of the App's token reads it too.
const AppBackoffKey = "backoff.app"

// HookLabel is hook's label in the sweep's lines and counts: its webhook id, as X-GitHub-Hook-ID
// carries it and a stored delivery from it is labelled by, never its App id.
func HookLabel(hook hooks.Hook) string { return hook.ID }

// LeaseName is the lease (lease.Key) that keeps hook's sweep to one process, named by its kind
// and its webhook id, and LeaseTerm how long after a take or a renewal its deadline lies.
func LeaseName(hook hooks.Hook) string { return "sweep." + string(hook.Kind) + "." + hook.ID }

// LeaseTerm is the sweep's lease's term.
const LeaseTerm = time.Minute

// Plan is the sweeps the processor starts for list, one for each hook. It refuses, naming the
// entry, a list that names a kind no sweep is built for (every kind but the App's at this head),
// and a list that holds more than one App entry, naming the first entry past the one App an
// installation configures; it checks no App's name or id.
func Plan(list hooks.List) ([]hooks.Hook, error) {
	var sweeps []hooks.Hook
	for i, hook := range list {
		if hook.Kind != hooks.App {
			return nil, fmt.Errorf("intake sweep: entry %d of the hook list, %s, has no sweep: at this head only an App's webhook has one", i+1, hook)
		}
		if len(sweeps) > 0 {
			return nil, fmt.Errorf("intake sweep: entry %d of the hook list, %s, is a second App: an installation configures one App", i+1, hook)
		}
		sweeps = append(sweeps, hook)
	}
	return sweeps, nil
}

// Config is one hook's sweep in one process.
type Config struct {
	// Hook is the hook swept, an App's webhook.
	Hook hooks.Hook
	// GitHub sends each call to GitHub's API at APIBase: Cipher's proxy transport under the
	// hook's profile entry in production, which puts the App's token on the request.
	GitHub  http.RoundTripper
	APIBase string
	// Lease keeps the sweep to one process (LeaseName).
	Lease *lease.Lease
	// State is envoy_intake_state, which holds the App's backoff (AppBackoffKey), and Records
	// envoy_webhook_redelivery, which holds the sweep's records, index and cursor; each opened,
	// never made. The processor's Records is its marked handle.
	State   bus.KeyValue
	Records bus.KeyValue
	// Clock is the clock the keep, the backoffs, the pace and the waits are read on.
	Clock clock.Clock
	// Logger takes the sweep's lines.
	Logger *slog.Logger
}

// Sweeper is one hook's sweep.
type Sweeper struct {
	config Config
	client *http.Client
	logger *slog.Logger
	// mu holds one pass at a time; lastAsked is when this sweeper's last redelivery request
	// went, which the next one waits RedeliveryPace after.
	mu        sync.Mutex
	lastAsked time.Time
	recovered bool
}

// New is the sweep config describes. It refuses a hook that is no App's webhook, since no other
// sweep is built, and a config that lacks a part.
// Redirects are refused; a 3xx remains the answer to the original operation.
func New(config Config) (*Sweeper, error) {
	if config.Hook.Kind != hooks.App || config.Hook.ID == "" {
		return nil, fmt.Errorf("intake sweep: %s is no App's webhook, the one hook a sweep is built for", config.Hook)
	}
	base, err := url.Parse(config.APIBase)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("intake sweep: the API base %q is no absolute URL", config.APIBase)
	}
	if config.GitHub == nil || config.Lease == nil || !config.State.Opened() || !config.Records.Opened() {
		return nil, errors.New("intake sweep: a transport, a lease and the state and redelivery buckets are required")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Sweeper{
		config: config,
		client: redirects.Refused(&http.Client{Transport: config.GitHub}),
		logger: config.Logger.With("hook", HookLabel(config.Hook)),
	}, nil
}

// Report is what one pass of a sweep did.
type Report struct {
	// Leased is whether this process held the sweep's lease for the pass.
	Leased bool
	// Asked is how many deliveries it asked GitHub to send again, Refused how many of those
	// requests were refused, and GaveUp how many deliveries it gave up at the keep.
	Asked   int
	Refused int
	GaveUp  int
	// WaitUntil is when the sweep may call GitHub again after a rate limit or the App's backoff;
	// zero where it need not wait.
	WaitUntil time.Time
}

// Pass is one pass: it takes or renews the lease and, under it, unless the App's backoff holds
// it, lists the hook's deliveries back to its window and asks again for each failed one that is
// due. A lease another process holds makes a pass that calls GitHub not at all. A lease lost
// during the pass ends it, the call in flight with it, and its error says so.
func (s *Sweeper) Pass(ctx context.Context) (Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var report Report
	leased, err := s.config.Lease.Run(ctx, func(ctx context.Context) error {
		var err error
		report, err = s.sweep(ctx)
		return err
	})
	report.Leased = leased
	return report, err
}

// Run makes a pass, then waits Interval, or until the moment a rate limit holds the sweep to
// where that is later, and passes again, until ctx ends. It then releases the lease, so another
// process takes it at once. A pass that fails is logged and the next goes on.
func (s *Sweeper) Run(ctx context.Context) {
	defer s.release()
	for {
		report, err := s.Pass(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logger.Warn("intake sweep pass failed", "error", err.Error())
		}
		now := s.config.Clock.Now()
		next := now.Add(Interval)
		if report.WaitUntil.After(next) {
			next = report.WaitUntil
		}
		if s.config.Clock.Sleep(ctx, next.Sub(now)) != nil {
			return
		}
	}
}

// releaseWait bounds the release of the lease once Run's context has ended.
const releaseWait = 5 * time.Second

func (s *Sweeper) release() {
	ctx, cancel := context.WithTimeout(context.Background(), releaseWait)
	defer cancel()
	if err := s.config.Lease.Release(ctx); err != nil {
		s.logger.Warn("intake sweep lease not released; another process takes it at its deadline", "error", err.Error())
	}
}
