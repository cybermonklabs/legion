package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrMeaningVectorsFillPaused asks the caller to retry a paused batch or one that yielded to a writer.
var ErrMeaningVectorsFillPaused = errors.New("meaning vector fill is paused or yielded to a writer")

// ErrMeaningVectorsFillProgressGone is the meaning vector fill's sentinel: the fill's progress row
// gone, or a table or function a statement uses missing, on its read of done
// (MeaningVectorsFillDone) and its batch (FillMeaningVectorsBatch), and the fill then stops for
// good (api's progressRowGone). The batch is one call of meaning_vectors_fill_batch, from migration
// 20261212052520, so any table or function missing in its body answers with it too:
// meaning_vectors_owner, which it calls, and the tables those two read. Its P0002 (the progress
// row gone under its `select into strict`) answers with it as well. A lock it cannot take answers
// ErrMeaningVectorsFillPaused, and any other failure is logged and tried again after the fill's
// retry, one minute.
var ErrMeaningVectorsFillProgressGone = errors.New("the meaning vector fill cannot read its progress row, or a table or function it uses is missing")

// MeaningVectorsFillBatchResult is the committed batch and the WAL written by the cluster while it ran.
type MeaningVectorsFillBatchResult struct {
	Written  int64
	WALBytes int64
	Done     bool
	Paused   bool
}

// FillMeaningVectorsBatch writes one bounded batch and advances its cursor in the same transaction.
func (s *Store) FillMeaningVectorsBatch(ctx context.Context) (MeaningVectorsFillBatchResult, error) {
	var start string
	if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return MeaningVectorsFillBatchResult{}, fmt.Errorf("read WAL before meaning vector batch: %w", err)
	}
	var result MeaningVectorsFillBatchResult
	if err := s.Pool.QueryRow(ctx, `select written, done, paused from public.meaning_vectors_fill_batch(200)`).
		Scan(&result.Written, &result.Done, &result.Paused); err != nil {
		var pgErr *pgconn.PgError
		if isLockNotAvailable(err) {
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillPaused, err)
		}
		if errors.As(err, &pgErr) && pgErr.Code == "P0002" {
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillProgressGone, err)
		}
		return result, fmt.Errorf("fill meaning vectors: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	if result.Paused && !result.Done {
		return result, ErrMeaningVectorsFillPaused
	}
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).
		Scan(&result.WALBytes); err != nil {
		return result, fmt.Errorf("read WAL after meaning vector batch: %w", err)
	}
	return result, nil
}

// MeaningVectorsFillDone reads completion without taking the fill lease.
func (s *Store) MeaningVectorsFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return false, fmt.Errorf("read meaning vector fill completion: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return done, nil
}

// The refusals of a change to the fill's progress row (envoy-dispatch meaning-fill). Each is
// returned before the change writes anything, beside the row the change found.
var (
	// ErrMeaningVectorsFillNotPaused refuses a resume of a fill that is not paused.
	ErrMeaningVectorsFillNotPaused = errors.New("the meaning vector fill is not paused")
	// ErrMeaningVectorsFillBackupRecorded refuses to record a backup on a row that records one:
	// the recorded reference is the one record of the backup the fill started after, so it is
	// never overwritten, not even by the same value.
	ErrMeaningVectorsFillBackupRecorded = errors.New("the meaning vector fill already records a backup")
	// ErrMeaningVectorsFillBackupRequired refuses a resume that records no backup of a row that
	// requires one and records none.
	ErrMeaningVectorsFillBackupRequired = errors.New("the meaning vector fill requires a backup and records none")
	// ErrMeaningVectorsFillBackupRefBlank refuses a backup reference that holds nothing but spaces.
	ErrMeaningVectorsFillBackupRefBlank = errors.New("the backup reference holds nothing but spaces")
)

// MeaningVectorsFillRow is the fill's progress row, public.meaning_vectors_fill (migration
// 20261212052520), as an operator reads it.
type MeaningVectorsFillRow struct {
	Done           bool
	Paused         bool
	RequiresBackup bool
	// BackupRef is backup_ref, empty where it is null.
	BackupRef string
	// BackupRecorded is whether backup_ref holds a character that is not a space, the table's own
	// test of a reference (its check backup_ref ~ '[^[:space:]]'); false where it is null.
	BackupRecorded bool
	// Kind and ID are the cursor: the kind and id of the last embedding the fill copied, both
	// empty before its first batch.
	Kind string
	ID   string
}

// MeaningVectorsFillChange is the fill's progress row before a change and after it.
type MeaningVectorsFillChange struct {
	Before MeaningVectorsFillRow
	After  MeaningVectorsFillRow
}

const meaningVectorsFillColumns = `done, paused, requires_backup, coalesce(backup_ref, ''),
	coalesce(backup_ref ~ '[^[:space:]]', false), kind, id`

func scanMeaningVectorsFillRow(row pgx.Row) (MeaningVectorsFillRow, error) {
	var fill MeaningVectorsFillRow
	err := row.Scan(&fill.Done, &fill.Paused, &fill.RequiresBackup, &fill.BackupRef, &fill.BackupRecorded, &fill.Kind, &fill.ID)
	return fill, err
}

// ReadMeaningVectorsFill reads the fill's progress row. A row or table that is gone answers
// ErrMeaningVectorsFillProgressGone.
func (s *Store) ReadMeaningVectorsFill(ctx context.Context) (MeaningVectorsFillRow, error) {
	fill, err := scanMeaningVectorsFillRow(s.Pool.QueryRow(ctx,
		`select `+meaningVectorsFillColumns+` from public.meaning_vectors_fill where singleton`))
	if err != nil {
		return fill, fmt.Errorf("read the meaning vector fill's progress row: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return fill, nil
}

// RecordBackupAndResumeMeaningVectorsFill records backupRef as the backup the fill starts after
// and unpauses the fill, in one statement. It refuses a blank backupRef before it reads or writes
// anything (ErrMeaningVectorsFillBackupRefBlank), and, beside the row it found and writing
// nothing, a row that is not paused (ErrMeaningVectorsFillNotPaused) or that records a backup
// (ErrMeaningVectorsFillBackupRecorded).
func (s *Store) RecordBackupAndResumeMeaningVectorsFill(ctx context.Context, backupRef string) (MeaningVectorsFillChange, error) {
	if strings.TrimSpace(backupRef) == "" {
		return MeaningVectorsFillChange{}, ErrMeaningVectorsFillBackupRefBlank
	}
	return s.changeMeaningVectorsFill(ctx, func(found MeaningVectorsFillRow) error {
		switch {
		case !found.Paused:
			return ErrMeaningVectorsFillNotPaused
		case found.BackupRecorded:
			return ErrMeaningVectorsFillBackupRecorded
		}
		return nil
	}, `update public.meaning_vectors_fill set backup_ref = $1, paused = false`, backupRef)
}

// ResumeMeaningVectorsFill unpauses the fill and records no backup: the resume after a pause. It
// refuses, beside the row it found and writing nothing, a row that is not paused
// (ErrMeaningVectorsFillNotPaused) or that requires a backup and records none
// (ErrMeaningVectorsFillBackupRequired), whose first start is RecordBackupAndResumeMeaningVectorsFill.
func (s *Store) ResumeMeaningVectorsFill(ctx context.Context) (MeaningVectorsFillChange, error) {
	return s.changeMeaningVectorsFill(ctx, func(found MeaningVectorsFillRow) error {
		switch {
		case !found.Paused:
			return ErrMeaningVectorsFillNotPaused
		case found.RequiresBackup && !found.BackupRecorded:
			return ErrMeaningVectorsFillBackupRequired
		}
		return nil
	}, `update public.meaning_vectors_fill set paused = false`)
}

// PauseMeaningVectorsFill pauses the fill and each partition's first graph build, whatever the
// row holds.
func (s *Store) PauseMeaningVectorsFill(ctx context.Context) (MeaningVectorsFillChange, error) {
	return s.changeMeaningVectorsFill(ctx, func(MeaningVectorsFillRow) error { return nil },
		`update public.meaning_vectors_fill set paused = true`)
}

// changeMeaningVectorsFill runs update, a statement on the progress row with no where clause, in
// one transaction that first locks the row and reads it: refuse decides from the row it found
// whether the change goes ahead, so no other writer of the row commits between the read and the
// write. A refusal is returned beside the row found, and nothing is written. A row or table that
// is gone answers ErrMeaningVectorsFillProgressGone. The fill's batch locks the same row, so a
// change waits for a batch under way to commit.
func (s *Store) changeMeaningVectorsFill(ctx context.Context, refuse func(MeaningVectorsFillRow) error,
	update string, args ...any) (MeaningVectorsFillChange, error) {
	var change MeaningVectorsFillChange
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		change.Before, err = scanMeaningVectorsFillRow(tx.QueryRow(ctx,
			`select `+meaningVectorsFillColumns+` from public.meaning_vectors_fill where singleton for update`))
		if err != nil {
			return fmt.Errorf("lock the meaning vector fill's progress row: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
		}
		if err := refuse(change.Before); err != nil {
			return err
		}
		change.After, err = scanMeaningVectorsFillRow(tx.QueryRow(ctx, update+` where singleton returning `+meaningVectorsFillColumns, args...))
		if err != nil {
			return fmt.Errorf("change the meaning vector fill's progress row: %w", err)
		}
		return nil
	})
	if err != nil {
		return MeaningVectorsFillChange{Before: change.Before}, err
	}
	return change, nil
}
