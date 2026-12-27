package store_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deliverySendRecordsDatabase(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	database := storetest.WithTestDeadline(t, enterPostAttemptDatabase(t))
	if _, err := database.MigrateVersions(ctx, nil, []int{deliverySendRecordsVersion}); err != nil {
		t.Fatalf("create the delivery send record tables: %v", err)
	}
	return database
}

func endedKeptDelivery() store.KeptDeliveryExpiry {
	return store.KeptDeliveryExpiry{EnvelopeID: "dispatch-41", Role: "reviewer", PostKind: "comment", PostID: enterPostAttemptTestA}
}

func recordKeptCopyExpiry(t *testing.T, ctx context.Context, tx pgx.Tx, expiry store.KeptDeliveryExpiry, sequence uint64, forward bool) {
	t.Helper()
	if err := store.RecordKeptDeliveryCopyExpiry(ctx, tx, expiry, sequence, forward); err != nil {
		t.Fatalf("record the end of copy %d of %+v: %v", sequence, expiry, err)
	}
}

func requireKeptCopyExpiry(t *testing.T, ctx context.Context, tx pgx.Tx, expiry store.KeptDeliveryExpiry, sequence uint64, wantForward, wantFound bool) {
	t.Helper()
	forward, found, err := store.ReadKeptDeliveryCopyExpiry(ctx, tx, expiry, sequence)
	if err != nil || forward != wantForward || found != wantFound {
		t.Fatalf("the end of copy %d of %+v = (forward %t, found %t, %v), want (forward %t, found %t, nil)",
			sequence, expiry, forward, found, err, wantForward, wantFound)
	}
}

func TestKeptDeliveryCopyExpiryBelongsToOneCopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, deliverySendRecordsDatabase(t, ctx))
	enterPostAttemptExec(t, ctx, tx, `set local search_path = ''`)

	ended := endedKeptDelivery()
	anotherEnvelope, anotherRole, anotherKind, anotherPost := ended, ended, ended, ended
	anotherEnvelope.EnvelopeID = "dispatch-42"
	anotherRole.Role = "tester"
	anotherKind.PostKind = "message"
	anotherPost.PostID = enterPostAttemptTestB
	for _, row := range []struct {
		name     string
		expiry   store.KeptDeliveryExpiry
		sequence uint64
	}{
		{"the next keep of the same event", ended, 8},
		{"the first sequence", ended, 1},
		{"the last sequence", ended, math.MaxInt64},
		{"another envelope", anotherEnvelope, 7},
		{"another role", anotherRole, 7},
		{"another post kind", anotherKind, 7},
		{"another post", anotherPost, 7},
	} {
		for _, forward := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/forward_%t", row.name, forward), func(t *testing.T) {
				savepoint, err := tx.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the row's savepoint: %v", err)
				}
				defer savepoint.Rollback(ctx)
				recordKeptCopyExpiry(t, ctx, savepoint, ended, 7, forward)
				requireKeptCopyExpiry(t, ctx, savepoint, row.expiry, row.sequence, false, false)
				recordKeptCopyExpiry(t, ctx, savepoint, row.expiry, row.sequence, !forward)
				requireKeptCopyExpiry(t, ctx, savepoint, row.expiry, row.sequence, !forward, true)
				requireKeptCopyExpiry(t, ctx, savepoint, ended, 7, forward, true)
			})
		}
	}
}

func TestRecordKeptDeliveryCopyExpiryKeepsAnUnconfirmedForward(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, deliverySendRecordsDatabase(t, ctx))
	for i, row := range []struct {
		notices []bool
		want    bool
	}{
		{[]bool{true, false}, true},
		{[]bool{false, true}, true},
		{[]bool{false, false}, false},
	} {
		sequence := uint64(i + 1)
		for _, forward := range row.notices {
			recordKeptCopyExpiry(t, ctx, tx, endedKeptDelivery(), sequence, forward)
		}
		requireKeptCopyExpiry(t, ctx, tx, endedKeptDelivery(), sequence, row.want, true)
	}
}

func TestReadKeptDeliveryCopyExpiryIgnoresAnEndWithNoSequence(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := deliverySendRecordsDatabase(t, ctx)
	if _, err := database.MigrateVersions(ctx, nil, []int{20261127073000}); err != nil {
		t.Fatalf("create the table of ends with no sequence: %v", err)
	}
	tx := enterPostAttemptBegin(t, ctx, database)
	if err := store.RecordKeptDeliveryExpiry(ctx, tx, endedKeptDelivery(), true); err != nil {
		t.Fatalf("record an end with no sequence: %v", err)
	}
	requireKeptCopyExpiry(t, ctx, tx, endedKeptDelivery(), 7, false, false)
}

func TestKeptDeliveryCopyExpiryRefusesASequenceBeforeItsStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, enterPostAttemptDatabase(t))
	requireRefused := func(call string, sequence uint64, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if err == nil || errors.As(err, &pgErr) {
			t.Fatalf("%s of copy %d = %v, want a refusal that sends no statement", call, sequence, err)
		}
	}
	for _, sequence := range []uint64{0, math.MaxInt64 + 1, math.MaxUint64} {
		requireRefused("the record", sequence, store.RecordKeptDeliveryCopyExpiry(ctx, tx, endedKeptDelivery(), sequence, true))
		forward, found, err := store.ReadKeptDeliveryCopyExpiry(ctx, tx, endedKeptDelivery(), sequence)
		requireRefused("the read", sequence, err)
		if forward || found {
			t.Fatalf("the refused read of copy %d = (forward %t, found %t), want neither", sequence, forward, found)
		}
	}
	enterPostAttemptExec(t, ctx, tx, `select 1`)
}

func TestKeptDeliveryCopyExpiryReturnsDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	recording := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptRequirePgError(t, store.RecordKeptDeliveryCopyExpiry(ctx, recording, endedKeptDelivery(), 7, true), "42P01")
	reading := enterPostAttemptBegin(t, ctx, database)
	forward, found, err := store.ReadKeptDeliveryCopyExpiry(ctx, reading, endedKeptDelivery(), 7)
	enterPostAttemptRequirePgError(t, err, "42P01")
	if forward || found {
		t.Fatalf("the failed read = (forward %t, found %t), want neither", forward, found)
	}
}
