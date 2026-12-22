package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// jobsFinalProofVersion is the migration that adds the two proof columns of a run's final job
// listing, delivery_runs.jobs_final_attempt and jobs_final_digest.
const jobsFinalProofVersion = 20261222161100

// runJobsFinalProofDownByStatement runs 20261222161100_delivery_runs_jobs_final_attempt.down.sql on
// store's database as `psql -v ON_ERROR_STOP=1 -f` runs a file with autocommit: each statement on
// its own, each its own transaction, stopping at the first that fails. It answers that statement's
// error. Sending the whole file in one Exec would run it as one implicit transaction, which an
// operator's psql run does not.
func runJobsFinalProofDownByStatement(t *testing.T, store *Store) error {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/20261222161100_delivery_runs_jobs_final_attempt.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range pgmigrate.Statements(string(down)) {
		if _, err := store.Pool.Exec(context.Background(), statement); err != nil {
			return err
		}
	}
	return nil
}

// jobsFinalProofColumns is how many of the two proof columns delivery_runs holds.
func jobsFinalProofColumns(t *testing.T, store *Store) int {
	t.Helper()
	var columns int
	if err := store.Pool.QueryRow(context.Background(), `
		select count(*) from pg_attribute
		where attrelid = 'delivery_runs'::regclass and not attisdropped
			and attname in ('jobs_final_attempt', 'jobs_final_digest')`).Scan(&columns); err != nil {
		t.Fatalf("read delivery_runs' proof columns: %v", err)
	}
	return columns
}

// jobsFinalProofVersionRecorded is whether schema_migrations records the migration's version.
func jobsFinalProofVersionRecorded(t *testing.T, store *Store) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, jobsFinalProofVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", jobsFinalProofVersion, err)
	}
	return recorded
}

// deliveryRunsChangedIgnoresProof is whether delivery_runs_changed() ignores jobs_final_attempt, as
// the up file's body does and 0100_delivery_changes' does not.
func deliveryRunsChangedIgnoresProof(t *testing.T, store *Store) bool {
	t.Helper()
	var body string
	if err := store.Pool.QueryRow(context.Background(), `select prosrc from pg_proc where proname = 'delivery_runs_changed'`).Scan(&body); err != nil {
		t.Fatalf("read delivery_runs_changed()'s body: %v", err)
	}
	return strings.Contains(body, "'jobs_final_attempt'")
}

// TestAJobsFinalProofDownMigrationWhoseVersionDeleteFailsChangesNothing: run statement by statement,
// as psql runs it with autocommit, a down migration whose delete of its version row fails leaves
// both proof columns, the version row and the up file's delivery_runs_changed(). A release that
// carries the migration then still finds the columns its jobs queries name, rather than a recorded
// version whose columns are gone, and its proof writes still log no delivery change.
func TestAJobsFinalProofDownMigrationWhoseVersionDeleteFailsChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, jobsFinalProofVersion)
	if _, err := store.Pool.Exec(ctx, `
		create function refuse_jobs_final_proof_version_delete() returns trigger language plpgsql as $$
		begin
			raise exception 'refused the delete of version %', old.version;
		end $$`); err != nil {
		t.Fatalf("create the refusing trigger's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, fmt.Sprintf(`
		create trigger refuse_jobs_final_proof_version_delete before delete on schema_migrations
		for each row when (old.version = %d)
		execute function refuse_jobs_final_proof_version_delete()`, jobsFinalProofVersion)); err != nil {
		t.Fatalf("create the trigger that refuses the version row's delete: %v", err)
	}
	err := runJobsFinalProofDownByStatement(t, store)
	if refusal := fmt.Sprintf("refused the delete of version %d", jobsFinalProofVersion); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("run the down migration with its version delete refused = %v, want that refusal", err)
	}
	if columns := jobsFinalProofColumns(t, store); columns != 2 {
		t.Fatalf("delivery_runs holds %d of its 2 proof columns after the refused down migration, want both", columns)
	}
	if !jobsFinalProofVersionRecorded(t, store) {
		t.Fatalf("schema_migrations no longer records %d after the refused down migration", jobsFinalProofVersion)
	}
	if !deliveryRunsChangedIgnoresProof(t, store) {
		t.Fatal("delivery_runs_changed() no longer ignores jobs_final_attempt after the refused down migration")
	}
}

// TestTheJobsFinalProofDownMigrationDropsItsColumnsAndItsVersion: run statement by statement, the
// down migration drops both proof columns and deletes the version row, so the next migrate applies
// the migration again and the columns are back.
func TestTheJobsFinalProofDownMigrationDropsItsColumnsAndItsVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, jobsFinalProofVersion)
	if err := runJobsFinalProofDownByStatement(t, store); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	if columns := jobsFinalProofColumns(t, store); columns != 0 {
		t.Fatalf("delivery_runs holds %d proof columns after the down migration, want none", columns)
	}
	if jobsFinalProofVersionRecorded(t, store) {
		t.Fatalf("schema_migrations still records %d after the down migration", jobsFinalProofVersion)
	}
	if err := store.migrate(ctx, migrationsThrough(t, jobsFinalProofVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", jobsFinalProofVersion, err)
	}
	if columns := jobsFinalProofColumns(t, store); columns != 2 {
		t.Fatalf("delivery_runs holds %d of its 2 proof columns after the migration applied again, want both", columns)
	}
	if !jobsFinalProofVersionRecorded(t, store) {
		t.Fatalf("schema_migrations does not record %d after the migration applied again", jobsFinalProofVersion)
	}
}
