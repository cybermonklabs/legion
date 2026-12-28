package api // want `^lockwaits: internal/dispatch/api/helpers\.go goneHelper is in lockwaits\.HelperSites, but the rule finds no lock that waits there: drop the entry, or name the site the lock moved to$`

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockFunction is a lock function of the migrations, named through a verb.
const lockFunction = "priority_members_lock"

// lockThings runs its locks through the lock-wait helpers.
func lockThings(ctx context.Context, tx pgx.Tx, b *store.LockBatch, w *store.WriteBatch, id string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from messages where id = $1 for no key update`, id); err != nil { // allowed: through store.ExecLockWait
		return err
	}
	if _, err := store.ExecLockWaitTag(ctx, tx, `lock table issues in share row exclusive mode`); err != nil { // allowed: through store.ExecLockWaitTag
		return err
	}
	store.QueueLockWait(b, "things", `select pg_advisory_xact_lock(3)`)                // allowed: through store.QueueLockWait
	w.QueueLockWait("things", `select pg_advisory_xact_lock_shared(4)`)                // allowed: through WriteBatch.QueueLockWait
	return store.ExecLockWait(ctx, tx, fmt.Sprintf("select %s($1)", lockFunction), id) // allowed: a call of a lock function, named through a verb
}

// lockLocal folds a local into its lock.
func lockLocal(ctx context.Context, tx pgx.Tx, id string) error {
	locking := "for no key update"
	return store.ExecLockWait(ctx, tx, "select 1 from messages where id = $1 "+locking, id) // allowed: the folded local's lock reaches the helper
}

// lockSession waits for a session-level lock on a connection that holds no transaction.
func lockSession(ctx context.Context, conn store.Conn, room string) error {
	return store.ExecSessionLockWait(ctx, conn, `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1))`, room) // allowed: through store.ExecSessionLockWait
}

// setMemberKind waits for a person's row through a lock-wait helper, then reads it with no lock.
func setMemberKind(ctx context.Context, tx pgx.Tx, login string) (string, error) {
	if err := store.ExecLockWait(ctx, tx, `select 1 from people where email = $1 for update`, login); err != nil { // allowed: through store.ExecLockWait
		return "", err
	}
	var kind string
	err := tx.QueryRow(ctx, `select member_kind from people where email = $1`, login).Scan(&kind) // allowed: a read that takes no lock
	return kind, err
}

// queueByHand lifts the default by hand in the batch of its lock, whose prepare runs before the
// lift does.
func queueByHand(b *pgx.Batch) {
	b.Queue(store.LiftDefaultStatementTimeout)
	b.Queue(`select pg_advisory_xact_lock(11)`) // want `^lockwaits: internal/dispatch/api/helpers\.go queueByHand runs select pg_advisory_xact_lock\(11\) through b\.Queue, which is not a lock-wait helper$`
}

// lockThingsSQL builds a lock, which each caller hands a lock-wait helper.
func lockThingsSQL() string {
	return `select pg_advisory_xact_lock(5)` // allowed: a builder
}

// lockStatements builds a lock for each thing.
func lockStatements() []string {
	return []string{`select pg_advisory_xact_lock(6)`, `select pg_advisory_xact_lock(8)`} // allowed: a builder of several
}

// builders holds a builder of a lock that its callers call through its field.
var builders = struct {
	lock func() string
}{
	lock: func() string { return `select pg_advisory_xact_lock(42)` }, // allowed: a builder in a field
}

// ranThings gives each builder's answer to a lock-wait helper, and some to none.
func ranThings(ctx context.Context, tx pgx.Tx, b *pgx.Batch) error {
	if err := store.ExecLockWait(ctx, tx, lockThingsSQL()); err != nil { // allowed: the builder's answer reaches a helper
		return err
	}
	for _, statement := range lockStatements() {
		if err := store.ExecLockWait(ctx, tx, statement); err != nil { // allowed: each element reaches a helper
			return err
		}
	}
	if err := store.ExecLockWait(ctx, tx, builders.lock()); err != nil { // allowed: the field builder's answer reaches a helper
		return err
	}
	if err := store.ExecLockWait(ctx, tx, store.OwnerLockStatement("1")); err != nil { // allowed: another package's builder reaches a helper
		return err
	}
	if _, err := tx.Exec(ctx, lockThingsSQL()); err != nil { // want `^lockwaits: internal/dispatch/api/helpers\.go calls lockThingsSQL, which builds the lock of internal/dispatch/api/helpers\.go lockThingsSQL, and gives its answer to no lock-wait helper$`
		return err
	}
	for _, statement := range lockStatements() { // want `^lockwaits: internal/dispatch/api/helpers\.go calls lockStatements, which builds the lock of internal/dispatch/api/helpers\.go lockStatements`
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, builders.lock()); err != nil { // want `^lockwaits: internal/dispatch/api/helpers\.go calls builders\.lock, which builds the lock of internal/dispatch/api/helpers\.go builders\.lock, and gives`
		return err
	}
	_, err := tx.Exec(ctx, store.OwnerLockStatement("2")) // want `^lockwaits: internal/dispatch/api/helpers\.go calls store\.OwnerLockStatement, which builds the lock of internal/dispatch/store/ownerlock\.go OwnerLockStatement, and gives its answer to no lock-wait helper$`
	return err
}

// ownersLockWell hands another package's lock value to a lock-wait helper.
func ownersLockWell(b *store.LockBatch) {
	store.QueueLockWait(b, "owners", store.OwnersLock) // allowed: through store.QueueLockWait
}

// ownersLockBadly hands another package's lock value to b.Queue.
func ownersLockBadly(b *pgx.Batch) {
	b.Queue(store.OwnersLock) // want `^lockwaits: internal/dispatch/api/helpers\.go ownersLockBadly takes a lock that waits, outside the lock-wait helpers and on neither list` `^lockwaits: internal/dispatch/api/helpers\.go passes store\.OwnersLock, the lock of internal/dispatch/store/ownerlock\.go OwnersLock, to b\.Queue, which is not a lock-wait helper$`
}

// lockDelivered is a helper site that runs its lock through tx.Exec.
func lockDelivered(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `select 1 from messages where id = $1 for no key update`, id) // want `^lockwaits: internal/dispatch/api/helpers\.go lockDelivered runs select 1 from messages where id = \$1 for no key update through tx\.Exec, which is not a lock-wait helper$`
	return err
}

// lockByVariable holds its whole lock in a local the rule does not fold.
func lockByVariable(ctx context.Context, tx pgx.Tx) error {
	statement := `select pg_advisory_xact_lock(7)` // want `^lockwaits: internal/dispatch/api/helpers\.go lockByVariable is in lockwaits\.HelperSites, but no call there carries its lock and it does not return it, so the rule cannot see it reach a lock-wait helper: select pg_advisory_xact_lock\(7\)$`
	return store.ExecLockWait(ctx, tx, statement)
}

// lockTwice is on both lists.
func lockTwice(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(12)`) // want `^lockwaits: internal/dispatch/api/helpers\.go lockTwice is in lockwaits\.HelperSites and in lockwaits\.Exemptions: name it in one$`
}

func unlockedHelper(ctx context.Context, tx pgx.Tx) error { // want `^lockwaits: internal/dispatch/api/helpers\.go unlockedHelper is in lockwaits\.HelperSites, but the rule finds no lock that waits there`
	_, err := tx.Exec(ctx, `select pg_try_advisory_xact_lock(13)`) // allowed: a try waits for nothing
	return err
}
