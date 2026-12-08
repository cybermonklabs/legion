// Package processestest builds and inspects databases that ran main's original column-adding
// registration migrations, with a process registered by that build before the head's carry
// migration runs.
//
// It imports neither processes nor storetest, so internal tests of processes import it without an
// import cycle and non-test environment-read guards see no storetest import outside storetest.
package processestest

import (
	"context"
	_ "embed"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed testdata/20261205112557_reference_excerpt_owed.up.sql
var originalExcerptMigrationSQL string

//go:embed testdata/20261202072449_search_text_versions_spec.up.sql
var originalKeywordMigrationSQL string

const (
	// SharedPrefix20261202061244Key is the storetest template key for a database this build's
	// migrations brought from empty through 20261202061244 (MigrateThrough20261202061244): the
	// schema both upgraded-from-main databases hold before either applies anything else, which
	// their templates copy.
	SharedPrefix20261202061244Key = "upgraded from main shared prefix through 20261202061244"

	// UpgradedFromMain8684184eKey is the storetest template key for a database migrated
	// through main's original 20261205112557_reference_excerpt_owed migration, holding
	// MainProcessID registered with excerpts_owed_by_document = true, and then upgraded by the
	// head's migrations.
	UpgradedFromMain8684184eKey = "upgraded from main 8684184e 20261205112557_reference_excerpt_owed"

	// UpgradedFromMain8e961bebKey is the storetest template key for a database that ran
	// both original column-adding registration migrations and main 8e961beb's admit before head.
	UpgradedFromMain8e961bebKey = "upgraded from main 8e961beb"

	// MainProcessID is the server_processes.instance written as main's admit wrote it before
	// head's carry migration: excerpts_owed_by_document true, keyword_spec_vectors 1 where its
	// original migration ran, and no registration-table row of either kind.
	MainProcessID = "00000000-0000-4000-8000-000000007254"

	// MainProcessSigningKey is the DISPATCH_SIGNING_KEY setting whose fingerprints MainProcessID
	// carries, so head registrations using the same key are admitted beside it.
	MainProcessSigningKey = "K0"

	// MainProcessSigningKeyFingerprint is auth's fingerprint of MainProcessSigningKey, the one
	// fingerprint MainProcessID registers. The package holds the value rather than computing it
	// because the module-order rule dispatch-module-order-platform refuses an import of auth from
	// internal/dispatch/processes; processes' TestMainProcessSigningKeyFingerprintIsAuths holds it
	// to auth.ParseSigningKeys(MainProcessSigningKey).Fingerprints().
	MainProcessSigningKeyFingerprint = "bd835cc9563c4d6c9d29d628b96d72a7"

	// OriginalExcerptMigrationVersion is the excerpt registration migration rewritten in place.
	OriginalExcerptMigrationVersion = 20261205112557

	// OriginalExcerptMigrationName is the file name recorded for main's original 20261205112557
	// text.
	OriginalExcerptMigrationName = "20261205112557_reference_excerpt_owed.up.sql"

	// OriginalExcerptMigrationChecksum is the sha256 of main 8684184e's verbatim
	// 20261205112557_reference_excerpt_owed.up.sql text.
	OriginalExcerptMigrationChecksum = "781a20e23f3965ae69ba3d2358fc11e452e4735a990ab131f0c70767ec0c2446"

	// OriginalKeywordMigrationVersion is the keyword registration migration rewritten in place.
	OriginalKeywordMigrationVersion = 20261202072449

	// OriginalKeywordMigrationName is main 8e961beb's keyword migration file name.
	OriginalKeywordMigrationName = "20261202072449_search_text_versions_spec.up.sql"

	// OriginalKeywordMigrationChecksum is the sha256 of main 8e961beb's verbatim keyword text.
	OriginalKeywordMigrationChecksum = "31977d88eb84b8fe93036cb3471661784c7baa6ac1146f84b97ab34f38894c01"

	// CarryMigrationVersion adds both registration tables to databases that ran replaced text.
	CarryMigrationVersion = 20261206134926

	// CarryMigrationName is the carry migration's file name, which schema_migrations records.
	CarryMigrationName = "20261206134926_server_process_registrations.up.sql"
)

// MigrateUpgradedFromMain8684184e rebuilds, from an empty database, the shape and pgmigrate
// identity of a database that ran main 8684184e's original 20261205112557_reference_excerpt_owed
// text: MigrateThrough20261202061244, then FinishUpgradedFromMain8684184e, on the database
// databaseURL names. It is passed to storetest.OpenFrom.
func MigrateUpgradedFromMain8684184e(databaseURL string) error {
	ctx := context.Background()
	if err := MigrateThrough20261202061244(ctx, databaseURL); err != nil {
		return err
	}
	return FinishUpgradedFromMain8684184e(ctx, databaseURL)
}

// MigrateUpgradedFromMain8e961beb rebuilds, from an empty database, a database that ran both of
// main 8e961beb's original registration migrations and its admit before head's carry migration:
// MigrateThrough20261202061244, then FinishUpgradedFromMain8e961beb, on the database databaseURL
// names. It is passed to storetest.OpenFrom.
func MigrateUpgradedFromMain8e961beb(databaseURL string) error {
	ctx := context.Background()
	if err := MigrateThrough20261202061244(ctx, databaseURL); err != nil {
		return err
	}
	return FinishUpgradedFromMain8e961beb(ctx, databaseURL)
}

// MigrateThrough20261202061244 applies this build's migrations through 20261202061244, the last
// version below main 8e961beb's original 20261202072449, to the database databaseURL names. Both
// upgraded-from-main databases run this build's files alone up to there, so a template of it
// (SharedPrefix20261202061244Key) serves as the start of both FinishUpgradedFromMain8684184e and
// FinishUpgradedFromMain8e961beb. It closes its store's pool before it returns.
func MigrateThrough20261202061244(ctx context.Context, databaseURL string) error {
	return onStore(ctx, databaseURL, func(database *store.Store) error {
		// MigrateThrough requires an existing version; this is the last one below 20261202072449.
		if err := database.MigrateThrough(ctx, 20261202061244); err != nil {
			return fmt.Errorf("migrate through 20261202061244: %w", err)
		}
		return nil
	})
}

// FinishUpgradedFromMain8684184e brings a database at 20261202061244 (MigrateThrough20261202061244)
// to the shape and pgmigrate identity of one that ran main 8684184e's original
// 20261205112557_reference_excerpt_owed text. It applies this build's migrations through
// 20261205103102, main 8684184e's last version below 20261205112557, then the verbatim original
// text recorded under its original identity, then this build's migrations through 20261206023337,
// main 8684184e's newest version. Those are this build's files, not main 8684184e's whole set: a
// later main adds versions below 20261206023337 (20261205141619). It then registers MainProcessID
// with excerpts_owed_by_document = true as main's admit did, and runs this build's store.Migrate
// over it. It runs this build's 20261202072449, which main 8684184e did not have, so the database
// has no server_processes.keyword_spec_vectors column. It closes its store's pool before it
// returns.
func FinishUpgradedFromMain8684184e(ctx context.Context, databaseURL string) error {
	return onStore(ctx, databaseURL, func(database *store.Store) error {
		if err := database.MigrateThrough(ctx, 20261205103102); err != nil {
			return fmt.Errorf("migrate through 20261205103102: %w", err)
		}

		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalExcerptMigrationVersion, Name: OriginalExcerptMigrationName,
			SQL: originalExcerptMigrationSQL, Checksum: OriginalExcerptMigrationChecksum,
		}); err != nil {
			return err
		}

		// These migrations' judgment of the recorded rows accepts the original 20261205112557
		// identity.
		if err := database.MigrateThrough(ctx, 20261206023337); err != nil {
			return fmt.Errorf("migrate through main 8684184e tip (20261206023337): %w", err)
		}

		if _, err := database.Pool.Exec(ctx, `
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
				legion_state_intake, excerpts_owed_by_document)
			values ($1, '8684184e', 'build-8684184e', $2, $3, $4, '', false, $5, 1, true)`,
			MainProcessID, []string{MainProcessSigningKeyFingerprint}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
		); err != nil {
			return fmt.Errorf("register main 8684184e process %s: %w", MainProcessID, err)
		}

		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate upgraded database to head: %w", err)
		}
		return nil
	})
}

// FinishUpgradedFromMain8e961beb brings a database at 20261202061244
// (MigrateThrough20261202061244) to main 8e961beb's: it applies main 8e961beb's verbatim original
// keyword registration text, this build's files up to its verbatim original excerpt registration
// text, that text, and this build's files through that main's newest version, 20261206113015,
// recording both originals under their original identities. It registers MainProcessID exactly as
// that build's admit did, with both old column values and neither registration row, then runs
// head's carry migration. It closes its store's pool before it returns.
func FinishUpgradedFromMain8e961beb(ctx context.Context, databaseURL string) error {
	return onStore(ctx, databaseURL, func(database *store.Store) error {
		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalKeywordMigrationVersion, Name: OriginalKeywordMigrationName,
			SQL: originalKeywordMigrationSQL, Checksum: OriginalKeywordMigrationChecksum,
		}); err != nil {
			return err
		}
		if err := database.MigrateThrough(ctx, 20261205103102); err != nil {
			return fmt.Errorf("migrate through 20261205103102: %w", err)
		}
		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalExcerptMigrationVersion, Name: OriginalExcerptMigrationName,
			SQL: originalExcerptMigrationSQL, Checksum: OriginalExcerptMigrationChecksum,
		}); err != nil {
			return err
		}
		if err := database.MigrateThrough(ctx, 20261206113015); err != nil {
			return fmt.Errorf("migrate through main 8e961beb tip (20261206113015): %w", err)
		}

		if _, err := database.Pool.Exec(ctx, `
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
				legion_state_intake, keyword_spec_vectors, excerpts_owed_by_document)
			values ($1, '8e961beb', 'build-8e961beb', $2, $3, $4, '', false, $5, 1, 1, true)`,
			MainProcessID, []string{MainProcessSigningKeyFingerprint}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
		); err != nil {
			return fmt.Errorf("register main 8e961beb process %s: %w", MainProcessID, err)
		}
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate upgraded database to head: %w", err)
		}
		return nil
	})
}

// onStore runs step on a store opened on the database databaseURL names, and closes the store's
// pool before it returns.
func onStore(ctx context.Context, databaseURL string, step func(database *store.Store) error) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	return step(database)
}

// applyOriginal checks the embedded text's checksum and applies it with its original identity in
// one transaction, as main's runner did.
func applyOriginal(ctx context.Context, database *store.Store, original pgmigrate.Migration) error {
	if got := pgmigrate.Checksum([]byte(original.SQL)); got != original.Checksum {
		return fmt.Errorf("embedded original %s has sha256 %s, want %s", original.Name, got, original.Checksum)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin original %s transaction: %w", original.Name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, original.SQL); err != nil {
		return fmt.Errorf("apply original %s: %w", original.Name, err)
	}
	if err := pgmigrate.Record(ctx, tx, "schema_migrations", original); err != nil {
		return fmt.Errorf("record original %s: %w", original.Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit original %s: %w", original.Name, err)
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

// DeregisterMainProcess deletes MainProcessID from server_processes, as both original builds'
// Deregister did.
func DeregisterMainProcess(t testing.TB, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`delete from server_processes where instance = $1`, MainProcessID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister main process %s: %v (%d rows)", MainProcessID, err, tag.RowsAffected())
	}
}

// HasColumn reports whether server_processes has column.
func HasColumn(t testing.TB, database *store.Store, column string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from information_schema.columns
			where table_schema = current_schema()
				and table_name = 'server_processes'
				and column_name = $1
		)`, column).Scan(&exists); err != nil {
		t.Fatalf("check server_processes.%s column: %v", column, err)
	}
	return exists
}

// ExcerptRegistrationExists reports whether server_process_excerpts_owed_by_document holds a row
// for instance.
func ExcerptRegistrationExists(t testing.TB, database *store.Store, instance string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`, instance).Scan(&exists); err != nil {
		t.Fatalf("check server_process_excerpts_owed_by_document row for %s: %v", instance, err)
	}
	return exists
}

// KeywordRegistration reports whether instance has a keyword registration row and its value.
// A missing row answers false and 0.
func KeywordRegistration(t testing.TB, database *store.Store, instance string) (exists bool, vectors int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from server_process_keyword_spec_vectors where instance = $1),
			coalesce((select keyword_spec_vectors from server_process_keyword_spec_vectors where instance = $1), 0)`,
		instance).Scan(&exists, &vectors); err != nil {
		t.Fatalf("read server_process_keyword_spec_vectors row for %s: %v", instance, err)
	}
	return exists, vectors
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
