package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const OwnerLockNamespace int32 = 0x4F574E52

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

func (o Owner) LockKey() string { return string(o.Kind) + ":" + o.Key }

type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

const (
	ownerLock        = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	ownersLock       = `select locked_key from public.owner_lock('exclusive', $1, $2::text[], 0, 0) as owner_lock`
	ownersLockShared = `select locked_key from public.owner_lock('shared', $1, $2::text[], 0, 0) as owner_lock`
	ownersTryLock    = `select locked_key from public.owner_lock('try', $1, $2::text[], 0, 0) as owner_lock`
)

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
	keys := lockKeys(owners)
	var (
		observer OwnerLockObserver
		take     int
	)
	if len(owners) > 0 {
		if observer, _ = ctx.Value(ownerLockObserverKey{}).(OwnerLockObserver); observer != nil {
			take = observer.OwnerLockTaking()
		}
	}
	if level.skips {
		rows, err := q.Query(ctx, level.statement, OwnerLockNamespace, keys)
		var held []Owner
		if err == nil {
			held, err = level.scan(rows, owners, keys)
		}
		if observer != nil {
			observer.OwnerLockTaken(take, err == nil && len(held) > 0)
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
	results := q.SendBatch(ctx, batch)
	held, err := level.waitFor(results, owners, keys)
	if observer != nil {
		observer.OwnerLockTaken(take, err == nil && len(held) > 0)
	}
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

func QueueLockOwner(b *WriteBatch, owner Owner) {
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
