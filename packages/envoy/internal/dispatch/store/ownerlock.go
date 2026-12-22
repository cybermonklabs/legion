package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

// lockOwnersAt takes the advisory locks of owners at level in one statement, and tells ctx's
// observer of the take (WithOwnerLockObserver) before the statement and once it has returned.
// When read is not nil, it runs as the next statement in the same batch, under the locks but
// without another round trip.
func lockOwnersAt(ctx context.Context, q OwnerLocker, level *ownerLockLevel, owners []Owner, read *guardedRead) ([]Owner, error) {
	keys := lockKeys(owners)
	var (
		rows     pgx.Rows
		results  pgx.BatchResults
		err      error
		observer OwnerLockObserver
		take     int
	)
	if len(owners) > 0 {
		if observer, _ = ctx.Value(ownerLockObserverKey{}).(OwnerLockObserver); observer != nil {
			take = observer.OwnerLockTaking()
		}
	}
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
	if observer != nil {
		observer.OwnerLockTaken(take, err == nil && len(held) > 0)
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

// OwnerLockObserver hears of each take of an owner lock made on a context that carries it
// (WithOwnerLockObserver), and of each rollback to a savepoint begun on such a context
// (BeginSavepoint), so that it can tell when the transaction may hold a lock: from before a
// take's statement, since a statement taking several keys holds the first while it waits for a
// later one, to where the take lets go of what it took. Its methods run on the goroutine of the
// take or the rollback, which waits for them.
type OwnerLockObserver interface {
	// OwnerLockTaking is called before a take's statement is sent, and answers the take's number,
	// which OwnerLockTaken is called with.
	OwnerLockTaking() (take int)
	// OwnerLockTaken is called once the take's statement has returned. held says the take holds a
	// lock from now on; where it does not, the statement failed, which let go of what it took while
	// it waited, or a try took none.
	OwnerLockTaken(take int, held bool)
	// OwnerLockSavepoint is called as a savepoint begins, and answers its mark, which
	// OwnerLocksRolledBack is called with.
	OwnerLockSavepoint() (mark int)
	// OwnerLocksRolledBack is called once a rollback to the savepoint marked has let go of every
	// owner lock taken since it began. A lock the transaction held before it began stays held.
	OwnerLocksRolledBack(mark int)
}

// ownerLockObserverKey is the context key WithOwnerLockObserver carries its observer under.
type ownerLockObserverKey struct{}

// WithOwnerLockObserver is ctx carrying observer, which hears of each take of an owner lock made
// on ctx: LockOwner, LockOwners, LockOwnerAndRead, LockOwnersAndRead, LockOwnersShared and
// TryLockOwners. QueueLockOwner, which takes again a lock its transaction already holds, tells it
// nothing. A context without one costs a take one lookup.
func WithOwnerLockObserver(ctx context.Context, observer OwnerLockObserver) context.Context {
	return context.WithValue(ctx, ownerLockObserverKey{}, observer)
}

// BeginSavepoint begins a savepoint of tx (pgx.Tx.Begin) under which a take may lock an owner.
// Postgres lets go of the advisory locks taken under a savepoint when a rollback undoes it, so
// where ctx carries an observer (WithOwnerLockObserver), the savepoint's Rollback tells it so.
func BeginSavepoint(ctx context.Context, tx pgx.Tx) (pgx.Tx, error) {
	observer, _ := ctx.Value(ownerLockObserverKey{}).(OwnerLockObserver)
	if observer == nil {
		return tx.Begin(ctx)
	}
	mark := observer.OwnerLockSavepoint()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &observedSavepoint{Tx: savepoint, observer: observer, mark: mark}, nil
}

// observedSavepoint is a savepoint whose rollback BeginSavepoint's observer hears of.
type observedSavepoint struct {
	pgx.Tx
	observer OwnerLockObserver
	mark     int
}

// Rollback rolls the savepoint back and tells the observer. A savepoint that had already ended
// (pgx.ErrTxClosed) tells nothing; one whose rollback failed tells it too, since pgx closes the
// savepoint either way, and a rollback that fails to reach the server leaves no transaction to
// hold a lock.
func (s *observedSavepoint) Rollback(ctx context.Context) error {
	err := s.Tx.Rollback(ctx)
	if !errors.Is(err, pgx.ErrTxClosed) {
		s.observer.OwnerLocksRolledBack(s.mark)
	}
	return err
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
