package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// SearchWordCountsFillBatch is the most rows one batch of the walk reads. The walk sizes its
// batches by the time each holds the search items lock, as the BM25 counts fill does
// (NextTimedBatch), against SearchWordCountsFillBatchTarget: a batch that starts the table or a
// kind reads one row (fillSearchWordCountsBatch).
//
// Each batch pays its fixed costs - its transaction, the lock, five statements and their round
// trips - once for up to this many rows, and a row costs the walk little: it reads the row's stored
// vector and adds its words to the counts in the database. It is a bound and not a measured optimum.
const SearchWordCountsFillBatch = 1000

// SearchWordCountsFillBatchTarget is how long one batch of the walk may hold the search items lock
// before the next batch reads fewer rows, for the reason BM25CountsFillBatchTarget is that fill's.
// A batch's size is set from the batch before it, so a batch runs past the target by as much as
// its rows cost more than the last batch's. The target leaves that overrun its room below 250 ms,
// the bound a hold of the lock has at p95, at the cost of more batches, each paying the fixed
// costs above.
const SearchWordCountsFillBatchTarget = 150 * time.Millisecond

const searchWordCountsWalkProgressEvery = 30 * time.Second

const (
	searchWordCountsWalkBeganLine    = "dispatch: the search word counts walk began"
	searchWordCountsWalkRelistedLine = "dispatch: the search word counts walk recounts a project that a pass over the word changes listed again for a count it found wrong"
	searchWordCountsWalkCountingLine = "dispatch: the search word counts walk is counting"
	searchWordCountsWalkFinishedLine = "dispatch: the search word counts walk finished"
)

const searchWordCountsOwedQuery = `
	select coalesce(bool_or(listed), false), coalesce(sum(relists), 0) from search_word_projects`

const searchWordCountsListedProjectsQuery = `
	select project_key, relists, coalesce(relisted_word, '') from search_word_projects where listed order by project_key`

// SearchWordCountsOwed answers, from one statement, whether a project is on the list the walk has
// not filled yet, so a walk is owed, and how many times in all a pass listed a project again
// for a count it found wrong (search_word_projects.relists, which a recount by hand leaves as it
// is): 0 where none has found a count wrong since the migration. It takes no lock.
func (s *Store) SearchWordCountsOwed(ctx context.Context) (listed bool, relists int64, err error) {
	if err := s.Pool.QueryRow(ctx, searchWordCountsOwedQuery).Scan(&listed, &relists); err != nil {
		return false, 0, fmt.Errorf("read whether a project's search word counts are owed: %w", err)
	}
	return listed, relists, nil
}

// FillSearchWordCounts walks search_items to its end, counting each listed project's rows past its
// cursor, and answers how many rows holding a word it counted. Each batch is one short
// transaction under the search items lock (fillSearchWordCountsBatch), sized by the time the batch
// before it held the lock (NextTimedBatch, up to SearchWordCountsFillBatch), since a
// worker batch waits behind the walk's batch that holds it. A walk stopped mid-way leaves each
// cursor at its last committed batch, and the next walk resumes from the smallest of them, at one
// row again.
//
// One walk serves every listed project, the ones a recount lists while it runs too: each batch
// starts after the smallest listed cursor, which a project listed mid-walk sets back to the start of
// the table. A walk with no project listed runs one read and writes nothing.
//
// What it logs: one line that it began, with the projects listed; one for each project that a
// pass listed again for a count it found wrong, with how many times (relists) and the count it
// found wrong the last time (relisted_word, "" for the item count), as the walk begins or, for a
// relist while it runs, after the next batch; one every searchWordCountsWalkProgressEvery while it
// runs with the rows and batches so far and the size of the next batch; and one that it finished,
// with the rows, the batches, how long it took and, as relisted, each project it took off the list
// that a pass ever listed again, with the same two, since a warning in the server's log is no
// count a reader of the deployment can rely on.
//
// warned holds, by project, the relists the caller's walks have warned of, and the walk adds its
// own: a project is warned of again only once its relists have grown, so a recount by hand, which
// leaves them as they are, warns of nothing. It must not be nil. A caller that starts with an empty
// map, as a server does, can repeat a warning an earlier one gave.
func (s *Store) FillSearchWordCounts(ctx context.Context, warned map[string]int) (int64, error) {
	listed, err := readSearchWordProjects(ctx, s.Pool, searchWordCountsListedProjectsQuery)
	if err != nil {
		return 0, fmt.Errorf("read the projects the search word counts walk owes: %w", err)
	}
	if len(listed) == 0 {
		return 0, nil
	}
	size := 1
	started := time.Now()
	slog.Info(searchWordCountsWalkBeganLine, "listed", len(listed), "batch", size)
	warnOfRelists(listed, warned)
	var counted, batches int64
	said := started
	for {
		batch, err := s.fillSearchWordCountsBatch(ctx, size)
		if err != nil {
			return counted, err
		}
		counted += batch.counted
		batches++
		if batch.finished {
			warnOfRelists(batch.relisted, warned)
			slog.Info(searchWordCountsWalkFinishedLine, "rows", counted, "batches", batches, "duration", time.Since(started),
				"relisted", describeRelists(batch.relisted))
			return counted, nil
		}
		if batch.fromStart {
			listed, err := readSearchWordProjects(ctx, s.Pool, searchWordCountsListedProjectsQuery)
			if err != nil {
				return counted, fmt.Errorf("read the projects listed while the search word counts walk runs: %w", err)
			}
			warnOfRelists(listed, warned)
		}
		size = NextTimedBatch(batch.size, SearchWordCountsFillBatch, batch.held, SearchWordCountsFillBatchTarget, false)
		if now := time.Now(); now.Sub(said) >= searchWordCountsWalkProgressEvery {
			said = now
			slog.Info(searchWordCountsWalkCountingLine, "rows", counted, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
	}
}

func warnOfRelists(projects []searchWordProject, warned map[string]int) {
	for _, project := range projects {
		if project.relists <= warned[project.key] {
			continue
		}
		warned[project.key] = project.relists
		slog.Warn(searchWordCountsWalkRelistedLine, "project", project.key, "relists", project.relists,
			"relisted_word", project.relistedWord)
	}
}

const (
	searchWordCountsStartQuery = `
	select p.cursor_kind, p.cursor_id,
	       coalesce((select kind from search_items where (kind, id) > (p.cursor_kind, p.cursor_id) order by kind, id limit 1), '')
	  from (select cursor_kind, cursor_id
	          from search_word_projects
	         where listed
	         order by cursor_kind, cursor_id
	         limit 1) p`
	searchWordCountsEndQuery = `
	select b.id
	  from (select id
	          from search_items
	         where kind = $1
	           and id > $2
	         order by id
	         limit $3) b
	 order by b.id desc
	 limit 1`
	searchWordCountsCountQuery = `
	select count(*) filter (where pg_catalog.length(s.search) > 0),
	       public.search_word_counts_add(pg_catalog.array_agg(s.project_key), pg_catalog.array_agg(s.search),
	                                     pg_catalog.array_agg(1))
	  from search_items s
	  join search_word_projects p on p.project_key = s.project_key and p.listed
	 where s.kind = $1
	   and s.id > $2
	   and s.id <= $3
	   and not public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, s.kind, s.id)`
	moveSearchWordCursorsQuery = `
	update search_word_projects
	   set cursor_kind = $1, cursor_id = $2
	 where listed
	   and (cursor_kind, cursor_id) < ($1, $2)`
	unlistSearchWordProjectsQuery = `
	with unlisted as (
	  update search_word_projects set listed = false where listed
	  returning project_key, relists, relisted_word
	)
	select project_key, relists, coalesce(relisted_word, '') from unlisted where relists > 0 order by project_key`
)

type searchWordCountsBatchResult struct {
	counted             int64
	finished, fromStart bool
	size                int
	held                time.Duration
	relisted            []searchWordProject
}

func (s *Store) fillSearchWordCountsBatch(ctx context.Context, limit int) (searchWordCountsBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("begin a search word counts batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A pass keeps the listed projects' rows for as long as it runs. The batch waits for it here, and not
	// at those rows with the search items lock in its hands, where every writer would wait too.
	if err := lockSearchWordChanges(ctx, tx); err != nil {
		return searchWordCountsBatchResult{}, err
	}
	if err := lockSearchItems(ctx, tx); err != nil {
		return searchWordCountsBatchResult{}, err
	}
	locked := s.clk().Now()
	var fromKind, fromID, kind string
	err = tx.QueryRow(ctx, searchWordCountsStartQuery).Scan(&fromKind, &fromID, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchWordCountsBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("read the search word counts' smallest cursor: %w", err)
	}
	if kind == "" {
		if err := tx.Rollback(ctx); err != nil {
			return searchWordCountsBatchResult{}, fmt.Errorf("end a search word counts batch that found no row: %w", err)
		}
		return s.finishSearchWordCounts(ctx, limit)
	}
	afterID := fromID
	if kind != fromKind {
		afterID, limit = "", 1
	}
	var endID string
	if err := tx.QueryRow(ctx, searchWordCountsEndQuery, kind, afterID, limit).Scan(&endID); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("read the end of a search word counts batch: %w", err)
	}
	var counted int64
	if err := tx.QueryRow(ctx, searchWordCountsCountQuery, kind, afterID, endID).Scan(&counted, nil); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("count a batch of search items into the search word counts: %w", err)
	}
	if _, err := tx.Exec(ctx, moveSearchWordCursorsQuery, kind, endID); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("move the search word counts' cursors: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("commit a search word counts batch: %w", err)
	}
	return searchWordCountsBatchResult{counted: counted, fromStart: fromKind == "", size: limit, held: s.clk().Now().Sub(locked)}, nil
}

// finishSearchWordCounts takes the listed projects off the list, where no row stands past their cursors,
// once the totals hold what the walk counted. A project off the list so has totals that are behind its
// rows by the last changes alone. Where a row came meanwhile, it leaves the list as it is, and the walk
// goes on with batches of limit rows.
func (s *Store) finishSearchWordCounts(ctx context.Context, limit int) (searchWordCountsBatchResult, error) {
	if err := s.ApplySearchWordChanges(ctx); err != nil {
		return searchWordCountsBatchResult{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("begin the search word counts walk's last batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSearchWordChanges(ctx, tx); err != nil {
		return searchWordCountsBatchResult{}, err
	}
	if err := lockSearchItems(ctx, tx); err != nil {
		return searchWordCountsBatchResult{}, err
	}
	locked := s.clk().Now()
	var fromKind, fromID, kind string
	err = tx.QueryRow(ctx, searchWordCountsStartQuery).Scan(&fromKind, &fromID, &kind)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return searchWordCountsBatchResult{}, fmt.Errorf("read the search word counts' smallest cursor: %w", err)
	}
	if kind != "" {
		return searchWordCountsBatchResult{fromStart: fromKind == "", size: limit, held: s.clk().Now().Sub(locked)}, nil
	}
	relisted, err := readSearchWordProjects(ctx, tx, unlistSearchWordProjectsQuery)
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("take the counted projects off the search word counts' list: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("commit the search word counts walk's last batch: %w", err)
	}
	return searchWordCountsBatchResult{finished: true, held: s.clk().Now().Sub(locked), relisted: relisted}, nil
}

func describeRelists(projects []searchWordProject) []string {
	described := []string{}
	for _, project := range projects {
		described = append(described, fmt.Sprintf("%s relists=%d relisted_word=%q", project.key, project.relists, project.relistedWord))
	}
	return described
}

type searchWordProject struct {
	key, relistedWord string
	relists           int
}

func readSearchWordProjects(ctx context.Context, q Queryer, query string) ([]searchWordProject, error) {
	rows, err := q.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var projects []searchWordProject
	for rows.Next() {
		var project searchWordProject
		if err := rows.Scan(&project.key, &project.relists, &project.relistedWord); err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	return projects, rows.Err()
}

const (
	zeroSearchWordCountsQuery  = `delete from search_word_counts where project_key = $1`
	listSearchWordProjectQuery = `
	insert into search_word_projects (project_key, items, listed)
	values ($1, 0, true)
	on conflict (project_key) do update
	   set items = 0, listed = true, cursor_kind = '', cursor_id = ''`
)

// RecountSearchWordCounts lists project again with no counts and its cursor at the start, so the
// next walk counts every row of it: the route for counts that a write made without the triggers
// left wrong, such as a move by hand or a restore of data alone, which the pass also takes itself for
// a project whose counts the open rows would take below zero (the migration's
// search_word_changes_apply). It deletes the project's open rows too. Under the lock of the pass, so no
// pass adds open rows that it read before the zeroing; and under the search items lock, so no writer's
// trigger counts a row of the project between the zeroing and the listing. From the commit no trigger
// counts one until the walk's cursor has passed it.
func (s *Store) RecountSearchWordCounts(ctx context.Context, project string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a recount of %s's search word counts: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSearchWordChanges(ctx, tx); err != nil {
		return err
	}
	if err := lockSearchItems(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, deleteSearchWordChangesQuery, project); err != nil {
		return fmt.Errorf("delete %s's search word changes: %w", project, err)
	}
	if _, err := tx.Exec(ctx, zeroSearchWordCountsQuery, project); err != nil {
		return fmt.Errorf("zero %s's search word counts: %w", project, err)
	}
	if _, err := tx.Exec(ctx, listSearchWordProjectQuery, project); err != nil {
		return fmt.Errorf("list %s for the search word counts walk: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit a recount of %s's search word counts: %w", project, err)
	}
	return nil
}
