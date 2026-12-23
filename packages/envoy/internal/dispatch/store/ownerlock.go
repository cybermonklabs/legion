package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// OwnerLockNamespace is the first key of every owner lock, defined in advisorystore.
// It is exported, with LockKey, so a test reads an owner's lock out of pg_locks by the keys this
// file takes it with rather than by spelling them again (api/files_test.go).
const OwnerLockNamespace = advisorystore.OwnerLockNamespace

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

// ownerKinds orders the advisory statements of a lock that waits for owners of several kinds:
// documents, issues, projects. Each statement sorts its kind's keys by hashtext.
var ownerKinds = [...]OwnerKind{OwnerArtifact, OwnerIssue, OwnerProject}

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

// OwnerOfEvent is the owner of an event that names an issue, document or project. An event
// naming none has no lock. The event broker rejects events naming more than one.
func OwnerOfEvent(issueKey, artifactID, projectKey *string) (Owner, bool) {
	if owner := OwnerOf(issueKey, artifactID); owner != nil {
		return *owner, true
	}
	if projectKey != nil {
		return ProjectOwner(*projectKey), true
	}
	return Owner{}, false
}

// LockKey is the text whose hashtext is the lock's second key: `<kind>:<key>`, the same spelling
// the event broker orders owners by. It is exported, with OwnerLockNamespace, for a test that
// reads an owner's lock out of pg_locks (api/files_test.go).
func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

// OwnerLocker is what an owner lock runs on: a transaction, or a savepoint of one, whose rollback
// gives back the locks taken under it. The pool satisfies it too, for a try that holds its lock
// only for its own statement. A lock of owners of several kinds, or one that runs the read it
// guards in the same round trip, sends a batch (lockOwnersAt).
type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// The owner lock statements are the registry's (advisorystore.OwnerLocks and
// advisorystore.OwnerWrite). Each names what it calls owner_lock and spells its keys' text type,
// so a session waiting on one is told apart in pg_stat_activity from a wait on the copy lock
// (advisorystore.LockProjectCopies), and no scan of this module's SQL mistakes one for the other.
//
// A read phase calls public.owner_lock with the namespace and the owners' lock keys. The last two
// arguments are unused; the function still accepts them for the previous release. Exclusive and
// shared take every key once in hash order; try returns the keys it took in the order given.
//
// The write phase's statement (QueueLockOwner) takes the lock again: a writer that locked the
// owner in its read phase returns from it at once, and any other waits on it past the role's
// default, as every registry take that waits does (advisorystore's lockwait.go).

// ownerLockLevel holds the registry mode and error wording for each read-phase advisory lock.
// At a level that skips, the statement returns only the keys whose locks it took.
type ownerLockLevel struct {
	mode  advisorystore.Mode
	skips bool
	named string
}

var (
	ownerLockExclusive = &ownerLockLevel{mode: advisorystore.Exclusive}
	ownerLockShared    = &ownerLockLevel{mode: advisorystore.Shared, named: " for share"}
	ownerLockTry       = &ownerLockLevel{mode: advisorystore.Tried, skips: true, named: " without waiting"}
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
// The lock's wait lifts the session's default statement_timeout while keeping any bound the
// transaction set of its own, and the read after it runs under the bound in force before
// (lockOwnersAt): the owner's writer may hold the lock past the role's default.
//
// A transaction that locks several owners takes them all through LockOwners. Taking the lock
// again in the transaction that holds it returns at once.
func LockOwner(ctx context.Context, q OwnerLocker, owner Owner) error {
	return LockOwners(ctx, q, owner)
}

// LockOwners takes the locks of every owner in owners (LockOwner), one statement per kind in
// documents, issues, projects order. Postgres sorts and deduplicates the keys within each
// statement by hashtext. The statements go in one round trip. As with LockOwner, the reads the
// locks guard come in statements after them.
func LockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockExclusive, owners, nil)
	return err
}

// lockOwnersAt is every read-phase owner lock. It takes the advisory locks of owners at level,
// one statement per kind of owner at a level that waits (ownerLockKeyGroups), and answers the
// owners whose locks the transaction now holds: all of owners, or at a level that skips, those
// whose lock it took. When read is not nil, it runs as the next statement in the same batch, under
// the locks but without another round trip.
//
// At a level that waits, each lock statement lifts the session's default statement_timeout while
// keeping any bound the transaction set of its own, for that statement alone and given back after
// it in its round trip, as the registry sends every take that waits (advisorystore's
// lockwait.go): the owner's writer may rightly hold the lock past the role's default - a
// block-index pass over a large document holds it for tens of seconds - and a write that waited
// for it would otherwise fail where it succeeds once the writer lets go. The read the lock guards
// runs under the bound in force before. A try waits for nothing and runs alone, under that bound.
func lockOwnersAt(ctx context.Context, q OwnerLocker, level *ownerLockLevel, owners []Owner, read *guardedRead) ([]Owner, error) {
	groups, count := ownerLockKeyGroups(level, owners)
	if count == 1 && read == nil {
		rows, err := advisorystore.OwnerLocks(level.mode, groups[0]).Query(ctx, q)
		var held []Owner
		if err == nil {
			held, err = level.scan(rows, owners, groups[0])
		}
		if err != nil {
			return nil, level.failed(owners, err)
		}
		return held, nil
	}
	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	var items [len(ownerKinds)]advisorystore.QueuedTake
	for i, keys := range groups[:count] {
		items[i] = locks.Queue(batch, advisorystore.OwnerLocks(level.mode, keys))
	}
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	results := locks.Send(ctx, q, batch)
	var held []Owner
	for i, item := range items[:count] {
		rows, err := item.Query(results)
		if err == nil {
			held, err = level.scan(rows, owners, groups[i])
		}
		if err != nil {
			_ = results.Close()
			return nil, level.failed(owners, err)
		}
	}
	if read != nil {
		return held, read.scan(results)
	}
	return held, results.Close()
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
// them, in one batch ahead of read.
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
// in the same batch that the lock guards. Where the transaction took the lock in its read phase it
// returns at once; otherwise it lifts only the session's default statement_timeout for its wait and
// keeps any bound the transaction set of its own, as the registry sends every take that waits
// (advisorystore's lockwait.go). It is the registry's take (advisorystore.OwnerWrite), tracked on
// the batch. Its failure is wrapped as LockOwner wraps it.
func QueueLockOwner(b *WriteBatch, owner Owner) {
	b.queueAdvisory(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), advisorystore.OwnerWrite(owner.LockKey()))
}

// QueueOwnerRow queues the event's advisory lock (QueueLockOwner), which returns at once where the
// transaction took it in its read phase and otherwise waits past the role's default while keeping
// any bound the transaction set of its own, and then locks its owner row for no key update. The
// row read has its own snapshot, taken after the lock is granted, and scans the owner's project.
// It also takes the transaction ID before the event insert draws an event ID.
func QueueOwnerRow(batch *WriteBatch, owner Owner, project *string) {
	var what, row string
	switch owner.Kind {
	case OwnerIssue:
		what = "issue"
		row = `select project_key, pg_current_xact_id() from issues where key = $1 for no key update`
	case OwnerArtifact:
		what = "unlinked artifact"
		row = `
			select project_key, pg_current_xact_id()
			from artifacts
			where id = $1 and issue_key is null
			for no key update
		`
	default:
		what = "project"
		row = `select key, pg_current_xact_id() from projects where key = $1 for no key update`
	}
	QueueLockOwner(batch, owner)
	batch.Queue("", row, owner.Key).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(project, nil); err != nil {
			return fmt.Errorf("lock %s for event: %w", what, err)
		}
		return nil
	})
}

// OwnerRows is the set of owners a writer takes before writing their rows.
type OwnerRows map[Owner]struct{}

// Add records the issue that owns a row, or the document if the row stands under no issue.
// A row with neither stands under no owner.
func (o OwnerRows) Add(issue, artifact string) {
	if issue != "" {
		o[IssueOwner(issue)] = struct{}{}
	} else if artifact != "" {
		o[ArtifactOwner(artifact)] = struct{}{}
	}
}

// LockOwnerRows takes the owner locks in the same order as the event broker. A row that
// disappeared or changed owner is no error: callers re-read the row under the lock before they
// write.
func LockOwnerRows(ctx context.Context, tx pgx.Tx, owners OwnerRows) error {
	locks := slices.SortedFunc(maps.Keys(owners), func(a, b Owner) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key))
	})
	if err := LockOwners(ctx, tx, locks...); err != nil {
		return fmt.Errorf("lock the owners of %d rows: %w", len(locks), err)
	}
	return nil
}

// ownerLockKeyGroups gives each blocking statement one kind's keys, in ownerKinds order.
// A try never waits, so it keeps one statement and the caller's key order.
func ownerLockKeyGroups(level *ownerLockLevel, owners []Owner) (groups [len(ownerKinds)][]string, count int) {
	if !level.skips {
		for i := 1; i < len(owners); i++ {
			if owners[i].Kind != owners[0].Kind {
				return mixedOwnerLockKeys(owners)
			}
		}
	}
	groups[0] = lockKeys(owners)
	return groups, 1
}

func mixedOwnerLockKeys(owners []Owner) (groups [len(ownerKinds)][]string, count int) {
	keys := make([]string, 0, len(owners))
	for _, kind := range ownerKinds {
		start := len(keys)
		for _, owner := range owners {
			if owner.Kind == kind {
				keys = append(keys, owner.LockKey())
			}
		}
		if len(keys) > start {
			groups[count] = keys[start:]
			count++
		}
	}
	if len(keys) != len(owners) {
		panic("store: unknown owner kind")
	}
	return groups, count
}

// lockKeys is each owner's lock key, in owners' order.
func lockKeys(owners []Owner) []string {
	keys := make([]string, len(owners))
	for index, owner := range owners {
		keys[index] = owner.LockKey()
	}
	return keys
}

// LockOwnersShared takes the locks of every owner in owners in shared mode. A shared lock
// conflicts with LockOwner's exclusive one exactly as `for share` conflicted with the
// writers' `for no key update` on the owner row, and not with another shared one: a transaction
// that writes only rows every owner writer orders itself against, and must not interleave with
// one (the Inbox's Mark all read and its dismissal, api's lockInboxReadOwners), waits for the
// writer that holds the owner and holds off the next one. The reads it guards come in statements
// after the locks, as LockOwner's do. The advisory statements use the same kind and key order as
// LockOwners. No owners means no locks.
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
