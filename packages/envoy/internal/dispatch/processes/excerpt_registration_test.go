package processes

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// insertEarlierBuildProcess inserts a server_processes row as an earlier build writes it (no row
// in any registration table), with heartbeat_at aged by age before now().
func insertEarlierBuildProcess(t *testing.T, database *store.Store, age time.Duration) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable,
			owner_lock_protocol, legion_state_intake, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', $1, 3, 3, $2, $3, now() - make_interval(secs => $4))
		returning instance::text`,
		fingerprints(t, processestest.MainProcessSigningKey), store.OwnerLockProtocol, LegionStateIntake, age.Seconds(),
	).Scan(&id); err != nil {
		t.Fatalf("insert earlier-build server_processes row: %v", err)
	}
	return id
}

func registryRows(t *testing.T, q store.Queryer, id string) (process, excerpt, keyword, upkeep, forms bool) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select exists (select from server_processes where instance = $1),
			exists (select from server_process_excerpts_owed_by_document where instance = $1),
			exists (select from server_process_keyword_spec_vectors where instance = $1),
			exists (select from server_process_search_upkeep where instance = $1),
			exists (select from server_process_version_forms where instance = $1)`,
		id).Scan(&process, &excerpt, &keyword, &upkeep, &forms); err != nil {
		t.Fatalf("read process %s's registry rows: %v", id, err)
	}
	return process, excerpt, keyword, upkeep, forms
}

// rolledBack runs change in a transaction of database's pool and rolls the transaction back, also
// when change fails the test. It returns only once the rollback ran, so what the caller reads
// after it is the committed state.
func rolledBack(t *testing.T, database *store.Store, change func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction to roll back: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	change(tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
}

func TestLiveReadsWhetherAProcessOwesExcerptsByDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	head := mustRegister(t, database, "head", processestest.MainProcessSigningKey)
	if !liveProcess(t, database, head.ID).ExcerptsOwedByDocument {
		t.Error("a process of this build is read as owing excerpts by row")
	}
	if earlier := insertEarlierBuildProcess(t, database, 0); liveProcess(t, database, earlier).ExcerptsOwedByDocument {
		t.Error("a process of an earlier build is read as owing excerpts by document")
	}
}

// TestRegistrationRollbackKeepsEveryRowAndCommitWritesOrDeletesThemAll checks that rolled-back
// admission, deregistration and prune leave the process's server_processes row and its excerpt,
// keyword and version forms rows as they were, and a committed change writes or deletes them all.
func TestRegistrationRollbackKeepsEveryRowAndCommitWritesOrDeletesThemAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	database := storetest.Open(t)
	requireRows := func(q store.Queryer, id, what string, want bool) {
		t.Helper()
		process, excerpt, keyword, upkeep, forms := registryRows(t, q, id)
		if process != want || excerpt != want || keyword != want || upkeep != want || forms != want {
			t.Fatalf("%s: process=%t excerpt=%t keyword=%t upkeep=%t forms=%t, want all %t",
				what, process, excerpt, keyword, upkeep, forms, want)
		}
	}

	rolledBackID := uuid.NewString()
	rolledBack(t, database, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, advisorystore.ProcessRegistryKey); err != nil {
			t.Fatalf("lock registry in admit rollback tx: %v", err)
		}
		refusal, err := admit(ctx, tx, rolledBackID, instanceHolding(t, "rolled-back", processestest.MainProcessSigningKey, nil))
		if refusal != nil || err != nil {
			t.Fatalf("admit in rollback tx: refusal=%v err=%v", refusal, err)
		}
		requireRows(tx, rolledBackID, "admit inside uncommitted tx", true)
	})
	requireRows(database.Pool, rolledBackID, "rolled-back admit", false)

	// A held clock keeps heartbeats from racing the aged row below.
	heldClock := clocktest.New(time.Now())
	procA := mustRegisterHolding(t, database, "head-a", processestest.MainProcessSigningKey, heldClock)
	procB := mustRegisterHolding(t, database, "head-b", processestest.MainProcessSigningKey, heldClock)
	for _, id := range []string{procA.ID, procB.ID} {
		requireRows(database.Pool, id, "committed Register", true)
	}

	rolledBack(t, database, func(tx pgx.Tx) {
		if err := deregister(ctx, tx, procA.ID); err != nil {
			t.Fatalf("deregister in rollback tx: %v", err)
		}
		requireRows(tx, procA.ID, "deregister inside uncommitted tx", false)
	})
	requireRows(database.Pool, procA.ID, "deregister rollback", true)
	if err := procA.Deregister(ctx); err != nil {
		t.Fatalf("Deregister procA: %v", err)
	}
	requireRows(database.Pool, procA.ID, "committed Deregister", false)
	requireRows(database.Pool, procB.ID, "Deregister of procA leaves procB", true)

	processestest.AgeHeartbeat(t, database, procB.ID, PruneAge+time.Second)
	rolledBack(t, database, func(tx pgx.Tx) {
		prunedCount, err := prune(ctx, tx)
		if err != nil || prunedCount != 1 {
			t.Fatalf("prune in rollback tx = %d, %v; want 1, nil", prunedCount, err)
		}
		requireRows(tx, procB.ID, "prune inside uncommitted tx", false)
	})
	requireRows(database.Pool, procB.ID, "prune rollback", true)
	prunedCount, err := prune(ctx, database.Pool)
	if err != nil || prunedCount != 1 {
		t.Fatalf("prune procB = %d, %v; want 1, nil", prunedCount, err)
	}
	requireRows(database.Pool, procB.ID, "committed prune", false)
}
