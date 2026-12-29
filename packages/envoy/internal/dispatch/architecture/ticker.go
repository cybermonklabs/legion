package architecture

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
)

const SyncInterval = 5 * time.Minute

const syncCover = time.Hour

const architectureImportLease = "architecture-import"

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
