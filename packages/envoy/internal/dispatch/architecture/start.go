package architecture

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const architectureImportLease = "architecture-import"

const (
	startPassPeriod = 5 * time.Minute
	staleAfter      = 24 * time.Hour
	staleCheckEvery = time.Hour
)

// Run makes the importer's pass as the process starts, then a pass each hour, until ctx ends. A
// pass reads each enabled source no read has reached since it was saved, each one an event marked
// whose import no process finished, and each one no read has reached for a day; a read that fails
// records the failure, so the pass leaves that source to its next event or to the pass a day
// later. The hourly pass asks GitHub nothing while each source was read within the day, so a push,
// a grant or a revocation that never reached the importer, or a GitHub outage that outlasted an
// event's tries, leaves a source stale for 25 hours at most. Two processes that start within one
// period (five minutes, or the period a test names) of each other make one start pass between
// them, and processes make one hourly pass between them each hour. Every other read follows an
// event: a push of the source's branch (Pushed), a grant or a revocation of the App's access
// (Granted, Revoked), a save of the source in Settings (Saved), or a person's sync.
func Run(ctx context.Context, importer *Importer, leases duty.Leases, period time.Duration) {
	if !importer.HasApp() {
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return
	}
	syncAllLeased(ctx, importer, leases, time.Now(), cmp.Or(period, startPassPeriod))
	hours := cmp.Or[clock.Clock](importer.Clock, clock.Real())
	duty.RunLeasedOn(ctx, hours, nil, leases, architectureImportLease, staleCheckEvery, duty.TickAfterInterval, func(caller context.Context) {
		importPass(caller, importer, "hourly pass")
	})
}

func syncAllLeased(ctx context.Context, importer *Importer, leases duty.Leases, due time.Time, period time.Duration) {
	duty.Exclusive(ctx, nil, leases, architectureImportLease, due, duty.LeasePeriod(period), func(caller context.Context) {
		importPass(caller, importer, "start pass")
	})
}

func importPass(caller context.Context, importer *Importer, pass string) {
	ctx, attempt := githubreads.Begin(caller, githubreads.ArchitectureImport)
	defer githubreads.Finish(caller, attempt, importer.GitHubReads, nil)
	syncPass(ctx, importer, pass)
}

func syncAll(ctx context.Context, importer *Importer) {
	syncPass(ctx, importer, "start pass")
}

func syncPass(ctx context.Context, importer *Importer, pass string) {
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
		log.Info("dispatch architecture: "+pass+" source", "pass_at", passAt, "project", enabled.Project, "repo", enabled.Repo,
			"github_requests", count.Load())
	}
	if ctx.Err() == nil {
		log.Info("dispatch architecture: "+pass+" finished", "pass_at", passAt, "sources", len(sources))
	}
}

func (i *Importer) unreadSources(ctx context.Context) ([]EnabledSource, error) {
	rows, err := i.store.Pool.Query(ctx, `
		select project_key, repo from architecture_sources
		where enabled and (succeeded_at is null or last_sync_at is null
		                   or succeeded_at < now() - make_interval(secs => $1::double precision))
		order by project_key, id
	`, staleAfter.Seconds())
	var sources []EnabledSource
	if err == nil {
		sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EnabledSource])
	}
	if err != nil {
		return nil, fmt.Errorf("list the enabled architecture sources a pass reads: %w", err)
	}
	return sources, nil
}
