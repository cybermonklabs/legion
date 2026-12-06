package store

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The store package's own test helpers, whose only change is testdbcost's measurement, do the same
// database work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same
// values and errors, and the same statements in the same order. In each copy of the binary the
// scenario builds a version template (migratedTemplate) and copies it (openDatabaseCopy), moves the
// copy forward (migrateThrough) and applies the next migration file by hand (applyMigrationFile),
// migrates a database through version 1 (migratedThrough), makes a database of a locale
// (localeDatabase), opens each migrated store a helper of the package opens (migratedEmptyStore,
// openFillTestStore, openFleetStore, openLabelTestStore, openMigratedProjectStore), runs the
// spec-check down migration on one (runRunReadsDown), and drops a test database and the role a test
// made in it (dropRoleAfterTestDatabase). Each step's databases are dropped by its own cleanups, one
// step after another, and the version template by TestMain. It prints each database's migrations,
// what each helper answered, and whether the database and role remain after their cleanups.
// runSessionTitlesBootScale is not here: its CHECKPOINT needs pg_checkpoint, which the issue pod's
// test login lacks.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans: []string{
			"migrate direct", "migrate store.migrateThrough",
			"create store.migratedTemplate", "migrate store.migratedTemplate",
			"create store.openDatabaseCopy", "drop store.openDatabaseCopy", "drop store.TestMain",
			"drop store.dropRoleAfterTestDatabase", "create store.localeDatabase", "drop store.localeDatabase",
			"migrate store.migratedThrough", "migrate store.migratedEmptyStore", "migrate store.openFillTestStore",
			"migrate store.openFleetStore", "migrate store.openLabelTestStore", "migrate store.openMigratedProjectStore",
			"drop store.setunsetCleanup",
		},
		Run: func(t *testing.T) {
			ctx := context.Background()
			describe := func(t *testing.T, what string, database *Store) {
				t.Helper()
				var migrations int
				var newest int64
				err := database.Pool.QueryRow(ctx, "select count(*), coalesce(max(version), 0) from schema_migrations").Scan(&migrations, &newest)
				setunset.Value(t, "%s: %s, %d migrations through %d, %v", what, setunset.Normalize(database.Pool.Config().ConnConfig.Database), migrations, newest, err)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Run("templates and direct migrations", func(t *testing.T) {
				admin := adminDatabaseURL(t)
				template := migratedTemplate(t, admin, 1)
				setunset.Value(t, "migratedTemplate: %s", setunset.Normalize(template))
				setunset.Value(t, "migratedTemplate again: %t", migratedTemplate(t, admin, 1) == template)
				database := openDatabaseCopy(t, admin, "dispatch_setunset_"+randomDatabaseSuffix(t), template)
				describe(t, "openDatabaseCopy", database)
				migrateThrough(t, database, 2)
				describe(t, "migrateThrough", database)
				// 0003 is past the version the copy records, so applying it by hand skips no migration.
				applyMigrationFile(t, database, "0003_events_unpublished_all.up.sql")
				var index string
				err := database.Pool.QueryRow(ctx, "select pg_get_indexdef('events_unpublished'::regclass)").Scan(&index)
				setunset.Value(t, "applyMigrationFile: %s, %v", index, err)
				if err != nil {
					t.Fatal(err)
				}
			})
			t.Run("migratedThrough", func(t *testing.T) { describe(t, "migratedThrough", migratedThrough(t, 1)) })
			t.Run("localeDatabase", func(t *testing.T) {
				database, name := localeDatabase(t, "encoding 'UTF8' locale 'C'")
				var encoding, locale string
				err := database.Pool.QueryRow(ctx, "select pg_encoding_to_char(encoding), datcollate from pg_database where datname = current_database()").Scan(&encoding, &locale)
				setunset.Value(t, "localeDatabase: %s, %s, %s, %v", setunset.Normalize(name), encoding, locale, err)
				if err != nil {
					t.Fatal(err)
				}
			})
			t.Run("migratedEmptyStore and runRunReadsDown", func(t *testing.T) {
				database := migratedEmptyStore(t)
				describe(t, "migratedEmptyStore", database)
				setunset.Value(t, "runRunReadsDown: %v", runRunReadsDown(t, database))
				setunset.Value(t, "runRunReadsDown left its table: %t", tableExists(t, database, "spec_check_run_reads"))
			})
			t.Run("openFillTestStore", func(t *testing.T) {
				database, rows := openFillTestStore(t, 2)
				describe(t, "openFillTestStore", database)
				setunset.Value(t, "openFillTestStore: %d returned rows, %d unlabelled", rows, unlabelledEmbeddings(t, database))
			})
			t.Run("openFleetStore", func(t *testing.T) {
				database, owners := openFleetStore(t)
				describe(t, "openFleetStore", database)
				for _, owner := range owners.all() {
					if owner == owners.document {
						// The document's id is gen_random_uuid()'s, which no two runs share.
						_, err := uuid.Parse(owner.Key)
						setunset.Value(t, "openFleetStore owner: %s, a uuid: %t", owner.Kind, err == nil)
						continue
					}
					setunset.Value(t, "openFleetStore owner: %s %s", owner.Kind, owner.Key)
				}
			})
			t.Run("openLabelTestStore", func(t *testing.T) {
				database := openLabelTestStore(t)
				describe(t, "openLabelTestStore", database)
				var issues, embeddings int
				err := database.Pool.QueryRow(ctx, "select (select count(*) from issues), (select count(*) from embeddings)").Scan(&issues, &embeddings)
				setunset.Value(t, "openLabelTestStore: %d issues, %d embeddings, %v", issues, embeddings, err)
				if err != nil {
					t.Fatal(err)
				}
			})
			t.Run("openMigratedProjectStore", func(t *testing.T) { describe(t, "openMigratedProjectStore", openMigratedProjectStore(t)) })
			adminURL := adminDatabaseURL(t)
			admin, err := pgx.Connect(ctx, testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_setunset_admin"))
			if err != nil {
				t.Fatalf("connect to the scenario's own admin database: %v", err)
			}
			t.Cleanup(func() { admin.Close(context.Background()) })
			parent := t
			var cleanupDatabase, cleanupRole string
			t.Run("dropRoleAfterTestDatabase", func(t *testing.T) {
				database := openEmptyTestStore(t)
				role := "setunset_role_" + randomDatabaseSuffix(t)
				if _, err := database.Pool.Exec(ctx, "create role "+role+" nologin"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, role) })
				cleanupDatabase, cleanupRole = database.Pool.Config().ConnConfig.Database, role
				// The parent compensates only after it reads the subtest's cleanup state.
				// Both statements run in either mode, even when the helper left nothing.
				parent.Cleanup(func() {
					statement := "drop database if exists " + pgx.Identifier{cleanupDatabase}.Sanitize() + " with (force)"
					drop := testdbcost.Start(parent, "drop", "store.setunsetCleanup", testdbcost.String("database", "test"), testdbcost.DB(cleanupDatabase))
					_, err := admin.Exec(context.Background(), statement)
					drop.End(err)
					if err != nil {
						parent.Errorf("compensate for the scenario's cleanup: %s: %v", statement, err)
					}
					statement = "drop role if exists " + pgx.Identifier{cleanupRole}.Sanitize()
					if _, err := admin.Exec(context.Background(), statement); err != nil {
						parent.Errorf("compensate for the scenario's cleanup: %s: %v", statement, err)
					}
				})
				setunset.Value(t, "dropRoleAfterTestDatabase's input: %s, %s", setunset.Normalize(database.Pool.Config().ConnConfig.Database), setunset.Normalize(role))
			})
			var databaseRemains, roleRemains bool
			err = admin.QueryRow(ctx, `
				select exists (select from pg_database where datname = $1),
				       exists (select from pg_roles where rolname = $2)`,
				cleanupDatabase, cleanupRole).Scan(&databaseRemains, &roleRemains)
			setunset.Value(t, "dropRoleAfterTestDatabase's state after cleanup: database remains %t, role remains %t, %v",
				databaseRemains, roleRemains, err)
			if err != nil {
				t.Fatal(err)
			}
			setunset.Value(t, "all synchronous database and role cleanups finished")
		},
	})
}
