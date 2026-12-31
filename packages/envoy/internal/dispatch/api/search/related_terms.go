package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const searchTermStatsLease = "search-term-stats"

const searchTermQueueSweep = `delete from search_term_queue q where ` + core.SearchTermQueueProjectSQL + ` is null`

const searchTermStatsInputsGone = `
select coalesce(string_agg(input.rel || '.' || input.col, ', ' order by input.rel), '')
  from (values ('issues', 'search'), ('document_search', 'search'), ('comments', 'search'),
               ('asks', 'search'), ('messages', 'search'), ('search_term_queue', 'old_search'),
               ('search_term_stats', 'ndoc'), ('search_term_totals', 'snapshot')) as input(rel, col)
 where not exists (select 1 from pg_attribute a
                    where a.attrelid = to_regclass(input.rel) and a.attname = input.col and not a.attisdropped)`

type searchTermStatsSkip struct {
	logged bool
}

func (skip *searchTermStatsSkip) gone(ctx context.Context, pool *store.Pool) (string, error) {
	var gone string
	if err := pool.QueryRow(ctx, searchTermStatsInputsGone).Scan(&gone); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: read whether the inputs of the search term statistics are there", "error", err)
		}
		return "", fmt.Errorf("read the search term statistics refresh inputs: %w", err)
	}
	if gone == "" {
		return "", nil
	}
	if !skip.logged {
		skip.logged = true
		slog.Info("dispatch: the search term statistics refresh reads and writes nothing, since an input it reads is gone",
			"gone", gone)
	}
	return gone, nil
}

type SearchTermStatsRefreshOutcome struct {
	MissingInputs string
}

func RefreshEverySearchTermStats(ctx context.Context, pool *store.Pool) (SearchTermStatsRefreshOutcome, error) {
	return refreshEverySearchTermStats(ctx, pool, &searchTermStatsSkip{})
}

func refreshEverySearchTermStats(ctx context.Context, pool *store.Pool, skip *searchTermStatsSkip) (SearchTermStatsRefreshOutcome, error) {
	gone, err := skip.gone(ctx, pool)
	if err != nil {
		return SearchTermStatsRefreshOutcome{}, err
	}
	if gone != "" {
		return SearchTermStatsRefreshOutcome{MissingInputs: gone}, nil
	}
	started := time.Now()
	projects, err := SearchTermStatsProjects(ctx, pool)
	if err != nil {
		slog.Warn("dispatch: list the projects whose search term statistics to refresh", "error", err)
		return SearchTermStatsRefreshOutcome{}, fmt.Errorf("list the projects whose search term statistics to refresh: %w", err)
	}
	refreshed, items, changes := 0, 0, 0
	var failures []error
	for _, project := range projects {
		result, err := core.RefreshSearchTermStats(ctx, pool, project)
		if err != nil {
			failures = append(failures, fmt.Errorf("refresh project %s's search term statistics: %w", project, err))
			if ctx.Err() != nil {
				return SearchTermStatsRefreshOutcome{}, errors.Join(failures...)
			}
			slog.Warn("dispatch: refresh a project's search term statistics", "project", project, "error", err)
			continue
		}
		refreshed++
		items += result.Items
		changes += result.Changes
		if result.Mode == core.SearchTermModeFull || result.Changes > 0 {
			slog.Info("dispatch: search term statistics refreshed for a project",
				"project", project, "mode", result.Mode, "changes", result.Changes)
		}
	}
	swept, err := sweepSearchTermQueue(ctx, pool)
	if err != nil {
		failures = append(failures, err)
	}
	slog.Info("dispatch: search term statistics refreshed",
		"projects", refreshed, "failed", len(projects)-refreshed, "items", items, "changes", changes,
		"swept", swept, "duration", time.Since(started).Round(time.Millisecond))
	return SearchTermStatsRefreshOutcome{}, errors.Join(failures...)
}

func SearchTermStatsProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func sweepSearchTermQueue(ctx context.Context, pool *store.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, searchTermQueueSweep)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: drop the queued search term changes that name no project", "error", err)
		}
		return 0, fmt.Errorf("drop the queued search term changes that name no project: %w", err)
	}
	return tag.RowsAffected(), nil
}

func RunSearchTermStatsRefresh(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	skip := &searchTermStatsSkip{}
	duty.RunLeased(ctx, leases, searchTermStatsLease, interval, duty.TickAtStart, func(ctx context.Context) {
		_, _ = refreshEverySearchTermStats(ctx, pool, skip)
	})
}
