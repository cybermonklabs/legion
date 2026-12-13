package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// Querier is the slice of a database pool the backfill runs on: what *store.Pool offers, named
// here so this package depends on no store.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	// Acquire takes one connection the caller holds until it releases it: where a pass keeps
	// its advisory lock, which Postgres scopes to the session that took it.
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
	// Begin opens a transaction: the one in which BackfillRows clears a row under its hash's
	// lock (moveRow).
	Begin(ctx context.Context) (pgx.Tx, error)
}

// backfillLock is the advisory lock one pass of BackfillRows or RestoreRows holds for its run, so
// two passes started together (a one-off task run twice) do not both move or restore the same
// rows in lockstep. Session-scoped, so a pass that dies releases it with its connection.
const backfillLock = 0x4c45_4749_4f4e_3532 // "LEGION52"

// ErrAnotherPassRunning is the refusal when the advisory lock is held by another run.
var ErrAnotherPassRunning = errors.New("another backfill-files pass holds the lock; wait for it to finish")

// acquire takes backfillLock on a connection of pool it holds for the pass, or answers
// ErrAnotherPassRunning. The lock is the session's, so it lives on that one connection, which the
// returned release unlocks and gives back (duty.FreeSessionLock). The pass's own statements run
// through pool, not that connection, so the unlock is bounded by that call alone.
func acquire(ctx context.Context, pool Querier) (func(), error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the backfill lock: %w", err)
	}
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, backfillLock).Scan(&held); err != nil {
		conn.Release()
		return nil, fmt.Errorf("take the backfill lock: %w", err)
	}
	if !held {
		conn.Release()
		return nil, ErrAnotherPassRunning
	}
	return func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1)`, backfillLock); err != nil {
			slog.Warn("dispatch: free the backfill lock", "error", err)
		}
	}, nil
}

// fileVersion is one row of artifact_versions the passes walk: a version that stores a file's
// bytes and no markdown, never a document's text. That is a version of a file or an image, and
// a version a document holds from before an upload made a file or an image that document (the api
// package's storeArtifact): the passes select a version by what it stores, not by its artifact's
// kind, so they move, restore and verify those bytes as any file's.
type fileVersion struct {
	id        string
	createdAt time.Time
	// sha is nil where the row records no hash, which no upload has ever written but the schema
	// allows; a pass names such a row rather than scanning it into a string and naming nothing.
	sha  *string
	mime string
}

// nextVersion is the oldest file version after (createdAt, id) matching where, with its bytes when
// withBytes. Keyset paging, so a row a pass fails on is passed over on the next step rather than
// returned again by `limit 1` for the rest of the run.
func nextVersion(ctx context.Context, pool Querier, after *fileVersion, where string, withBytes bool) (*fileVersion, []byte, error) {
	content := "null::bytea"
	if withBytes {
		content = "v.content"
	}
	var afterAt time.Time
	var afterID string
	if after != nil {
		afterAt, afterID = after.createdAt, after.id
	}
	row := pool.QueryRow(ctx, `
		select v.id::text, v.created_at, v.sha256, coalesce(v.mime, 'application/octet-stream'), `+content+`
		from artifact_versions v
		where v.markdown is null and (`+where+`) and (v.created_at, v.id::text) > ($1, $2)
		order by v.created_at, v.id
		limit 1
	`, afterAt, afterID)
	var version fileVersion
	var body []byte
	err := row.Scan(&version.id, &version.createdAt, &version.sha, &version.mime, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the next file version: %w", err)
	}
	return &version, body, nil
}

type PassReport struct {
	// Done is the rows the pass moved, restored or verified.
	Done int
	// Bytes is the size of those rows' files, summed; VerifyRows reads none and leaves it zero.
	Bytes int64
	// Failed names each row the pass could not finish, with its error. The pass goes on past it.
	Failed []string
}

func (r *PassReport) fail(out io.Writer, id string, err error) {
	r.Failed = append(r.Failed, fmt.Sprintf("version %s: %v", id, err))
	fmt.Fprintf(out, "FAILED version %s: %v\n", id, err)
}

// failWhereHeld is the pass's answer to err, the store's failure on the object of the version id,
// listed under the hash sha: a cancelled context stops the pass with its own error; else the row
// is read again (rowStillHoldsHash), and err counts as a failure of the pass only where the row
// still holds sha. A row a delete took since the pass listed it holds no hash, its object gone or
// going with the delete, and is passed over as no failure. A failure of that read stops the pass.
func (r *PassReport) failWhereHeld(ctx context.Context, db rowReader, out io.Writer, id, sha string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	holds, holdsErr := rowStillHoldsHash(ctx, db, id, sha)
	if holdsErr != nil {
		return fmt.Errorf("version %s: %w", id, holdsErr)
	}
	if holds {
		r.fail(out, id, err)
	}
	return nil
}

// PassOptions is what a caller sets for one run of BackfillRows, RestoreRows or VerifyRows, an
// argument of each call rather than a package variable, so tests that run beside each other each
// pass their own. Production passes the zero value.
type PassOptions struct {
	// BetweenReadAndWrite, when set, is called on the pass's goroutine with each row's version
	// id, after the pass read what it acts on and before it acts: BackfillRows after it read the
	// row's bytes and before it puts them in the store; RestoreRows after it read the object and
	// before it writes the bytes into the row; VerifyRows after its listing named the row and
	// before it reads the object. A test deletes the row or removes its object there.
	BetweenReadAndWrite func(ctx context.Context, versionID string)
}

func (o PassOptions) betweenReadAndWrite(ctx context.Context, versionID string) {
	if o.BetweenReadAndWrite != nil {
		o.BetweenReadAndWrite(ctx, versionID)
	}
}

// rowHoldsHash reads whether the version $1 is live and still holds the hash $2. A version a
// delete took since a pass read it has a row of artifact_version_deletions and holds no hash,
// its tombstone having cleared it; a row that is gone holds nothing.
const rowHoldsHash = `select exists (select from artifact_versions v where v.id = $1 and v.sha256 = $2
	and not exists (select from artifact_version_deletions d where d.version_id = v.id))`

// rowReader is what rowStillHoldsHash reads through: the pool, or the move's transaction.
type rowReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// rowStillHoldsHash reads rowHoldsHash of the version id and the hash sha.
func rowStillHoldsHash(ctx context.Context, db rowReader, id, sha string) (bool, error) {
	var holds bool
	if err := db.QueryRow(ctx, rowHoldsHash, id, sha).Scan(&holds); err != nil {
		return false, fmt.Errorf("read the version again: %w", err)
	}
	return holds, nil
}

// BackfillRows moves every file version that still holds its bytes in Postgres into store, oldest
// first, one row at a time (moveRow): it writes the object, reads it back against the hash, and
// only then clears the row, in one update that clears only a row still holding them and the hash.
// A row it cannot move (a store failure, a row whose bytes do not hash to its hash) is named in the
// report and passed over, so one bad row does not hold every newer one; a run stopped anywhere
// leaves each row either done or untouched, and the next run picks up what is left. A row a
// delete took between its read and its clear is no failure, whether the clear found it deleted or
// the store failed the Put or the read-back: the move owes its hash's removal again, so any object
// it wrote leaves the store once no version holds the hash, and no run leaves an object of a
// deleted hash that no owed removal names. The server keeps serving a row from its bytes until
// they are cleared. A database failure, or a cancelled context, stops the pass with that error. A
// server process with no bucket serves a file only from its row, so backfill-files runs this only
// while no live server process lacks one (cmd/dispatch, bucketlessProcesses); RestoreRows and
// VerifyRows take no bytes out of a row and run beside one.
func BackfillRows(ctx context.Context, pool Querier, store Store, out io.Writer, options PassOptions) (PassReport, error) {
	release, err := acquire(ctx, pool)
	if err != nil {
		return PassReport{}, err
	}
	defer release()
	var report PassReport
	var cursor *fileVersion
	for {
		version, body, err := nextVersion(ctx, pool, cursor, "v.content is not null", true)
		if err != nil {
			return report, err
		}
		if version == nil {
			return report, nil
		}
		cursor = version
		if version.sha == nil {
			report.fail(out, version.id, errors.New("the row records no sha256 to store its bytes under"))
			continue
		}
		options.betweenReadAndWrite(ctx, version.id)
		cleared, err := moveRow(ctx, pool, store, version.id, *version.sha, version.mime, body)
		if err != nil {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			report.fail(out, version.id, err)
			continue
		}
		if !cleared {
			// Cleared by another run since the read, or deleted since it, its hash owed its
			// removal again whether or not the object was written: nothing here counts it.
			continue
		}
		report.Done++
		report.Bytes += int64(len(body))
		fmt.Fprintf(out, "moved version %s (%s, %d bytes)\n", version.id, *version.sha, len(body))
	}
}

// clearRowBytes clears the bytes of the version $1 where it still holds them and still holds the
// hash $2 they were stored under.
const clearRowBytes = `update artifact_versions set content = null where id = $1 and content is not null and sha256 = $2`

// moveRow writes one row's bytes to the store, reads them back and checks the hash, and only then
// clears the row (clearRowBytes), in a transaction that takes the hash's lock first (LockHash), so
// the clear and the removal pass take turns on the hash. It reports whether this call cleared the
// row. Once the Put has been tried, every outcome goes through that transaction: where the clear
// finds nothing to clear, or the Put or the read-back failed, it reads the row again
// (rowStillHoldsHash). A row a delete took since its read holds no hash, and its hash is owed its
// removal again (OweRemovals) in the same transaction, which commits, and the call answers no
// failure: a Put that failed may still have written the object, a pass may have removed the
// object before the Put wrote it back, and owing a hash no version holds is always safe, since
// the pass reads the hash's holders before it deletes. A row that still holds the hash owes
// nothing: one another run cleared answers no failure, and the store's failure of one still
// holding its bytes is answered as it was.
func moveRow(ctx context.Context, pool Querier, store Store, id, sha, mime string, body []byte) (bool, error) {
	if got := SHA256(body); got != sha {
		return false, fmt.Errorf("row records sha256 %s but its bytes hash to %s", sha, got)
	}
	// writeErr is the store's failure once the Put was tried: the Put's own, or the read-back's.
	writeErr := store.Put(ctx, sha, mime, body)
	if writeErr == nil {
		if err := Verify(ctx, store, sha); err != nil {
			writeErr = fmt.Errorf("read back: %w", err)
		}
	}
	// failed answers a database failure of the transaction, after the store's where it had one.
	failed := func(err error) (bool, error) {
		if writeErr != nil {
			return false, fmt.Errorf("%w; read the row again after it: %v", writeErr, err)
		}
		return false, fmt.Errorf("clear bytes: %w", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return failed(err)
	}
	defer tx.Rollback(ctx)
	if err := LockHash(ctx, tx, sha); err != nil {
		return failed(err)
	}
	cleared := false
	if writeErr == nil {
		tag, err := tx.Exec(ctx, clearRowBytes, id, sha)
		if err != nil {
			return failed(err)
		}
		cleared = tag.RowsAffected() > 0
	}
	if !cleared {
		holds, err := rowStillHoldsHash(ctx, tx, id, sha)
		if err != nil {
			return failed(err)
		}
		if holds {
			// Nothing written in this transaction, which rolls back.
			return false, writeErr
		}
		if err := OweRemovals(ctx, tx, []string{sha}); err != nil {
			return failed(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return failed(err)
	}
	return cleared, nil
}

// writeRowBytes writes the bytes $2 into the version $1 where it holds none and still holds the
// hash $3 the pass read the object under: a version a delete took since holds no hash, and gets
// no bytes.
const writeRowBytes = `update artifact_versions set content = $2 where id = $1 and content is null and sha256 = $3`

// RestoreRows is the rollback: it reads every file version whose bytes have left Postgres back
// from store, verified against the row's hash, and writes the bytes into the row, in one update
// that fills only a row still empty that still holds the hash it read (writeRowBytes). Once it has
// run, a server with no store configured, or an image from before the store existed, serves every
// file from its row again; the objects stay in the bucket, and a later BackfillRows moves the rows
// out once more. A row whose object is missing or wrong is named and passed over, unless the row
// no longer holds the hash when it is read again: a row a delete took since its read is passed
// over and counted as no failure, its object gone or going with the delete.
func RestoreRows(ctx context.Context, pool Querier, store Store, out io.Writer, options PassOptions) (PassReport, error) {
	release, err := acquire(ctx, pool)
	if err != nil {
		return PassReport{}, err
	}
	defer release()
	var report PassReport
	var cursor *fileVersion
	for {
		version, _, err := nextVersion(ctx, pool, cursor, "v.content is null and v.sha256 is not null", false)
		if err != nil {
			return report, err
		}
		if version == nil {
			return report, nil
		}
		cursor = version
		body, err := ReadAll(ctx, store, *version.sha)
		if err != nil {
			if stop := report.failWhereHeld(ctx, pool, out, version.id, *version.sha, err); stop != nil {
				return report, stop
			}
			continue
		}
		options.betweenReadAndWrite(ctx, version.id)
		tag, err := pool.Exec(ctx, writeRowBytes, version.id, body, *version.sha)
		if err != nil {
			return report, fmt.Errorf("version %s: write bytes back: %w", version.id, err)
		}
		if tag.RowsAffected() == 0 {
			// Filled by another run since the read, or deleted: nothing to restore either way.
			continue
		}
		report.Done++
		report.Bytes += int64(len(body))
		fmt.Fprintf(out, "restored version %s (%s, %d bytes)\n", version.id, *version.sha, len(body))
	}
}

// VerifyRows reads back every file version whose bytes have left Postgres and checks each object
// against the row's hash, changing nothing. A row still holding its bytes is not checked here;
// BackfillRows checks it when it moves it. A row whose object is missing or wrong is read again
// before it counts as a failure: a row a delete took since the listing no longer holds the hash,
// its object gone or going with the delete, and is passed over as no failure.
func VerifyRows(ctx context.Context, pool Querier, store Store, out io.Writer, options PassOptions) (PassReport, error) {
	rows, err := pool.Query(ctx, `
		select v.id::text, v.sha256
		from artifact_versions v
		where v.markdown is null and v.content is null and v.sha256 is not null
		order by v.created_at, v.id
	`)
	if err != nil {
		return PassReport{}, fmt.Errorf("list the versions to verify: %w", err)
	}
	// Collected before any object is read, so no connection is held while the store answers.
	type version struct{ id, sha string }
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (version, error) {
		var v version
		return v, row.Scan(&v.id, &v.sha)
	})
	if err != nil {
		return PassReport{}, fmt.Errorf("list the versions to verify: %w", err)
	}
	var report PassReport
	for _, r := range pending {
		options.betweenReadAndWrite(ctx, r.id)
		if err := Verify(ctx, store, r.sha); err != nil {
			if stop := report.failWhereHeld(ctx, pool, out, r.id, r.sha, err); stop != nil {
				return report, stop
			}
			continue
		}
		report.Done++
	}
	return report, nil
}
