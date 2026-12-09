// Package sweep is the processor's sweep of each hook on its hook list (R12): at this head the one
// sweep of an App's webhook, that of the one App the installation configures, which lists the
// hook's deliveries, page by page, and asks GitHub again for each failed one within GitHub's 3-day
// keep. One process at a time runs a hook's sweep, under a lease of
// internal/intake/lease; its backoff lives in envoy_intake_state; it obeys Retry-After and the
// rate-limit reset; it keeps its records and its cursor in envoy_webhook_redelivery in the format
// of Dispatch's sweep, read as data with no Dispatch import; and each delivery it gives up at the
// 3-day keep writes one "intake gave up" line. It calls GitHub only through the transport it is
// given, Cipher's proxy in production, and writes no Dispatch table.
package sweep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the sweep is built.
var errNotBuilt = errors.New("intake sweep: not built")

// Keep is how long GitHub keeps a hook's deliveries, past which a failed one is given up.
const Keep = 72 * time.Hour

// GaveUpLine is the line written once for each delivery a sweep gives up, with the hook
// (HookLabel), the sender's id and the time of the delivery.
const GaveUpLine = "intake gave up"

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
	// Hook is the hook swept.
	Hook hooks.Hook
	// GitHub sends each call to GitHub's API at APIBase: Cipher's proxy transport under the
	// hook's profile entry in production.
	GitHub  http.RoundTripper
	APIBase string
	// Lease keeps the sweep to one process (sweep.<hook>).
	Lease *lease.Lease
	// State is envoy_intake_state, which holds the sweep's backoff, and Records
	// envoy_webhook_redelivery, which holds its records and its cursor; each opened, never made.
	State   nats.KeyValue
	Records nats.KeyValue
	// Clock is the clock the keep, the backoff and the waits are read on.
	Clock clock.Clock
	// Logger takes the sweep's lines and Metrics its counts.
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Sweeper is one hook's sweep.
type Sweeper struct{}

// New is the sweep config describes.
func New(config Config) (*Sweeper, error) { return nil, errNotBuilt }

// Report is what one pass of a sweep did.
type Report struct {
	// Leased is whether this process held the sweep's lease for the pass.
	Leased bool
	// Asked is how many deliveries it asked GitHub to send again, and GaveUp how many it gave up
	// at the keep.
	Asked  int
	GaveUp int
	// WaitUntil is when the sweep may call GitHub again after a rate limit or a backoff; zero
	// where it need not wait.
	WaitUntil time.Time
}

// Pass is one pass: it takes or renews the lease, and, unless its backoff or a rate limit holds
// it, lists the hook's deliveries to the end of the window and asks again for each failed one.
func (s *Sweeper) Pass(ctx context.Context) (Report, error) { return Report{}, errNotBuilt }

// Run makes a pass on the sweep's own schedule, until ctx ends.
func (s *Sweeper) Run(ctx context.Context) error { return errNotBuilt }
