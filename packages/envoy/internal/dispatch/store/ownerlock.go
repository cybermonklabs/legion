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

const OwnerLockNamespace = advisorystore.OwnerLockNamespace

const OwnerLockProtocol = 1

const OwnerLockLegacyWindow = 10 * time.Minute

// LockDeliveryEvidenceForAdmission excludes concurrent evidence writes through the admission
// commit. Acquire it after the existing graph lock and before taking issue owner locks.
func LockDeliveryEvidenceForAdmission(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockDeliveryEvidence(advisorystore.Exclusive).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock delivery evidence for checked admission: %w", err)
	}
	return nil
}

// LockDeliveryEvidence lets evidence writers run together and excludes checked admission until
// their writes commit. Take it before repository, pull request or owner locks. A transaction
// that already takes the graph lock exclusively has the required hold.
func LockDeliveryEvidence(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockDeliveryEvidence(advisorystore.Shared).Exec(ctx, tx); err != nil {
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

type OwnerLocker interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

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
	if level.skips {
		rows, err := advisorystore.OwnerLocks(level.mode, keys).Query(ctx, q)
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
	var locks advisorystore.Batch
	item := locks.Queue(batch, advisorystore.OwnerLocks(level.mode, keys))
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	results := locks.Send(ctx, q, batch)
	rows, err := item.Query(results)
	var held []Owner
	if err == nil {
		held, err = level.scan(rows, owners, keys)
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
	b.queueAdvisory(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), advisorystore.OwnerWrite(owner.LockKey()))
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
	batch.Queue("", row, owner.Key).QueryRow(func(row pgx.Row) error {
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
