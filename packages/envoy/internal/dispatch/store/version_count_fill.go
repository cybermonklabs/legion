package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// VersionCountFillBatch is how many artifacts with no row one statement of FillVersionCounts
// fills.
const VersionCountFillBatch = 1000

// FillVersionCounts stores a row of artifact_version_counts (migration 20261203071000) for each
// artifact that has none, its count of versions, returning how many rows it stored. The release
// pass in cmd/dispatch/release_passes.go runs it after migrations, in migrate or step-off boot.
// Step-on startup waits for its completion without running it. An artifact with no row has a
// count not stored yet, which every reader counts with count(*), so the fill moves no answer: it
// spares the readers that count.
//
// Each batch is one insert of up to VersionCountFillBatch rows, each artifact's count(*) of
// versions, which does nothing for an artifact that has a row by then. A version write stores
// the row itself (20261203071001's triggers) and holds it until it commits. The insert is a try
// (TryWrite), so it waits for no such row inside its transaction: the row refuses it at once, the
// fill waits for that row outside its transaction, in tries that roll back (Pool.RunHolding), and
// then runs the batch again, which does nothing for that artifact: the write's row counts every
// version the fill would have. A write that rolls back leaves no row, and the batch run again
// stores its own count. A write that meets the fill's row waits on it and then adds its delta to
// it, since the fill's count misses a version that was not committed when the fill's statement
// began.
//
// The batches walk the artifacts in id order, each after the last id of the batch before it, so
// the fill reads each artifact once. It walks them once: an artifact made during the walk with an
// id the walk has passed has no row until its first version write stores one, as every artifact
// made after the fill has.
//
// A batch's insert reads the artifacts its list names as they stand when it starts. A document
// removal (api/artifact_removal.go) that is open on one of them deletes the artifact's versions,
// which stores its row, 0, where it had versions, and then the artifact, which takes that row
// with it. That row or the artifact's row refuses the insert, and once the removal commits, the
// foreign key refuses the insert's row of the artifact (SQLSTATE 23503). The fill then runs the
// same batch again from the same point of the walk, and the batch's list no longer names the
// removed artifact. Each retry follows a removal that committed, so the walk ends.
//
// A wait that Postgres ends to break a cycle of lock waits (SQLSTATE 40P01), with a transaction
// that writes versions of two artifacts with no row in an order other than id order (the
// decisions step's conversion, docs.DecisionStep.RestoreAndConvert), rolls the batch back whole,
// and the fill runs it again from the same point of the walk. Each such retry follows a write that
// went on holding the rows of the cycle, so the walk ends.
func FillVersionCounts(ctx context.Context, pool *Pool) (int64, error) {
	var filled, batches int64
	var after *string
	for {
		rows, last, err := fillVersionCountsBatch(ctx, pool, after)
		if isForeignKeyViolation(err) {
			slog.Info("dispatch: artifact_version_counts fill batch met an artifact a removal deleted, reading the batch again", "batches", batches)
			continue
		}
		if isDeadlock(err) {
			slog.Info("dispatch: artifact_version_counts fill batch was ended by a deadlock with a version write of two documents, running the batch again", "batches", batches)
			continue
		}
		if err != nil {
			return filled, err
		}
		if last == "" {
			if filled > 0 {
				slog.Info("dispatch: artifact_version_counts fill finished", "rows", filled, "batches", batches)
			}
			return filled, nil
		}
		filled += rows
		batches++
		after = &last
		slog.Info("dispatch: artifact_version_counts fill committed a batch", "rows", rows, "filled", filled, "batches", batches)
	}
}

// fillVersionCountsBatch stores the count of up to VersionCountFillBatch artifacts with no row
// whose id comes after after (every id where after is nil), returning the number of rows it
// stored and the last id the batch read, "" when no artifact with no row follows after.
func fillVersionCountsBatch(ctx context.Context, pool *Pool, after *string) (int64, string, error) {
	var (
		listed pgx.Rows
		err    error
	)
	if after == nil {
		listed, err = pool.Query(ctx, `
			select a.id::text
			  from artifacts a
			 where not exists (select from artifact_version_counts kept where kept.artifact_id = a.id)
			 order by a.id
			 limit $1
		`, VersionCountFillBatch)
	} else {
		listed, err = pool.Query(ctx, `
			select a.id::text
			  from artifacts a
			 where a.id > $1::uuid
			   and not exists (select from artifact_version_counts kept where kept.artifact_id = a.id)
			 order by a.id
			 limit $2
		`, *after, VersionCountFillBatch)
	}
	if err != nil {
		return 0, "", fmt.Errorf("read a batch of artifacts with no stored version count: %w", err)
	}
	ids, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return 0, "", fmt.Errorf("read the ids of artifacts with no stored version count: %w", err)
	}
	if len(ids) == 0 {
		return 0, "", nil
	}
	var tag pgconn.CommandTag
	err = pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		var err error
		tag, err = TryWrite(ctx, tx, versionCountFillStatement, ids)
		return err
	})
	if err != nil {
		return 0, "", fmt.Errorf("fill a batch of artifact_version_counts: %w", err)
	}
	return tag.RowsAffected(), ids[len(ids)-1], nil
}

// versionCountFillStatement stores, in artifact id order, the count of versions of each artifact
// of $1 that exists when it starts, and does nothing for one that has a row by then, which a
// version write stored before the batch ran again.
const versionCountFillStatement = `
		insert into artifact_version_counts (artifact_id, version_count)
		select a.id, (
		         select count(*)
		           from artifact_versions v
		          where v.artifact_id = a.id
		       )
		  from artifacts a
		 where a.id = any($1::uuid[])
		 order by a.id
		on conflict (artifact_id) do nothing
	`

// isForeignKeyViolation reports whether err is Postgres's refusal of a row whose foreign key names
// a row that does not exist (SQLSTATE 23503).
func isForeignKeyViolation(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation)
}

// isDeadlock reports whether err is Postgres's end of a transaction it chose to break a cycle of
// lock waits (SQLSTATE 40P01).
func isDeadlock(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.DeadlockDetected)
}
