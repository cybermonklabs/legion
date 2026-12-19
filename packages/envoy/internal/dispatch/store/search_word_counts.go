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

// search_word_counts and search_word_projects (migration 20261219040000) hold, for each project,
// each word's count of its rows of search_items and the number of its rows that hold a word, for
// the term picker (api's pickRelatedTerms). Statement triggers on search_items keep them for
// every project off the list (search_word_projects.listed), and for a listed project its rows at
// or before its cursor; the walk (FillSearchWordCounts) counts a listed project's other rows and
// takes the project off the list once its cursor reaches the end of the table. The rule which rows
// the counts hold has one copy, the migration's search_word_counts_hold, which the walk reads too.

// SearchWordCountsListedSQL is a boolean expression, true where the project at $1 is on the list
// the walk has not filled yet: its counts do not hold all of its rows, so a reader of that project
// counts its rows another way.
const SearchWordCountsListedSQL = `exists (select 1 from search_word_projects where project_key = $1 and listed)`

// SearchWordCountsFillBatch is the most rows one batch of the walk reads. The walk sizes its
// batches by the time each holds the search items lock, as the search items fill does
// (nextSearchItemsFillBatch), against SearchWordCountsFillBatchTarget: a walk starts at one row,
// and each kind at one row again.
//
// It is higher than SearchItemsFillBatch because a row costs the walk less: it reads the row's
// stored vector and adds its words to the counts in the database, where the search items fill reads
// every item's text from the live tables, normalizes it again and carries it through Go. Each
// batch pays its fixed costs - its transaction, the lock, five statements and their round trips -
// once for up to this many rows. It is a bound and not a measured optimum.
const SearchWordCountsFillBatch = 1000

// SearchWordCountsFillBatchTarget is how long one batch of the walk may hold the search items lock
// before the next batch reads fewer rows, for the reason SearchItemsFillBatchTarget is the fill's.
// A batch's size is set from the batch before it, so a batch runs past the target by as much as
// its rows cost more than the last batch's, and on a seeded database of 390,486 rows walked under
// writes at thirteen times production's mean rate, a walk sized against 250 ms held the lock
// 288.6 ms at p95 over 6,722 batches, 1.15 times the target. At 150 ms the same overrun lands
// near 175 ms, inside 250 ms, the bound a hold of the lock has at p95, at the cost of more
// batches, each paying the fixed costs above.
const SearchWordCountsFillBatchTarget = 150 * time.Millisecond

// The lines a walk writes, distinct sentences so that a reader of a stopped deployment's log tells a
// walk still running from one that finished.
const (
	searchWordCountsWalkBeganLine    = "dispatch: the search word counts walk began"
	searchWordCountsWalkRelistedLine = "dispatch: the search word counts walk recounts a project that a statement listed again for a count it found wrong"
	searchWordCountsWalkCountingLine = "dispatch: the search word counts walk is counting"
	searchWordCountsWalkFinishedLine = "dispatch: the search word counts walk finished"
)

// searchWordCountsListedQuery is whether any project is on the list.
const searchWordCountsListedQuery = `select exists (select 1 from search_word_projects where listed)`

// searchWordCountsListedProjectsQuery is each project on the list, with how many times a statement
// listed it again for a count it found wrong and the count it found wrong the last time.
const searchWordCountsListedProjectsQuery = `
	select project_key, relists, coalesce(relisted_word, '') from search_word_projects where listed order by project_key`

// searchWordCountsRelistsQuery is how many times in all a statement listed a project again for a
// count it found wrong.
const searchWordCountsRelistsQuery = `select coalesce(sum(relists), 0) from search_word_projects`

// SearchWordCountsListed answers whether a project is on the list the walk has not filled yet:
// whether a walk is owed. It takes no lock.
func (s *Store) SearchWordCountsListed(ctx context.Context) (bool, error) {
	var listed bool
	if err := s.Pool.QueryRow(ctx, searchWordCountsListedQuery).Scan(&listed); err != nil {
		return false, fmt.Errorf("read whether a project's search word counts are owed: %w", err)
	}
	return listed, nil
}

// SearchWordCountsRelists answers how many times in all a statement listed a project again for a
// count it found wrong (search_word_projects.relists, which a recount by hand leaves as it is): 0
// where no statement has found a count wrong since the migration. It takes no lock.
func (s *Store) SearchWordCountsRelists(ctx context.Context) (int64, error) {
	var relists int64
	if err := s.Pool.QueryRow(ctx, searchWordCountsRelistsQuery).Scan(&relists); err != nil {
		return 0, fmt.Errorf("read how many times a statement relisted a project for the search word counts walk: %w", err)
	}
	return relists, nil
}

// FillSearchWordCounts walks search_items to its end, counting each listed project's rows past its
// cursor, and answers how many rows holding a word it counted. Each batch is one short
// transaction under the search items lock (fillSearchWordCountsBatch), sized by the time the batch
// before it held the lock (nextSearchItemsFillBatch, up to SearchWordCountsFillBatch), since a
// worker batch waits behind the walk's batch that holds it. A walk stopped mid-way leaves each
// cursor at its last committed batch, and the next walk resumes from the smallest of them, at one
// row again.
//
// One walk serves every listed project, the ones a recount lists while it runs too: each batch
// starts after the smallest listed cursor, which a project listed mid-walk sets back to the start of
// the table. A walk with no project listed runs one read and writes nothing.
//
// What it logs, in the shape FillSearchItems logs: one line that it began, with the projects
// listed, and one for each of them that a statement listed again for a count it found wrong, with
// how many times (relists) and the count it found wrong the last time (relisted_word, "" for the
// item count), so a relist is in the server's log within a look of the walk's loop and does not
// wait for the walk to end; one every searchItemsFillProgressEvery while it runs with the rows and
// batches so far and the size of the next batch; and one that it finished, with the rows, the
// batches, how long it took and, as relisted, each project it took off the list that a statement
// ever listed again, with the same two, since a warning in the server's log is no count a reader
// of the deployment can rely on.
func (s *Store) FillSearchWordCounts(ctx context.Context) (int64, error) {
	listed, err := readSearchWordProjects(ctx, s.Pool, searchWordCountsListedProjectsQuery)
	if err != nil {
		return 0, fmt.Errorf("read the projects the search word counts walk owes: %w", err)
	}
	if len(listed) == 0 {
		return 0, nil
	}
	// One row, not most, for the reason FillSearchItems starts at one item.
	size := 1
	started := time.Now()
	slog.Info(searchWordCountsWalkBeganLine, "listed", len(listed), "batch", size)
	for _, project := range listed {
		if project.relists > 0 {
			slog.Warn(searchWordCountsWalkRelistedLine, "project", project.key, "relists", project.relists,
				"relisted_word", project.relistedWord)
		}
	}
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
			slog.Info(searchWordCountsWalkFinishedLine, "rows", counted, "batches", batches, "duration", time.Since(started),
				"relisted", batch.relisted)
			return counted, nil
		}
		size = nextSearchItemsFillBatch(size, SearchWordCountsFillBatch, SearchWordCountsFillBatchTarget, batch.held, batch.newKind)
		if now := time.Now(); now.Sub(said) >= searchItemsFillProgressEvery {
			said = now
			slog.Info(searchWordCountsWalkCountingLine, "rows", counted, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
	}
}

// searchWordCountsStartQuery reads the smallest cursor of the listed projects, a null cursor (the
// start of the table) first, in the order of search_items' key.
const searchWordCountsStartQuery = `
	select cursor_kind, cursor_id
	  from search_word_projects
	 where listed
	 order by cursor_kind nulls first, cursor_id nulls first
	 limit 1`

// The end of a batch: of the first limit rows of search_items in key order past the start, within
// the kind of the first of them, the last row's key and how many rows were read. No row is the end
// of the table. One statement from the start of the table and one past a key, so each reads the
// primary key's index from where it starts.
const (
	searchWordCountsFirstEndQuery = `
	select b.kind, b.id, count(*) over ()
	  from (select kind, id
	          from search_items
	         where kind = (select kind from search_items order by kind, id limit 1)
	         order by kind, id
	         limit $1) b
	 order by b.kind desc, b.id desc
	 limit 1`
	searchWordCountsAfterEndQuery = `
	select b.kind, b.id, count(*) over ()
	  from (select kind, id
	          from search_items
	         where (kind, id) > ($1, $2)
	           and kind = (select kind from search_items where (kind, id) > ($1, $2) order by kind, id limit 1)
	         order by kind, id
	         limit $3) b
	 order by b.kind desc, b.id desc
	 limit 1`
)

// The count of a batch: each row of the batch's range of keys whose project is listed and whose
// key is past that project's cursor, the rows the counts do not hold (search_word_counts_hold), is
// added to its project's counts (search_word_counts_add). It answers how many of them hold a word.
// One statement for a batch from the start of the table, ($1, $2] its end, and one past a key,
// ($1, $2) to ($3, $4].
const (
	searchWordCountsFirstCountQuery = `
	select count(*) filter (where pg_catalog.length(s.search) > 0),
	       public.search_word_counts_add(pg_catalog.array_agg(s.project_key), pg_catalog.array_agg(s.search),
	                                     pg_catalog.array_agg(1))
	  from search_items s
	  join search_word_projects p on p.project_key = s.project_key and p.listed
	 where (s.kind, s.id) <= ($1, $2)
	   and not public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, s.kind, s.id)`
	searchWordCountsAfterCountQuery = `
	select count(*) filter (where pg_catalog.length(s.search) > 0),
	       public.search_word_counts_add(pg_catalog.array_agg(s.project_key), pg_catalog.array_agg(s.search),
	                                     pg_catalog.array_agg(1))
	  from search_items s
	  join search_word_projects p on p.project_key = s.project_key and p.listed
	 where (s.kind, s.id) > ($1, $2)
	   and (s.kind, s.id) <= ($3, $4)
	   and not public.search_word_counts_hold(p.listed, p.cursor_kind, p.cursor_id, s.kind, s.id)`
)

// moveSearchWordCursorsQuery moves each listed project's cursor that lies behind the batch's end to
// it; a cursor past the end stays.
const moveSearchWordCursorsQuery = `
	update search_word_projects
	   set cursor_kind = $1, cursor_id = $2
	 where listed
	   and (cursor_kind is null or (cursor_kind, cursor_id) < ($1, $2))`

// unlistSearchWordProjectsQuery takes every listed project off the list, once no row of
// search_items lies past the smallest cursor: every project's rows are then counted. It answers each
// of them that a statement ever listed again for a count it found wrong, with how many times and the
// count it found wrong the last time.
const unlistSearchWordProjectsQuery = `
	with unlisted as (
	  update search_word_projects set listed = false where listed
	  returning project_key, relists, relisted_word
	)
	select project_key, relists, coalesce(relisted_word, '') from unlisted where relists > 0 order by project_key`

// searchWordCountsBatchResult is what one batch of the walk answers (fillSearchWordCountsBatch).
type searchWordCountsBatchResult struct {
	// counted is the rows holding a word the batch added to the counts.
	counted int64
	// finished is no project left on the list, and newKind the batch read its kind to the end, so
	// the next batch reads rows of a kind no batch of the walk has read.
	finished, newKind bool
	// held is how long the batch held the search items lock on the store's clock (clk), from the
	// moment it had it to its commit: the time a worker batch that came meanwhile waited behind it.
	held time.Duration
	// relisted is each project the batch took off the list that a statement ever listed again, as
	// "<project> relists=<n> relisted_word=<word>" (unlistSearchWordProjectsQuery).
	relisted []string
}

// fillSearchWordCountsBatch runs one batch of the walk in a transaction of its own and commits it.
//
// It takes the search items lock (lockSearchItemsQuery) before it reads anything, so no writer of
// search_items, and so no trigger, runs between its reads and its writes. It reads the smallest
// cursor of the listed projects, and finishes where none is listed. It reads up to limit rows of
// search_items past that cursor in key order, within the kind of the first of them; where there are
// none, every listed project's rows are counted, and it takes them all off the list. Otherwise it
// adds to each listed project's counts the rows of that range past the project's own cursor, and
// moves every listed cursor behind the range's end to it.
func (s *Store) fillSearchWordCountsBatch(ctx context.Context, limit int) (searchWordCountsBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("begin a search word counts batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("take the search items lock: %w", err)
	}
	locked := s.clk().Now()
	var fromKind, fromID *string
	err = tx.QueryRow(ctx, searchWordCountsStartQuery).Scan(&fromKind, &fromID)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchWordCountsBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("read the search word counts' smallest cursor: %w", err)
	}
	var endKind, endID string
	var read int
	if fromKind == nil {
		err = tx.QueryRow(ctx, searchWordCountsFirstEndQuery, limit).Scan(&endKind, &endID, &read)
	} else {
		err = tx.QueryRow(ctx, searchWordCountsAfterEndQuery, *fromKind, *fromID, limit).Scan(&endKind, &endID, &read)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		relisted, err := unlistSearchWordProjects(ctx, tx)
		if err != nil {
			return searchWordCountsBatchResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return searchWordCountsBatchResult{}, fmt.Errorf("commit the search word counts walk's last batch: %w", err)
		}
		return searchWordCountsBatchResult{finished: true, held: s.clk().Now().Sub(locked), relisted: relisted}, nil
	}
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("read the end of a search word counts batch: %w", err)
	}
	// The second column is search_word_counts_add's void, which nothing reads.
	var counted int64
	if fromKind == nil {
		err = tx.QueryRow(ctx, searchWordCountsFirstCountQuery, endKind, endID).Scan(&counted, nil)
	} else {
		err = tx.QueryRow(ctx, searchWordCountsAfterCountQuery, *fromKind, *fromID, endKind, endID).Scan(&counted, nil)
	}
	if err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("count a batch of search items into the search word counts: %w", err)
	}
	if _, err := tx.Exec(ctx, moveSearchWordCursorsQuery, endKind, endID); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("move the search word counts' cursors: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchWordCountsBatchResult{}, fmt.Errorf("commit a search word counts batch: %w", err)
	}
	return searchWordCountsBatchResult{counted: counted, newKind: read < limit, held: s.clk().Now().Sub(locked)}, nil
}

// unlistSearchWordProjects takes every listed project off the list (unlistSearchWordProjectsQuery)
// and answers each of them that a statement ever listed again, as the batch's relisted holds it.
func unlistSearchWordProjects(ctx context.Context, tx pgx.Tx) ([]string, error) {
	unlisted, err := readSearchWordProjects(ctx, tx, unlistSearchWordProjectsQuery)
	if err != nil {
		return nil, fmt.Errorf("take the counted projects off the search word counts' list: %w", err)
	}
	relisted := []string{}
	for _, project := range unlisted {
		relisted = append(relisted, fmt.Sprintf("%s relists=%d relisted_word=%q", project.key, project.relists, project.relistedWord))
	}
	return relisted, nil
}

// searchWordProject is a row of search_word_projects as the walk's lines name it: its project, how
// many times a statement listed it again for a count it found wrong, and the count it found wrong
// the last time ("" for the item count, and for a project never relisted).
type searchWordProject struct {
	key, relistedWord string
	relists           int
}

// readSearchWordProjects runs query, a statement that answers a project, its relists and its
// relisted word for each of its rows, on q and answers the rows in its order.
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

// The two statements of a recount: the project's word counts go, and the project is listed with
// no item and its cursor at the start, a row made where it had none.
const (
	zeroSearchWordCountsQuery  = `delete from search_word_counts where project_key = $1`
	listSearchWordProjectQuery = `
	insert into search_word_projects (project_key, items, listed, cursor_kind, cursor_id)
	values ($1, 0, true, null, null)
	on conflict (project_key) do update
	   set items = 0, listed = true, cursor_kind = null, cursor_id = null`
)

// RecountSearchWordCounts lists project again with no counts and its cursor at the start, so the
// next walk counts every row of it: the route for counts that a write made without the triggers
// left wrong, such as a move by hand or a restore of data alone, which the triggers also take
// themselves for a project whose counts a statement would take below zero (the migration's
// search_word_counts_add). Under the search items lock, so no writer's trigger counts a row of the
// project between the zeroing and the listing; from the commit no trigger counts one until the
// walk's cursor has passed it.
func (s *Store) RecountSearchWordCounts(ctx context.Context, project string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a recount of %s's search word counts: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return fmt.Errorf("take the search items lock: %w", err)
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
