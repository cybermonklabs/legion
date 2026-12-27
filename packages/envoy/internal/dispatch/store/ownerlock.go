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

// OwnerLockProtocol is the owner lock protocol this build registers in
// server_processes.owner_lock_protocol (migration 20261115100924, processes.Register) and names in
// the dashboard_builds row it publishes (migration 20261115200014, dashboard.Publish). An earlier
// build's rows read those columns' default, 0: that build takes an owner's row first and no
// advisory lock, so its writers and this build's would not exclude each other's reads, and both
// inserts refuse 0 (migration 20261221082654). A build at 0 that publishes no dashboard (one
// before 0136_dashboard_assets, or with no index.html) is first refused at its registration, after
// its boot has begun writing. A subcommand of a build at 0 is never refused, whatever that build
// publishes, since a subcommand neither publishes nor registers.
const OwnerLockProtocol = 1

const OwnerLockLegacyWindow = 10 * time.Minute

// OwnerKind is what an owner lock is taken for: an issue, a project document (keyed by its
// artifact) or a project.
type OwnerKind string

const (
	OwnerIssue    OwnerKind = "issue"
	OwnerArtifact OwnerKind = "artifact"
	OwnerProject  OwnerKind = "project"
)

var ownerKinds = [...]OwnerKind{OwnerArtifact, OwnerIssue, OwnerProject}

type Owner struct {
	Kind OwnerKind
	Key  string
}

func IssueOwner(key string) Owner { return Owner{Kind: OwnerIssue, Key: key} }

func ArtifactOwner(id string) Owner { return Owner{Kind: OwnerArtifact, Key: id} }

func ProjectOwner(key string) Owner { return Owner{Kind: OwnerProject, Key: key} }

// OwnerOf is the owner that a row's issue key or document id names. A writer reads such a row
// before it takes the owner's lock only where the row's owner never changes, as putThreadRead's
// user_threads row and lockArtifactOwner's artifacts row.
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

// LockOwner takes owner's lock, an exclusive transaction advisory lock: Dispatch's per-owner
// serialization. LockOwner, LockOwners, LockOwnersShared and TryLockOwners are how most writers of
// an owner's rows order themselves against each other, and with each of them the caller reads what
// the lock guards in later statements. The lock assigns no transaction id, so a write transaction
// whose read phase takes only advisory locks holds one only from its first write or row lock to
// its commit.
func LockOwner(ctx context.Context, q OwnerLocker, owner Owner) error {
	return LockOwners(ctx, q, owner)
}

// LockOwners takes the locks of owners in one batch, one statement for each owner kind, whose keys
// Postgres deduplicates and sorts by hashtext.
func LockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockExclusive, owners, nil)
	return err
}

// lockOwnersAt is every read-phase owner lock. Each of its statements is one call of
// public.owner_lock, which takes the owners' advisory locks exclusive, shared or tried, and goes
// out through the registry's take paths: alone through Take.Query, or beside the other kinds'
// statements and the read they guard through advisorystore.Batch.Send. So a lock that waits lifts
// the session's default statement_timeout for its wait alone and keeps any bound the transaction
// set of its own, and the read runs under the bound in force before the lock. A try waits for
// nothing and runs alone, in one statement, under that bound.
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

// LockOwnerAndRead takes owner's lock and then runs read, the statement the lock guards, in the
// lock's round trip, as LockOwnersAndRead does for several owners. The two stay separate
// statements: under READ COMMITTED a statement's snapshot is taken before it waits, so a read in
// the lock's own statement would miss a close committed during the wait.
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

// QueueLockOwner queues owner's lock on b, a write phase's batch, as the registry's take tracked on
// it (advisorystore.OwnerWrite), one pg_advisory_xact_lock. Where the read phase took the lock it
// returns at once; otherwise it waits past the role's default statement_timeout and keeps any
// bound the transaction set of its own, as every registry take that waits does (advisorystore's
// lockwait.go). It queues nothing for an owner that the batch's transaction creates
// (WriteBatch.Creates).
func QueueLockOwner(b *WriteBatch, owner Owner) {
	if _, created := b.created[owner]; created {
		return
	}
	b.queueAdvisory(fmt.Sprintf("lock %s %s", owner.Kind, owner.Key), advisorystore.OwnerWrite(owner.LockKey()))
}

// QueueOwnerRow queues the event's advisory lock (QueueLockOwner), which is not sent for an owner
// that the transaction creates, returns at once where the transaction took it in its read phase and
// otherwise waits past the role's default while keeping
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

func lockKeys(owners []Owner) []string {
	keys := make([]string, len(owners))
	for index, owner := range owners {
		keys[index] = owner.LockKey()
	}
	return keys
}

// LockOwnersShared takes the owners' locks in shared mode, in LockOwners' order.
func LockOwnersShared(ctx context.Context, q OwnerLocker, owners ...Owner) error {
	if len(owners) == 0 {
		return nil
	}
	_, err := lockOwnersAt(ctx, q, ownerLockShared, owners, nil)
	return err
}

// TryLockOwners is the advisory form of `skip locked`, for background passes: it takes, without
// waiting, the locks of the owners no other transaction holds, and answers those owners.
func TryLockOwners(ctx context.Context, q OwnerLocker, owners ...Owner) ([]Owner, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	return lockOwnersAt(ctx, q, ownerLockTry, owners, nil)
}
