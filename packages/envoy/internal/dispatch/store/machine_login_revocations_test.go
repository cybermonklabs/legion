package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func recordMachineLoginRevocation(t *testing.T, database *Store, email string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return RecordMachineLoginRevocation(t.Context(), tx, email)
	}); err != nil {
		t.Fatal(err)
	}
}

func recordedMachineLoginRevocation(t *testing.T, database *Store, email string) (generation int64, owed bool) {
	t.Helper()
	err := database.Pool.QueryRow(t.Context(), `select generation, done_at is null from machine_login_revocations where email = $1`, email).Scan(&generation, &owed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the revocation of %s's machine logins: %v", email, err)
	}
	return generation, owed
}

func TestARemovalRecordedAgainOwesALaterGeneration(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	const email = "erin@other.example"
	if _, owed := recordedMachineLoginRevocation(t, database, email); owed {
		t.Fatalf("%s's revocation is owed before any removal; want none", email)
	}
	recordMachineLoginRevocation(t, database, " Erin@Other.example ")
	first, owed := recordedMachineLoginRevocation(t, database, email)
	if !owed {
		t.Fatalf("%s's revocation is not owed after the removal; want it owed", email)
	}
	recordMachineLoginRevocation(t, database, " Erin@Other.example ")
	if again, owed := recordedMachineLoginRevocation(t, database, email); !owed || again != first+1 {
		t.Fatalf("after a second removal %s's revocation is owed %t at generation %d; want it owed at %d", email, owed, again, first+1)
	}
	if _, err := database.Pool.Exec(t.Context(), `update machine_login_revocations set done_at = now() where email = $1`, email); err != nil {
		t.Fatal(err)
	}
	recordMachineLoginRevocation(t, database, email)
	if later, owed := recordedMachineLoginRevocation(t, database, email); !owed || later != first+2 {
		t.Fatalf("after a removal that follows a settled one %s's revocation is owed %t at generation %d; want it owed at %d", email, owed, later, first+2)
	}
}

func TestARecordOfAMachineLoginRevocationTakesThePersonsApprovalLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	const email = "erin@other.example"
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}

	removal := begin()
	if err := RecordMachineLoginRevocation(ctx, removal, " Erin@Other.example "); err != nil {
		t.Fatalf("a record in a transaction that took no approval lock = %v, want it recorded", err)
	}
	approval := begin()
	if err := tryMachineLoginApprovals(ctx, approval, email); !errors.Is(err, ErrMachineLoginApprovalInFlight) {
		t.Fatalf("a try for erin's approval lock while the record's transaction is open = %v; want ErrMachineLoginApprovalInFlight, the record holding it", err)
	}
	if err := RecordMachineLoginRevocation(ctx, removal, email); err != nil {
		t.Fatalf("a second record in the transaction that holds erin's approval lock = %v, want it recorded", err)
	}
	for _, tx := range []pgx.Tx{approval, removal} {
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	inFlight := begin()
	if err := tryMachineLoginApprovals(ctx, inFlight, email); err != nil {
		t.Fatalf("a try for erin's approval lock with no holder = %v; want it held", err)
	}
	bounded := testwait.Context(t)
	if err := RecordMachineLoginRevocation(bounded, begin(), email); !errors.Is(err, ErrMachineLoginApprovalInFlight) {
		t.Fatalf("a record while an approval of erin's holds her approval lock = %v, want ErrMachineLoginApprovalInFlight at once", err)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if generation, owed := recordedMachineLoginRevocation(t, database, email); generation != 0 || owed {
		t.Fatalf("after every record was rolled back or refused, %s's revocation is owed %t at generation %d; want none", email, owed, generation)
	}
}
