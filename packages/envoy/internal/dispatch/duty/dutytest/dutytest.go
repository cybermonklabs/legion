// Package dutytest reads whether a lease is held (LeaseHeld), ends the session of a lease (LoseLease) as
// a holder whose lease connection died loses it, and, in the testhooks build alone, runs a woken loop (duty.WokenLoop) as duty.RunWoken
// runs it, under a test that takes each wait the loop is about to make and holds the loop there
// until the test lets it go on (RunWoken).
// It is an ordinary package rather than a _test.go file because Go cannot share test-only code
// across packages.
package dutytest

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// LeaseHeld reports whether any session holds the lease named name.
func LeaseHeld(ctx context.Context, db duty.LeaseReader, name string) (bool, error) {
	var held bool
	if err := db.QueryRow(ctx, `select exists (select from pg_locks l where `+duty.LeaseHeldCondition("l", "$1")+`)`, name).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the lease %s is held: %w", name, err)
	}
	return held, nil
}

// LoseLease ends the database session that holds name's lease (duty.Exclusive), as a holder whose
// lease connection died loses it, and returns once the lease is free. The holder's pass runs on.
func LoseLease(t testing.TB, db duty.LeaseReader, name string) {
	t.Helper()
	ctx := testwait.Context(t)
	var ended bool
	if err := db.QueryRow(ctx, `
		select pg_terminate_backend(pid) from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = $1::oid and objid = hashtext($2)::oid`, advisorystore.LeaseNamespace, name).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the session that holds the lease %s: ended %t, %v", name, ended, err)
	}
	var freed bool
	if err := db.QueryRow(ctx, `
		with taken as materialized (select pg_advisory_lock($1, hashtext($2)))
		select pg_advisory_unlock($1, hashtext($2)) from taken`, advisorystore.LeaseNamespace, name).Scan(&freed); err != nil || !freed {
		t.Fatalf("wait for the lease %s to be free: freed %t, %v", name, freed, err)
	}
}
