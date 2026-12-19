package outbox

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A kept delivery's expiry settles its post's attempts under the post's owner lock, which it waits
// for before its holder transaction begins (keptPostHold, inHolderTransaction). With that lock
// held by another writer of the issue for storetest.RouteHeldWaitSpan, a wait that crosses one full
// try and ends inside the record's own bound (recordTimeout, 5 s), the expiry pass waits on the
// hold's statement with no transaction of its own older than storetest.HeldWaitTransactionBound,
// and once the lock is given back settles the attempt the copy carried, in another
// virtualtransaction than its waits, and appends its receipt.
func TestAKeptDeliverysExpiryWaitsForItsPostsOwnerOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over a hold of storetest.RouteHeldWaitSpan.
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-held-" + kind.post
			rig.silent(t, contracts.RoleTopicPrefix+role)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			failed, samples := storetest.HoldPastTriesFor(t, rig.database, 0, storetest.RouteHeldWaitSpan,
				storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
				func() bool {
					_, failed := outbox.passKeptExpiries(context.Background(), unfenced{})
					return failed
				})
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if failed {
				t.Fatal("the expiry pass reported a failure once the owner lock was given back")
			}
			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(queued)}, []roleAttempt{queued})
		})
	}
}

// A record that ends an event's delivery to a role appends the event's role.undelivered record on
// the event's owner (appendUndelivered), so it holds that owner from before its holder
// transaction begins (eventOwnerHold). It is checked for both such records: a notice's record of
// the event's last expiry (recordKeptExpiry) and a record of a copy that cannot be kept again
// (recordCannotKeep). With the issue's owner lock held by another writer for
// storetest.RouteHeldWaitSpan, the expiry pass waits on the hold's statement with no transaction of
// its own older than storetest.HeldWaitTransactionBound, and once the lock is given back records
// the event undelivered, once, in another virtualtransaction than its waits.
func TestARecordThatEndsAnEventsDeliveryWaitsForItsOwnerOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over a hold of storetest.RouteHeldWaitSpan.
	for _, record := range []struct {
		name    string
		prepare func(t *testing.T, rig *roleRig, outbox *Outbox, role string, event model.Event)
	}{
		{"a notice's record at the bound", func(t *testing.T, rig *roleRig, outbox *Outbox, role string, event model.Event) {
			outbox.scan(context.Background(), unfenced{})
			expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps-1)
			if last := expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID)); last.Attempt != maxRoleKeeps {
				t.Fatalf("event %d's newest copy names attempt %d before the last expiry, want %d", event.ID, last.Attempt, maxRoleKeeps)
			}
		}},
		{"a record of a copy that cannot be kept again", func(t *testing.T, rig *roleRig, outbox *Outbox, role string, event model.Event) {
			owedExpiry(t, rig.database, event.ID, role, 1, 999991, nil)
		}},
	} {
		t.Run(record.name, func(t *testing.T) {
			rig := newRoleRig(t)
			const role = "expiry-owner-held"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.deps())
			record.prepare(t, rig, outbox, role, event)
			failed, samples := storetest.HoldPastTriesFor(t, rig.database, 0, storetest.RouteHeldWaitSpan,
				storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
				func() bool {
					_, failed := outbox.passKeptExpiries(context.Background(), unfenced{})
					return failed
				})
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if failed {
				t.Fatal("the expiry pass reported a failure once the owner lock was given back")
			}
			if records := undeliveredCount(t, rig.database, event.ID); records != 1 {
				t.Fatalf("event %d has %d role.undelivered records once the owner lock was given back, want one", event.ID, records)
			}
		})
	}
}

// Only duty's statements write the publisher hold's row, each in a transaction of its own, so a
// holder transaction takes its final lock of the row without waiting, and where one of them holds
// the row it rolls back, waits for the row outside (waitForPublisherHoldRow) and runs again. Here a
// transaction holds the row as a renewal does, past storetest.RouteHeldWaitSpan, while the expiry
// pass records a copy that cannot be kept again: the pass waits for the row on its wait statement
// with no transaction of its own older than storetest.HeldWaitTransactionBound, and once the row is
// let go records the event undelivered, once, in another virtualtransaction than its waits.
func TestAHolderTransactionWaitsForThePublisherHoldsRowOutsideIt(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over a hold of storetest.RouteHeldWaitSpan.
	rig := newRoleRig(t)
	const role = "expiry-hold-row-held"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	owedExpiry(t, rig.database, event.ID, role, 1, 999991, nil)
	lock := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update duty_holds set expires_at = expires_at where name = $1`, publisherHold)
			return err
		},
		Statement: publisherHoldRowWait,
	}.Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner("T-1"))).Writing("outbox_role_copy_expiries")
	failed, samples := storetest.HoldPastTriesFor(t, rig.database, 0, storetest.RouteHeldWaitSpan, lock, func() bool {
		_, failed := outbox.passKeptExpiries(context.Background(), unfenced{})
		return failed
	})
	samples.RequireOutside(t, publisherHoldRowWait)
	if failed {
		t.Fatal("the expiry pass reported a failure once the hold's row was let go")
	}
	if records := undeliveredCount(t, rig.database, event.ID); records != 1 {
		t.Fatalf("event %d has %d role.undelivered records once the hold's row was let go, want one", event.ID, records)
	}
}

// The publisher hold's row wait (waitForPublisherHoldRow) sets each try's bound before its
// statement is parsed (store.BeginTry). While a migration holds duty_holds in access exclusive mode
// past one try, the wait's statement, which its connection has never prepared, waits at its parse;
// each try ends at its bound, so no sample of the wait's backend shows a transaction older than
// storetest.HeldWaitTransactionBound, and the wait ends once the table is let go.
func TestThePublisherHoldsRowWaitBoundsEachTryWhileItsStatementIsParsed(t *testing.T) {
	// Not parallel: it checks storetest.HeldWaitTransactionBound across a held table.
	database := storetest.Open(t)
	single, pid := storetest.SingleConnectionBackend(t, database)
	samples, err := storetest.HoldTablePastATry(t, database, "duty_holds", pid, func() error {
		return waitForPublisherHoldRow(context.Background(), Deps{Store: single})
	})
	if err != nil {
		t.Fatalf("the wait answered %v once duty_holds was let go, want nil", err)
	}
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("a try of the wait kept its transaction open %v while duty_holds was held, want under %v: it waited at its statement's parse outside its bound", samples.Longest, storetest.HeldWaitTransactionBound)
	}
}
