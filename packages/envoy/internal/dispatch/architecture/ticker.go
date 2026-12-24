package architecture

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// SyncInterval is the longest the server waits between two passes over the enabled architecture
// sources: each wait is more than 0.9 of it and at most it (duty.RunJittered). While a process's
// delivery intake holds its durable, it hands each push of a source's branch to its importer,
// which imports that source at once (Importer.Pushed), and the Refresh button and the `dispatch
// architecture-sync` command are the impatient paths; this pass is the repair where a push event
// never arrives (GitHub did not deliver it, or no process took it), and it keeps a model honest on
// its own, reading each source once its last successful sync is syncCover old. Where no intake
// holds it, as without NATS, no push reaches an importer, and every pass reads every enabled
// source.
const SyncInterval = 5 * time.Minute

const syncCover = time.Hour

const architectureImportLease = "architecture-import"

// Run imports the enabled architecture sources that are due about every SyncInterval,
// one source at a time, until ctx is cancelled. The first tick is jittered within one interval so
// a restart does not stampede GitHub, each later one comes at most SyncInterval after the pass
// before it ended, and a server without App credentials logs once and stops: no sync can be
// signed. Shares its jittered-ticker loop with delivery.Reconcile.Run via duty.RunJittered.
//
// Each pass runs under architectureImportLease for one period of duty.LeasePeriod(SyncInterval),
// so one process imports per period however many serve the database - the second process's tick,
// jittered to a phase of its own, finds that period imported and skips rather than spending the
// same GitHub calls again; leases is required, as it is of every leased loop (cmd/dispatch exits at
// boot if the lease pool cannot be opened).
//
// atStart runs one pass as Run starts, before its jittered ticks, for an end-to-end test that must
// see a pass inside its window (DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START, under the test hooks),
// as delivery.Reconcile.FirstPassAtStart does for the delivery reconcile. The pass takes the lease
// for the period its start falls in, as any tick's does: a bucket of duty.LeasePeriod(SyncInterval),
// aligned to the epoch. The first jittered tick comes within one SyncInterval of the start, so it
// can land in that bucket and find it served. A deployment never sets it: the jitter is what keeps
// a restart from stampeding GitHub.
func Run(ctx context.Context, importer *Importer, leases duty.Leases, atStart bool) {
	if atStart && importer.HasApp() {
		syncAllLeased(ctx, importer, leases, time.Now())
	}
	duty.RunJittered(ctx, SyncInterval, func() bool {
		if importer.HasApp() {
			return false
		}
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return true
	}, func(ctx context.Context, due time.Time) { syncAllLeased(ctx, importer, leases, due) })
}

func syncAllLeased(ctx context.Context, importer *Importer, leases duty.Leases, due time.Time) {
	duty.Exclusive(ctx, nil, leases, architectureImportLease, due, duty.LeasePeriod(SyncInterval), func(caller context.Context) {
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
