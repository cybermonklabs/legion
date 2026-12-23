package architecture

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// SyncInterval is the default longest wait between two passes over the enabled architecture
// sources: each wait is more than 0.9 of it and at most it (duty.RunJittered). Run uses it with a
// zero interval. A nonzero interval, which only a test sets (the server's
// DISPATCH_TEST_LEASE_INTERVAL), replaces the initial jitter window, the waits between passes and
// the interval from which duty.LeasePeriod is computed. While a process's delivery intake holds
// its durable, it hands each push of a source's branch to its importer, which imports that source
// at once (Importer.Pushed), and the Refresh button and the `dispatch architecture-sync` command
// are the impatient paths; this pass is the repair where a push event never arrives (GitHub did
// not deliver it, or no process took it), and it keeps a model honest on its own, reading each
// source once its last successful sync is syncCover old. Where no intake holds it, as without
// NATS, no push reaches an importer, and every pass reads every enabled source.
const SyncInterval = 5 * time.Minute

// syncCover is how long a successful sync covers its source, whatever started it, while a
// process's delivery intake holds its durable (Importer.PushIntakeHold): the pass skips a source
// whose latest sync succeeded less than syncCover ago. A push of the branch
// that never reached the importer is repaired by the first pass once syncCover has passed, or
// sooner by Dispatch's webhook redelivery sweep where GitHub's delivery of it failed; an
// importer's read of the sources that fails hands the push back to the intake (delivery's
// errPushNotHandedOver), and a push that reached an importer and that no import covered marks its
// source for the next pass (Importer.readAtNextPass). The intake takes its hold before it reaches
// NATS and keeps it while the database answers (delivery.PushIntakeHold), so syncCover also bounds
// the lag while that NATS is out of reach.
const syncCover = time.Hour

// architectureImportLease names the lease one import pass runs under. Every pass reads each source
// due an import from GitHub against one installation's rate limit, so N processes importing is N
// times those calls for one result.
const architectureImportLease = "architecture-import"

// Run imports the enabled architecture sources that are due about every interval
// (SyncInterval when zero), one source at a time, until ctx is cancelled. The first tick is
// jittered within one interval so a restart does not stampede GitHub. Later ticks come at most one
// interval after the previous pass ended. A server without App credentials logs once and stops: no
// sync can be signed. The loop shares duty.RunJittered with delivery.Reconcile.Run.
//
// Each pass runs under architectureImportLease for one period of duty.LeasePeriod(interval),
// so one process imports per period however many serve the database - the second process's tick,
// jittered to a phase of its own, finds that period imported and skips rather than spending the
// same GitHub calls again; leases is required, as it is of every leased loop (cmd/dispatch exits at
// boot if the lease pool cannot be opened).
//
// atStart runs one pass as Run starts, before its jittered ticks, for an end-to-end test that must
// see a pass inside its window (DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START, under the test hooks),
// as delivery.Reconcile.FirstPassAtStart does for the delivery reconcile. The pass takes the lease
// for the period its start falls in, as any tick's does: a bucket of duty.LeasePeriod(interval),
// aligned to the epoch. The first jittered tick comes within one interval of the start, so it
// can land in that bucket and find it served. A deployment never sets it: the jitter is what keeps
// a restart from stampeding GitHub.
func Run(ctx context.Context, importer *Importer, leases duty.Leases, atStart bool, interval time.Duration) {
	interval = cmp.Or(interval, SyncInterval)
	if atStart && importer.HasApp() {
		syncAllLeased(ctx, importer, leases, time.Now(), interval)
	}
	duty.RunJittered(ctx, interval, func() bool {
		if importer.HasApp() {
			return false
		}
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return true
	}, func(ctx context.Context, due time.Time) { syncAllLeased(ctx, importer, leases, due, interval) })
}

// syncAllLeased runs one import pass under the lease, for the tick due at due. Its period is
// duty.LeasePeriod(interval), shorter than any wait the loop leaves between two ticks, so a
// lone process's tick is never refused as a period its own last pass served.
//
// The pass the lease runs is one attempt at reading GitHub (githubreads), recorded through
// importer.GitHubReads when it ends: the GitHub client notes on it each request and each failure
// no caller takes as data, and each sync notes the reads of GitHub it gave up (syncOnce). It opens
// here and not in the sync, which the Settings Refresh route, `dispatch architecture-sync` and the
// import a push starts (Importer.Pushed's worker, through syncAfter) also run. It is recorded on
// the context the lease handed the pass, so a pass this process's shutdown cut short records
// nothing. Begin also names the read as the caller kind its calls to GitHub are counted under, for
// the rate reading.
func syncAllLeased(ctx context.Context, importer *Importer, leases duty.Leases, due time.Time, interval time.Duration) {
	duty.Exclusive(ctx, nil, leases, architectureImportLease, due, duty.LeasePeriod(interval), func(caller context.Context) {
		ctx, attempt := githubreads.Begin(caller, githubreads.ArchitectureImport)
		defer githubreads.Finish(caller, attempt, importer.GitHubReads, nil)
		syncAll(ctx, importer)
	})
}

func syncAll(ctx context.Context, importer *Importer) {
	log := importer.ScheduledLog
	if log == nil {
		log = slog.Default()
	}
	passAt := time.Now().UTC()
	sources, err := importer.scheduledSources(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Error("dispatch architecture: list sources", "pass_at", passAt, "error", err)
		}
		return
	}
	for _, enabled := range sources {
		if ctx.Err() != nil {
			return
		}
		var requests int64
		if enabled.due {
			sourceCtx, count := accesslog.CountGitHubCalls(ctx)
			source, err := importer.Sync(sourceCtx, enabled.Project, enabled.Repo)
			requests = count.Load()
			switch {
			case err == nil:
				commit := ""
				if source.LastCommit != nil {
					commit = *source.LastCommit
				}
				slog.Debug("dispatch architecture: synced", "project", enabled.Project, "repo", enabled.Repo, "commit", commit)
			case errors.Is(err, context.Canceled):
				return
			default:
				slog.Warn("dispatch architecture: sync failed", "project", enabled.Project, "repo", enabled.Repo, "error", err)
			}
		}
		log.Info("dispatch architecture: scheduled source", "pass_at", passAt, "project", enabled.Project, "repo", enabled.Repo,
			"due", enabled.due, "github_requests", requests)
	}
	if ctx.Err() == nil {
		log.Info("dispatch architecture: scheduled pass finished", "pass_at", passAt, "sources", len(sources))
	}
}
