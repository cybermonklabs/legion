package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// ciReceiptRepairRow reads id's row in server_process_ci_receipt_repair: the ci_receipt_repair it
// holds, and whether the process has a row there at all.
func ciReceiptRepairRow(t *testing.T, database *store.Store, id string) (int64, bool) {
	t.Helper()
	var repair int64
	err := database.Pool.QueryRow(context.Background(),
		`select ci_receipt_repair from server_process_ci_receipt_repair where instance = $1`, id).Scan(&repair)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read process %s's row in server_process_ci_receipt_repair: %v", id, err)
	}
	return repair, true
}

// A process registers this build's CIReceiptRepair (1) in server_process_ci_receipt_repair as it
// is admitted, and deregistration deletes the row with the process's. EarlierCIReceiptRepair is
// false while every live process has the row, true while a live process of an earlier build (a
// server_processes row alone) serves, and false again once that process's row is gone. The release
// before registers nothing (fails: the process has no row).
func TestAProcessRecordsThatItRepairsReceiptsByKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	if repair, registered := ciReceiptRepairRow(t, database, registration.ID); !registered || repair != CIReceiptRepair {
		t.Fatalf("the registered process's row in server_process_ci_receipt_repair = (registered %t, %d), want (true, %d)",
			registered, repair, CIReceiptRepair)
	}
	if earlier, err := EarlierCIReceiptRepair(ctx, database.Pool); err != nil || earlier {
		t.Fatalf("EarlierCIReceiptRepair with every live process registered = %t, %v; want false", earlier, err)
	}
	var other string
	if err := database.Pool.QueryRow(ctx, `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), '{K1}', now(), $1) returning instance::text`, store.OwnerLockProtocol).Scan(&other); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
	if earlier, err := EarlierCIReceiptRepair(ctx, database.Pool); err != nil || !earlier {
		t.Errorf("EarlierCIReceiptRepair with a live process of an earlier build = %t, %v; want true", earlier, err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, other); err != nil {
		t.Fatal(err)
	}
	if earlier, err := EarlierCIReceiptRepair(ctx, database.Pool); err != nil || earlier {
		t.Errorf("EarlierCIReceiptRepair once the earlier build's process left = %t, %v; want false", earlier, err)
	}
	if err := registration.Deregister(ctx); err != nil {
		t.Fatalf("deregister: %v", err)
	}
	if _, registered := ciReceiptRepairRow(t, database, registration.ID); registered {
		t.Error("the deregistered process's row in server_process_ci_receipt_repair is still there")
	}
}
