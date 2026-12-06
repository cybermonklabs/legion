package textcheck

import (
	"strings"
	"testing"
)

// migrationReadersExempt names the functions of test code that read shipped migration text and
// run none of it, by file and function, each with what it does with the text instead.
var migrationReadersExempt = map[string]string{
	"internal/cipher/store/identity_test.go TestTheShippedSetMatchesADatabaseAnEarlierRunnerMigrated": "loads the set only to count it; " +
		"its migrations run through the store's Migrate, which pgmigratetest.CheckVersionsOfAnEarlierRunner calls and which reports each",
	"internal/cipher/store/migrate_guard_test.go TestMigrationSetIsNumberedOneToN":                        "hands the embedded set to pgmigratetest.CheckNumberedOneToN, which reads its file names",
	"internal/cipher/store/migrate_guard_test.go TestEveryMigrationFileIsEmbedded":                        "hands the embedded set to pgmigratetest.CheckEmbedsEveryFile, which compares its files with the directory's",
	"internal/cipher/store/migrate_guard_test.go TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates": "hands the embedded set to pgmigratetest.CheckTouchedTablesAreKnown, which reads each file's text for the tables it names",
	"internal/dispatch/api/projection_store_test.go requireNoMigrationWritesAProjection":                  "reads each file's text for the clauses that write a projected table, and runs none",
	"internal/dispatch/docs/graph_edges_cutover_test.go createPreviousGraphEdges": "cuts the select of graph_edges out of the migration's text and creates a view of " +
		"another name from it; the migration itself never runs",
	"internal/dispatch/graphstore/index_plan_test.go requireIndexSetOfTheFirstMigration":                           "reads each file's text for the indexes it declares, and runs none",
	"internal/dispatch/store/btree_gin_migration_test.go TestTheBtreeGinMigrationIsOneCreateExtensionStatement":    "splits the migration's text into its statements (pgmigrate.Statements) and runs none",
	"internal/dispatch/store/census_test.go TestCensusPassesAFreshDatabase":                                        "hands the embedded set to census, which reads the catalog, counts the rows of each pending migration and applies none",
	"internal/dispatch/store/census_test.go TestTheAnswersAndBacklogIndexMigrationsCreateNoExtension":              "reads two migrations' text (MigrationText) for their words, and runs neither",
	"internal/dispatch/store/document_search_migrations_test.go TestTheTriggerMigrationsTouchOnlyWhatTheyMustLock": "reads each file's text for the tables pgmigrate.TouchedTables finds in it, and runs none",
	"internal/dispatch/store/dsn_refusal_test.go TestTheStorePrintsNoPartOfTheDatabasePassword": "hands the embedded set to census over a DSN whose password no error may print; " +
		"the census applies nothing",
	"internal/dispatch/store/embedded_migrations_test.go TestTheEmbeddedMigrationsPassEveryCheckLoadMakes": "loads the embedded set to hold it to Load's checks, and runs none",
	"internal/dispatch/store/identity_test.go TestTheShippedSetMatchesADatabaseAnEarlierRunnerMigrated": "loads the set only to count it; " +
		"its migrations run through the store's Migrate, which pgmigratetest.CheckVersionsOfAnEarlierRunner calls and which reports each",
	"internal/dispatch/store/issues_last_event_at_census_test.go migrationBefore": "lists the embedded files' names for the version below one, and reads no file's text",
	"internal/dispatch/store/issues_search_fastupdate_migrations_test.go TestTheIssuesSearchFastupdateMigrationTouchesOnlyIssues": "reads the migration's text for the tables " +
		"TouchedTables and CensusTables find in it, and runs none of it",
	"internal/dispatch/store/issues_search_spec_migrations_test.go TestTheIssuesSearchSpecMigrationsTouchOnlyWhatTheyMustLock":       "reads each file's text for the tables pgmigrate.TouchedTables finds in it, and runs none",
	"internal/dispatch/store/next_number_test.go TestMigrationSetRefusesANewMigrationNumberedAfterTheShippedSet":                     "loads the embedded set for its versions and names, and runs none",
	"internal/dispatch/store/question_map_revisions_migration_test.go TestTheQuestionMapRevisionsMigrationTouchesOnlyWhatItMustLock": "reads the migration's text for the tables pgmigrate.TouchedTables finds in it, and runs none of it",
	"internal/dispatch/store/question_map_revisions_migration_test.go TestTheQuestionMapRevisionTriggersLockTheirTablesInOneOrder":   "reads the migration's text for the order of its triggers, and runs none of it",
	"internal/dispatch/store/refs_decisions_forms_migrations_test.go TestTheRefsDecisionsFormsSeedRunsAfterEveryTriggerOfTheQueue":   "loads the shipped set for the versions of the seed and of the queue's five triggers, found by name, which it compares, and runs none",
	"internal/dispatch/store/repo_projects_migration_test.go censusCount":                                                            "hands the set migrationsThrough answers to census, which applies none",
	"internal/dispatch/store/search_items_migrations_test.go TestSearchItemsMigrationsTouchOnlyWhatTheyMustLock":                     "reads each file's text for the tables pgmigrate.TouchedTables finds in it, and runs none",
	"internal/dispatch/store/search_items_migrations_test.go TestSearchItemsQueueTriggersLockTheirTablesInOneOrder":                  "reads the migration's text for the order of its triggers, and runs none",
	"internal/dispatch/store/search_term_queue_migrations_test.go TestTheSearchTermQueueMigrationsTouchOnlyWhatTheyMustLock":         "reads each file's text for the tables pgmigrate.TouchedTables finds in it, and runs none",
	"internal/dispatch/store/search_term_queue_migrations_test.go TestTheSearchTermQueueTriggersLockTheirTablesInOneOrder":           "reads the migration's text for the order of its triggers, and runs none",
	"internal/dispatch/store/store_test.go TestMigrationSetTakesNumbersThenTimestamps":                                               "loads the embedded set for its versions, which migrationid.Check judges, and runs none",
	"internal/dispatch/store/store_test.go TestEveryMigrationFileIsEmbedded":                                                         "hands the embedded set to pgmigratetest.CheckEmbedsEveryFile, which compares its files with the directory's",
	"internal/dispatch/store/store_test.go TestEveryMigrationFromTheCensusRuleOnDeclaresACensus":                                     "hands the embedded set to pgmigratetest.CheckCensusDeclaredFrom, which reads which files declare a census",
	"internal/dispatch/store/store_test.go TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates":                                  "hands the embedded set to pgmigratetest.CheckTouchedTablesAreKnown, which reads each file's text for the tables it names",
	"internal/dispatch/store/store_test.go TestTheBlockEmbeddingMigrationsLockOneTableEach":                                          "loads the embedded set for the tables five migrations' text names (TouchedTables), and runs none",
	"internal/dispatch/store/store_test.go assertRecordsEveryVersion":                                                                "loads the embedded set for its versions, which it compares with the rows schema_migrations records",
	"internal/dispatch/store/touched_tables_test.go TestTheTablesThisChildsMigrationsTouch":                                          "reads each file thisChildsMigrations lists for the tables pgmigrate.TouchedTables finds in its text, which it logs, and runs none",
	"internal/dispatch/textversions/reread_plan_test.go TestTheReReadsLogReadUsesItsIndex":                                           "reads the index's migration for the predicate its text holds, and runs none of it",
	"internal/pgmigrate/nontransactional_test.go TestLoadBuiltKeepsTheMarkerChecks":                                                  "loads a set the test writes in an fstest.MapFS, no shipped migration, and runs none",
	"internal/pgmigrate/parse_tree_test.go TestConstantsReadTheArmTheParserSets": "parses a migration's text (parseStatements) for the constant its column default " +
		"holds, and runs none of it",
	"internal/pgmigrate/parse_tree_test.go TestTheTypedWalkReadsEveryNodeThatNamesARelationOrAFunction": "parses two migrations' text (parseStatements) for the " +
		"relations their statements name, and runs none of it",
}

// Every migration a test runs is timed, whoever runs it. A store, or pgmigrate's package
// functions, apply one through pgmigrate's Report points (Locking.Exec and
// Locking.ExecNonTransactional), which report it to migrationtime and so to testdbcost's
// observer; test code that runs a migration's statements itself runs them inside
// testdbcost.Migration. Two rules over every Go file of the module hold that:
//
//   - an Exec(<ctx>, <x>.SQL), with no argument after the statement, outside the Report points'
//     files runs inside a testdbcost.Migration call (a call that passes arguments runs a statement
//     of its own, not a migration: refs' held_document_plan_test.go, explaintest's batch.go);
//   - a function of a test file, or of a test helper package, that reads shipped migration text
//     (migrationFiles, migrations.All, MigrationText, shippedMigrations, LoadBuilt, or a ReadFile
//     whose path names a migrations directory, by a literal or a constant of its package) calls
//     testdbcost.Migration, hands the text to a runner that reports it (a store's Migrate,
//     applyMigration, pgmigrate.Exec or ExecNonTransactional), or answers it to callers judged the
//     same way (shippedMigrations, census_test.go's migrationsThrough), or is listed in
//     migrationReadersExempt with what it does with the text instead.
//
// Each Report point file calls reportMigration, which keeps its Exec out of the first rule.
func TestEveryShippedMigrationATestRunsIsTimed(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := inventory.untimedMigration; len(offences) > 0 {
		t.Fatalf("%d migrations a test runs are not timed:\n\t%s\n"+
			"run each inside testdbcost.Migration(t, database, version, name, func() error { ... }), or hand it to a store's runner (packages/envoy/testdbcost)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
