package store

import "testing"

const (
	recipientFirstTryVersion = 20261229072732
	keptCopyFirstTryVersion  = 20261229072733
)

// The end of a kept copy settles its row of outbox_role_copy_expiries and then writes a comment, whose
// event inserts into event_recipients. The recipient write takes the two tables the other way round, so
// that the migrations rest on neither order.
func TestTheRoleFirstTryMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	const (
		insertRecipient = `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		values ($1, 'role', 'reviewer', 'route', 1, false, true, now())`
		insertExpiry = `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, next_attempt_at)
		values ($1, 'reviewer', 1, $1, 'lock-order', now(), now(), now())`
	)
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "role copies' first try",
		first:      recipientFirstTryVersion,
		last:       keptCopyFirstTryVersion,
		count:      2,
		tables:     [2]string{"event_recipients", "outbox_role_copy_expiries"},
		setup:      []lockOrderStatement{{"the expired copy", insertExpiry, []any{1}}},
		held: lockOrderWrite{name: "end of a copy",
			first:  lockOrderStatement{"expiry", `update outbox_role_copy_expiries set settled_at = now(), outcome = 'undelivered' where event_id = $1`, []any{1}},
			second: lockOrderStatement{"comment's recipient", insertRecipient, []any{2}},
			committed: `select exists (select from outbox_role_copy_expiries where event_id = 1 and settled_at is not null)` +
				` and exists (select from event_recipients where event_id = 2)`},
		other: lockOrderWrite{name: "recipient write",
			first:  lockOrderStatement{"recipient", insertRecipient, []any{3}},
			second: lockOrderStatement{"expiry", insertExpiry, []any{3}},
			committed: `select exists (select from event_recipients where event_id = 3)` +
				` and exists (select from outbox_role_copy_expiries where event_id = 3)`},
	})
}
