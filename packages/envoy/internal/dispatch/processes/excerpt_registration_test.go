package processes

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testtmp"
)

// registrationSchemaCase is one database shape the registration tests run on: a fresh head
// database, or one that ran main's original column-adding text of the excerpt registration
// (upgraded) and, where keywordColumn is set, of the keyword registration too.
type registrationSchemaCase struct {
	name          string
	upgraded      bool
	keywordColumn bool
	open          func(t *testing.T) *store.Store
}

// upgradedSharedPrefixTemplate is this build's migrations from empty through 20261202061244, the
// schema both upgraded-from-main templates copy, built once per test binary for both.
var upgradedSharedPrefixTemplate = storetest.Built{
	Key:   processestest.SharedPrefix20261202061244Key,
	From:  storetest.Template1,
	Build: processestest.MigrateThrough20261202061244,
}

// upgradedFromMain8684184eTemplate and upgradedFromMain8e961bebTemplate are the two
// upgraded-from-main databases, each a copy of the shared prefix that its Finish brings on. The
// package's TestMain makes both before the tests (storetest.MainEagerBuilt).
var (
	upgradedFromMain8684184eTemplate = storetest.Built{
		Key:   processestest.UpgradedFromMain8684184eKey,
		From:  &upgradedSharedPrefixTemplate,
		Build: processestest.FinishUpgradedFromMain8684184e,
	}
	upgradedFromMain8e961bebTemplate = storetest.Built{
		Key:   processestest.UpgradedFromMain8e961bebKey,
		From:  &upgradedSharedPrefixTemplate,
		Build: processestest.FinishUpgradedFromMain8e961beb,
	}
)

func registrationSchemaCases() []registrationSchemaCase {
	return []registrationSchemaCase{
		{
			name:     "fresh head schema",
			upgraded: false,
			open: func(t *testing.T) *store.Store {
				t.Helper()
				return storetest.Open(t)
			},
		},
		{
			name:     "upgraded from main 8684184e",
			upgraded: true,
			open: func(t *testing.T) *store.Store {
				t.Helper()
				return storetest.OpenBuilt(t, upgradedFromMain8684184eTemplate)
			},
		},
		{
			name:          "upgraded from main 8e961beb",
			upgraded:      true,
			keywordColumn: true,
			open: func(t *testing.T) *store.Store {
				t.Helper()
				return storetest.OpenBuilt(t, upgradedFromMain8e961bebTemplate)
			},
		},
	}
}

// The upgraded templates serve present-time search as a small-table boot does.
func TestUpgradedMainFixturesHaveSearchIndexes(t *testing.T) {
	t.Parallel()
	for _, sc := range registrationSchemaCases() {
		if !sc.upgraded {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			control := sc.open(t)
			if _, err := control.Pool.Exec(t.Context(), "drop index search_items_bm25_issue"); err != nil {
				t.Fatalf("remove an index from the control: %v", err)
			}
			ready, err := control.SearchIndexesReady(t.Context())
			if err != nil || ready {
				t.Fatalf("the control with a missing index is ready=%t, err=%v; want false and no error", ready, err)
			}

			database := sc.open(t)
			ready, err = database.SearchIndexesReady(t.Context())
			if err != nil || !ready {
				t.Fatalf("the upgraded fixture is ready=%t, err=%v; want true and no error", ready, err)
			}
		})
	}
}

// hnswIndexesOfEmbeddings is the name of each HNSW index of embeddings in database, valid or not,
// in order.
func hnswIndexesOfEmbeddings(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw'`).Scan(&names); err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	return names
}

// Every registration schema, storetest's fresh head (Open) and the upgraded databases
// processestest builds, ends without the indexes this release retires, as a booted server leaves a
// database once it serves: migration 0072 builds embeddings_cosine on each, and the harness drops
// it after its migrations (store.Store.RetireIndexes). The HNSW indexes of embeddings are the three
// per-kind graphs alone. The control rebuilds the graph on another copy of the same template, as a
// rollback's rebuild does, and reads it there, so a reading that could not see the graph fails.
func TestEveryRegistrationSchemaHoldsNoRetiredIndex(t *testing.T) {
	t.Parallel()
	perKind := []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			control := sc.open(t)
			for _, statement := range store.RetiredIndexRebuildsForTest() {
				if _, err := control.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("rebuild %q on the control: %v", statement, err)
				}
			}
			if got, want := hnswIndexesOfEmbeddings(t, control), []string{"embeddings_cosine", "embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}; !slices.Equal(got, want) {
				t.Fatalf("the control with the graph rebuilt holds the HNSW indexes %q; want %q", got, want)
			}
			database := sc.open(t)
			if got := hnswIndexesOfEmbeddings(t, database); !slices.Equal(got, perKind) {
				t.Fatalf("the HNSW indexes of embeddings are %q; want the per-kind graphs alone, %q", got, perKind)
			}
			for _, name := range store.RetiredIndexes() {
				var stands bool
				if err := database.Pool.QueryRow(t.Context(), "select to_regclass($1) is not null", name).Scan(&stands); err != nil || stands {
					t.Fatalf("the retired index %s stands: %t, %v; want it gone", name, stands, err)
				}
			}
		})
	}
}

// assertSchemaInvariants checks which old columns exist, the original identities where their text
// ran, the carry's identity, and main's unchanged column values without backfilled registrations.
// The fixture is unchanged here, before registrations or transitions begin, so these reads share
// one batch.
func assertSchemaInvariants(t *testing.T, database *store.Store, sc registrationSchemaCase) {
	t.Helper()
	columns := []struct {
		name string
		want bool
	}{
		{"excerpts_owed_by_document", sc.upgraded},
		{"keyword_spec_vectors", sc.keywordColumn},
	}
	const recordedMigrationSQL = `select coalesce(name, ''), coalesce(checksum, ''), coalesce(applied_checksum, '') from schema_migrations where version = $1`
	batch := &pgx.Batch{}
	for _, column := range columns {
		batch.Queue(`
			select exists (
				select 1 from information_schema.columns
				where table_schema = current_schema()
					and table_name = 'server_processes'
					and column_name = $1
			)`, column.name)
	}
	batch.Queue(recordedMigrationSQL, processestest.CarryMigrationVersion)
	if sc.upgraded {
		batch.Queue(recordedMigrationSQL, processestest.OriginalExcerptMigrationVersion)
		if sc.keywordColumn {
			batch.Queue(recordedMigrationSQL, processestest.OriginalKeywordMigrationVersion)
		}
		// Inspect old values through the row's JSON so this check also runs where the keyword
		// column does not exist. No serving reader uses either old column.
		batch.Queue(`
			select (to_jsonb(p)->>'excerpts_owed_by_document')::boolean,
				(to_jsonb(p)->>'keyword_spec_vectors')::integer
			from server_processes p where instance = $1`,
			processestest.MainProcessID)
		batch.Queue(`select exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`,
			processestest.MainProcessID)
		batch.Queue(`
			select exists (select from server_process_keyword_spec_vectors where instance = $1),
				coalesce((select keyword_spec_vectors from server_process_keyword_spec_vectors where instance = $1), 0)`,
			processestest.MainProcessID)
	}
	results := database.Pool.SendBatch(context.Background(), batch)
	defer func() {
		if err := results.Close(); err != nil {
			t.Errorf("close schema invariant reads: %v", err)
		}
	}()
	for _, column := range columns {
		var got bool
		if err := results.QueryRow().Scan(&got); err != nil {
			t.Fatalf("check server_processes.%s column: %v", column.name, err)
		}
		if got != column.want {
			t.Fatalf("server_processes.%s present = %t, want %t", column.name, got, column.want)
		}
	}
	var carryName, carryChecksum, carryApplied string
	if err := results.QueryRow().Scan(&carryName, &carryChecksum, &carryApplied); err != nil {
		t.Fatalf("read schema_migrations row for %d: %v", processestest.CarryMigrationVersion, err)
	}
	if carryName != processestest.CarryMigrationName {
		t.Fatalf("carry migration recorded as %q, want %s", carryName, processestest.CarryMigrationName)
	}
	if !sc.upgraded {
		return
	}
	requireOriginal := func(version int, wantName, wantChecksum string) {
		t.Helper()
		var name, checksum, applied string
		if err := results.QueryRow().Scan(&name, &checksum, &applied); err != nil {
			t.Fatalf("read schema_migrations row for %d: %v", version, err)
		}
		if name != wantName || checksum != wantChecksum || applied != wantChecksum {
			t.Fatalf("recorded %d = (%q, %q, %q), want (%q, %q, %q)",
				version, name, checksum, applied, wantName, wantChecksum, wantChecksum)
		}
	}
	requireOriginal(processestest.OriginalExcerptMigrationVersion, processestest.OriginalExcerptMigrationName, processestest.OriginalExcerptMigrationChecksum)
	if sc.keywordColumn {
		requireOriginal(processestest.OriginalKeywordMigrationVersion, processestest.OriginalKeywordMigrationName, processestest.OriginalKeywordMigrationChecksum)
	}
	var oldExcerpt *bool
	var oldKeyword *int
	if err := results.QueryRow().Scan(&oldExcerpt, &oldKeyword); err != nil {
		t.Fatalf("read main process %s's old column values: %v", processestest.MainProcessID, err)
	}
	if oldExcerpt == nil || !*oldExcerpt {
		t.Fatalf("main process %s excerpts_owed_by_document = %v, want true", processestest.MainProcessID, oldExcerpt)
	}
	if sc.keywordColumn && (oldKeyword == nil || *oldKeyword != 1) {
		t.Fatalf("main process %s keyword_spec_vectors = %v, want 1", processestest.MainProcessID, oldKeyword)
	}
	var excerptExists bool
	if err := results.QueryRow().Scan(&excerptExists); err != nil {
		t.Fatalf("check server_process_excerpts_owed_by_document row for %s: %v", processestest.MainProcessID, err)
	}
	if excerptExists {
		t.Fatalf("carry backfilled excerpt registration for main process %s, want empty", processestest.MainProcessID)
	}
	var keywordExists bool
	var keywordVectors int
	if err := results.QueryRow().Scan(&keywordExists, &keywordVectors); err != nil {
		t.Fatalf("read server_process_keyword_spec_vectors row for %s: %v", processestest.MainProcessID, err)
	}
	if keywordExists {
		t.Fatalf("carry backfilled keyword registration for main process %s, want empty", processestest.MainProcessID)
	}
}

// insertEarlierBuildProcess inserts a server_processes row as an earlier build writes it (no row
// in either registration table), with heartbeat_at aged by age before now().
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

// registryRows reports in one read whether the process and each of the three registration tables
// this test reads (excerpts, keyword, search upkeep) hold id.
func registryRows(t *testing.T, q store.Queryer, id string) (process, excerpt, keyword, upkeep bool) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select exists (select from server_processes where instance = $1),
			exists (select from server_process_excerpts_owed_by_document where instance = $1),
			exists (select from server_process_keyword_spec_vectors where instance = $1),
			exists (select from server_process_search_upkeep where instance = $1)`,
		id).Scan(&process, &excerpt, &keyword, &upkeep); err != nil {
		t.Fatalf("read process %s's registry rows: %v", id, err)
	}
	return process, excerpt, keyword, upkeep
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
// ExcerptsOwedByRow on a fresh head database and databases upgraded from main 8684184e and
// 8e961beb, where main registered a process before the carry migration ran.
func TestExcerptRegistrationLiveAndFleetReadOnFreshAndUpgradedSchemas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc)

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
				if !processestest.ExcerptRegistrationExists(t, database, id) {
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

			staleEarlier := insertEarlierBuildProcess(t, database, time.Hour)
			requireByRow("two head processes and a stale earlier process", false)
			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, staleEarlier); err != nil {
				t.Fatalf("delete stale earlier process: %v", err)
			}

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

// TestRegistrationRollbackKeepsAllFourRowsAndCommitWritesOrDeletesAll checks, on fresh and
// upgraded schemas, that rolled-back admission, deregistration and prune leave the process's
// server_processes, excerpt, keyword and search upkeep rows as they were, and a committed change
// writes or deletes all four.
func TestRegistrationRollbackKeepsAllFourRowsAndCommitWritesOrDeletesAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc)
			if sc.upgraded {
				processestest.DeregisterMainProcess(t, database)
			}
			requireRows := func(q store.Queryer, id, what string, want bool) {
				t.Helper()
				process, excerpt, keyword, upkeep := registryRows(t, q, id)
				if process != want || excerpt != want || keyword != want || upkeep != want {
					t.Fatalf("%s: process=%t excerpt=%t keyword=%t upkeep=%t, want all %t", what, process, excerpt, keyword, upkeep, want)
				}
			}

			rolledBackID := uuid.NewString()
			rolledBack(t, database, func(tx pgx.Tx) {
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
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

			ageHeartbeat(t, database, procB.ID, PruneAge+time.Second)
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
		})
	}
}

// runRegistrationCheck runs scripts/excerpt-writes.sh --registration-check on databaseURL and
// answers the script's exit code and its output, standard error included.
func runRegistrationCheck(t *testing.T, databaseURL string) (int, string) {
	t.Helper()
	script := filepath.Join("..", "..", "..", "scripts", "excerpt-writes.sh")
	cmd := exec.CommandContext(context.Background(), "bash", script, "--registration-check", databaseURL)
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

// TestExcerptWritesRegistrationCheckScript runs scripts/excerpt-writes.sh --registration-check
// against fresh head, both upgraded main schemas with their pre-upgrade process, and base
// schemas that predate the registration table (skip).
func TestExcerptWritesRegistrationCheckScript(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	requireScript := func(t *testing.T, database *store.Store, what string, wantExit int) {
		t.Helper()
		code, out := runRegistrationCheck(t, database.Pool.Config().ConnString())
		t.Logf("%s:\n%s", what, out)
		if code != wantExit {
			t.Fatalf("%s: exit code = %d, want %d; output:\n%s", what, code, wantExit, out)
		}
	}

	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc)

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

// TestExcerptWritesRegistrationCheckRefusesUnreachableDatabase runs scripts/excerpt-writes.sh
// --registration-check with psql on a socket directory that does not exist, so psql reaches no
// server and exits 2: the check refuses with exit 1 and its diagnostic after psql's own error,
// and says neither that it passed nor that it skipped.
//
// It opens no database, but it skips where its neighbours' storetest.Open does, when no test
// database is set: neither DISPATCH_TEST_DATABASE_URL nor the variable
// DISPATCH_TEST_DATABASE_URL_FROM names is set. A run without a test database need not have psql,
// and without psql the script exits with "psql is required" before the check runs.
func TestExcerptWritesRegistrationCheckRefusesUnreachableDatabase(t *testing.T) {
	t.Parallel()
	if from := os.Getenv(storetest.DatabaseURLFromEnv); os.Getenv(storetest.DatabaseURLEnv) == "" && (from == "" || os.Getenv(from) == "") {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set to run Postgres-backed Dispatch tests")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed Dispatch tests")
	}
	socketDir := filepath.Join(testtmp.Dir(t, "no-server/.s.PGSQL.5432"), "no-server")
	code, out := runRegistrationCheck(t, "postgres:///postgres?host="+url.QueryEscape(socketDir))
	t.Logf("unreachable database:\n%s", out)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; output:\n%s", code, out)
	}
	const refusal = "excerpt-writes: to_regclass('public.server_process_excerpts_owed_by_document') answered ''"
	if !slices.Contains(strings.Split(out, "\n"), refusal) {
		t.Fatalf("output holds no line %q; output:\n%s", refusal, out)
	}
	// psql's own error names the socket it tried, which is under socketDir.
	if !strings.Contains(out, socketDir) {
		t.Fatalf("output names no socket under %s, so psql's own error is missing; output:\n%s", socketDir, out)
	}
	for _, line := range []string{"excerpt-writes: registration check passed", "excerpt-writes: registration check skipped"} {
		if strings.Contains(out, line) {
			t.Fatalf("output holds %q; output:\n%s", line, out)
		}
	}
}

func TestExcerptWritesRegistrationCheckPreservesCountFailureExitStatus(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		alter table server_processes rename column heartbeat_at to unavailable_heartbeat`); err != nil {
		t.Fatalf("make the registration count fail: %v", err)
	}
	code, out := runRegistrationCheck(t, database.Pool.Config().ConnString())
	if code != 1 {
		t.Fatalf("registration count error: exit code = %d, want 1; output:\n%s", code, out)
	}
	if !strings.Contains(out, "heartbeat_at") || !strings.Contains(out, "does not exist") {
		t.Fatalf("missing SQL error for the registration count; output:\n%s", out)
	}
	for _, claim := range []string{"registration check passed", "registration check skipped"} {
		if strings.Contains(out, claim) {
			t.Fatalf("failed count claims %q; output:\n%s", claim, out)
		}
	}
}

// processestest holds MainProcessSigningKey's fingerprint as a value, since the module-order rule
// refuses its import of auth, and registers MainProcessID with it. The value must be auth's
// fingerprint of that key, or a head process registered with the key is refused beside the main
// process; the control is another key, whose fingerprint is not that value.
func TestMainProcessSigningKeyFingerprintIsAuths(t *testing.T) {
	t.Parallel()
	got := fingerprints(t, processestest.MainProcessSigningKey)
	if len(got) != 1 || got[0] != processestest.MainProcessSigningKeyFingerprint {
		t.Fatalf("auth's fingerprints of MainProcessSigningKey %q are %q, want [%q]",
			processestest.MainProcessSigningKey, got, processestest.MainProcessSigningKeyFingerprint)
	}
	other := fingerprints(t, "K1")
	if len(other) != 1 || other[0] == processestest.MainProcessSigningKeyFingerprint {
		t.Fatalf("auth's fingerprints of control key K1 are %q, want one other than %q",
			other, processestest.MainProcessSigningKeyFingerprint)
	}
}
