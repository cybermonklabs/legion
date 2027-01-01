package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func fenceRegistration(t *testing.T, database *store.Store, id string) (exists bool, protocol int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from server_process_fence_protocols where instance = $1),
			coalesce((select fence_protocol from server_process_fence_protocols where instance = $1), 0)`,
		id).Scan(&exists, &protocol); err != nil {
		t.Fatalf("read process %s's fence registration: %v", id, err)
	}
	return exists, protocol
}

// A process registers at this build's fence protocol (FenceProtocol), which no Instance carries, in
// its row of server_process_fence_protocols, so neither its registration nor the heartbeat that
// writes its pruned rows again reads as a build that does not check the Legion fence: the process
// has its fence row at 1 both times, and EarlierFenceBuilds lists neither. A process with no such
// row would hold every raise of a project's fence to a higher epoch at 503
// FENCE_NOT_CHECKED (legion.RaiseFence), and once a fence stands the database refuses its insert
// (the trigger of migration 20261208055908). A registration that records no process records no
// fence row either: one whose precondition answers false, which tryRegister asks before admit
// writes, one whose dashboard build is not published, whose admission rolls back, and one a live
// peer's key set refuses although its precondition passed, which answers ErrKeySetMismatch as one
// with no precondition does.
func TestAProcessRegistersTheFenceProtocol(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K0", fake)
	heartbeatADayAhead(t, database, registration.ID)
	checksTheFence := func(what string) {
		t.Helper()
		if exists, protocol := fenceRegistration(t, database, registration.ID); !exists || protocol != FenceProtocol {
			t.Errorf("%s: the fence registration = (%t, %d), want (true, this build's %d)", what, exists, protocol, FenceProtocol)
		}
		earlier, err := EarlierFenceBuilds(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the processes of a build that does not check the fence: %v", what, err)
		}
		if len(earlier) != 0 {
			t.Errorf("%s: the processes of a build that does not check the fence are %+v, want none", what, earlier)
		}
	}
	checksTheFence("the registered row")

	fenceRows := func() int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_process_fence_protocols`).Scan(&rows); err != nil {
			t.Fatalf("count the fence registrations: %v", err)
		}
		return rows
	}
	before := fenceRows()
	passing := func(context.Context, pgx.Tx) (bool, error) { return true, nil }
	failing := func(context.Context, pgx.Tx) (bool, error) { return false, nil }
	for _, c := range []struct {
		what     string
		instance Instance
		check    Precondition
	}{
		{"a registration whose precondition answers false", Instance{Commit: "c1", SigningKeys: fingerprints(t, "K0")}, failing},
		{"a registration whose dashboard build is not published", Instance{Commit: "c1", DashboardBuild: "unpublished", SigningKeys: fingerprints(t, "K0")}, passing},
	} {
		other, err := Register(context.Background(), database.Pool, c.instance, c.check)
		if other != nil {
			t.Cleanup(func() { _ = other.Deregister(context.Background()) })
		}
		if other != nil || !errors.Is(err, ErrNotYet) {
			t.Errorf("%s: Register = %v, %v, want ErrNotYet", c.what, other, err)
		}
	}
	refusal, err := tryRegister(context.Background(), registration.pool, "00000000-0000-0000-0000-000000000003",
		Instance{Commit: "c2", SigningKeys: fingerprints(t, "K1")}, passing)
	if err != nil || !errors.Is(refusal, ErrKeySetMismatch) {
		t.Errorf("a registration beside a live peer whose key set it does not share, with a passing precondition: (%v, %v), want ErrKeySetMismatch", refusal, err)
	}
	if after := fenceRows(); after != before {
		t.Errorf("registrations that recorded no process left %d fence registrations, want the %d before them", after, before)
	}

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	requireLiveAfterHeartbeat(t, database, registration.ID, fake, "a process whose row was pruned")
	requireNotLost(t, registration, "a process whose row was pruned")
	checksTheFence("the row written again after a prune")
}

// A process of a build before this one writes no row in server_process_fence_protocols:
// EarlierFenceBuilds lists it, by its instance and its build, live or lapsed, for as long as its
// server_processes row is in the registry, and not once that row is gone (deregistered, or pruned
// after PruneAge). It lists no process of this build.
func TestEarlierFenceBuildsListsARowOfAnEarlierBuildUntilItIsGone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustRegister(t, database, "c1", "K0")
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
		returning instance::text`, fingerprints(t, "K0")).Scan(&id); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	earlier := func(what string) []EarlierFenceBuild {
		t.Helper()
		found, err := EarlierFenceBuilds(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("%s: read the processes of a build that does not check the fence: %v", what, err)
		}
		return found
	}
	for _, row := range []struct {
		what string
		age  time.Duration
	}{
		{"a live row of an earlier build", 0},
		{"a row of an earlier build silent past the live window", LiveWindow + time.Minute},
		{"a row of an earlier build silent past the prune age, not yet pruned", PruneAge + time.Minute},
	} {
		processestest.AgeHeartbeat(t, database, id, row.age)
		if found := earlier(row.what); len(found) != 1 || found[0].ID != id || found[0].Build() != "commit c0" {
			t.Errorf("%s: the processes of a build that does not check the fence are %+v, want %s of commit c0 alone", row.what, found, id)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, id); err != nil {
		t.Fatalf("prune the earlier build's row: %v", err)
	}
	if found := earlier("a fleet whose earlier build's row is gone"); len(found) != 0 {
		t.Errorf("once the earlier build's row is gone, the processes of a build that does not check the fence are %+v, want none", found)
	}
}

func requireFenceRow(t *testing.T, q store.Queryer, id, what string, want bool) {
	t.Helper()
	var stopProtocol *int
	var process, fence bool
	if err := q.QueryRow(context.Background(), `
		select exists (select from server_processes where instance = $1),
			exists (select from server_process_fence_protocols where instance = $1),
			(select stop_protocol from server_process_merge_bot_stop_protocols where instance = $1)`, id).Scan(&process, &fence, &stopProtocol); err != nil {
		t.Fatalf("%s: read process %s's rows: %v", what, id, err)
	}
	if process != want || fence != want {
		t.Fatalf("%s: process=%t fence=%t, want both %t", what, process, fence, want)
	}
	if (stopProtocol != nil) != want || stopProtocol != nil && *stopProtocol != MergeBotStopProtocol {
		t.Fatalf("%s: merge bot stop protocol=%v, want present=%t with version %d", what, stopProtocol, want, MergeBotStopProtocol)
	}
}

// TestTheFenceRowIsWrittenAndDeletedWithItsProcess fails if registration misses either protocol
// row, deregistration or pruning leaves it behind, or a rollback fails to restore matching rows.
func TestTheFenceRowIsWrittenAndDeletedWithItsProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			if sc.upgraded {
				processestest.DeregisterMainProcess(t, database)
			}
			rolledBackID := uuid.NewString()
			rolledBack(t, database, func(tx pgx.Tx) {
				if err := LockRegistry(ctx, tx); err != nil {
					t.Fatalf("lock the registry in the transaction to roll back: %v", err)
				}
				refusal, err := admit(ctx, tx, rolledBackID, instanceHolding(t, "rolled-back", processestest.MainProcessSigningKey, nil))
				if refusal != nil || err != nil {
					t.Fatalf("admit in the transaction to roll back: refusal=%v err=%v", refusal, err)
				}
				requireFenceRow(t, tx, rolledBackID, "inside an uncommitted admission", true)
			})
			requireFenceRow(t, database.Pool, rolledBackID, "after a rolled-back admission", false)

			held := clocktest.New(time.Now())
			gone := mustRegisterHolding(t, database, "head-a", processestest.MainProcessSigningKey, held)
			old := mustRegisterHolding(t, database, "head-b", processestest.MainProcessSigningKey, held)
			recent := mustRegisterHolding(t, database, "head-c", processestest.MainProcessSigningKey, held)
			live := mustRegisterHolding(t, database, "head-d", processestest.MainProcessSigningKey, held)
			for _, registration := range []*Registration{gone, old, recent, live} {
				requireFenceRow(t, database.Pool, registration.ID, "after a committed registration", true)
			}

			rolledBack(t, database, func(tx pgx.Tx) {
				if err := deregister(ctx, tx, gone.ID); err != nil {
					t.Fatalf("deregister in the transaction to roll back: %v", err)
				}
				requireFenceRow(t, tx, gone.ID, "inside an uncommitted deregistration", false)
			})
			requireFenceRow(t, database.Pool, gone.ID, "after a rolled-back deregistration", true)
			if err := gone.Deregister(ctx); err != nil {
				t.Fatalf("deregister: %v", err)
			}
			requireFenceRow(t, database.Pool, gone.ID, "after a deregistration", false)

			processestest.AgeHeartbeat(t, database, old.ID, PruneAge+time.Second)
			processestest.AgeHeartbeat(t, database, recent.ID, PruneAge-time.Minute)
			rolledBack(t, database, func(tx pgx.Tx) {
				if pruned, err := prune(ctx, tx); err != nil || pruned != 1 {
					t.Fatalf("prune in the transaction to roll back = %d, %v; want 1, nil", pruned, err)
				}
				requireFenceRow(t, tx, old.ID, "inside an uncommitted prune", false)
			})
			requireFenceRow(t, database.Pool, old.ID, "after a rolled-back prune", true)
			if pruned, err := prune(ctx, database.Pool); err != nil || pruned != 1 {
				t.Fatalf("prune = %d, %v; want 1, nil", pruned, err)
			}
			requireFenceRow(t, database.Pool, old.ID, "after a prune", false)
			requireFenceRow(t, database.Pool, recent.ID, "after a prune, of a process silent for less than PruneAge", true)
			requireFenceRow(t, database.Pool, live.ID, "after a prune, of a live process", true)
		})
	}
}

func TestARefusedProcessWritesNoFenceRowAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "c1", "K1 K0", fake)
	var peer string
	underRegistryLock(t, database, func(tx pgx.Tx) {
		prunedRow(t, tx, registration.ID)
		peer = livePeer(t, tx, "K9")
	})
	requireRefusal(t, database, registration, fake, peer, "a process whose row was pruned, beside a peer with a key of its own")
	requireFenceRow(t, database.Pool, registration.ID, "after the refused heartbeat", false)
}
