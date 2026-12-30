package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// OwnerLockNamespace is apart from the Legion fence's gate (legion.FenceGateNamespace, "FENC")
// and its activation lock (legion.FenceActivationNamespace, "FENA"), so an owner lock never waits
// on either.
const OwnerLockNamespace int32 = 0x4F574E52

const OwnerLockProtocol = 1

const OwnerLockLegacyWindow = 10 * time.Minute

const deploymentDeliveryEvidenceLock = `hashtext('dispatch-delivery-evidence-deployment'), 0`

// LockDeliveryEvidenceForAdmission excludes concurrent evidence writes through the admission
// commit. Acquire it after the existing graph lock and before taking issue owner locks.
func LockDeliveryEvidenceForAdmission(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+deploymentDeliveryEvidenceLock+`)`); err != nil {
		return fmt.Errorf("lock delivery evidence for checked admission: %w", err)
	}
	return nil
}

// LockDeliveryEvidence lets evidence writers run together and excludes checked admission until
// their writes commit. Take it before repository, pull request or owner locks, and before the
// transaction's first write, so that the wait itself adds no transaction id. A transaction
// that already takes the graph lock exclusively has the required hold.
func LockDeliveryEvidence(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(`+deploymentDeliveryEvidenceLock+`)`); err != nil {
		return fmt.Errorf("lock delivery evidence for write: %w", err)
	}
	return nil
}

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

func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

const (
	ownerLock        = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	ownersLock       = `select locked_key from public.owner_lock('exclusive'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`
	ownersLockShared = `select locked_key from public.owner_lock('shared'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`
	ownersTryLock    = `select locked_key from public.owner_lock('try'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`
)

type ownerLockLevel struct {
	statement string
	skips     bool
	named     string
	mode      turnMode
}

var (
	ownerLockExclusive = &ownerLockLevel{statement: ownersLock, mode: turnExclusive}
	ownerLockShared    = &ownerLockLevel{statement: ownersLockShared, named: " for share", mode: turnShared}
	ownerLockTry       = &ownerLockLevel{statement: ownersTryLock, skips: true, named: " without waiting"}
)

func (level *ownerLockLevel) failed(owners []Owner, err error) error {
	if len(owners) == 1 {
		return fmt.Errorf("lock %s %s%s: %w", owners[0].Kind, owners[0].Key, level.named, err)
	}
	return fmt.Errorf("lock owners %v%s: %w", lockKeys(owners), level.named, err)
}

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

func LockOwner(ctx context.Context, q OwnerLocker, owner Owner) error {
	return LockOwners(ctx, q, owner)
}

func LockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockExclusive, owners, nil)
	return err
}

func lockOwnersAt(ctx context.Context, q OwnerLocker, level *ownerLockLevel, owners []Owner, read *guardedRead) ([]Owner, error) {
	if turn := openingTurn(q); turn != nil && !level.skips {
		return owners, turn.take(ctx, q, ownerTurnLocks(owners), level.mode, read)
	}
	if watch := watchedTurns.Load(); watch != nil && !level.skips {
		watch.locks(q, owners)
	}
	keys := lockKeys(owners)
	if level.skips {
		rows, err := q.Query(ctx, level.statement, OwnerLockNamespace, keys)
		var held []Owner
		if err == nil {
			held, err = level.scan(rows, owners, keys)
		}
		if err != nil {
			return nil, level.failed(owners, err)
		}
		return held, nil
	}
	batch := &pgx.Batch{}
	QueueLockWait(batch, "", level.statement, OwnerLockNamespace, keys)
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	answered := accesslog.EditOf(ctx).AwaitLock()
	results := q.SendBatch(ctx, batch)
	held, err := level.waitFor(results, owners, keys)
	answered(err == nil)
	if err != nil {
		_ = results.Close()
		return nil, level.failed(owners, err)
	}
	if read != nil {
		return held, read.scan(results)
	}
	return held, results.Close()
}

func (level *ownerLockLevel) waitFor(results pgx.BatchResults, owners []Owner, keys []string) ([]Owner, error) {
	if err := readBeforeBound(results); err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		return nil, err
	}
	held, err := level.scan(rows, owners, keys)
	if err != nil {
		return nil, err
	}
	if _, err := results.Exec(); err != nil {
		return nil, err
	}
	return held, nil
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
	_, err := lockOwnersAt(ctx, tx, ownerLockExclusive, owners, &guardedRead{sql: read, args: args, dest: dest})
	return err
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

// QueueLockOwner waits for nothing where its transaction already holds the owner's lock exclusive,
// because PostgreSQL grants a transaction again at once an advisory lock that it holds.
func QueueLockOwner(b *WriteBatch, owner Owner) {
	if watchedTurns.Load() != nil {
		b.watched = append(b.watched, owner)
	}
	b.QueueLockWait(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), ownerLock, OwnerLockNamespace, owner.LockKey())
}

func lockKeys(owners []Owner) []string {
	keys := make([]string, len(owners))
	for index, owner := range owners {
		keys[index] = owner.LockKey()
	}
	return keys
}

const OwnersLockShared = ownersLockShared

const OwnerLockStatement = ownersLock

func LockOwnersShared(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockShared, owners, nil)
	return err
}

func TryLockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) ([]Owner, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	return lockOwnersAt(ctx, q, ownerLockTry, owners, nil)
}
