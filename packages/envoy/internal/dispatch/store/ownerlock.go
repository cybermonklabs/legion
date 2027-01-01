package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// OwnerLockNamespace is apart from the Legion fence's gate (legion.FenceGateNamespace, "FENC")
// and its activation lock (legion.FenceActivationNamespace, "FENA"), so an owner lock never waits
// on either.
const OwnerLockNamespace = advisorystore.OwnerLockNamespace

const OwnerLockProtocol = 1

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

// OwnerOfEvent resolves the issue, project document or project whose sequence an event advances.
func OwnerOfEvent(issueKey, artifactID, projectKey *string) (Owner, bool) {
	if owner := OwnerOf(issueKey, artifactID); owner != nil {
		return *owner, true
	}
	if projectKey != nil {
		return ProjectOwner(*projectKey), true
	}
	return Owner{}, false
}

func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

const ownersTryLock = `select locked_key from public.owner_lock('try'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`

var (
	ownerKeysWait = advisorystore.WaitKeys(ownerKeys([]Owner{{Kind: OwnerIssue}}), []advisorystore.Mode{advisorystore.Exclusive}).SQL()
	ownerKeysTry  = advisorystore.TryKeys(advisorystore.Exclusive, ownerKeys([]Owner{{Kind: OwnerIssue}})...).SQL()
)

type ownerLockLevel struct {
	statement string
	named     string
	mode      turnMode
}

var (
	ownerLockExclusive = &ownerLockLevel{mode: turnExclusive}
	ownerLockShared    = &ownerLockLevel{named: " for share", mode: turnShared}
	ownerLockTry       = &ownerLockLevel{statement: ownersTryLock, named: " without waiting"}
)

func (level *ownerLockLevel) name(owners []Owner, keys []string) string {
	if len(owners) == 1 {
		return fmt.Sprintf("lock %s %s%s", owners[0].Kind, owners[0].Key, level.named)
	}
	return fmt.Sprintf("lock owners %v%s", keys, level.named)
}

func (level *ownerLockLevel) failed(owners []Owner, err error) error {
	var keys []string
	if len(owners) != 1 {
		keys = lockKeys(owners)
	}
	return fmt.Errorf("%s: %w", level.name(owners, keys), err)
}

func scanHeldOwners(rows pgx.Rows, owners []Owner, keys []string) ([]Owner, error) {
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

func LockOwner(ctx context.Context, tx pgx.Tx, owner Owner) error {
	return LockOwners(ctx, tx, owner)
}

func LockOwners(ctx context.Context, tx pgx.Tx, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	return lockOwnersAt(ctx, tx, ownerLockExclusive, owners, nil)
}

func lockOwnersAt(ctx context.Context, tx pgx.Tx, level *ownerLockLevel, owners []Owner, read *guardedRead) error {
	if turn := openingTurn(tx); turn != nil && len(owners) > 0 {
		return turn.take(ctx, tx, ownerTurnLocks(owners), level.mode, true, read)
	}
	watchLocks(tx, owners)
	batch := &LockBatch{}
	if len(owners) > 0 {
		keys := ownerKeys(owners)
		restore := queueLiftDefaultStatementTimeout(&batch.batch)
		batch.QueueKeys(advisorystore.WaitKeys(keys, level.mode.each(len(keys))))
		restore()
	}
	readStarted := false
	var readErr error
	if read != nil {
		batch.Queue(read.sql, read.args...).Query(func(rows pgx.Rows) error {
			readStarted = true
			readErr = (batchRow{rows: rows}).Scan(read.dest...)
			if readErr == pgx.ErrNoRows {
				return nil
			}
			return readErr
		})
	}
	if err := SendBatch(ctx, tx, batch); err != nil {
		if !readStarted {
			return level.failed(owners, err)
		}
		return err
	}
	return readErr
}

func ownerKeys(owners []Owner) []advisorystore.TakeKey {
	return advisorystore.OwnerLocks(advisorystore.Exclusive, lockKeys(owners)).Keys()
}

// OwnerLock says that a transaction holds an owner's lock, alone and until it ends. HoldOwner and
// HoldOwnerAndRead give one out. The zero value covers no owner.
type OwnerLock struct {
	tx    pgx.Tx
	owner Owner
}

// ErrOwnerNotLocked answers a write whose OwnerLock is not of the written row's owner in the
// write's own transaction.
var ErrOwnerNotLocked = errors.New("store: the write needs its owner's lock, taken in its own transaction")

// Covers returns nil where l is the lock of owner in tx. A lock taken in a savepoint covers
// that savepoint alone, since Postgres gives the lock up when the savepoint is rolled back. A
// savepoint that is sent as SQL, and not opened with tx.Begin, is not noticed.
func (l OwnerLock) Covers(tx pgx.Tx, owner Owner) error {
	if l.tx == nil || l.tx != tx || l.owner != owner {
		return ErrOwnerNotLocked
	}
	return nil
}

// HoldOwner takes the owner's lock in tx. A transaction that has the lock already waits for
// nothing, and gets the proof of it.
func HoldOwner(ctx context.Context, tx pgx.Tx, owner Owner) (OwnerLock, error) {
	if err := LockOwner(ctx, tx, owner); err != nil {
		return OwnerLock{}, err
	}
	return OwnerLock{tx: tx, owner: owner}, nil
}

// HoldOwnerAndRead is HoldOwner with a read in the same round trip, which sees what the lock
// waited for. A read that finds no row returns its error beside the lock.
func HoldOwnerAndRead(ctx context.Context, tx pgx.Tx, owner Owner, read string, args []any, dest ...any) (OwnerLock, error) {
	err := LockOwnerAndRead(ctx, tx, owner, read, args, dest...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OwnerLock{}, err
	}
	return OwnerLock{tx: tx, owner: owner}, err
}

func LockOwnerAndRead(ctx context.Context, tx pgx.Tx, owner Owner, read string, args []any, dest ...any) error {
	return LockOwnersAndRead(ctx, tx, []Owner{owner}, read, args, dest...)
}

func LockOwnersAndRead(ctx context.Context, tx pgx.Tx, owners []Owner, read string, args []any, dest ...any) error {
	return lockOwnersAt(ctx, tx, ownerLockExclusive, owners, &guardedRead{sql: read, args: args, dest: dest})
}

type guardedRead struct {
	sql  string
	args []any
	dest []any
}

func (read *guardedRead) scan(results pgx.BatchResults) error {
	err := results.QueryRow().Scan(read.dest...)
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	return err
}

// QueueLockOwners queues LockOwners' primary acquisition without changing the legacy
// binding of QueueLockOwner. what prefixes owner-named execution errors; failures
// before a queued result identifies its statement retain WriteBatch's raw error.
// Sent while BeginInTurn opens its transaction, the batch first takes the locks as LockOwners does.
func QueueLockOwners(b *WriteBatch, what string, owners ...Owner) {
	if len(owners) == 0 {
		return
	}
	b.locks.add(owners...)
	b.owners = append(b.owners, owners...)
	name := ownerLockExclusive.name(owners, lockKeys(owners))
	if what != "" {
		name = what + ": " + name
	}
	b.queueOwnerWait(name, owners)
}

// QueueLockOwner waits for nothing where its transaction already holds the owner's lock exclusive,
// because PostgreSQL grants a transaction again at once an advisory lock that it holds.
func QueueLockOwner(b *WriteBatch, owner Owner) {
	b.locks.add(owner)
	b.queueOwnerWait(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), []Owner{owner})
}

// QueueOwnerRow takes the owner's advisory lock, then its row and transaction ID before an event draws an ID.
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
	batch.QueueLockRows("", row, owner.Key).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(project, nil); err != nil {
			return fmt.Errorf("lock %s for event: %w", what, err)
		}
		return nil
	})
}

// OwnerRows is the set of owners a writer locks before writing their rows.
type OwnerRows map[Owner]struct{}

// Add records a row's issue owner, or its project document when it has no issue.
func (o OwnerRows) Add(issue, artifact string) {
	if issue != "" {
		o[IssueOwner(issue)] = struct{}{}
	} else if artifact != "" {
		o[ArtifactOwner(artifact)] = struct{}{}
	}
}

// LockOwnerRows takes every owner in one statement, deduplicated and sorted by hashtext in PostgreSQL.
func LockOwnerRows(ctx context.Context, tx pgx.Tx, owners OwnerRows) error {
	locks := slices.SortedFunc(maps.Keys(owners), func(a, b Owner) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key))
	})
	if err := LockOwners(ctx, tx, locks...); err != nil {
		return fmt.Errorf("lock the owners of %d rows: %w", len(locks), err)
	}
	return nil
}

func lockKeys(owners []Owner) []string {
	keys := make([]string, len(owners))
	for index, owner := range owners {
		keys[index] = owner.LockKey()
	}
	return keys
}

// OwnerLockStatement is the statement at which a session of this build waits for owner locks, in
// either mode: LockOwners, LockOwnersShared, LockOwnersAndRead, QueueLockOwners, QueueLockOwner and
// a write in its turn (Pool.BeginInTurn) send the lock registry's wait over owner keys
// (advisorystore.WaitKeys), whose text is the same whatever the owners and their modes. A session
// of the release before this one waits at public.owner_lock instead.
var OwnerLockStatement = ownerKeysWait

// OwnersLockShared is OwnerLockStatement: a shared wait for owners sends the same text, with its
// modes in its arguments.
var OwnersLockShared = ownerKeysWait

// OwnerLockTryStatement is the statement by which a write in its turn tries owner locks exclusive
// (advisorystore.TryKeys); its shared try has a text of its own, and TryLockOwners sends
// public.owner_lock's try.
var OwnerLockTryStatement = ownerKeysTry

func LockOwnersShared(ctx context.Context, tx pgx.Tx, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	return lockOwnersAt(ctx, tx, ownerLockShared, owners, nil)
}

func TryLockOwners(ctx context.Context, q Queryer, owners ...Owner) ([]Owner, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	keys := lockKeys(owners)
	rows, err := q.Query(ctx, ownerLockTry.statement, OwnerLockNamespace, keys)
	var held []Owner
	if err == nil {
		held, err = scanHeldOwners(rows, owners, keys)
	}
	if err != nil {
		return nil, ownerLockTry.failed(owners, err)
	}
	return held, nil
}
