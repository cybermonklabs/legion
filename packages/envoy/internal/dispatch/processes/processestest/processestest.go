package processestest

import (
	"context"
	_ "embed"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

//go:embed testdata/20261205112557_reference_excerpt_owed.up.sql
var originalExcerptMigrationSQL string

//go:embed testdata/20261202072449_search_text_versions_spec.up.sql
var originalKeywordMigrationSQL string

const (
	SharedPrefix20261202061244Key = "upgraded from main shared prefix through 20261202061244"

	UpgradedFromMain8684184eKey = "upgraded from main 8684184e 20261205112557_reference_excerpt_owed"

	UpgradedFromMain8e961bebKey = "upgraded from main 8e961beb"

	MainProcessID = "00000000-0000-4000-8000-000000007254"

	MainProcessSigningKey = "K0"

	MainProcessSigningKeyFingerprint = "bd835cc9563c4d6c9d29d628b96d72a7"

	OriginalExcerptMigrationVersion = 20261205112557

	OriginalExcerptMigrationName = "20261205112557_reference_excerpt_owed.up.sql"

	OriginalExcerptMigrationChecksum = "781a20e23f3965ae69ba3d2358fc11e452e4735a990ab131f0c70767ec0c2446"

	OriginalKeywordMigrationVersion = 20261202072449

	OriginalKeywordMigrationName = "20261202072449_search_text_versions_spec.up.sql"

	OriginalKeywordMigrationChecksum = "31977d88eb84b8fe93036cb3471661784c7baa6ac1146f84b97ab34f38894c01"

	CarryMigrationVersion = 20261206134926

	CarryMigrationName = "20261206134926_server_process_registrations.up.sql"
)

type Migrations struct {
	withBuildDeadline func(*store.Store) *store.Store
}

func NewMigrations(withBuildDeadline func(*store.Store) *store.Store) Migrations {
	return Migrations{withBuildDeadline: withBuildDeadline}
}

func (m Migrations) MigrateUpgradedFromMain8684184e(databaseURL string) error {
	ctx := context.Background()
	if err := m.MigrateThrough20261202061244(ctx, databaseURL); err != nil {
		return err
	}
	return m.FinishUpgradedFromMain8684184e(ctx, databaseURL)
}

func (m Migrations) MigrateUpgradedFromMain8e961beb(databaseURL string) error {
	ctx := context.Background()
	if err := m.MigrateThrough20261202061244(ctx, databaseURL); err != nil {
		return err
	}
	return m.FinishUpgradedFromMain8e961beb(ctx, databaseURL)
}

func (m Migrations) MigrateThrough20261202061244(ctx context.Context, databaseURL string) error {
	return m.onStore(ctx, databaseURL, func(database *store.Store) error {
		if err := storetest.MigrateThrough(ctx, database, 20261202061244); err != nil {
			return fmt.Errorf("migrate through 20261202061244: %w", err)
		}
		return nil
	})
}

func (m Migrations) FinishUpgradedFromMain8684184e(ctx context.Context, databaseURL string) error {
	return m.onStore(ctx, databaseURL, func(database *store.Store) error {
		if err := storetest.MigrateThrough(ctx, database, 20261205103102); err != nil {
			return fmt.Errorf("migrate through 20261205103102: %w", err)
		}

		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalExcerptMigrationVersion, Name: OriginalExcerptMigrationName,
			SQL: originalExcerptMigrationSQL, Checksum: OriginalExcerptMigrationChecksum,
		}); err != nil {
			return err
		}

		if err := storetest.MigrateThrough(ctx, database, 20261206023337); err != nil {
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
		return buildSearchIndexes(ctx, database)
	})
}

func (m Migrations) FinishUpgradedFromMain8e961beb(ctx context.Context, databaseURL string) error {
	return m.onStore(ctx, databaseURL, func(database *store.Store) error {
		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalKeywordMigrationVersion, Name: OriginalKeywordMigrationName,
			SQL: originalKeywordMigrationSQL, Checksum: OriginalKeywordMigrationChecksum,
		}); err != nil {
			return err
		}
		if err := storetest.MigrateThrough(ctx, database, 20261205103102); err != nil {
			return fmt.Errorf("migrate through 20261205103102: %w", err)
		}
		if err := applyOriginal(ctx, database, pgmigrate.Migration{
			Version: OriginalExcerptMigrationVersion, Name: OriginalExcerptMigrationName,
			SQL: originalExcerptMigrationSQL, Checksum: OriginalExcerptMigrationChecksum,
		}); err != nil {
			return err
		}
		if err := storetest.MigrateThrough(ctx, database, 20261206113015); err != nil {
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
		return buildSearchIndexes(ctx, database)
	})
}

func (m Migrations) onStore(ctx context.Context, databaseURL string, step func(database *store.Store) error) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	m.withBuildDeadline(database)
	defer database.Pool.Close()
	return step(database)
}

func buildSearchIndexes(ctx context.Context, database *store.Store) error {
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the upgraded database: %w", err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		return fmt.Errorf("retire the retired indexes on the upgraded database: %w", err)
	}
	return nil
}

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

func SetMainProcessHeartbeat(t testing.TB, database *store.Store, offset time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() + make_interval(secs => $2) where instance = $1`,
		MainProcessID, offset.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set main process %s heartbeat offset %v: %v (%d rows)", MainProcessID, offset, err, tag.RowsAffected())
	}
}

// AgeHeartbeat sets the heartbeat of process instance to age before the database's now(), the clock
// the registry measures by.
func AgeHeartbeat(t testing.TB, database *store.Store, instance string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, instance, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age process %s's heartbeat by %v: %v (%d rows)", instance, age, err, tag.RowsAffected())
	}
}

func DeregisterMainProcess(t testing.TB, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`delete from server_processes where instance = $1`, MainProcessID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deregister main process %s: %v (%d rows)", MainProcessID, err, tag.RowsAffected())
	}
}

func ExcerptRegistrationExists(t testing.TB, database *store.Store, instance string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`, instance).Scan(&exists); err != nil {
		t.Fatalf("check server_process_excerpts_owed_by_document row for %s: %v", instance, err)
	}
	return exists
}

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
