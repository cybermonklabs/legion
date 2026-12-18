package store // want `^lockwaits: internal/dispatch/store holds a site of lockwaits\.HelperSites \(internal/dispatch/store/ownerlock\.go OwnerLockStatement\), and no test file of package store itself declares a test whose name ends in PastTheRolesDefault: add one that holds its lock waits past the role's default \(storetest\.RequireLockWaitsPastTheRolesDefault\)$`

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// OwnerLockStatement builds an owner's lock, which each caller hands a lock-wait helper.
func OwnerLockStatement(key string) string { // want OwnerLockStatement:"builds the lock of internal/dispatch/store/ownerlock.go OwnerLockStatement"
	return "select pg_advisory_xact_lock(" + key + ")" // allowed: a helper site that returns its lock
}

// OwnersLock locks the owners, a value each caller hands a lock-wait helper.
const OwnersLock = `select pg_advisory_xact_lock(hashtext('owners'))` // want OwnersLock:"holds the lock of internal/dispatch/store/ownerlock.go OwnersLock"

// ownersLock locks the owners exclusive.
const ownersLock = `select pg_advisory_xact_lock(hashtext('owners'), 1)` // allowed: a helper site whose callers are helpers

// ownerLockLevel is a level of the owner lock.
type ownerLockLevel struct {
	statement string
}

// ownerLockExclusive holds its lock in a field, which no call carries.
var ownerLockExclusive = ownerLockLevel{statement: ownersLock} // allowed: a value that is not text, which the rule does not follow

// QueueLockOwner queues the owners' lock through a lock-wait helper.
func QueueLockOwner(b *WriteBatch) {
	b.QueueLockWait("owners", ownersLock) // allowed: through WriteBatch.QueueLockWait
}

// queueOwnersBadly queues the owners' lock with b.Queue, which waits under the role's default.
func queueOwnersBadly(b *pgx.Batch) {
	b.Queue(ownersLock) // want `^lockwaits: internal/dispatch/store/ownerlock\.go queueOwnersBadly takes a lock that waits, outside the lock-wait helpers and on neither list: select pg_advisory_xact_lock\(hashtext\('owners'\), 1\)\.` `^lockwaits: internal/dispatch/store/ownerlock\.go passes ownersLock, the lock of internal/dispatch/store/ownerlock\.go ownersLock, to b\.Queue, which is not a lock-wait helper$`
}

// QueueOwnerWrite takes the write phase's owner lock through the registry's take, whose take paths
// lift the default around it.
func QueueOwnerWrite(ctx context.Context, tx pgx.Tx, key string) error {
	return advisorystore.OwnerWrite(key).Exec(ctx, tx) // allowed: a registry take that waits behind the lift
}

// queueOwnerWriteEmbedded embeds the write phase's owner lock in a statement of its own, which goes
// out without the lift.
func queueOwnerWriteEmbedded(ctx context.Context, tx pgx.Tx, key string) error {
	return advisorystore.OwnerWrite(key).Embed("select 1; "+key).Exec(ctx, tx) // want `^lockwaits: internal/dispatch/store/ownerlock\.go queueOwnerWriteEmbedded takes a lock that waits, outside the lock-wait helpers and on neither list: select 1;\. Take an advisory lock through its advisorystore row without Embed`
}

var _ = ownerLockExclusive
