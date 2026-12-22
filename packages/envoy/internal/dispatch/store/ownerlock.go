package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OwnerLockNamespace is the first key of every owner lock ("OWNR"). Postgres keeps the two-key
// advisory key space apart from the single-key one, and within it the other namespaces of this
// module are the copy locks' (docs.copiedAsksLockNamespace, "COPY"), the duty leases'
// (duty.leaseNamespace, "LOOP"), a conditional edit's admission's
// (docs.conditionalEditQueueLockNamespace, "QUEU"), the API's test
// hooks' (api.testHookLockNamespace, "HOOK"), the API's person marks locks'
// (api.personMarksLockNamespace, "MARK"), the HNSW freeze backend's work guard
// (hnswfreeze.WorkNamespace, "FRZE") and the hashtext of a name (the dependency locks), none of
// which is this value, so an owner lock never waits on one of those whatever its owner hashes to.
// It is exported, with LockKey, so a test reads an owner's lock out of pg_locks by the keys this
// file takes it with rather than by spelling them again (api/files_test.go).
const OwnerLockNamespace int32 = 0x4F574E52

// OwnerLockProtocol is the owner lock protocol this build registers in server_processes
// (owner_lock_protocol, migration 20261115100924_server_processes_owner_lock_protocol;
// processes.Register) and names in the dashboard_builds row it publishes (migration
// 20261115200014_owner_lock_legacy_gate; dashboard.Publish): 1, a build that serialises an
// owner's writers on its advisory lock (LockOwner) and takes the owner's row only in its write
// phase. Both inserts refuse a build whose row reads the column's default, 0 (migration
// 20261221082654_owner_lock_gate_retired).
const OwnerLockProtocol = 1

// OwnerLockLegacyWindow is how long after its last heartbeat a server_processes row of an earlier
// build counts in the fleet reads processes.EarlierLegionIntake and
// processes.EarlierKeywordSpecVectors make, unless it is deregistered first. A heartbeat outside
// this window stops counting without a prune. The window equals processes.PruneAge, declared in
// two packages only because this one cannot import processes
// (processes.TestTheOwnerLockLegacyWindowIsThePruneAge).
const OwnerLockLegacyWindow = 10 * time.Minute

type OwnerKind string

const (
	OwnerIssue    OwnerKind = "issue"
	OwnerArtifact OwnerKind = "artifact"
	OwnerProject  OwnerKind = "project"
)

type Owner struct {
	Kind OwnerKind
	Key  string
}

func IssueOwner(key string) Owner { return Owner{Kind: OwnerIssue, Key: key} }

func ArtifactOwner(id string) Owner { return Owner{Kind: OwnerArtifact, Key: id} }

func ProjectOwner(key string) Owner { return Owner{Kind: OwnerProject, Key: key} }

// OwnerOf is the owner of a row that names the issue it belongs to, the document it belongs to, or
// neither: the issue when it names one, since an issue owns its document and every comment, ask
// and message under it, and otherwise the document, which owns the comments and asks on a document
// no issue owns. A row naming neither has no owner and nil is returned, a direct message among
// them, whose conversation is no owner. The rule is one rule, so every reader and writer of such a
// row takes the same lock (refs.sourceOwner).
func OwnerOf(issueKey, artifactID *string) *Owner {
	switch {
	case issueKey != nil:
		owner := IssueOwner(*issueKey)
		return &owner
	case artifactID != nil:
		owner := ArtifactOwner(*artifactID)
		return &owner
	}
	return nil
}

// LockKey is the text whose hashtext is the lock's second key: `<kind>:<key>`, the same spelling
// the event broker orders owners by. It is exported, with OwnerLockNamespace, for a test that
// reads an owner's lock out of pg_locks (api/files_test.go).
func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

// OwnerLocker is what an owner lock runs on: a transaction, or a savepoint of one, whose rollback
// gives back the locks taken under it. The pool satisfies it too, for a try that holds its lock
// only for its own statement. LockOwnersAndRead sends a batch on a transaction.
type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// The owner lock statements. Each names what it calls owner_lock and spells its keys' text type,
// so a session waiting on one is told apart in pg_stat_activity from a wait on the copy lock
// (docs.projectCopiesLock), and no scan of this module's SQL mistakes one for the other.
//
// A read phase calls public.owner_lock with the namespace and the owners' lock keys. The last two
// arguments are unused; the function still accepts them for the previous release. Exclusive and
// shared take every key once in hash order; try returns the keys it took in the order given.
//
// QueueLockOwner takes again a lock the transaction already holds in its write phase.
const (
	ownerLock        = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	ownersLock       = `select locked_key from public.owner_lock('exclusive', $1, $2::text[], 0, 0) as owner_lock`
	ownersLockShared = `select locked_key from public.owner_lock('shared', $1, $2::text[], 0, 0) as owner_lock`
	ownersTryLock    = `select locked_key from public.owner_lock('try', $1, $2::text[], 0, 0) as owner_lock`
)

// ownerLockLevel holds the statement and error wording for each read-phase advisory lock.
// At a level that skips, the statement returns only the keys whose locks it took.
type ownerLockLevel struct {
	statement string
	skips     bool
	named     string
}

var (
	ownerLockExclusive = &ownerLockLevel{statement: ownersLock}
	ownerLockShared    = &ownerLockLevel{statement: ownersLockShared, named: " for share"}
	ownerLockTry       = &ownerLockLevel{statement: ownersTryLock, skips: true, named: " without waiting"}
)

// failed is err, the failure of level's owner lock statement for owners, naming what it locked.
func (level *ownerLockLevel) failed(owners []Owner, err error) error {
	if len(owners) == 1 {
		return fmt.Errorf("lock %s %s%s: %w", owners[0].Kind, owners[0].Key, level.named, err)
	}
	return fmt.Errorf("lock owners %v%s: %w", lockKeys(owners), level.named, err)
}

// scan runs the lock statement to its end and returns the owners whose locks it took.
func (level *ownerLockLevel) scan(rows pgx.Rows, owners []Owner, keys []string) ([]Owner, error) {
	if !level.skips {
		rows.Close()
		return owners, rows.Err()
	}
	defer rows.Close()
	byKey := make(map[string]Owner, len(owners))
	for index, owner := range owners {
		byKey[keys[index]] = owner
	}
	var held []Owner
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		held = append(held, byKey[key])
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return held, nil
}

// LockOwner takes owner's lock: a transaction advisory lock, exclusive, held until the transaction
// ends. It is Dispatch's per-owner serialization. Every transaction that writes an owner's
// collaboration rows, its own row or anything a write to the owner decides on takes it before it
// reads what that decision rests on, so writers of one owner run one at a time, as they did under
// the owner row's `for no key update`; unlike that row lock it assigns the transaction no
// transaction id, so a transaction holds one only from its first write on.
//
// The lock and the read it guards must be separate statements. Under READ COMMITTED a statement's
// snapshot is taken when it starts, before it waits, so a statement that both took this lock and
// read the owner (`select pg_advisory_xact_lock(...), closed_at from issues ...`) would read the
// row as it stood before the wait and miss a close the lock's previous holder committed meanwhile.
// The statement after the lock takes a fresh snapshot, which holds every commit of that holder.
// LockOwnerAndRead sends the two in one round trip.
//
// A transaction that locks several owners takes them all through LockOwners, which orders them by
// lock key. Taking the lock again in the transaction that holds it returns at once.
func LockOwner(ctx context.Context, q OwnerLocker, owner Owner) error {
	return LockOwners(ctx, q, owner)
}

// LockOwners takes the locks of every owner in owners (LockOwner) in one statement, sorted and
// deduplicated by the lock's key rather than by the owner's name: two owners whose names hash to
// the same key share one lock, and ordering by name could take that lock before a third owner's in
// one transaction and after it in another, a cycle Postgres breaks with `deadlock detected`. Sorted
// by key, every transaction takes any two keys in the same order. As with LockOwner, the reads the
// locks guard come in statements after this one.
func LockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockExclusive, owners, nil)
	return err
}

// lockOwnersAt takes the advisory locks of owners at level in one statement. When read is not
// nil, it runs as the next statement in the same batch, under the locks but without another
// round trip.
//
// Inside a held transaction (Pool.BeginHolding) a lock that waits is first checked against the
// hold (heldOwners.admit), and one that would make the hold no prefix of the transaction's lock
// calls is refused with ErrHoldIncomplete before it sends anything.
func lockOwnersAt(ctx context.Context, q OwnerLocker, level *ownerLockLevel, owners []Owner, read *guardedRead) ([]Owner, error) {
	if err := admitHeld(ctx, level, owners); err != nil {
		return nil, level.failed(owners, err)
	}
	keys := lockKeys(owners)
	var (
		rows    pgx.Rows
		results pgx.BatchResults
		err     error
	)
	if read == nil {
		rows, err = q.Query(ctx, level.statement, OwnerLockNamespace, keys)
	} else {
		batch := &pgx.Batch{}
		batch.Queue(level.statement, OwnerLockNamespace, keys)
		batch.Queue(read.sql, read.args...)
		results = q.SendBatch(ctx, batch)
		rows, err = results.Query()
	}
	var held []Owner
	if err == nil {
		held, err = level.scan(rows, owners, keys)
	}
	if err != nil {
		if read != nil {
			results.Close()
		}
		return nil, level.failed(owners, err)
	}
	if read != nil {
		err = read.scan(results)
	}
	return held, err
}

// heldOwnerTransaction is ctx's tracker while ctx's caller is inside a held transaction
// (BeginHolding stores its hold's owners there from its begin to its end, a hold of keys alone
// included), and nil otherwise: a transaction no hold began, or a context the pool does not track.
// A savepoint of the held transaction carries the same context, and so the same answer.
func heldOwnerTransaction(ctx context.Context) *heldState {
	tracker := trackedBy(ctx)
	if tracker == nil || tracker.owners.Load() == nil {
		return nil
	}
	return tracker
}

// LockOwnerAndRead takes owner's lock (LockOwner) and then runs read with args, the statement the
// lock guards, scanning its one row into dest. The two go in one batch, one round trip, and stay
// two statements: the server starts read, taking its snapshot, only once the lock is granted, so
// read sees every commit of the lock's previous holder. A session waiting on the lock shows the
// lock's statement (owner_lock) in pg_stat_activity. The lock's failure is wrapped as LockOwner
// wraps it; read's comes back as Scan returned it, pgx.ErrNoRows included.
func LockOwnerAndRead(ctx context.Context, tx pgx.Tx, owner Owner, read string, args []any, dest ...any) error {
	return LockOwnersAndRead(ctx, tx, []Owner{owner}, read, args, dest...)
}

// LockOwnersAndRead is LockOwnerAndRead for the locks of several owners, taken as LockOwners takes
// them, in one statement ahead of read.
func LockOwnersAndRead(ctx context.Context, tx pgx.Tx, owners []Owner, read string, args []any, dest ...any) error {
	_, err := lockOwnersAt(ctx, tx, ownerLockExclusive, owners, &guardedRead{sql: read, args: args, dest: dest})
	return err
}

// guardedRead is the read a read-phase owner lock guards when the lock sends it
// (LockOwnersAndRead): its statement and arguments, and what its one row is scanned into.
type guardedRead struct {
	sql  string
	args []any
	dest []any
}

// scan scans read's row, the next result of results, into its destinations and closes results.
// Its failure comes back as Scan returned it, pgx.ErrNoRows included.
func (read *guardedRead) scan(results pgx.BatchResults) error {
	err := results.QueryRow().Scan(read.dest...)
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	return err
}

// QueueLockOwner queues owner's lock (LockOwner) on a write phase's batch, for a statement after it
// in the same batch that the lock guards: a write that takes its owner's lock again where the
// transaction took it in its read phase, which returns at once. Its failure is wrapped as
// LockOwner wraps it.
func QueueLockOwner(b *WriteBatch, owner Owner) {
	b.Queue(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), ownerLock, OwnerLockNamespace, owner.LockKey())
}

// lockKeys is each owner's lock key, in owners' order.
func lockKeys(owners []Owner) []string {
	keys := make([]string, len(owners))
	for index, owner := range owners {
		keys[index] = owner.LockKey()
	}
	return keys
}

// OwnersLockShared is the statement LockOwnersShared runs, exported so a test can watch for a
// session waiting on it in pg_stat_activity (api/inbox_dismiss_race_test.go).
const OwnersLockShared = ownersLockShared

// OwnerLockStatement is the statement LockOwner and LockOwners run in a read phase, for one owner
// or several, exported so a test can find a session waiting on it in pg_stat_activity
// (cmd/dispatch/shutdown_test.go).
const OwnerLockStatement = ownersLock

// LockOwnersShared takes the locks of every owner in owners in shared mode, in one statement. A
// shared lock conflicts with LockOwner's exclusive one exactly as `for share` conflicted with the
// writers' `for no key update` on the owner row, and not with another shared one: a transaction
// that writes only rows every owner writer orders itself against, and must not interleave with
// one (the Inbox's Mark all read and its dismissal, api's lockInboxReadOwners), waits for the
// writer that holds the owner and holds off the next one. The reads it guards come in statements
// after this one, as LockOwner's do. The owners are sorted and deduplicated by the lock's key as
// LockOwners sorts them, so a transaction taking several waits for them in the one order every
// other transaction does. It runs the same statement however many owners it takes, so a session
// waiting on it is told apart by the owners it named rather than by its text. No owners means
// no locks.
func LockOwnersShared(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockShared, owners, nil)
	return err
}

// TryLockOwners tries each owner's exclusive lock without waiting and answers, in owners' order,
// the owners whose lock this transaction now holds; an owner another transaction holds is left out.
// It is the advisory form of `for no key update skip locked`: a background pass takes the owners
// nobody is writing and leaves the rest. As with LockOwner, what the pass reads of an owner it took
// is read in a statement after this one. Run on the pool, outside a transaction, a lock it takes is
// released when its statement ends, which makes it a probe of whether anyone holds the owner.
func TryLockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) ([]Owner, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	return lockOwnersAt(ctx, q, ownerLockTry, owners, nil)
}

// OwnerTry is what TryOwnerLocks answers of the owners it tried, each in one of three lists, in
// owners' order: Taken, the owners this transaction now holds as LockOwners would hold them;
// Locked, those whose advisory lock another transaction holds; and Rows, those whose advisory lock
// it took but whose row, beside an earlier build, another transaction holds.
type OwnerTry struct {
	Taken, Locked, Rows []Owner
}

// TryOwnerLocks is TryLockOwners for a writer that waits for a held owner outside its transaction
// and then writes again: it never waits, and answers why each owner it did not take is held. It
// tries the owners' exclusive advisory locks and the owner lock gate in the one statement
// TryLockOwners runs, and beside an earlier build then tries their rows, `for no key update skip
// locked`. An owner whose advisory lock another transaction holds is Locked, which a hold of the
// owner waits for outside any transaction (Pool.BeginHolding). An owner whose row it could not
// take is Rows where the row stands - a writer of that build holds it, which WaitForOwnerRows
// waits for outside any transaction - and Taken where no row stands, which leaves that build's
// writers nothing to hold and LockOwners nothing to wait for. Every lock it took, the advisory
// locks of Rows among them, stays held to the end of the transaction. A writer that took every
// owner then locks them as LockOwners does, which they already are: it waits for nothing.
func TryOwnerLocks(ctx context.Context, q OwnerLocker, owners ...Owner) (OwnerTry, error) {
	if len(owners) == 0 {
		return OwnerTry{}, nil
	}
	keys := lockKeys(owners)
	rows, err := q.Query(ctx, ownerLockTry.statement, ownerLockArgs(keys)...)
	if err != nil {
		return OwnerTry{}, ownerLockTry.failed(owners, err)
	}
	advisory, legacy, err := ownerLockTry.scan(rows, owners, keys)
	if err != nil {
		return OwnerTry{}, ownerLockTry.failed(owners, err)
	}
	var try OwnerTry
	for _, owner := range owners {
		if !slices.Contains(advisory, owner) {
			try.Locked = append(try.Locked, owner)
		}
	}
	if !legacy || len(advisory) == 0 {
		try.Taken = advisory
		return try, nil
	}
	taken, rowsHeld, err := tryOwnerRows(ctx, q, advisory, false)
	if err != nil {
		return OwnerTry{}, err
	}
	try.Taken, try.Rows = taken, rowsHeld
	return try, nil
}

// ownerLockSharedTry is the level a held transaction tries the rows of owners it holds shared at
// (tryOwnerRows): `for share skip locked`, the row lock LockOwnersShared takes beside an earlier
// build, without waiting.
var ownerLockSharedTry = &ownerLockLevel{
	rowLocks: map[OwnerKind]string{
		OwnerArtifact: ownerRowsArtifacts + " for share skip locked",
		OwnerIssue:    ownerRowsIssues + " for share skip locked",
		OwnerProject:  ownerRowsProjects + " for share skip locked",
	},
	skips: true,
	named: " for share without waiting",
}

// tryOwnerRows tries the rows of owners, whose advisory locks q's transaction holds, beside an
// earlier build, as LockOwners takes them (`for no key update`) or, shared, as LockOwnersShared
// does (`for share`), without waiting, and answers, in owners' order, the owners whose row it now
// holds or which no row stands for (taken), and those whose row another transaction holds (held).
// A row another transaction is deleting still stands until that delete commits, so it is held.
func tryOwnerRows(ctx context.Context, q OwnerLocker, owners []Owner, shared bool) (taken, held []Owner, err error) {
	level := ownerLockTry
	if shared {
		level = ownerLockSharedTry
	}
	rowsTaken, err := lockOwnerRows(ctx, q, level, owners, nil)
	if err != nil {
		return nil, nil, err
	}
	var skipped []Owner
	for _, owner := range owners {
		if !slices.Contains(rowsTaken, owner) {
			skipped = append(skipped, owner)
		}
	}
	if len(skipped) == 0 {
		return owners, nil, nil
	}
	standing, err := ownerRowsStanding(ctx, q, skipped)
	if err != nil {
		return nil, nil, err
	}
	for _, owner := range owners {
		if key, ok := owner.rowKey(); ok && standing[Owner{Kind: owner.Kind, Key: key}] {
			held = append(held, owner)
		} else {
			taken = append(taken, owner)
		}
	}
	return taken, held, nil
}

// ownerRowsRead takes no lock: its row statements read each kind's rows without a lock clause, the
// head of every row lock of the kind (ownerLockLevel.rowLocks), grouped as a level's row locks are
// (ownerRowLocks) for ownerRowsStanding.
var ownerRowsRead = &ownerLockLevel{
	rowLocks: map[OwnerKind]string{
		OwnerArtifact: ownerRowsArtifacts,
		OwnerIssue:    ownerRowsIssues,
		OwnerProject:  ownerRowsProjects,
	},
}

// ownerRowsStanding is which of owners' rows stand, read with no lock, by kind and row key.
func ownerRowsStanding(ctx context.Context, q OwnerLocker, owners []Owner) (map[Owner]bool, error) {
	standing := make(map[Owner]bool, len(owners))
	for _, lock := range ownerRowLocks(owners, ownerRowsRead) {
		rows, err := q.Query(ctx, lock.statement, lock.keys)
		if err != nil {
			return nil, fmt.Errorf("read %s rows %v: %w", lock.kind, lock.keys, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read %s rows %v: %w", lock.kind, lock.keys, err)
		}
		for _, key := range keys {
			standing[Owner{Kind: lock.kind, Key: key}] = true
		}
	}
	return standing, nil
}

// WaitForOwnerRows waits, outside any transaction of the caller's, for the row of each of owners
// that another transaction holds, as TryOwnerLocks answers them (OwnerTry.Rows): it locks each row
// as LockOwners locks it beside an earlier build, `for no key update`, which waits for that
// build's writers and its Inbox's `for share` alike. Each row is waited for in tries, each one
// transaction of its own that locks that one row and gives it back when it ends, so the
// wait never holds a row while it waits for another (ownerRowWaits), and the rows are waited for
// in the order a transaction takes them. Each try is bounded whole by its own statement_timeout of
// SessionLockTry, or less where the caller's deadline is nearer (waitForOwnerRow). A writer that
// found a row held thus waits for its holder holding nothing, and writes again. It takes a
// connection of the pool only once the caller's transaction has ended (Pool.guard refuses a context
// marked as holding one), and under WithHoldApplicationName the tries show that name.
func WaitForOwnerRows(ctx context.Context, pool *Pool, owners ...Owner) error {
	return waitForOwnerRows(ctx, pool, ownerLockExclusive, owners)
}

// waitForOwnerRows is WaitForOwnerRows at level's row lock: exclusive, `for no key update`, or
// shared, `for share`, the lock a held transaction's shared owner takes beside an earlier build,
// which waits for that build's writers alone. The guard comes first, so a caller whose transaction
// has not ended is refused whatever its owners are.
func waitForOwnerRows(ctx context.Context, pool *Pool, level *ownerLockLevel, owners []Owner) error {
	if err := pool.guard(ctx); err != nil {
		return err
	}
	rows := ownerRowWaits(owners, level)
	if len(rows) == 0 {
		return nil
	}
	conn, err := pool.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	name, _ := ctx.Value(holdNameKey{}).(string)
	for _, row := range rows {
		if err := waitForOwnerRow(ctx, conn, name, row); err != nil {
			return row.failed(err)
		}
	}
	return nil
}

// ownerRowWaits is the row locks of owners at level one row each, in the order a transaction takes
// them (ownerRowLocks): kind by kind in ownerRowKinds' order, and each kind's keys in byte order,
// the order of each row lock's `order by` (a key collated "C", an artifact's canonical id, whose
// text sorts as its uuid does). A statement of one row never locks a row while it waits for the
// next, as a statement of several does, and a try that ends gives back the row it took.
func ownerRowWaits(owners []Owner, level *ownerLockLevel) []ownerRowLock {
	var rows []ownerRowLock
	for _, lock := range ownerRowLocks(owners, level) {
		slices.Sort(lock.keys)
		for _, key := range lock.keys {
			rows = append(rows, ownerRowLock{kind: lock.kind, statement: lock.statement, keys: []string{key}})
		}
	}
	return rows
}

// waitForOwnerRow waits on conn for row, one owner's row, in tries. Each try is a transaction of
// its own that it rolls back: its first round trip begins it and sets its lock_timeout and its
// statement_timeout, both local to it (BeginTry, RowTryBound), and the row statement follows in a
// round trip of its own, so both bounds are in force when that statement is parsed; the try's end
// gives the row back. A row statement can wait on several locks in turn - the table, the tuple
// behind an earlier waiter, then each transaction it finds holding the row, one after another -
// and lock_timeout bounds each of those waits apart, starting again at each; statement_timeout
// runs from the statement's start to its end. Both bounds are SessionLockTry, or what is left
// before ctx's deadline where that is less (at least a millisecond, since 0 turns a bound off), so
// a try ends at its own bound, never at ctx's, which would close the connection. A try that ends at
// either bound (55P03, 57014; a pg_cancel_backend of the try answers 57014 too) took nothing, and
// the next try begins at once, from the back of the row's queue, while ctx lasts. It answers nil
// once a try has taken the row, ctx's own error once ctx has ended, and any other error as it is.
func waitForOwnerRow(ctx context.Context, conn *pgxpool.Conn, name string, row ownerRowLock) error {
	deadline, bounded := ctx.Deadline()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := SessionLockTry
		if bounded {
			left := time.Until(deadline)
			if left <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
			bound = min(bound, left)
		}
		tx, err := BeginTry(ctx, conn, name, RowTryBound, strconv.FormatInt(StatementTimeout(bound).Milliseconds(), 10))
		if err == nil {
			lock := &pgx.Batch{}
			lock.Queue(row.statement, row.keys)
			err = EndTry(ctx, tx, false, conn.SendBatch(ctx, lock).Close())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return nil
		}
		if !TryEndedAtBound(err) {
			return err
		}
	}
}
