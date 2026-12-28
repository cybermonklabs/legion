package architecture

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const architectureImportLease = "architecture-import"

const startPassPeriod = 5 * time.Minute

// Run makes the importer's one pass as the process starts and returns. The pass reads each
// enabled source no read has reached since it was saved, and each one a push marked whose import
// no process finished; a read that fails records the failure, so the pass leaves that source to
// its next event. Two processes that start within one period (five minutes, or the period a test
// names) of each other make one pass between them. Every other read follows an event: a push of
// the source's branch (Pushed), a grant of the App's access after a read the App was refused
// (Granted), a save of the source in Settings (Saved), or a person's sync.
func Run(ctx context.Context, importer *Importer, leases duty.Leases, period time.Duration) {
	if !importer.HasApp() {
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return
	}
	syncAllLeased(ctx, importer, leases, time.Now(), cmp.Or(period, startPassPeriod))
}

func syncAllLeased(ctx context.Context, importer *Importer, leases duty.Leases, due time.Time, period time.Duration) {
	duty.Exclusive(ctx, nil, leases, architectureImportLease, due, duty.LeasePeriod(period), func(caller context.Context) {
		ctx, attempt := githubreads.Begin(caller, githubreads.ArchitectureImport)
		defer githubreads.Finish(caller, attempt, importer.GitHubReads, nil)
		syncAll(ctx, importer)
	})
}

func syncAll(ctx context.Context, importer *Importer) {
	log := importer.PassLog
	if log == nil {
		log = slog.Default()
	}
	passAt := time.Now().UTC()
	sources, err := importer.unreadSources(ctx)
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
		sourceCtx, count := accesslog.CountGitHubCalls(ctx)
		source, err := importer.Sync(sourceCtx, enabled.Project, enabled.Repo)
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
		log.Info("dispatch architecture: start pass source", "pass_at", passAt, "project", enabled.Project, "repo", enabled.Repo,
			"github_requests", count.Load())
	}
	if ctx.Err() == nil {
		log.Info("dispatch architecture: start pass finished", "pass_at", passAt, "sources", len(sources))
	}
}

func (i *Importer) unreadSources(ctx context.Context) ([]EnabledSource, error) {
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo from architecture_sources
		where enabled and succeeded_at is null
		order by project_key, id
	`)
	var sources []EnabledSource
	if err == nil {
		sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EnabledSource])
	}
	if err != nil {
		return nil, fmt.Errorf("list the enabled architecture sources no read reached: %w", err)
	}
	return sources, nil
}
