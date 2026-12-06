package processes

//ci:reads packages/envoy/scripts/excerpt-writes.sh TestExcerptWritesRegistrationCheckScript runs bash ../../../scripts/excerpt-writes.sh --registration-check against fresh head, upgraded-from-original, pre-owed and original-owed-migration test databases

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

// registryRows reports, in one read through q, whether server_processes and
// server_process_excerpts_owed_by_document each hold a row for id.
func registryRows(t *testing.T, q rowQuerier, id string) (process, registration bool) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select exists (select from server_processes where instance = $1),
			exists (select from server_process_excerpts_owed_by_document where instance = $1)`,
		id).Scan(&process, &registration); err != nil {
		t.Fatalf("read process %s's registry rows: %v", id, err)
	}
	return process, registration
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
			rolledBack(t, database, func(tx pgx.Tx) {
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
					t.Fatalf("lock registry in admit rollback tx: %v", err)
				}
				refusal, err := admit(ctx, tx, rolledBackID, instanceHolding(t, "rolled-back", processestest.MainProcessSigningKey, nil))
				if refusal != nil || err != nil {
					t.Fatalf("admit in rollback tx: refusal=%v err=%v", refusal, err)
				}
				if process, registration := registryRows(t, tx, rolledBackID); !process || !registration {
					t.Fatalf("admit inside uncommitted tx wrote process=%t registration=%t, want both", process, registration)
				}
			})
			if process, registration := registryRows(t, database.Pool, rolledBackID); process || registration {
				t.Fatalf("rolled-back admit left rows for %s: process=%t registration=%t", rolledBackID, process, registration)
			}

			// 2. Register two head processes on a held fake clock so heartbeats do not race aging.
			heldClock := clocktest.New(time.Now())
			procA := mustRegisterHolding(t, database, "head-a", processestest.MainProcessSigningKey, heldClock)
			procB := mustRegisterHolding(t, database, "head-b", processestest.MainProcessSigningKey, heldClock)
			for _, id := range []string{procA.ID, procB.ID} {
				if process, registration := registryRows(t, database.Pool, id); !process || !registration {
					t.Fatalf("registered process %s missing row: process=%t registration=%t", id, process, registration)
				}
			}

			// 3. Deregister rollback preserves both rows; real Deregister deletes both rows.
			rolledBack(t, database, func(tx pgx.Tx) {
				if err := deregister(ctx, tx, procA.ID); err != nil {
					t.Fatalf("deregister in rollback tx: %v", err)
				}
				if process, registration := registryRows(t, tx, procA.ID); process || registration {
					t.Fatalf("deregister inside uncommitted tx left process=%t registration=%t, want neither", process, registration)
				}
			})
			if process, registration := registryRows(t, database.Pool, procA.ID); !process || !registration {
				t.Fatalf("deregister rollback lost rows for %s: process=%t registration=%t", procA.ID, process, registration)
			}

			if err := procA.Deregister(ctx); err != nil {
				t.Fatalf("Deregister procA: %v", err)
			}
			if process, registration := registryRows(t, database.Pool, procA.ID); process || registration {
				t.Fatalf("Deregister left rows for %s: process=%t registration=%t", procA.ID, process, registration)
			}
			if process, registration := registryRows(t, database.Pool, procB.ID); !process || !registration {
				t.Fatalf("Deregister of procA affected procB %s: process=%t registration=%t", procB.ID, process, registration)
			}

			// 4. Prune rollback preserves both rows; real prune deletes both rows.
			ageHeartbeat(t, database, procB.ID, PruneAge+time.Second)

			rolledBack(t, database, func(tx pgx.Tx) {
				prunedCount, err := prune(ctx, tx)
				if err != nil {
					t.Fatalf("prune in rollback tx: %v", err)
				}
				if prunedCount != 1 {
					t.Fatalf("prune in rollback tx pruned %d processes, want 1", prunedCount)
				}
				if process, registration := registryRows(t, tx, procB.ID); process || registration {
					t.Fatalf("prune inside uncommitted tx left process=%t registration=%t, want neither", process, registration)
				}
			})
			if process, registration := registryRows(t, database.Pool, procB.ID); !process || !registration {
				t.Fatalf("prune rollback lost rows for %s: process=%t registration=%t", procB.ID, process, registration)
			}

			prunedCount, err := prune(ctx, database.Pool)
			if err != nil {
				t.Fatalf("prune procB: %v", err)
			}
			if prunedCount != 1 {
				t.Fatalf("prune procB pruned %d processes, want 1", prunedCount)
			}
			if process, registration := registryRows(t, database.Pool, procB.ID); process || registration {
				t.Fatalf("prune left rows for %s: process=%t registration=%t", procB.ID, process, registration)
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
		if _, err := database.Pool.Exec(ctx, `
			drop table server_process_excerpts_owed_by_document;
			alter table server_processes add column excerpts_owed_by_document boolean`); err != nil {
			t.Fatalf("restore the original 20261205112557 schema: %v", err)
		}
		requireScript(t, database, "base build with original owed migration", 0)
	})
}
