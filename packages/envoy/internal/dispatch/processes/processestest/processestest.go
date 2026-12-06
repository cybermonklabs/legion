// Package processestest builds and inspects databases upgraded from main's original
// 20261205112557_reference_excerpt_owed migration (the column-adding text replaced in place),
// with a process registered by that build before the head's carry migration runs.
//
// It imports neither processes nor storetest, so internal tests of processes import it without an
// import cycle and non-test environment-read guards see no storetest import outside storetest.
package processestest

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed testdata/20261205112557_reference_excerpt_owed.up.sql
var originalMigrationSQL string

const (
	// UpgradedFromOriginalKey is the storetest.OpenFrom template key for a database migrated
	// through main's original 20261205112557_reference_excerpt_owed migration, holding
	// MainProcessID registered with excerpts_owed_by_document = true, and then upgraded by the
	// head's migrations.
	UpgradedFromOriginalKey = "upgraded from main 8684184e 20261205112557_reference_excerpt_owed"

	// MainProcessID is the server_processes.instance written as main 8684184e's processes.admit
	// wrote it (with excerpts_owed_by_document = true and no registration-table row) before the
	// head's migrations ran.
	MainProcessID = "00000000-0000-4000-8000-000000007254"

	// MainProcessSigningKey is the DISPATCH_SIGNING_KEY setting whose fingerprints MainProcessID
	// carries, so head registrations using the same key are admitted beside it.
	MainProcessSigningKey = "K0"

	// OriginalMigrationVersion is the migration version rewritten in place.
	OriginalMigrationVersion = 20261205112557

	// OriginalMigrationName is the file name recorded for main's original 20261205112557 text.
	OriginalMigrationName = "20261205112557_reference_excerpt_owed.up.sql"

	// OriginalMigrationChecksum is the sha256 of main 8684184e's verbatim
	// 20261205112557_reference_excerpt_owed.up.sql text.
	OriginalMigrationChecksum = "781a20e23f3965ae69ba3d2358fc11e452e4735a990ab131f0c70767ec0c2446"

	// CarryMigrationVersion is the carry migration that adds
	// server_process_excerpts_owed_by_document to databases that ran the original text.
	CarryMigrationVersion = 20261206134926
)

// MigrateUpgradedFromOriginal brings an empty database through main 8684184e's migrations using
// the verbatim original 20261205112557_reference_excerpt_owed.up.sql and its real pgmigrate
// identity, registers MainProcessID with excerpts_owed_by_document = true as main's admit did, and
// then runs the head's store.Migrate over it. It is passed to storetest.OpenFrom.
func MigrateUpgradedFromOriginal(databaseURL string) error {
	sum := sha256.Sum256([]byte(originalMigrationSQL))
	if got := hex.EncodeToString(sum[:]); got != OriginalMigrationChecksum {
		return fmt.Errorf("embedded original %s has sha256 %s, want %s", OriginalMigrationName, got, OriginalMigrationChecksum)
	}
	keys, err := auth.ParseSigningKeys(MainProcessSigningKey)
	if err != nil {
		return fmt.Errorf("parse signing key %q: %w", MainProcessSigningKey, err)
	}

	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()

	// Every migration strictly before 20261205112557 on main 8684184e.
	if err := database.MigrateThrough(ctx, 20261205103102); err != nil {
		return fmt.Errorf("migrate through 20261205103102: %w", err)
	}

	// Apply main 8684184e's verbatim 20261205112557 SQL and record its original identity.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin original 20261205112557 transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, originalMigrationSQL); err != nil {
		return fmt.Errorf("apply original %s: %w", OriginalMigrationName, err)
	}
	original := pgmigrate.Migration{
		Version:  OriginalMigrationVersion,
		Name:     OriginalMigrationName,
		SQL:      originalMigrationSQL,
		Checksum: OriginalMigrationChecksum,
	}
	if err := pgmigrate.Record(ctx, tx, "schema_migrations", original); err != nil {
		return fmt.Errorf("record original %s: %w", OriginalMigrationName, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit original %s: %w", OriginalMigrationName, err)
	}

	// Apply the remaining migrations of main 8684184e; this also verifies head's Reconcile
	// accepts the replaced 20261205112557 identity.
	if err := database.MigrateThrough(ctx, 20261206023337); err != nil {
		return fmt.Errorf("migrate through main 8684184e tip (20261206023337): %w", err)
	}

	// Register a process exactly as main 8684184e's processes.admit wrote it (setting
	// server_processes.excerpts_owed_by_document = true) before the head's carry migration runs.
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			legion_state_intake, excerpts_owed_by_document)
		values ($1, '8684184e', 'build-8684184e', $2, $3, $4, '', false, $5, 1, true)`,
		MainProcessID, keys.Fingerprints(), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
	); err != nil {
		return fmt.Errorf("register main 8684184e process %s: %w", MainProcessID, err)
	}

	// Upgrade to the head schema (applies 20261206134926_server_process_excerpts_owed_by_document).
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate upgraded database to head: %w", err)
	}
	return nil
}

// SetMainProcessHeartbeat moves MainProcessID's heartbeat to now() + offset on the database's
// clock. Pass a positive offset to keep it live throughout a test, or a negative offset past
// LiveWindow to make it stale.
func SetMainProcessHeartbeat(t testing.TB, database *store.Store, offset time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() + make_interval(secs => $2) where instance = $1`,
		MainProcessID, offset.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set main process %s heartbeat offset %v: %v (%d rows)", MainProcessID, offset, err, tag.RowsAffected())
	}
}

// DeregisterMainProcess deletes MainProcessID from server_processes, as main 8684184e's
// Deregister did.
func DeregisterMainProcess(t testing.TB, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`delete from server_processes where instance = $1`, MainProcessID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister main process %s: %v (%d rows)", MainProcessID, err, tag.RowsAffected())
	}
}

// HasColumnExcerptsOwedByDocument reports whether server_processes has the old
// excerpts_owed_by_document column.
func HasColumnExcerptsOwedByDocument(t testing.TB, database *store.Store) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from information_schema.columns
			where table_schema = current_schema()
				and table_name = 'server_processes'
				and column_name = 'excerpts_owed_by_document'
		)`).Scan(&exists); err != nil {
		t.Fatalf("check server_processes.excerpts_owed_by_document column: %v", err)
	}
	return exists
}

// ProcessRowExists reports whether server_processes holds a row for instance.
func ProcessRowExists(t testing.TB, database *store.Store, instance string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_processes where instance = $1)`, instance).Scan(&exists); err != nil {
		t.Fatalf("check server_processes row for %s: %v", instance, err)
	}
	return exists
}

// RegistrationRowExists reports whether server_process_excerpts_owed_by_document holds a row for
// instance.
func RegistrationRowExists(t testing.TB, database *store.Store, instance string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`, instance).Scan(&exists); err != nil {
		t.Fatalf("check server_process_excerpts_owed_by_document row for %s: %v", instance, err)
	}
	return exists
}

// RecordedMigration reads schema_migrations for version.
func RecordedMigration(t testing.TB, database *store.Store, version int) (name, checksum, appliedChecksum string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(name, ''), coalesce(checksum, ''), coalesce(applied_checksum, '') from schema_migrations where version = $1`,
		version).Scan(&name, &checksum, &appliedChecksum); err != nil {
		t.Fatalf("read schema_migrations row for %d: %v", version, err)
	}
	return name, checksum, appliedChecksum
}
