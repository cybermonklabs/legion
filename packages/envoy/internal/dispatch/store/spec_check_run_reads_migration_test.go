package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testdbcost"
)

// specCheckRunReadsVersion is the migration that records each attempt of a CI-results run
// Dispatch read (spec_check_run_reads).
const specCheckRunReadsVersion = 20261201131239

// insertRunRead writes one read of run 41 of example-org/example-repo at attempt, straight into
// spec_check_run_reads, with repository, outcome, code, words and results as given.
func insertRunRead(ctx context.Context, store *Store, repository string, attempt int, outcome string, code, words *string, results int) error {
	_, err := store.Pool.Exec(ctx, `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha,
			outcome, reason_code, reason, results)
		values ($1, 41, $2, 'ACME', '.github/workflows/ci-results-push.yaml', 'push', repeat('a', 40), $3, $4, $5, $6)`,
		repository, attempt, outcome, code, words, results)
	return err
}

// tableExists is whether store's database holds a relation named table.
func tableExists(t *testing.T, store *Store, table string) bool {
	t.Helper()
	var exists bool
	if err := store.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
		t.Fatalf("read whether %s exists: %v", table, err)
	}
	return exists
}

// runRunReadsDown runs 20261201131239_spec_check_run_reads.down.sql on store's database, as an
// operator does by hand, timed as the migration it is (testdbcost.Migration), and returns its
// error.
func runRunReadsDown(t *testing.T, store *Store) error {
	t.Helper()
	const file = "20261201131239_spec_check_run_reads.down.sql"
	down, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var recordedDB string
	if testdbcost.Recording() {
		recordedDB = store.Pool.Config().ConnConfig.Database
	}
	return testdbcost.Migration(t, recordedDB, specCheckRunReadsVersion, file, func() error {
		_, err := store.Pool.Exec(context.Background(), string(down))
		return err
	})
}

// runReadsVersionRecorded is whether schema_migrations records the migration's version.
func runReadsVersionRecorded(t *testing.T, store *Store) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, specCheckRunReadsVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", specCheckRunReadsVersion, err)
	}
	return recorded
}

// TestTheSpecCheckRunReadsMigrationCreatesItsTable: the census counts no row and the table is not
// there before the migration; after it a recorded read and a refused read are kept once under
// their key, and the table's checks refuse a repository not in lower case, a refusal with no code
// or no words or a code in lower case, a refusal that counts results, and a recorded read that
// names a reason.
func TestTheSpecCheckRunReadsMigrationCreatesItsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, specCheckRunReadsVersion-1)
	if tableExists(t, store, "spec_check_run_reads") {
		t.Fatalf("spec_check_run_reads exists at %d, before its migration", specCheckRunReadsVersion-1)
	}
	if got := censusCount(t, store, specCheckRunReadsVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration creates a table and touches none", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, specCheckRunReadsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", specCheckRunReadsVersion, err)
	}

	code, words := "CALLER_NOT_THE_SHAPE", "the caller holds a second job"
	if err := insertRunRead(ctx, store, "example-org/example-repo", 1, "recorded", nil, nil, 3); err != nil {
		t.Fatalf("a recorded read: %v", err)
	}
	if err := insertRunRead(ctx, store, "example-org/example-repo", 2, "refused", &code, &words, 0); err != nil {
		t.Fatalf("a refused read: %v", err)
	}
	if err := insertRunRead(ctx, store, "example-org/example-repo", 1, "refused", &code, &words, 0); !isSQLState(err, "23505") {
		t.Fatalf("a second read of run 41 attempt 1: %v, want SQLSTATE 23505 from the key", err)
	}
	empty, lower := "", "caller_not_the_shape"
	for _, refused := range []struct {
		name, repository, outcome string
		code, words               *string
		results                   int
		constraint                string
	}{
		{"a repository not in lower case", "Example-Org/example-repo", "recorded", nil, nil, 0, "spec_check_run_reads_repository_check"},
		{"a refusal with no code", "example-org/example-repo", "refused", nil, &words, 0, "spec_check_run_reads_reason"},
		{"a refusal with no words", "example-org/example-repo", "refused", &code, nil, 0, "spec_check_run_reads_reason"},
		{"a refusal with empty words", "example-org/example-repo", "refused", &code, &empty, 0, "spec_check_run_reads_reason"},
		{"a refusal whose code is in lower case", "example-org/example-repo", "refused", &lower, &words, 0, "spec_check_run_reads_reason"},
		{"a refusal that counts results", "example-org/example-repo", "refused", &code, &words, 1, "spec_check_run_reads_reason"},
		{"a recorded read with a code", "example-org/example-repo", "recorded", &code, nil, 1, "spec_check_run_reads_reason"},
		{"a recorded read with words", "example-org/example-repo", "recorded", nil, &words, 1, "spec_check_run_reads_reason"},
		{"another outcome", "example-org/example-repo", "skipped", nil, nil, 0, "spec_check_run_reads_outcome_check"},
	} {
		var refusal *pgconn.PgError
		err := insertRunRead(ctx, store, refused.repository, 9, refused.outcome, refused.code, refused.words, refused.results)
		if !errors.As(err, &refusal) || refusal.Code != "23514" || refusal.ConstraintName != refused.constraint {
			t.Errorf("%s: %v, want SQLSTATE 23514 from %s", refused.name, err, refused.constraint)
		}
	}
	var kept string
	if err := store.Pool.QueryRow(ctx, `
		select string_agg(attempt || ' ' || outcome || ' ' || coalesce(reason_code, '-') || ' ' || results, ', ' order by attempt)
		from spec_check_run_reads`).Scan(&kept); err != nil {
		t.Fatalf("read the kept reads: %v", err)
	}
	if want := "1 recorded - 3, 2 refused CALLER_NOT_THE_SHAPE 0"; kept != want {
		t.Fatalf("the table keeps %q, want %q", kept, want)
	}
}

// TestTheSpecCheckRunReadsDownMigrationRefusesATableThatHoldsARead: with one read in the table the
// down migration fails with SQLSTATE 55000 and words that say the results of the reads stay and
// would be written again, and the read and the migration's version row both remain.
func TestTheSpecCheckRunReadsDownMigrationRefusesATableThatHoldsARead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, specCheckRunReadsVersion)
	if err := insertRunRead(ctx, store, "example-org/example-repo", 1, "recorded", nil, nil, 3); err != nil {
		t.Fatalf("a recorded read: %v", err)
	}

	err := runRunReadsDown(t, store)
	if !isSQLState(err, "55000") || !strings.Contains(err.Error(), "spec_check_results") || !strings.Contains(err.Error(), "a second time") {
		t.Fatalf("the down migration over one read: %v, want SQLSTATE 55000 saying its results stay in spec_check_results and would be written a second time", err)
	}
	var kept string
	if err := store.Pool.QueryRow(ctx, `
		select string_agg(repository || ' ' || run_id || ' ' || attempt || ' ' || outcome || ' ' || results, ', ')
		from spec_check_run_reads`).Scan(&kept); err != nil {
		t.Fatalf("read the reads after the refused down migration: %v", err)
	}
	if want := "example-org/example-repo 41 1 recorded 3"; kept != want {
		t.Fatalf("after the refused down migration the table keeps %q, want %q", kept, want)
	}
	if !runReadsVersionRecorded(t, store) {
		t.Fatalf("schema_migrations no longer records %d after the refused down migration", specCheckRunReadsVersion)
	}
}

// TestTheSpecCheckRunReadsDownMigrationDropsAnEmptyTable: on an empty table the down migration
// drops the table and deletes the version row, so the next migrate applies it again.
func TestTheSpecCheckRunReadsDownMigrationDropsAnEmptyTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, specCheckRunReadsVersion)
	if err := runRunReadsDown(t, store); err != nil {
		t.Fatalf("run the down migration over an empty table: %v", err)
	}
	if tableExists(t, store, "spec_check_run_reads") {
		t.Fatal("spec_check_run_reads exists after the down migration")
	}
	if runReadsVersionRecorded(t, store) {
		t.Fatalf("schema_migrations still records %d after the down migration", specCheckRunReadsVersion)
	}
	if err := store.migrate(ctx, migrationsThrough(t, specCheckRunReadsVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", specCheckRunReadsVersion, err)
	}
	if !tableExists(t, store, "spec_check_run_reads") {
		t.Fatal("spec_check_run_reads is not there after the migration applied again")
	}
}
