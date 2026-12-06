package processes

//ci:reads packages/envoy/scripts/excerpt-writes.sh TestExcerptWritesRegistrationCheckScript runs bash ../../../scripts/excerpt-writes.sh --registration-check against fresh, upgraded, unmigrated-original and pre-owed test databases

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type excerptSchemaCase struct {
	name     string
	upgraded bool
	open     func(t *testing.T) *store.Store
}

func excerptSchemaCases() []excerptSchemaCase {
	return []excerptSchemaCase{
		{
			name:     "fresh head schema",
			upgraded: false,
			open: func(t *testing.T) *store.Store {
				t.Helper()
				return storetest.Open(t)
			},
		},
		{
			name:     "upgraded from original 20261205112557",
			upgraded: true,
			open: func(t *testing.T) *store.Store {
				t.Helper()
				return storetest.OpenFrom(t, processestest.UpgradedFromOriginalKey, processestest.MigrateUpgradedFromOriginal)
			},
		},
	}
}

// assertSchemaInvariants verifies the expected column presence and, on an upgraded database, the
// preserved original 20261205112557 identity, the applied carry migration, and the unbackfilled
// main-registered process row.
func assertSchemaInvariants(t *testing.T, database *store.Store, upgraded bool) {
	t.Helper()
	hasCol := processestest.HasColumnExcerptsOwedByDocument(t, database)
	if hasCol != upgraded {
		t.Fatalf("server_processes.excerpts_owed_by_document present = %t, want %t", hasCol, upgraded)
	}
	if !upgraded {
		return
	}
	name, checksum, applied := processestest.RecordedMigration(t, database, processestest.OriginalMigrationVersion)
	if name != processestest.OriginalMigrationName || checksum != processestest.OriginalMigrationChecksum || applied != processestest.OriginalMigrationChecksum {
		t.Fatalf("recorded 20261205112557 = (%q, %q, %q), want (%q, %q, %q)",
			name, checksum, applied,
			processestest.OriginalMigrationName, processestest.OriginalMigrationChecksum, processestest.OriginalMigrationChecksum)
	}
	carryName, _, _ := processestest.RecordedMigration(t, database, processestest.CarryMigrationVersion)
	if carryName == "" {
		t.Fatalf("carry migration %d not recorded in schema_migrations", processestest.CarryMigrationVersion)
	}
	var oldCol *bool
	if err := database.Pool.QueryRow(context.Background(),
		`select excerpts_owed_by_document from server_processes where instance = $1`,
		processestest.MainProcessID).Scan(&oldCol); err != nil {
		t.Fatalf("read main process %s excerpts_owed_by_document: %v", processestest.MainProcessID, err)
	}
	if oldCol == nil || !*oldCol {
		t.Fatalf("main process %s excerpts_owed_by_document = %v, want true", processestest.MainProcessID, oldCol)
	}
	if processestest.RegistrationRowExists(t, database, processestest.MainProcessID) {
		t.Fatalf("carry migration backfilled server_process_excerpts_owed_by_document for main process %s, want empty", processestest.MainProcessID)
	}
}

// insertEarlierBuildProcess inserts a server_processes row as an earlier build writes it (no row
// in server_process_excerpts_owed_by_document), with heartbeat_at aged by age before now().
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

// TestExcerptRegistrationLiveAndFleetReadOnFreshAndUpgradedSchemas checks Live and
// ExcerptsOwedByRow across both a fresh head database (no excerpts_owed_by_document column) and a
// database upgraded from main 8684184e's original 20261205112557 migration where main's code
// registered a process before the carry migration ran.
func TestExcerptRegistrationLiveAndFleetReadOnFreshAndUpgradedSchemas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, sc := range excerptSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc.upgraded)

			requireByRow := func(what string, want bool) {
				t.Helper()
				got, err := ExcerptsOwedByRow(ctx, database.Pool)
				if err != nil {
					t.Fatalf("ExcerptsOwedByRow (%s): %v", what, err)
				}
				if got != want {
					t.Errorf("ExcerptsOwedByRow (%s) = %t, want %t", what, got, want)
				}
			}

			if sc.upgraded {
				processestest.SetMainProcessHeartbeat(t, database, time.Hour)
			}

			head1 := mustRegister(t, database, "head-1", processestest.MainProcessSigningKey)
			head2 := mustRegister(t, database, "head-2", processestest.MainProcessSigningKey)
			for _, id := range []string{head1.ID, head2.ID} {
				if !processestest.RegistrationRowExists(t, database, id) {
					t.Fatalf("head process %s has no row in server_process_excerpts_owed_by_document", id)
				}
			}

			if sc.upgraded {
				live, err := Live(ctx, database.Pool)
				if err != nil {
					t.Fatalf("Live with main process active: %v", err)
				}
				byID := map[string]Process{}
				for _, p := range live {
					byID[p.ID] = p
				}
				if !byID[head1.ID].ExcerptsOwedByDocument || !byID[head2.ID].ExcerptsOwedByDocument {
					t.Errorf("head processes in Live = (%+v, %+v), want ExcerptsOwedByDocument true for both", byID[head1.ID], byID[head2.ID])
				}
				mainProc, ok := byID[processestest.MainProcessID]
				if !ok {
					t.Fatalf("main process %s missing from Live", processestest.MainProcessID)
				}
				if mainProc.ExcerptsOwedByDocument {
					t.Errorf("main process %s ExcerptsOwedByDocument = true, want false (no registration table row)", processestest.MainProcessID)
				}
				requireByRow("two head processes beside live main process", true)

				processestest.DeregisterMainProcess(t, database)
			}

			// Two live head processes alone.
			live, err := Live(ctx, database.Pool)
			if err != nil {
				t.Fatalf("Live with two head processes: %v", err)
			}
			if len(live) != 2 {
				t.Fatalf("Live count = %d (%+v), want 2 head processes", len(live), live)
			}
			for _, p := range live {
				if !p.ExcerptsOwedByDocument {
					t.Errorf("head process %s ExcerptsOwedByDocument = false, want true", p.ID)
				}
			}
			requireByRow("two live head processes alone", false)

			// A stale earlier-build process is ignored.
			staleEarlier := insertEarlierBuildProcess(t, database, time.Hour)
			requireByRow("two head processes and a stale earlier process", false)
			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, staleEarlier); err != nil {
				t.Fatalf("delete stale earlier process: %v", err)
			}

			// A live earlier-build process flips Live and ExcerptsOwedByRow.
			liveEarlier := insertEarlierBuildProcess(t, database, 0)
			if got := liveProcess(t, database, liveEarlier); got.ExcerptsOwedByDocument {
				t.Errorf("live earlier process %s ExcerptsOwedByDocument = true, want false", liveEarlier)
			}
			requireByRow("two head processes beside a live earlier process", true)

			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, liveEarlier); err != nil {
				t.Fatalf("delete live earlier process: %v", err)
			}
			requireByRow("two head processes after earlier process removed", false)
		})
	}
}

// TestExcerptRegistrationAtomicAdmitDeregisterAndPruneWithRollback checks that admit, deregister,
// and prune each update server_processes and server_process_excerpts_owed_by_document atomically:
// commit applies both rows, and rolling back any of the three preserves the pre-transaction state
// of both tables, on both fresh and upgraded schemas.
func TestExcerptRegistrationAtomicAdmitDeregisterAndPruneWithRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, sc := range excerptSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc.upgraded)
			if sc.upgraded {
				processestest.DeregisterMainProcess(t, database)
			}

			// 1. Admission transaction rollback writes neither server_processes nor registration row.
			rolledBackID := uuid.NewString()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin admit rollback tx: %v", err)
			}
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("lock registry in admit rollback tx: %v", err)
			}
			refusal, err := admit(ctx, tx, rolledBackID, instanceHolding(t, "rolled-back", processestest.MainProcessSigningKey, nil))
			if refusal != nil || err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("admit in rollback tx: refusal=%v err=%v", refusal, err)
			}
			var bothInTx bool
			if err := tx.QueryRow(ctx, `
				select exists (select 1 from server_processes where instance = $1)
					and exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`,
				rolledBackID).Scan(&bothInTx); err != nil || !bothInTx {
				_ = tx.Rollback(ctx)
				t.Fatalf("admit inside uncommitted tx wrote both rows = %t (err=%v), want true", bothInTx, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("rollback admit tx: %v", err)
			}
			if processestest.ProcessRowExists(t, database, rolledBackID) || processestest.RegistrationRowExists(t, database, rolledBackID) {
				t.Fatalf("rolled-back admit left rows for %s: process=%t registration=%t",
					rolledBackID, processestest.ProcessRowExists(t, database, rolledBackID), processestest.RegistrationRowExists(t, database, rolledBackID))
			}

			// 2. Register two head processes on a held fake clock so heartbeats do not race aging.
			heldClock := clocktest.New(time.Now())
			procA := mustRegisterHolding(t, database, "head-a", processestest.MainProcessSigningKey, heldClock)
			procB := mustRegisterHolding(t, database, "head-b", processestest.MainProcessSigningKey, heldClock)
			for _, id := range []string{procA.ID, procB.ID} {
				if !processestest.ProcessRowExists(t, database, id) || !processestest.RegistrationRowExists(t, database, id) {
					t.Fatalf("registered process %s missing row: process=%t registration=%t",
						id, processestest.ProcessRowExists(t, database, id), processestest.RegistrationRowExists(t, database, id))
				}
			}

			// 3. Deregister rollback preserves both rows; real Deregister deletes both rows.
			tx, err = database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin deregister rollback tx: %v", err)
			}
			if err := deregister(ctx, tx, procA.ID); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("deregister in rollback tx: %v", err)
			}
			var anyInTx bool
			if err := tx.QueryRow(ctx, `
				select exists (select 1 from server_processes where instance = $1)
					or exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`,
				procA.ID).Scan(&anyInTx); err != nil || anyInTx {
				_ = tx.Rollback(ctx)
				t.Fatalf("deregister inside uncommitted tx left rows = %t (err=%v), want false", anyInTx, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("rollback deregister tx: %v", err)
			}
			if !processestest.ProcessRowExists(t, database, procA.ID) || !processestest.RegistrationRowExists(t, database, procA.ID) {
				t.Fatalf("deregister rollback lost rows for %s: process=%t registration=%t",
					procA.ID, processestest.ProcessRowExists(t, database, procA.ID), processestest.RegistrationRowExists(t, database, procA.ID))
			}

			if err := procA.Deregister(ctx); err != nil {
				t.Fatalf("Deregister procA: %v", err)
			}
			if processestest.ProcessRowExists(t, database, procA.ID) || processestest.RegistrationRowExists(t, database, procA.ID) {
				t.Fatalf("Deregister left rows for %s: process=%t registration=%t",
					procA.ID, processestest.ProcessRowExists(t, database, procA.ID), processestest.RegistrationRowExists(t, database, procA.ID))
			}
			if !processestest.ProcessRowExists(t, database, procB.ID) || !processestest.RegistrationRowExists(t, database, procB.ID) {
				t.Fatalf("Deregister of procA affected procB %s: process=%t registration=%t",
					procB.ID, processestest.ProcessRowExists(t, database, procB.ID), processestest.RegistrationRowExists(t, database, procB.ID))
			}

			// 4. Prune rollback preserves both rows; real prune deletes both rows.
			ageHeartbeat(t, database, procB.ID, PruneAge+time.Second)

			tx, err = database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin prune rollback tx: %v", err)
			}
			prunedCount, err := prune(ctx, tx)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("prune in rollback tx: %v", err)
			}
			if prunedCount != 1 {
				_ = tx.Rollback(ctx)
				t.Fatalf("prune in rollback tx pruned %d processes, want 1", prunedCount)
			}
			if err := tx.QueryRow(ctx, `
				select exists (select 1 from server_processes where instance = $1)
					or exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`,
				procB.ID).Scan(&anyInTx); err != nil || anyInTx {
				_ = tx.Rollback(ctx)
				t.Fatalf("prune inside uncommitted tx left rows = %t (err=%v), want false", anyInTx, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("rollback prune tx: %v", err)
			}
			if !processestest.ProcessRowExists(t, database, procB.ID) || !processestest.RegistrationRowExists(t, database, procB.ID) {
				t.Fatalf("prune rollback lost rows for %s: process=%t registration=%t",
					procB.ID, processestest.ProcessRowExists(t, database, procB.ID), processestest.RegistrationRowExists(t, database, procB.ID))
			}

			prunedCount, err = prune(ctx, database.Pool)
			if err != nil {
				t.Fatalf("prune procB: %v", err)
			}
			if prunedCount != 1 {
				t.Fatalf("prune procB pruned %d processes, want 1", prunedCount)
			}
			if processestest.ProcessRowExists(t, database, procB.ID) || processestest.RegistrationRowExists(t, database, procB.ID) {
				t.Fatalf("prune left rows for %s: process=%t registration=%t",
					procB.ID, processestest.ProcessRowExists(t, database, procB.ID), processestest.RegistrationRowExists(t, database, procB.ID))
			}
		})
	}
}

// TestExcerptWritesRegistrationCheckScript runs the real scripts/excerpt-writes.sh
// --registration-check mode against real Postgres databases: fresh head schema (no old column),
// upgraded original-20261205112557 schema (with main's pre-upgrade registered process), and
// base schemas that predate the registration table (skip).
func TestExcerptWritesRegistrationCheckScript(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	script := filepath.Join("..", "..", "..", "scripts", "excerpt-writes.sh")

	runCheck := func(t *testing.T, database *store.Store) (int, string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "bash", script, "--registration-check", database.Pool.Config().ConnString())
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run %s --registration-check: %v\n%s", script, err, out)
		}
		return exitErr.ExitCode(), string(out)
	}

	requireScript := func(t *testing.T, database *store.Store, what string, wantExit int) {
		t.Helper()
		code, out := runCheck(t, database)
		t.Logf("%s:\n%s", what, out)
		if code != wantExit {
			t.Fatalf("%s: exit code = %d, want %d; output:\n%s", what, code, wantExit, out)
		}
	}

	for _, sc := range excerptSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc.upgraded)

			if sc.upgraded {
				processestest.SetMainProcessHeartbeat(t, database, time.Hour)
			}
			_ = mustRegister(t, database, "head-script", processestest.MainProcessSigningKey)

			if sc.upgraded {
				requireScript(t, database, "head beside live main process", 1)
				processestest.DeregisterMainProcess(t, database)
			}

			requireScript(t, database, "head process alone", 0)

			earlier := insertEarlierBuildProcess(t, database, 0)
			requireScript(t, database, "head beside live earlier process", 1)

			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
				t.Fatalf("delete earlier process: %v", err)
			}
			requireScript(t, database, "head after earlier process removed", 0)
		})
	}

	t.Run("pre-owed schema skips", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			drop table reference_excerpt_owed;
			drop table server_process_excerpts_owed_by_document`); err != nil {
			t.Fatalf("drop 20261205112557 tables: %v", err)
		}
		requireScript(t, database, "pre-owed schema", 0)
	})

	t.Run("original owed migration predates registration table", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `drop table server_process_excerpts_owed_by_document`); err != nil {
			t.Fatalf("drop server_process_excerpts_owed_by_document: %v", err)
		}
		requireScript(t, database, "base build with original owed migration", 0)
	})
}
