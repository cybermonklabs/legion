package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"strings"
)

const searchTermStatsLease = "search-term-stats"

const searchTermQueueSweep = `delete from search_term_queue q where ` + SearchTermQueueProjectSQL + ` is null`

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
		result, err := RefreshSearchTermStats(ctx, pool, project)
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
		if result.Mode == SearchTermModeFull || result.Changes > 0 {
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

const SearchTermStatsInterval = 10 * time.Minute

var searchTermItemsSQL = `
select i.search from issues i where i.project_key = {project}
union all
select d.search from document_search d
  join artifacts a on a.id = d.artifact_id
 where a.kind = 'doc' and a.project_key = {project}
union all
select c.search from comments c
  left join issues i on i.key = c.issue_key
  left join artifacts a on a.id = c.artifact_id
 where coalesce(i.project_key, a.project_key) = {project}
union all
select k.search from ` + askrows.Unchecked(askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Search) + ` k
  left join issues i on i.key = k.issue_key
  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
 where coalesce(i.project_key, a.project_key) = {project}
union all
select m.search from messages m join issues i on i.key = m.issue_key where i.project_key = {project}`

var searchTermItemsTSStat = strings.ReplaceAll(searchTermItemsSQL, "{project}", "%1$L")

const (
	searchTermTotalsClaim = `insert into search_term_totals (project_key, items, refreshed_at) values ($1, 0, now())
on conflict (project_key) do nothing`
	searchTermTotalsMode = `select items, snapshot is not null and refreshed_at is not distinct from snapshot_at
from search_term_totals where project_key = $1 for update`
	searchTermStatsClear = `delete from search_term_stats where project_key = $1`
)

const SearchTermQueueProjectSQL = `coalesce(
           (select i.project_key from issues i where i.key = q.issue_key),
           (select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc')))`

const searchTermQueueItemKeySQL = `coalesce(item_id::text, issue_key, artifact_id::text)`

var searchTermQueuedItemSQL = `
    select i.search, true as present from issues i
     where it.kind = 'issue' and i.key = it.issue_key and i.project_key = $1
    union all
    select d.search, true from document_search d
      join artifacts a on a.id = d.artifact_id
     where it.kind = 'document' and d.artifact_id = it.artifact_id and a.kind = 'doc' and a.project_key = $1
    union all
    select c.search, true from comments c
      left join issues i on i.key = c.issue_key
      left join artifacts a on a.id = c.artifact_id
     where it.kind = 'comment' and c.id = it.item_id and coalesce(i.project_key, a.project_key) = $1
    union all
    select k.search, true from ` + askrows.Unchecked(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Search) + ` k
      left join issues i on i.key = k.issue_key
      left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
     where it.kind = 'ask' and k.id = it.item_id and coalesce(i.project_key, a.project_key) = $1
    union all
    select m.search, true from messages m
      join issues i on i.key = m.issue_key
     where it.kind = 'message' and m.id = it.item_id and i.project_key = $1`

var searchTermStatsStep = `
with snapshot as materialized (
  select pg_current_snapshot() as taken, statement_timestamp() as at
),
queued as (
  select q.id, q.kind, q.issue_key, q.artifact_id, q.item_id, q.old_search
    from search_term_queue q, snapshot sn
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + SearchTermQueueProjectSQL + ` = $1
),
drained as (
  delete from search_term_queue d where d.id in (select id from queued)
),
changed as (
  select distinct on (kind, ` + searchTermQueueItemKeySQL + `)
         kind, issue_key, artifact_id, item_id, old_search
    from queued
   order by kind, ` + searchTermQueueItemKeySQL + `, id
),
held as (
  select it.old_search, v.search as now_search, v.present
    from changed it
    left join lateral (` + searchTermQueuedItemSQL + `
    ) v on true
),
held_before as (
  select u.lexeme, count(*) as n from held h cross join lateral unnest(h.old_search) u group by u.lexeme
),
held_now as (
  select u.lexeme, count(*) as n from held h cross join lateral unnest(h.now_search) u group by u.lexeme
),
counted as (
  select coalesce(b.lexeme, n.lexeme) as lexeme,
         coalesce(s.ndoc, 0) + coalesce(n.n, 0) - coalesce(b.n, 0) as ndoc
    from held_before b
    full join held_now n on n.lexeme = b.lexeme
    left join search_term_stats s on s.project_key = $1 and s.lexeme = coalesce(b.lexeme, n.lexeme)
   where coalesce(n.n, 0) <> coalesce(b.n, 0)
),
dropped as (
  delete from search_term_stats s
   where s.project_key = $1 and s.lexeme in (select lexeme from counted where ndoc <= 0)
),
written as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, lexeme, ndoc from counted where ndoc > 0
  on conflict (project_key, lexeme) do update set ndoc = excluded.ndoc
)
update search_term_totals t
   set items = t.items + (select count(*) filter (where h.present)
                               - count(*) filter (where h.old_search is not null) from held h),
       refreshed_at = sn.at,
       snapshot = sn.taken,
       snapshot_at = sn.at
  from snapshot sn
 where t.project_key = $1 and exists (select 1 from queued)
returning t.items, (select count(*) from changed)`

var searchTermStatsRebuild = `
with snapshot as materialized (
  select pg_current_snapshot() as taken, statement_timestamp() as at
),
stats as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, word, ndoc from ts_stat(format($2::text, $1::text))
),
drained as (
  delete from search_term_queue q using snapshot sn
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + SearchTermQueueProjectSQL + ` = $1
)
update search_term_totals t
   set items = (select count(*) from (` + strings.ReplaceAll(searchTermItemsSQL, "{project}", "$1::text") + `
       ) items),
       refreshed_at = sn.at,
       snapshot = sn.taken,
       snapshot_at = sn.at
  from snapshot sn
 where t.project_key = $1
returning t.items`

type searchTermRefresh struct {
	Items   int
	Mode    string
	Changes int
}

const (
	searchTermModeStep = "step"
	SearchTermModeFull = "full"
)

func RefreshSearchTermStats(ctx context.Context, pool *store.Pool, project string) (searchTermRefresh, error) {
	tx, err := beginSearchTermRefresh(ctx, pool)
	if err != nil {
		return searchTermRefresh{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchTermTotalsClaim, project); err != nil {
		return searchTermRefresh{}, err
	}
	var items int
	var step bool
	if err := tx.QueryRow(ctx, searchTermTotalsMode, project).Scan(&items, &step); err != nil {
		return searchTermRefresh{}, err
	}
	if step {
		var changes int
		err := tx.QueryRow(ctx, searchTermStatsStep, project).Scan(&items, &changes)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return searchTermRefresh{}, err
		}
		return searchTermRefresh{Items: items, Mode: searchTermModeStep, Changes: changes}, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, searchTermStatsClear, project); err != nil {
		return searchTermRefresh{}, err
	}
	if err := tx.QueryRow(ctx, searchTermStatsRebuild, project, searchTermItemsTSStat).Scan(&items); err != nil {
		return searchTermRefresh{}, err
	}
	return searchTermRefresh{Items: items, Mode: SearchTermModeFull, Changes: items}, tx.Commit(ctx)
}

const searchTermRefreshStatementTimeout = 140 * time.Second

func beginSearchTermRefresh(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return searchkit.BeginBounded(ctx, pool, searchTermRefreshStatementTimeout)
}
