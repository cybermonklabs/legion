package files

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
)

// RemovalsOwedChannel is the Postgres notification channel an owed removal of an object announces
// itself on at commit: the row trigger artifact_object_removals_owed_notify (migration
// 20261201174912_artifact_object_removals) notifies it for each insert of an
// artifact_object_removals row, and for each update of the row's owed_at or removed_at that
// leaves it owed (removed_at null), whichever build or command wrote it. It is the channel whose
// pglisten.Hub wake the server passes to the removal pass, so the pass runs after the commit of
// each delete that owes a removal. An update that names neither column, the record of a failed
// try (tried_at, last_error), announces nothing.
const RemovalsOwedChannel = "dispatch_object_removals_owed"

// HashLockNamespace is the first key of the lock of an object's hash ("FILE"), its second the
// hash's hashtext (LockHash). It is the two-key form, which Postgres keeps apart from the
// single-key locks (a document's room, docs' lockDocumentRoom, among them), and no other family of
// the module's two-key locks takes this first key (duty.leaseNamespace's comment lists them). It
// is exported so a test reads the lock out of pg_locks by the keys LockHash takes it with.
const HashLockNamespace int32 = 0x46494C45

// lockHash is the statement LockHash sends: a transaction advisory lock, HashLockNamespace and
// the hash's hashtext. It names what it takes file_hash_lock and spells its key's text type, as
// the owner lock statements do (store's ownerLock), so a session waiting on it is told apart in
// pg_stat_activity from a wait on a project's copy lock (docs.projectCopiesLock), which takes the
// same two-key form, and no scan of this module's SQL mistakes one for the other: the copy-lock
// guard (api's TestCopyLockComesBeforeEveryPendingRowAndEvent) finds the copy lock by its
// statement.
const lockHash = `select pg_advisory_xact_lock($1, hashtext($2::text)) as file_hash_lock`

// LockHash takes, in tx, the lock of the object stored under sha, held until tx ends. It is how
// an upload of the hash (KeepForUpload), the removal pass (RemovalPass) and the backfill's move of
// a row holding it (BackfillRows) take turns on the object: the pass deletes the object only
// while it holds the lock, and an upload that holds it reads whether a removal of the hash
// stands, so the two never interleave between that read and the upload's commit. Two hashes whose
// hashtext is the same only wait for each other. It is a statement of its own, and the reads it
// guards are made in the statements after it: under READ COMMITTED a statement's snapshot is
// taken before the lock's wait, so a read in the lock's own statement would miss what the
// transaction it waited for committed.
//
// Lock order. Each actor takes the locks it needs of these in one order: an owner's lock, an
// object's hash lock, a version's row, then a hash's row of artifact_object_removals (its owed
// row). An upload holds its owner's lock, then the hash lock, then the owed row (KeepForUpload);
// the removal pass holds the hash lock, then the owed row, and takes no owner's lock; the
// backfill's move holds the hash lock, then the version's row, then the owed row; and a delete of
// a file holds its owner's lock, then its versions' rows, then the owed rows of the hashes it
// cleared, in sha256 order (OweRemovals), and takes no hash lock. So no cycle can form: an actor
// that waits for a lock holds only locks earlier in that order, and the holder it waits for goes
// on to take only locks later in it, never one the waiter holds. Where one actor takes more than
// one lock of a kind, two such actors cannot cross: each takes one hash lock at most; a delete
// takes its own file's versions' rows under that file's owner's lock, and the backfill one row;
// and a delete takes its owed rows in sha256 order. The pass holds the owed row across its delete
// of the object, which is bounded by WriteTimeout, and that is the cost: a delete that owes the
// same hash meanwhile waits for it, holding its owner's lock.
func LockHash(ctx context.Context, tx pgx.Tx, sha string) error {
	if _, err := tx.Exec(ctx, lockHash, HashLockNamespace, sha); err != nil {
		return fmt.Errorf("take the lock of file %s: %w", sha, err)
	}
	return nil
}

// oweRemovals owes the removal of each distinct hash of $1, in sha256 order: a new row, owed now,
// or the row of a hash already owed or already removed, owed again from now (its removed_at
// cleared), which the trigger announces (RemovalsOwedChannel).
const oweRemovals = `
	insert into artifact_object_removals (sha256)
	select distinct sha256 from unnest($1::text[]) as owed (sha256) order by sha256
	on conflict (sha256) do update set owed_at = now(), removed_at = null`

// OweRemovals owes, in tx, the removal of the object of each hash in hashes: the removal pass
// deletes a hash's object once no row of artifact_versions holds the hash. The delete of a file
// owes the hashes its tombstones cleared in the transaction that writes them, queued in its
// write phase after them (QueueOweRemovals), so the pass, which waits for that commit on the
// hash's owed row, reads the tombstones committed; the backfill calls it for a row a delete took
// since its read, once it has tried to put the row's object, whether or not the store says the
// Put worked (BackfillRows). A hash a pass already removed is owed again, since the object may
// have been written back since.
//
// It takes no hash lock, and takes the owed rows in sha256 order, whatever order hashes is in, so
// two deletes that owe the same hashes wait for each other in no cycle (LockHash, "Lock order").
// Its cost: a delete that owes a hash a pass is removing waits for that pass's commit, holding
// its owner's lock, for at most the pass's bounded store delete (WriteTimeout).
func OweRemovals(ctx context.Context, tx pgx.Tx, hashes []string) error {
	if len(hashes) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, oweRemovals, hashes); err != nil {
		return fmt.Errorf("owe the removal of %d files' objects: %w", len(hashes), err)
	}
	return nil
}

// QueueOweRemovals is OweRemovals for a transaction that runs in two phases, whose read phase
// writes nothing: it hands queue the statement OweRemovals sends, with hashes, for the write
// phase, as KeepForUpload hands its own. The delete of a file or of one version (the api
// package's deleteFileAs and removeArtifactVersion) queues it on its ledger (queueExec) after its
// tombstones, so the owed rows are taken after the versions' rows, in sha256 order, as the lock
// order says (LockHash). It queues nothing for no hash, and calls queue at most once.
func QueueOweRemovals(hashes []string, queue func(sql string, args ...any) error) error {
	if len(hashes) == 0 {
		return nil
	}
	return queue(oweRemovals, hashes)
}

// removalStands reads whether a removal of the hash $1 stands, owed or removed. KeepForUpload
// reads it in a statement after the hash lock's.
const removalStands = `select exists (select from artifact_object_removals where sha256 = $1)`

// clearRemoval deletes the removal of the hash $1, owed or removed: the write KeepForUpload queues
// once it has put the object again, and the pass's delete of a removal a live version made moot.
const clearRemoval = `delete from artifact_object_removals where sha256 = $1`

// ErrStoreFailed is what KeepForUpload's error matches (errors.Is) when the file store failed to
// put the object again, as the upload route's first Put can fail: the caller refuses the upload
// as it refuses that one (FILE_STORE_UNAVAILABLE). Any other error is the database's or queue's.
// The store's own error is wrapped beside it.
var ErrStoreFailed = errors.New("the file store did not accept the object")

// KeepForUpload makes the object of an upload's file stand when the upload's version commits. The
// upload of a file or an image to a store puts its object before its transaction (U1), with no
// lock held, and a removal pass can delete that object before the transaction commits the version
// that names it (U2): the pass reads no live version of the hash, since the version is not
// committed yet. So U2 calls this in its transaction's read phase, after its owner's lock and
// before the insert of its version, with tx that transaction: it takes the hash's lock
// (LockHash), which it then holds to its commit, and reads in a statement of its own whether a
// removal of the hash stands, owed or removed (removalStands). Where none stands, no pass can
// have deleted the object since U1 (a removed row is kept for 24 hours, and U1 and U2 are seconds
// apart), and none can before the commit, since a pass takes the same lock. Where one stands, it
// puts body under sha again in store (Put writes nothing where the store holds the object) and
// hands queue the delete of that removal's row, for the transaction's write phase, so the commit
// leaves the hash's object in the store and no removal of it standing.
//
// queue is the write phase the delete goes in, the caller's ledger (the api package's queueExec),
// since the read phase writes nothing; it is called at most once. store is the upload's: an
// upload with no store writes no object and calls none of this. A Put that fails answers an error
// ErrStoreFailed matches, so no committed row names a missing object, and the caller refuses
// the upload. The cost, on this path alone, which only an upload of a hash a delete owes takes:
// the transaction holds its owner's lock across one store write, bounded by WriteTimeout. The
// lock order is LockHash's.
func KeepForUpload(ctx context.Context, tx pgx.Tx, store Store, sha, mime string, body []byte, queue func(sql string, args ...any) error) error {
	if err := LockHash(ctx, tx, sha); err != nil {
		return err
	}
	var stands bool
	if err := tx.QueryRow(ctx, removalStands, sha).Scan(&stands); err != nil {
		return fmt.Errorf("read whether the removal of file %s stands: %w", sha, err)
	}
	if !stands {
		return nil
	}
	if err := store.Put(ctx, sha, mime, body); err != nil {
		return fmt.Errorf("%w: put file %s again over its removal: %w", ErrStoreFailed, sha, err)
	}
	return queue(clearRemoval, sha)
}

// RemovalPeriod is the time from one removal pass to the next when nothing wakes it (Pass's
// answer): an owed removal whose wake was missed, one a failed try left owed and one the fleet
// gate held are each tried again within it.
const RemovalPeriod = 5 * time.Minute

// removedKept is how long a removed row stays before a pass deletes it: long enough that an
// upload whose object was put before the removal and whose version commits after it, seconds
// later, finds the row (KeepForUpload).
const removedKept = 24 * time.Hour

// The statements of a pass. owedRemovals lists the owed hashes with no lock, oldest owed first;
// each is then settled in a transaction of its own, under the hash's lock: claimRemoval takes its
// row if it is still owed, versionHoldsHash reads whether a row of artifact_versions holds the
// hash (a deleted version holds none; artifact_versions_sha256 serves it), clearRemoval deletes
// a removal a live version made moot, markRemoved is P3, the mark of the object removed, and
// recordFailedRemoval records a failed try in tried_at and last_error alone, which the trigger
// does not announce, so a failed try wakes no pass. pruneRemoved deletes the removed rows older
// than $1 seconds, passing over a row another transaction holds (an upload deleting it, a delete
// owing it again), so it never waits on a lock and takes no rows in an order another actor could
// cross; a later pass deletes that row.
const (
	owedRemovals = `
		select sha256 from artifact_object_removals where removed_at is null order by owed_at, sha256`
	claimRemoval = `
		select 1 from artifact_object_removals where sha256 = $1 and removed_at is null for update`
	versionHoldsHash    = `select exists (select from artifact_versions where sha256 = $1)`
	markRemoved         = `update artifact_object_removals set removed_at = now() where sha256 = $1`
	recordFailedRemoval = `update artifact_object_removals set tried_at = now(), last_error = $2 where sha256 = $1`
	pruneRemoved        = `
		delete from artifact_object_removals where sha256 in (
			select sha256 from artifact_object_removals
			where removed_at < now() - make_interval(secs => $1)
			for update skip locked)`
)

// RemovalDB is the slice of a database pool the removal pass runs on: what *store.Pool and a
// test's pool offer, named here so this package depends on no store.
type RemovalDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RemovalPass deletes the object of each hash a delete owes once no version holds the hash
// (OweRemovals), one hash at a time. A server process with a file store runs it, as a woken loop
// (duty.RunWoken, with Pass as the loop's pass and no lease: the hash lock keeps two passes apart
// on one hash), woken on RemovalsOwedChannel. A process with no store runs none, so a pass with no
// Store is a programming error, as one with no EarlierBuild is: Pass panics on either.
//
// For each owed hash, in one transaction: the hash's lock first (LockHash), then the owed row,
// for update, passing over a row that is gone or already removed; then the fleet gate
// (EarlierBuild), read in that transaction, so a process of an earlier build that registered
// since the pass began is seen; then whether a version holds the hash. Where one does, the
// removal is moot: the owed row is deleted and no object is. Where none does (P1), the object is
// deleted from the store (P2), within WriteTimeout on a context of its own, and the row is marked
// removed (P3), then committed. A delete the store fails leaves the row owed, records the try in
// tried_at and last_error, and writes one error line naming the hash and the error; the next pass
// tries it again. The lock order and its cost, a delete that owes the same hash waiting for the
// pass's bounded store delete, are LockHash's.
type RemovalPass struct {
	// DB is the database of the owed removals and the versions.
	DB RemovalDB
	// Store is the file store whose objects the pass deletes. It must be set.
	Store Store
	// EarlierBuild is the fleet gate: whether a process of a build that does not take part in
	// the removal, whose upload takes no hash lock (KeepForUpload), is in the fleet, read on the
	// hash's transaction tx. While it answers true the pass deletes nothing and leaves every row
	// owed, to be tried at its next run. It must be set: cmd/dispatch sets
	// processes.EarlierFileRemoval, which this package does not import, since processes imports
	// store and this package depends on no store.
	EarlierBuild func(ctx context.Context, tx pgx.Tx) (bool, error)
	// Clock is the time of Pass's answer and of the bound of the store's delete: clock.Real when
	// nil, and production runs on the real clock.
	Clock clock.Clock
	// Logger is where the pass writes its error lines; nil is the default logger as it is when
	// the line is written.
	Logger *slog.Logger
	// AfterP1, AfterP2 and BeforeP3Commit, when set, are called on the pass's goroutine with the
	// hash's transaction and the hash: after P1, the read that found no version holding the hash;
	// after P2, the store's delete of its object, when it succeeded; and after P3, the mark of
	// the row removed, before the commit. The transaction holds the hash's lock and its owed row
	// throughout. Production leaves them nil: a test stops the pass between its steps with them,
	// and reads what waits on its locks through tx.
	AfterP1        func(ctx context.Context, tx pgx.Tx, sha string)
	AfterP2        func(ctx context.Context, tx pgx.Tx, sha string)
	BeforeP3Commit func(ctx context.Context, tx pgx.Tx, sha string)
}

// Pass is one run of the removal pass, duty.WokenLoop's Pass: it reads the owed hashes with no
// lock, settles each in a transaction of its own (remove), deletes the removed rows older than 24
// hours, and answers RemovalPeriod on from now, when it runs again with no wake. A hash it cannot
// settle for a failure of the database or the gate is written to the log and left owed, and the
// pass goes on to the next; a cancelled ctx ends the pass with nothing logged.
func (p *RemovalPass) Pass(ctx context.Context) (next time.Time) {
	if p.Store == nil || p.EarlierBuild == nil {
		panic("files: a RemovalPass runs only with a Store and an EarlierBuild gate")
	}
	next = p.clock().Now().Add(RemovalPeriod)
	rows, err := p.DB.Query(ctx, owedRemovals)
	var hashes []string
	if err == nil {
		hashes, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		if ctx.Err() == nil {
			p.log().Error("dispatch: read the owed removals of files' objects", "error", err)
		}
		return next
	}
	for _, sha := range hashes {
		if ctx.Err() != nil {
			return next
		}
		if err := p.remove(ctx, sha); err != nil && ctx.Err() == nil {
			p.log().Error("dispatch: settle the owed removal of a file's object", "sha256", sha, "error", err)
		}
	}
	if ctx.Err() != nil {
		return next
	}
	if _, err := p.DB.Exec(ctx, pruneRemoved, removedKept.Seconds()); err != nil && ctx.Err() == nil {
		p.log().Error("dispatch: delete the removed rows of files' objects", "error", err)
	}
	return next
}

// remove settles the owed removal of sha in one transaction, as RemovalPass says. It answers nil
// where the row is gone or removed, where the gate holds the removal, where a version holds the
// hash, and where the store failed the delete, which it records and logs itself; any other error
// is the database's or the gate's, and leaves the row as it was.
func (p *RemovalPass) remove(ctx context.Context, sha string) error {
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := LockHash(ctx, tx, sha); err != nil {
		return err
	}
	var claimed int
	switch err := tx.QueryRow(ctx, claimRemoval, sha).Scan(&claimed); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("take the owed removal: %w", err)
	}
	earlier, err := p.EarlierBuild(ctx, tx)
	if err != nil {
		return err
	}
	if earlier {
		return nil
	}
	var held bool
	if err := tx.QueryRow(ctx, versionHoldsHash, sha).Scan(&held); err != nil {
		return fmt.Errorf("read whether a version holds the hash: %w", err)
	}
	if held {
		if _, err := tx.Exec(ctx, clearRemoval, sha); err != nil {
			return fmt.Errorf("delete the removal a version holds the hash of: %w", err)
		}
		return tx.Commit(ctx)
	}
	if p.AfterP1 != nil {
		p.AfterP1(ctx, tx, sha)
	}
	deleteCtx, cancel := p.clock().WithTimeout(ctx, WriteTimeout)
	deleteErr := p.Store.Delete(deleteCtx, sha)
	cancel()
	if deleteErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := tx.Exec(ctx, recordFailedRemoval, sha, deleteErr.Error()); err != nil {
			return fmt.Errorf("record the failed delete (%v): %w", deleteErr, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit the failed delete (%v): %w", deleteErr, err)
		}
		p.log().Error("dispatch: delete a file's object no version holds", "sha256", sha, "error", deleteErr)
		return nil
	}
	if p.AfterP2 != nil {
		p.AfterP2(ctx, tx, sha)
	}
	if _, err := tx.Exec(ctx, markRemoved, sha); err != nil {
		return fmt.Errorf("mark the object removed: %w", err)
	}
	if p.BeforeP3Commit != nil {
		p.BeforeP3Commit(ctx, tx, sha)
	}
	return tx.Commit(ctx)
}

// clock is the pass's Clock, or the real clock when it has none.
func (p *RemovalPass) clock() clock.Clock {
	if p.Clock == nil {
		return clock.Real()
	}
	return p.Clock
}

// log is the pass's Logger, or the default logger as it is now when it has none.
func (p *RemovalPass) log() *slog.Logger {
	if p.Logger == nil {
		return slog.Default()
	}
	return p.Logger
}
