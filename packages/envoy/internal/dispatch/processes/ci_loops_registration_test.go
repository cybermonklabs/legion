package processes

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciLoopsRow is process id's row in server_process_ci_loops, and whether it has one.
func ciLoopsRow(t *testing.T, q store.Queryer, id string) (string, bool) {
	t.Helper()
	var loops string
	err := q.QueryRow(context.Background(), `select ci_loops from server_process_ci_loops where instance = $1`, id).Scan(&loops)
	if err == pgx.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("read process %s's CI loops row: %v", id, err)
	}
	return loops, true
}

// requireRunners requires that CILoopRunners answers want, in any order.
func requireRunners(t *testing.T, database *store.Store, what string, want ...string) {
	t.Helper()
	got, err := CILoopRunners(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("CILoopRunners (%s): %v", what, err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("CILoopRunners (%s) = %v, want %v", what, got, want)
	}
}

// The registry's CI loops side table (migration 20261210111937) on a fresh and on each upgraded
// schema: a process registers which program runs Dispatch's three CI loops in
// server_process_ci_loops beside its server_processes row, in the same statement, so the migration
// alters and locks nothing of server_processes; a live process with no row there, an earlier
// build's (main's own process of an upgraded schema among them), is one that runs the loops, as
// is one that registered dispatch, and one that registered intake runs none of them; the fact
// lasts across a heartbeat that rejoins (renew, then admit), and deregistration and prune delete
// the row with the process's.
func TestTheCILoopsRegistrationNamesTheLiveProcessesThatRunTheLoops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			if sc.upgraded {
				processestest.SetMainProcessHeartbeat(t, database, time.Hour)
				if _, found := ciLoopsRow(t, database.Pool, processestest.MainProcessID); found {
					t.Fatal("the migration backfilled a CI loops row for main's process")
				}
				requireRunners(t, database, "main's process of the upgraded schema, which registered no CI loops row", processestest.MainProcessID)
				processestest.DeregisterMainProcess(t, database)
			}
			requireRunners(t, database, "no live process")

			// A held clock keeps heartbeats from racing the rows the test changes.
			held := clocktest.New(time.Now())
			stopped, err := registerInstance(t, database, Instance{Commit: "stopped", SigningKeys: fingerprints(t, processestest.MainProcessSigningKey), CILoops: CILoopsIntake, Clock: held})
			if err != nil {
				t.Fatalf("register a process under intake: %v", err)
			}
			if loops, found := ciLoopsRow(t, database.Pool, stopped.ID); !found || loops != CILoopsIntake {
				t.Fatalf("the intake process's CI loops row = %q, %t; want %s", loops, found, CILoopsIntake)
			}
			requireRunners(t, database, "a process under intake alone")

			running := mustRegister(t, database, "running", processestest.MainProcessSigningKey)
			if loops, found := ciLoopsRow(t, database.Pool, running.ID); !found || loops != CILoopsDispatch {
				t.Fatalf("the default process's CI loops row = %q, %t; want %s", loops, found, CILoopsDispatch)
			}
			requireRunners(t, database, "a process of the default setting beside one under intake", running.ID)
			if err := running.Deregister(ctx); err != nil {
				t.Fatal(err)
			}
			if _, found := ciLoopsRow(t, database.Pool, running.ID); found {
				t.Error("deregistration left the process's CI loops row")
			}

			earlier := insertEarlierBuildProcess(t, database, 0)
			requireRunners(t, database, "a live process of an earlier build, which has no CI loops row", earlier)
			ageHeartbeat(t, database, earlier, LiveWindow+time.Second)
			requireRunners(t, database, "the earlier build's row lapsed")

			// A heartbeat that finds its row gone writes it again as it registered it and commits.
			stopped.stop()
			<-stopped.stopped
			if _, err := database.Pool.Exec(ctx, deregisterStatement, stopped.ID); err != nil {
				t.Fatal(err)
			}
			if refusal, err := stopped.renew(ctx); refusal != nil || err != nil {
				t.Fatalf("renew after row deletion: %v, %v", refusal, err)
			}
			if loops, found := ciLoopsRow(t, database.Pool, stopped.ID); !found || loops != CILoopsIntake {
				t.Errorf("a rejoining process's CI loops row = %q, %t; want %s", loops, found, CILoopsIntake)
			}
			requireRunners(t, database, "after an intake process rejoined via heartbeat renewal")
			pruned, err := registerInstance(t, database, Instance{Commit: "pruned", SigningKeys: fingerprints(t, processestest.MainProcessSigningKey), CILoops: CILoopsIntake, Clock: held})
			if err != nil {
				t.Fatal(err)
			}
			ageHeartbeat(t, database, pruned.ID, PruneAge+time.Second)
			if _, err := prune(ctx, database.Pool); err != nil {
				t.Fatal(err)
			}
			if _, found := ciLoopsRow(t, database.Pool, pruned.ID); found {
				t.Error("the prune left the pruned process's CI loops row")
			}
		})
	}
}
