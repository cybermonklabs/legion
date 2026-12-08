package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The store package's own test helpers, whose only change is testdbcost's measurement, do the same
// database work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same
// values and errors, and the same statements in the same order. In each copy of the binary the
// scenario builds a version template on the package's ladder (migratedTemplates.template) and
// copies it (openDatabaseCopy, which copyOfTemplate makes), moves the copy forward (migrateThrough)
// and applies the next migration file by hand (applyMigrationFile), opens another copy of that
// template (openMigratedTestStore), makes a database of a locale (localeDatabase), opens a copy of
// the newest template (openTestStore) and each migrated store a helper of the package opens
// (openFillTestStore, openFleetStore, openLabelTestStore), runs the spec-check down migration on
// one (runRunReadsDown), and drops a test database and the role a test made in it
// (dropRoleAfterTestDatabase). Each step's databases are dropped by its own cleanups, one step
// after another, and the ladder's templates by TestMain (dropAll). It prints each database's
// migrations, what each helper answered, and whether the database and role remain after their
// cleanups.
// runSessionTitlesBootScale is not here: its CHECKPOINT needs pg_checkpoint, which the issue pod's
// test login lacks.
//
// TestMain fixes storeTests.pools before any helper starts. Every pool opened by the four
// in-package openers pings on every acquire in both copies; ordinary tests keep ShouldPing nil.
//
// The runner's lock watch is left out: the ladder's builds (templateLadder.lockingClock) and
// migrateThrough's store migrate on a clocktest.Fake that nothing moves, in both modes, since
// whether the watch dials a connection of its own, and what it reads on it, depends on timing,
// which the recorder moves (SetLockingClockForTest says how). pgmigrate's own tests cover the watch
// instead: TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans: []string{
			"migrate direct", "migrate store.migrateThrough",
			"create store.templateLadder", "migrate store.templateLadder", "drop store.templateLadder",
			"create store.copyOfTemplate", "drop store.copyOfTemplate",
			"drop store.dropRoleAfterTestDatabase", "create store.localeDatabase", "drop store.localeDatabase",
			"drop store.setunsetCleanup",
		},
		Run: func(t *testing.T) {
			ctx := context.Background()
			// Every migrate of the copy runs the runner's timers on a clock that never moves, so
			// its lock watch never dials. The copy runs this test alone, before any ask of the
			// package's ladder.
			unmoved := clocktest.New(time.Unix(0, 0).UTC())
			migratedTemplates.lockingClock = unmoved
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
				template := migratedTemplates.template(t, admin, 1)
				setunset.Value(t, "migratedTemplates.template: %s", setunset.Normalize(template))
				setunset.Value(t, "migratedTemplates.template again: %t", migratedTemplates.template(t, admin, 1) == template)
				database := openDatabaseCopy(t, admin, "dispatch_setunset_"+randomDatabaseSuffix(t), template)
				describe(t, "openDatabaseCopy", database)
				database.locking.Clock = unmoved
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
			t.Run("openMigratedTestStore", func(t *testing.T) { describe(t, "openMigratedTestStore", openMigratedTestStore(t, 1)) })
			t.Run("localeDatabase", func(t *testing.T) {
				database, name := localeDatabase(t, "encoding 'UTF8' locale 'C'")
				var encoding, locale string
				err := database.Pool.QueryRow(ctx, "select pg_encoding_to_char(encoding), datcollate from pg_database where datname = current_database()").Scan(&encoding, &locale)
				setunset.Value(t, "localeDatabase: %s, %s, %s, %v", setunset.Normalize(name), encoding, locale, err)
				if err != nil {
					t.Fatal(err)
				}
			})
			t.Run("openTestStore and runRunReadsDown", func(t *testing.T) {
				database := openTestStore(t)
				describe(t, "openTestStore", database)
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
					err := drop.Statement(func() error {
						_, err := admin.Exec(context.Background(), statement)
						return err
					})
					drop.End(err)
					if err != nil {
						parent.Errorf("compensate for the scenario's cleanup: %s: %v", statement, err)
					}
					dropRole := "drop role if exists " + pgx.Identifier{cleanupRole}.Sanitize()
					if _, err := admin.Exec(context.Background(), dropRole); err != nil {
						parent.Errorf("compensate for the scenario's cleanup: %s: %v", dropRole, err)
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

// This build has no later migration or rung that consumes its product. A changed migration
// record or schema reaches the value comparison through a copy, not a later setup failure.
// The ladder and copy cleanups use their known created names, not a value the scenario prints.
func TestTheTemplateBuildReturnsTheSameSchemaWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans: []string{
			"create store.templateLadder", "migrate store.templateLadder", "drop store.templateLadder",
			"create store.copyOfTemplate", "drop store.copyOfTemplate",
		},
		Run: func(t *testing.T) {
			ctx := context.Background()
			admin := adminDatabaseURL(t)
			ladder := ladderOver(t, admin, ladderTestSet)
			ladder.lockingClock = clocktest.New(time.Unix(0, 0).UTC())
			rung := &templateRung{version: 2, name: "dispatch_template_" + randomDatabaseSuffix(t), built: make(chan struct{})}
			ladder.build(t, admin, rung, nil)
			database := openDatabaseCopy(t, admin, "dispatch_setunset_"+randomDatabaseSuffix(t), rung.name)
			var schema string
			var versions []int64
			var relations, columns, constraints []string
			err := database.Pool.QueryRow(ctx, `
				select current_schema(),
				       array(select version from schema_migrations order by version),
				       array(select tablename from pg_tables
				             where schemaname = current_schema() order by tablename),
				       array(select table_name || '.' || column_name || ': ' || udt_name || ' ' || is_nullable
				             from information_schema.columns where table_schema = current_schema()
				             order by table_name, ordinal_position),
				       array(select conrelid::regclass::text || ': ' || pg_get_constraintdef(oid)
				             from pg_constraint where connamespace = current_schema()::regnamespace
				             order by conrelid::regclass::text, conname)`).Scan(&schema, &versions, &relations, &columns, &constraints)
			setunset.Value(t, "templateLadder.build product: schema %s, versions %v, relations %q, columns %q, constraints %q, error %v",
				schema, versions, relations, columns, constraints, err)
			if err != nil {
				t.Fatalf("read the completed template's copy: %v", err)
			}
		},
	})
}

// The ladder's own drop runs before Run returns, so its actual error and the remaining database
// are compared. As in the broker's drop scenario, an upstream IS_TEMPLATE mark makes Postgres
// refuse the real drop with 42809; clearing it permits the next drop. Cleanup also clears it and
// drops the known database if setup or a helper fails. Neither returned error supplies cleanup.
func TestTheTemplateDropsReturnTheSameErrorsWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans: []string{
			"create store.templateLadder", "migrate store.templateLadder", "drop store.templateLadder",
		},
		Run: func(t *testing.T) {
			ctx := context.Background()
			admin := adminDatabaseURL(t)
			upstream, err := url.Parse(setunset.Upstream(t, "DISPATCH_TEST_DATABASE_URL"))
			if err != nil {
				t.Fatal("the upstream server's URL does not parse")
			}
			observer, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, testdb.DatabaseURL(*upstream, "postgres")))
			if err != nil {
				t.Fatalf("connect to observe the ladder's template: %v", err)
			}
			t.Cleanup(func() { observer.Close(ctx) })
			ladder := ladderOver(t, admin, ladderTestSet)
			ladder.lockingClock = clocktest.New(time.Unix(0, 0).UTC())
			name := "dispatch_template_" + randomDatabaseSuffix(t)
			quoted := pgx.Identifier{name}.Sanitize()
			t.Cleanup(func() {
				var exists bool
				if err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name).Scan(&exists); err != nil {
					t.Errorf("look for the ladder's template during cleanup: %v", err)
				} else if !exists {
					return
				}
				if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template false"); err != nil {
					t.Errorf("clear the ladder's template mark during cleanup: %v", err)
				}
				drop := testdbcost.Start(t, "drop", "store.setunsetCleanup", testdbcost.String("database", "template"), testdbcost.DB(name))
				err := drop.Statement(func() error {
					_, err := observer.Exec(ctx, "drop database if exists "+quoted+" with (force)")
					return err
				})
				drop.End(err)
				if err != nil {
					t.Errorf("drop the ladder's known template during cleanup: %v", err)
				}
			})
			rung := &templateRung{version: 2, name: name, built: make(chan struct{})}
			ladder.build(t, admin, rung, nil)
			if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template true"); err != nil {
				t.Fatalf("mark the ladder's database as a template: %v", err)
			}
			describe := func(what string, failure error) (bool, bool) {
				var exists, marked bool
				if err := observer.QueryRow(ctx, `
					select exists (select from pg_database where datname = $1),
					       coalesce((select datistemplate from pg_database where datname = $1), false)`,
					name).Scan(&exists, &marked); err != nil {
					t.Fatalf("read the ladder's template after its drop: %v", err)
				}
				setunset.Value(t, "%s: error %s, remaining database %s, exists %t, is_template %t",
					what, setunset.Normalize(fmt.Sprint(failure)), setunset.Normalize(name), exists, marked)
				return exists, marked
			}
			failure := ladder.dropAll(admin)
			exists, marked := describe("templateLadder.dropAll refused", failure)
			var postgres *pgconn.PgError
			if !errors.As(failure, &postgres) || postgres.Code != "42809" {
				t.Fatalf("drop the marked template = %v, want SQLSTATE 42809", failure)
			}
			if !exists || !marked {
				t.Fatal("the refused drop did not leave the marked template on the server")
			}
			if _, err := observer.Exec(ctx, "alter database "+quoted+" is_template false"); err != nil {
				t.Fatalf("clear the ladder's template mark: %v", err)
			}
			failure = ladder.dropAll(admin)
			exists, _ = describe("templateLadder.dropAll after clearing the mark", failure)
			if failure != nil || exists {
				t.Fatalf("drop the unmarked template = %v, database remains %t; want no error and no database", failure, exists)
			}
		},
	})
}
