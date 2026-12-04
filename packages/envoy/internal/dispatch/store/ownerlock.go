package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// OwnerLockNamespace is the first key of every owner lock, defined in advisorystore.
// It is exported with LockKey so tests can read an owner's lock out of pg_locks.
const OwnerLockNamespace = advisorystore.OwnerLockNamespace

// OwnerLockProtocol is the owner lock protocol this build registers in server_processes
// and names in the dashboard_builds row it publishes: 1, a build that serialises an
// owner's writers on its advisory lock (LockOwner) and takes the owner's row only in its
// write phase. Both inserts refuse a build whose row reads the column's default, 0.
const OwnerLockProtocol = 1

type OwnerKind string

const (
	OwnerIssue    OwnerKind = "issue"
	OwnerArtifact OwnerKind = "artifact"
	OwnerProject  OwnerKind = "project"
)

// ownerLockKinds orders the blocking advisory statements: documents, issues, projects.
// Each statement sorts and deduplicates its keys by hashtext.
var ownerLockKinds = [...]OwnerKind{OwnerArtifact, OwnerIssue, OwnerProject}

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

// LockKey is the text whose hashtext is the lock's second key: `<kind>:<key>`.
// It is exported with OwnerLockNamespace so tests can read an owner's lock out of pg_locks.
func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

// OwnerLocker is what an owner lock runs on: a transaction, or a savepoint of one, whose rollback
// gives back the locks taken under it. The pool satisfies it too, for a try that holds its lock
// only for its own statement. LockOwnersAndRead sends a batch on a transaction.
type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

func ownerLockFailed(mode advisorystore.Mode, owners []Owner, err error) error {
	var named string
	switch mode {
	case advisorystore.Shared:
		named = " for share"
	case advisorystore.Tried:
		named = " without waiting"
	}
	if len(owners) == 1 {
		return fmt.Errorf("lock %s %s%s: %w", owners[0].Kind, owners[0].Key, named, err)
	}
	return fmt.Errorf("lock owners %v%s: %w", lockKeys(owners), named, err)
}

// LockOwner takes owner's lock: a transaction advisory lock, exclusive, held until the transaction
// ends. It is Dispatch's per-owner serialization. Every transaction that writes an owner's
// collaboration rows, its own row or anything a write to the owner decides on takes it before it
// reads what that decision rests on, so writers of one owner run one at a time, as they did under
// the owner row's `for no key update`; unlike that row lock it assigns the transaction no
// transaction id, so a transaction holds one only from its first write on.
//
// The lock and the read it guards must be separate statements. Under READ COMMITTED a statement's
// snapshot is taken when it starts, before it waits, so taking the lock and reading the owner in
// one statement would miss a close the lock's previous holder committed meanwhile.
// The statement after the lock takes a fresh snapshot, which holds every commit of that holder.
// LockOwnerAndRead sends the two in one round trip.
//
// A transaction that locks several owners takes them all through LockOwners. Taking the lock
// again in the transaction that holds it returns at once.
func LockOwner(ctx context.Context, q OwnerLocker, owner Owner) error {
	return LockOwners(ctx, q, owner)
}

// LockOwners takes the locks of every owner in owners (LockOwner), one statement per kind in
// documents, issues, projects order. Postgres sorts and deduplicates the keys within each
// statement by hashtext. The statements go in one round trip. The reads they guard come after them.
func LockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	return lockOwnersAt(ctx, q, advisorystore.Exclusive, owners, nil)
}

// lockOwnersAt takes blocking owner locks in registry order. If read is not nil, it runs in
// the same batch as the locks, after they are granted and without another round trip.
func lockOwnersAt(ctx context.Context, q OwnerLocker, mode advisorystore.Mode, owners []Owner, read *guardedRead) error {
	groups, count := ownerLockKeyGroups(owners)
	if count == 0 && read == nil {
		return nil
	}
	if count == 1 && read == nil {
		rows, err := advisorystore.OwnerLocks(mode, groups[0]).Query(ctx, q)
		if err == nil {
			rows.Close()
			err = rows.Err()
		}
		if err != nil {
			return ownerLockFailed(mode, owners, err)
		}
		return nil
	}

	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	var items [len(ownerLockKinds)]advisorystore.QueuedTake
	for i, keys := range groups[:count] {
		items[i] = locks.Queue(batch, advisorystore.OwnerLocks(mode, keys))
	}
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	results := locks.Send(ctx, q, batch)
	for _, item := range items[:count] {
		if _, err := item.Exec(results); err != nil {
			results.Close()
			return ownerLockFailed(mode, owners, err)
		}
	}
	if read != nil {
		return read.scan(results)
	}
	return results.Close()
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
	return lockOwnersAt(ctx, tx, advisorystore.Exclusive, owners, &guardedRead{sql: read, args: args, dest: dest})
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

// QueueOwnerRow queues the event's advisory lock and then locks its owner row for no key update.
// The row read has its own snapshot, taken after the lock is granted, and scans the owner's
// project. It also takes the transaction ID before the event insert draws an event ID.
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
	batch.queueAdvisory(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), advisorystore.OwnerWrite(owner.LockKey()))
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

// LockOwnerRows takes the advisory locks of these rows' owners. A row that disappeared
// or changed owner is no error: callers re-read the row under the lock before they write.
func LockOwnerRows(ctx context.Context, tx pgx.Tx, owners OwnerRows) error {
	locks := make([]Owner, 0, len(owners))
	for owner := range owners {
		locks = append(locks, owner)
	}
	slices.SortFunc(locks, func(a, b Owner) int {
		if byKind := cmp.Compare(a.Kind, b.Kind); byKind != 0 {
			return byKind
		}
		return cmp.Compare(a.Key, b.Key)
	})
	if err := LockOwners(ctx, tx, locks...); err != nil {
		return fmt.Errorf("lock the owners of %d rows: %w", len(locks), err)
	}
	return nil
}

// ownerLockKeyGroups gives each blocking statement one kind's keys, in ownerLockKinds order.
func ownerLockKeyGroups(owners []Owner) (groups [len(ownerLockKinds)][]string, count int) {
	if len(owners) == 0 {
		return groups, 0
	}
	for i := 1; i < len(owners); i++ {
		if owners[i].Kind != owners[0].Kind {
			return mixedOwnerLockKeys(owners)
		}
	}
	groups[0] = lockKeys(owners)
	return groups, 1
}

func mixedOwnerLockKeys(owners []Owner) (groups [len(ownerLockKinds)][]string, count int) {
	keys := make([]string, 0, len(owners))
	for _, kind := range ownerLockKinds {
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

// OwnersLockShared is the statement LockOwnersShared runs, exported so a test can watch for a
// session waiting on it in pg_stat_activity (api/inbox_dismiss_race_test.go).
const OwnersLockShared = advisorystore.OwnersLockShared

// OwnerLockStatement is the statement LockOwner and LockOwners run in a read phase, for one owner
// or several of one kind, exported so a test can find a session waiting on it in pg_stat_activity
// (cmd/dispatch/shutdown_test.go).
const OwnerLockStatement = advisorystore.OwnerLockStatement

// LockOwnersShared takes the locks of every owner in owners in shared mode. A shared lock
// conflicts with LockOwner's exclusive one exactly as `for share` conflicted with the
// writers' `for no key update` on the owner row, and not with another shared one: a transaction
// that writes only rows every owner writer orders itself against, and must not interleave with
// one (the Inbox's Mark all read and its dismissal, api's lockInboxReadOwners), waits for the
// writer that holds the owner and holds off the next one. The reads it guards come in statements
// after the locks, as LockOwner's do. The statements use the same kind and key order as LockOwners.
func LockOwnersShared(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	return lockOwnersAt(ctx, q, advisorystore.Shared, owners, nil)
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
	// A try never waits, so one statement can keep the caller's order across kinds.
	keys := lockKeys(owners)
	rows, err := advisorystore.OwnerLocks(advisorystore.Tried, keys).Query(ctx, q)
	if err != nil {
		return nil, ownerLockFailed(advisorystore.Tried, owners, err)
	}
	defer rows.Close()
	byKey := make(map[string]Owner, len(owners))
	for i, owner := range owners {
		byKey[keys[i]] = owner
	}
	var held []Owner
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, ownerLockFailed(advisorystore.Tried, owners, err)
		}
		held = append(held, byKey[key])
	}
	if err := rows.Err(); err != nil {
		return nil, ownerLockFailed(advisorystore.Tried, owners, err)
	}
	return held, nil
}
