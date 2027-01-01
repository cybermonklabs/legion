package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// EmbeddingsWriteCountsRollUpAge is how old a row of embeddings_write_counts is before the sweep
// folds it with the other rows of its UTC hour and class: until then the counts of the last two
// hours keep one row for each write statement and class.
const EmbeddingsWriteCountsRollUpAge = 2 * time.Hour

// EmbeddingsWriteCountsRetention is how long the hourly write counts are kept: 35 days, five weeks
// of hours, so the same hour of each of the seven days before any day of the last four weeks is
// still there to compare it with. An hour's rows go together, once the whole hour is older than
// this, since a fold stamps them all at the hour's start.
const EmbeddingsWriteCountsRetention = 35 * 24 * time.Hour

// EmbeddingsWriteCountsSweepLimit is the most rows one pass of the sweep consumes in its fold, and
// the most it deletes past retention. The triggers append at most one row for each class a write
// statement wrote, so a pass a minute (usecases.MaintenanceSweepInterval) folds up to 10,000 of the rows
// they append each minute, and drains a backlog left while no pass ran.
const EmbeddingsWriteCountsSweepLimit = 10000

// embeddingsWriteCountsClasses is how many classes the table's check admits: insert, delete,
// update_embed, update_vector and update_keep.
const embeddingsWriteCountsClasses = 5

// embeddingsWriteCountsGroups is the most hours and classes the fold can find: every class of
// each hour from the hour retention's cutoff falls in to the hour two hours ago, counted with one
// hour to spare at each end.
const embeddingsWriteCountsGroups = embeddingsWriteCountsClasses * (int(EmbeddingsWriteCountsRetention/time.Hour) + 2)

// sweepExpiredWriteCounts deletes the limit oldest rows of the hours that ended more than
// retention before the database's clock, by their row addresses (a TID scan), which no statement
// changes: the table takes inserts and deletes alone, and only the sweep deletes.
const sweepExpiredWriteCounts = `
	delete from embeddings_write_counts
	where ctid = any(array(
		select ctid from embeddings_write_counts
		where at < date_trunc('hour', now() - make_interval(secs => $1), 'UTC')
		order by at
		limit $2))`

// rollUpWriteCounts folds, in one statement, rows older than rollUpAge, within the hours retention
// keeps, of each UTC hour and class that holds two or more of them, into one row stamped at the
// hour's start that holds their sum. An hour and class holding one such row keeps it as it is,
// wherever it is stamped, so the fold needs no mark of a row it wrote: two rows at one hour's
// start, from two passes that overlapped or from two statements of a transaction whose now() was
// that instant, fold like any others.
//
// It reads only the oldest $4 of those rows, through the index on at, so its work does not grow
// with a backlog; $4 is limit and embeddingsWriteCountsGroups more, so where the table holds more
// eligible rows than that, the prefix holds more rows than there are hours and classes, and at
// least one of its groups two or more. Within the prefix it takes the groups oldest hour first and
// whole, while the rows it takes stay within limit; a first group larger than limit gives its limit
// oldest rows, which fold into one row the next pass folds with the rest. Every row it deletes
// counts under limit. A group the prefix cuts folds the rows the prefix holds, and the next pass
// folds the rest with them. A row a transaction wrote before the pass and commits after it is
// invisible to this pass, which neither deletes nor sums it, and the next pass folds it with its
// group. It answers how many rows it deleted.
const rollUpWriteCounts = `
	with prefix as (
		select ctid as tid, class, at
		from embeddings_write_counts
		where at < now() - make_interval(secs => $1)
		  and at >= date_trunc('hour', now() - make_interval(secs => $2), 'UTC')
		order by at
		limit $4
	), candidates as (
		select tid, class, date_trunc('hour', at, 'UTC') as hour,
		       count(*) over w as group_rows,
		       row_number() over (w order by at, tid) as nth
		from prefix
		window w as (partition by date_trunc('hour', at, 'UTC'), class)
	), groups as (
		select hour, class, group_rows,
		       sum(group_rows) over (order by hour, class) - group_rows as rows_before
		from candidates
		where nth = 1 and group_rows > 1
	), chosen as (
		select c.tid
		from candidates c join groups g on g.hour = c.hour and g.class = c.class
		where (g.rows_before = 0 and c.nth <= $3) or g.rows_before + g.group_rows <= $3
	), rolled as (
		delete from embeddings_write_counts
		where ctid = any(array(select tid from chosen))
		returning class, n, date_trunc('hour', at, 'UTC') as hour
	), summed as (
		insert into embeddings_write_counts (class, n, at)
		select class, sum(n), hour from rolled group by class, hour
	)
	select count(*) from rolled`

// SweepEmbeddingsWriteCounts is one pass of the write counts' sweep, which the maintenance sweep
// runs: it deletes at most limit rows of the hours past EmbeddingsWriteCountsRetention, the oldest
// first, then folds the rows older than EmbeddingsWriteCountsRollUpAge of each UTC hour and class
// into one, consuming at most limit rows (rollUpWriteCounts). It answers how many rows the fold
// consumed and how many it deleted. A limit below two is refused: a fold of one row changes
// nothing. The caller holds the maintenance sweep's lease, so no two passes run at once; if two
// did, each delete returns only the rows it deleted, so each hour's total would still hold, and
// the next pass folds what both left.
func SweepEmbeddingsWriteCounts(ctx context.Context, pool *Pool, limit int) (rolled, expired int64, err error) {
	if limit < 2 {
		return 0, 0, fmt.Errorf("sweep the write counts: a limit of %d folds no pair of rows; give 2 or more", limit)
	}
	tag, err := pool.Exec(ctx, sweepExpiredWriteCounts, EmbeddingsWriteCountsRetention.Seconds(), limit)
	if err != nil {
		return 0, 0, fmt.Errorf("delete the write counts past %v: %w", EmbeddingsWriteCountsRetention, err)
	}
	expired = tag.RowsAffected()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, expired, fmt.Errorf("begin the fold of the write counts: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if rolled, err = foldWriteCounts(ctx, tx, limit); err != nil {
		return 0, expired, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, expired, fmt.Errorf("commit the fold of the write counts: %w", err)
	}
	return rolled, expired, nil
}

// PlanByKey keeps a statement that takes its rows by key from reading a whole table. PostgreSQL keeps
// one plan of a statement for each connection, and a plan made while a table was empty reads all of
// it, however large it grows, until the table is analyzed.
const PlanByKey = `set local enable_seqscan = off; set local enable_bitmapscan = off`

// foldWriteCounts runs rollUpWriteCounts for a pass that consumes at most limit rows in tx, and
// answers how many rows it consumed. PlanByKey keeps the fold's prefix on the index on at: with no
// statistics yet, or ones taken before a backlog, the planner would read every eligible row and
// sort them for the prefix instead, and a pass would then grow with the backlog.
func foldWriteCounts(ctx context.Context, tx pgx.Tx, limit int) (int64, error) {
	if _, err := tx.Exec(ctx, PlanByKey); err != nil {
		return 0, fmt.Errorf("set the fold's planner settings: %w", err)
	}
	var rolled int64
	if err := tx.QueryRow(ctx, rollUpWriteCounts, rollUpWriteCountsArgs(limit)...).Scan(&rolled); err != nil {
		return 0, fmt.Errorf("fold the write counts past %v into hours: %w", EmbeddingsWriteCountsRollUpAge, err)
	}
	return rolled, nil
}

// rollUpWriteCountsArgs is the arguments of rollUpWriteCounts for a pass that consumes at most
// limit rows: the prefix it reads is limit and embeddingsWriteCountsGroups more.
func rollUpWriteCountsArgs(limit int) []any {
	return []any{EmbeddingsWriteCountsRollUpAge.Seconds(), EmbeddingsWriteCountsRetention.Seconds(), limit, limit + embeddingsWriteCountsGroups}
}
