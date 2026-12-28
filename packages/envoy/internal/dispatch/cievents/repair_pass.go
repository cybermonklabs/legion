package cievents

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CIRepairScanPerPass bounds the receipts one loss pass takes from the database.
const CIRepairScanPerPass = 128

// The scan path a pass ran (the pass log's scan_path): prefix where the repair reads the
// dedicated copy stream, legacy where it reads the notification stream.
const (
	scanPathPrefix = "prefix"
	scanPathLegacy = "legacy"
)

// The scope of a stop (the stop log's scope): one installation's reads for the rest of the
// pass, or the pass.
const (
	stopScopeInstallation = "installation"
	stopScopePass         = "pass"
)

// What a stop left of its receipt's claim (claimAtStop): none taken, released, or standing until
// its lease ends.
const (
	claimNone     = "none"
	claimReleased = "released"
	claimLease    = "lease"
)

// lossPass is one repair pass's state across its interior and prefix scans: its register of
// refusals, the owners whose receipts it reads no more since their installation stopped, its own
// stop, and the receipts it charged to its scan bound.
type lossPass struct {
	stops    *githubreads.Stops
	without  []string
	stop     *githubreads.Refusal
	scanned  int
	scanPath string
	log      *slog.Logger
	metrics  *repairMetrics
}

// receiptStop is the refusal that stopped the reads at page[index]: an installation's or the
// pass's, with what it left of the receipt's claim.
type receiptStop struct {
	index   int
	refusal githubreads.Refusal
	claim   string
}

// stopOf is the stop the refusals of one receipt's read make, if any: the first that stops the
// pass, or else the first, which stops an installation.
func (p *lossPass) stopOf(refusals []githubreads.Refusal) (githubreads.Refusal, bool) {
	if i := slices.IndexFunc(refusals, func(r githubreads.Refusal) bool { return !r.Installation() }); i >= 0 {
		return refusals[i], true
	}
	if len(refusals) > 0 {
		return refusals[0], true
	}
	return githubreads.Refusal{}, false
}

// stopAt records stop, whose receipt d's position the cursor keeps at pinnedAt (the raw sequence
// of the last receipt the cursor passed), and logs it. An installation's stop adds the owners
// whose receipts used its key, and d's own, to the owners the pass reads no more.
func (p *lossPass) stopAt(stop receiptStop, d receiptDebt, pinnedAt int64) {
	r := stop.refusal
	scope := stopScopePass
	if r.Installation() {
		scope = stopScopeInstallation
		owners := append(p.stops.OwnersOf(r.Key), repositoryOwner(d.object.Repo))
		for _, owner := range owners {
			owner = strings.ToLower(owner)
			if owner != "" && !slices.Contains(p.without, owner) {
				p.without = append(p.without, owner)
			}
		}
	} else if p.stop == nil {
		p.stop = &r
	}
	owner := r.Owner
	if owner == "" {
		owner = repositoryOwner(d.object.Repo)
	}
	p.log.Info("dispatch ci loss recovery: stopped", "scope", scope, "installation", keyLabel(r.Key), "owner", owner,
		"reason", r.Reason, "wait_s", r.Wait.Seconds(), "repo", d.object.Repo, "raw_seq", d.rawSeq,
		"pinned_at", pinnedAt, "claim", stop.claim)
	p.metrics.stop(scope, r.Reason)
}

// claimAtStop is what the read of d, which a refusal stopped, left of d's claim: none where it
// claimed nothing, released where the read released its claim, and lease where the claim stands
// until its lease ends (CIRepairClaimLease). It changes nothing: a release of the claim on a
// refusal of the receipt's first object read belongs here, in the one function each stop calls.
func (s *RepairStep) claimAtStop(_ context.Context, _ receiptDebt, read receiptRead, _ githubreads.Refusal) string {
	switch {
	case !read.claimed:
		return claimNone
	case read.released:
		return claimReleased
	}
	return claimLease
}

// repositoryOwner is the account of repo, owner/name.
func repositoryOwner(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// keyLabel is key as the logs and metrics name it: an installation's id, app for the App's key,
// and pass for a refusal that names no credential.
func keyLabel(key int64) string {
	switch {
	case key == githubreads.AppKey:
		return "app"
	case key < 0:
		return "pass"
	}
	return strconv.FormatInt(key, 10)
}

// logPass logs the pass's line and each key's budget line, and counts the pass in its metrics.
func (s *RepairStep) logPass(ctx context.Context, p *lossPass, began time.Time, fence *githubapp.RepairFence) {
	took := time.Since(began)
	var stats githubapp.RepairPassStats
	if s.Meter != nil {
		stats = s.Meter.EndPass()
	}
	requests := githubreads.Spent(ctx)
	if s.Meter != nil {
		requests = 0
		for _, k := range stats.Keys {
			requests += k.Calls
		}
	}
	passStop := ""
	switch {
	case fence != nil && fence.Closed != "":
		passStop = githubreads.ReasonClosed
	case p.stop != nil:
		passStop = p.stop.Reason
	}
	ownersMax := p.stops.OwnersPerInstallationMax()
	pOwner := "held"
	if ownersMax > 1 {
		pOwner = "violated"
	}
	u1 := "ok"
	if stats.ClockCharged {
		u1 = "charged"
	}
	openSince, fenceState := "", ""
	if fence != nil {
		fenceState = fence.Closed
		if !fence.OpenSince.IsZero() {
			openSince = fence.OpenSince.UTC().Format(time.RFC3339)
		}
	}
	mean, p95 := requestTimes(stats.RequestTimes)
	app := stats.Keys[githubreads.AppKey]
	p.log.Info("dispatch ci loss recovery: pass", "duration_s", took.Seconds(), "requests", requests,
		"mean_request_ms", mean, "p95_request_ms", p95, "scanned", p.scanned, "pass_stop", passStop, "fence", fenceState,
		"open_since", openSince, "scan_path", p.scanPath, "app_calls_pass", app.Calls, "app_calls_rolling", app.Rolling,
		"app_mints_pass", app.Mints, "u1", u1, "clock_offset_ms_max", stats.ClockOffsetMax.Milliseconds(),
		"p_mint", "inferred", "p_owner", pOwner, "owners_per_installation_max", ownersMax)
	refusals := map[int64]map[string]int{}
	for _, r := range p.stops.Refusals() {
		if refusals[r.Key] == nil {
			refusals[r.Key] = map[string]int{}
		}
		refusals[r.Key][r.Reason]++
		p.metrics.refusal(r.Key, r.Reason)
	}
	failed := p.stops.HoldRecordFailed()
	keys := make([]int64, 0, len(stats.Keys)+len(refusals)+len(failed))
	for key := range stats.Keys {
		keys = append(keys, key)
	}
	for key := range refusals {
		keys = append(keys, key)
	}
	for key := range failed {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	release, host := "", ""
	if s.Meter != nil {
		release, host = s.Meter.Build(), s.Meter.Holder()
	}
	for _, key := range slices.Compact(keys) {
		k := stats.Keys[key]
		setAt := ""
		if !k.AllowanceSetAt.IsZero() {
			setAt = k.AllowanceSetAt.UTC().Format(time.RFC3339)
		}
		p.log.Info("dispatch ci loss recovery: budget", "installation", keyLabel(key), "allowance", k.Allowance,
			"set_at", setAt, "calls_pass", k.Calls, "calls_rolling", k.Rolling, "refusals", refusals[key],
			"held_read_failed", refusals[key][githubreads.ReasonHeldReadFailed], "hold_record_failed", failed[key],
			"ambiguous_commits", k.AmbiguousCommits, "lock_wait_ms_max", k.LockWaitMax.Milliseconds(),
			"write_wait_ms_max", k.WriteWaitMax.Milliseconds(), "reused_connections", k.ReusedConnections,
			"redirect_hops", k.RedirectHops, "release", release, "host", host)
		p.metrics.calls(key, k.Calls)
	}
	p.metrics.pass(took)
}

// requestTimes is the mean and the 95th percentile, in milliseconds, of times.
func requestTimes(times []time.Duration) (mean, p95 float64) {
	if len(times) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	var sum time.Duration
	for _, t := range sorted {
		sum += t
	}
	at := (len(sorted)*95+99)/100 - 1
	return float64(sum.Microseconds()) / float64(len(sorted)) / 1000, float64(sorted[at].Microseconds()) / 1000
}

// repairMetrics is the repair's counts of one registry: requests admitted and refused by key,
// stops by scope and reason, and each pass's duration.
type repairMetrics struct {
	callsTotal    *metrics.Counter
	refusalsTotal *metrics.Counter
	stopsTotal    *metrics.Counter
	passSeconds   *metrics.Histogram
}

var repairMetricsOf sync.Map

func repairMetricsFor(registry *metrics.Registry) *repairMetrics {
	if registry == nil {
		return nil
	}
	m, _ := repairMetricsOf.LoadOrStore(registry, sync.OnceValue(func() *repairMetrics {
		return &repairMetrics{
			callsTotal: registry.NewCounter("envoy_dispatch_ci_repair_calls_total",
				"GitHub requests of the CI repair the meter admitted, by installation (app for the App's key)."),
			refusalsTotal: registry.NewCounter("envoy_dispatch_ci_repair_refusals_total",
				"GitHub requests of the CI repair refused, by installation and reason."),
			stopsTotal: registry.NewCounter("envoy_dispatch_ci_repair_stops_total",
				"Stops of a CI repair pass's reads, by scope (installation or pass) and reason."),
			passSeconds: registry.NewHistogram("envoy_dispatch_ci_repair_pass_seconds",
				"Duration of each CI repair loss pass.", []float64{0.5, 1, 5, 10, 30, 60, 120, 300}),
		}
	}))
	return m.(func() *repairMetrics)()
}

func (m *repairMetrics) calls(key int64, n int) {
	if m != nil && n > 0 {
		m.callsTotal.Add(int64(n), [2]string{"installation", keyLabel(key)})
	}
}

func (m *repairMetrics) refusal(key int64, reason string) {
	if m != nil {
		m.refusalsTotal.Inc([2]string{"installation", keyLabel(key)}, [2]string{"reason", reason})
	}
}

func (m *repairMetrics) stop(scope, reason string) {
	if m != nil {
		m.stopsTotal.Inc([2]string{"scope", scope}, [2]string{"reason", reason})
	}
}

func (m *repairMetrics) pass(took time.Duration) {
	if m != nil {
		m.passSeconds.Observe(took.Seconds())
	}
}
