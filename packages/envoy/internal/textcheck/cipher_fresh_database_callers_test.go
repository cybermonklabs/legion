package textcheck

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// This is an inventory, not startup evidence. Each source site has one database owner:
// fresh runs that build's migrate before serving; template clones storetest's migrated
// template; empty deliberately tests refusal; listen needs no schema; stack inherits a
// stack's migrated database; builder only produces an artifact; fake never serves Cipher;
// command binds no listener; text only configures or documents something. A shared process
// primitive is stack-classed with its caller's ownership stated, including empty refusals.
// A new site, a stale row, an absent proof, or an unscoped/late migrate fails separately.
const (
	cipherFresh           = "fresh-database launcher"
	cipherTemplate        = "migrated-template user"
	cipherEmpty           = "deliberate empty-schema refusal"
	cipherListen          = "LISTEN-only/no schema"
	cipherStack           = "caller-owned/already-migrated stack"
	cipherBuilder         = "builder only"
	cipherFake            = "stand-in/fake"
	cipherCommand         = "non-serving command"
	cipherText            = "docs/config text"
	cipherPackage         = "packages/envoy/cmd/cipherd"
	cipherTemplatePackage = "packages/envoy/internal/cipher/store/storetest"
	cipherFreshProof      = "packages/envoy/scripts/fresh-broker-check.sh"
)

// FreshDatabaseCaller is one path/symbol's classification and proof. Keep named fields:
// database-login ownership can be added here without making a second caller inventory.
// Symbol is a Go function/method, a shell/TypeScript function, or Path for file-level text.
// Delegate names another row by Path::Symbol; that row, not an unrelated file occurrence,
// must migrate before its first serving invocation. GoTest is checked even for tagged files.
type FreshDatabaseCaller struct {
	Path     string
	Symbol   string
	Class    string
	Reason   string
	Proof    string
	Launcher string
	GoTest   string
	Delegate string
}

// cipherDatabaseCallers is hand-kept. Only the repeated direct-template rows below share
// construction: every path and every symbol is still explicit, and each becomes its own row.
var cipherDatabaseCallers = slices.Concat([]FreshDatabaseCaller{
	{Path: "packages/envoy/scripts/dev-broker.sh", Symbol: "packages/envoy/scripts/dev-broker.sh", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "dev-broker"},
	{Path: "packages/envoy/scripts/dev-airlock.sh", Symbol: "start_broker", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "dev-airlock"},
	{Path: "packages/envoy/scripts/dev-stack.sh", Symbol: "start_broker", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "dev-stack"},
	{Path: "packages/envoy/scripts/lib/callout-stack.sh", Symbol: "callout_after_first_broker", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "callout", Delegate: "packages/envoy/scripts/dev-stack.sh::start_broker"},
	{Path: "packages/dispatch/e2e/run-broker.sh", Symbol: "exec_broker", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "dispatch-e2e"},
	{Path: "packages/envoy-client/test/ci-results-stack.ts", Symbol: "startCIResultsStack", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "ci-results"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "startBrokerPair", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "fleet", GoTest: "TestTwoBrokers", Delegate: cipherPackage + "/multiprocess_test.go::startBrokerFleet"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "startBrokerFleet", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "fleet", GoTest: "TestABrokerFleetDerivesItsRereadRate"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "startSoloBroker", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "solo", GoTest: "TestTwoBrokers"},
	{Path: cipherPackage + "/restricted_member_test.go", Symbol: "TestARestrictedMembersMachineLoginEnrollsNothing", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "restricted-member", GoTest: "TestARestrictedMembersMachineLoginEnrollsNothing"},
	{Path: "docs/site/media/broker/rig.sh", Symbol: "docs/site/media/broker/rig.sh", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "media"},
	{Path: "packages/envoy/scripts/approve-check.sh", Symbol: "start_stack", Class: cipherFresh, Proof: cipherFreshProof, Launcher: "approve", Delegate: "packages/envoy/scripts/dev-stack.sh::start_broker"},

	{Path: cipherPackage + "/signin_status_test.go", Symbol: "TestEndSessionsDoesNotMigrateTheDatabase", Class: cipherEmpty, Reason: "end-sessions must fail on the intentionally empty database without creating tables", Proof: "go test ./cmd/cipherd -run '^TestEndSessionsDoesNotMigrateTheDatabase$'"},
	{Path: cipherPackage + "/versions_test.go", Symbol: "TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing", Class: cipherCommand, Reason: "versions deliberately reads an empty database, then a separately explicitly migrated positive control; neither invocation serves", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing$'"},
	{Path: "packages/envoy/internal/cipher/reread/reread_test.go", Symbol: "listener", Class: cipherListen, Reason: "LISTEN/NOTIFY uses a connection and no broker tables", Proof: "go test ./internal/cipher/reread -run '^TestARereadAnotherPodSentIsRunHere$'"},
	{Path: "packages/envoy/internal/cipher/oauthstore/pod_session_test.go", Symbol: "newStoreDefaulting", Class: cipherCommand, Reason: "explicitly migrates the oauthstore library fixture with a custom transaction default; starts no binary", Proof: "go test ./internal/cipher/oauthstore -run '^TestConcurrentFirstRegistrationsKeepTheHigherGeneration$'"},
	{Path: cipherPackage + "/lock_classes_multiprocess_test.go", Symbol: "TestTheMergeBaseBrokerServesOnTheHeadSchema", Class: cipherStack, Reason: "runs head's explicit migration LOGIN before the baseline; no-DDL baseline serving uses S, while a source-classified immutable boot-migrating baseline alone uses historical A, never as restricted-old-login compatibility proof", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestTheMergeBaseBrokerServesOnTheHeadSchema$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestTheBinaryMigrateNeedsOnlyDatabaseSettingsAndReportsFailures", Class: cipherCommand, Reason: "executes migrate, including its usage and failure paths, never serving", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryMigrateNeedsOnlyDatabaseSettingsAndReportsFailures$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestTheBinaryMigrateCancelsOnInterruptAndTerminate", Class: cipherCommand, Reason: "starts and signals the explicit migration command, not a server", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryMigrateCancelsOnInterruptAndTerminate$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "migrationCommand", Class: cipherCommand, Reason: "constructs an explicit migrate subprocess with only database settings", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryMigrateNeedsOnlyDatabaseSettingsAndReportsFailures$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "migrateServingDatabase", Class: cipherCommand, Reason: "requires the normal head's explicit migration command to succeed before its caller starts a broker", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesAnIncompatibleRecordedIdentity$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "servingRefusal", Class: cipherStack, Reason: "starts a caller-owned deliberately absent, incomplete or incompatible schema and requires a nonzero exit before any listener; never repairs it", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesEveryMissingEmbeddedMigration$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "buildReplacementBrokerFrom", Class: cipherBuilder, Reason: "builds only a child broker of this module or of the tested head/control source with a composed test-only SQL overlay; the head's explicit command prepares the replacement fixture's database", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesAnIncompatibleRecordedIdentity$'"},
	{Path: cipherPackage + "/startup_runtime_multiprocess_test.go", Symbol: "migratedStartupDatabase", Class: cipherCommand, Reason: "creates one startup audit row's own database and runs the tested target's explicit migrate command on it; starts no server", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeStartup$'"},
	{Path: cipherPackage + "/startup_runtime_multiprocess_test.go", Symbol: "startupVersionGate", Class: cipherEmpty, Reason: "its absent and empty version-table rows keep an empty database and require refusal before listening with no table or row appearing; every other row starts from migratedStartupDatabase", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeStartup$'"},
	{Path: cipherPackage + "/startup_runtime_multiprocess_test.go", Symbol: "startTarget", Class: cipherStack, Reason: "starts the tested head, control or rollback broker on its caller's explicitly migrated, deliberately broken or empty database; never migrates or repairs it", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeStartup$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRefusesAnAbsentVersionTable", Class: cipherEmpty, Reason: "deliberately retains an absent or empty version table and requires refusal without creating or repairing any schema", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesAnAbsentVersionTable$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRefusesEveryMissingEmbeddedMigration", Class: cipherTemplate, Reason: "clones the migrated template separately for each embedded id, removes only that version row and requires read-only refusal", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesEveryMissingEmbeddedMigration$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRefusesASchemaThatLacksItsMigration", Class: cipherTemplate, Reason: "clones the migrated template then removes the newest required version row to require read-only refusal", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesASchemaThatLacksItsMigration$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRefusesAnInteriorMigrationHole", Class: cipherTemplate, Reason: "clones the migrated template then deletes two interior version rows while retaining a newer row", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesAnInteriorMigrationHole$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRefusesAnIncompatibleRecordedIdentity", Class: cipherStack, Reason: "refusal rows mutate migrated-template clones; the accepted-replacement child runs only after the normal head explicitly migrates its separate fresh database", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesAnIncompatibleRecordedIdentity$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeRunsNoDDL", Class: cipherTemplate, Reason: "starts head only on a migrated-template clone after installing and calibrating the per-database DDL recorder", Proof: "go test ./cmd/cipherd -run '^TestServeRunsNoDDL$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeTakesNoMigrationLock", Class: cipherTemplate, Reason: "serves on a migrated-template clone while each actual migration advisory lock remains independently held", Proof: "go test ./cmd/cipherd -run '^TestServeTakesNoMigrationLock$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeStartsWithAdditionalDatabaseVersions", Class: cipherTemplate, Reason: "clones the migrated template, adds unknown version rows and checks that serving leaves all history unchanged", Proof: "go test ./cmd/cipherd -run '^TestServeStartsWithAdditionalDatabaseVersions$'"},
	{Path: cipherPackage + "/migrate_test.go", Symbol: "TestServeAcceptsANamelessVersionWithoutWritingIt", Class: cipherTemplate, Reason: "clears one name on a migrated-template clone; serving must not fill it and a later separate explicit migration must", Proof: "go test ./cmd/cipherd -run '^TestServeAcceptsANamelessVersionWithoutWritingIt$'"},
	{Path: cipherPackage + "/signin_status_test.go", Symbol: "runBrokerCommand", Class: cipherCommand, Reason: "runs versions/end-sessions subcommands with a caller-owned database, including deliberate empty-schema tests", Proof: "go test ./cmd/cipherd -run '^TestEndSessionsDoesNotMigrateTheDatabase$'"},
	{Path: cipherPackage + "/main_test.go", Symbol: "buildBroker", Class: cipherBuilder, Reason: "memoizes the current cipherd binary; the database-owning caller decides migration or refusal", Proof: "go test ./cmd/cipherd -run '^TestMainLogsRealBoundAddress$'"},
	{Path: cipherPackage + "/main_test.go", Symbol: "buildBrokerWithTestTimeUnit", Class: cipherBuilder, Reason: "builds cipherd with the existing test clock tag and owns no database", Proof: "go test ./cmd/cipherd -run '^TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction$'"},
	{Path: cipherPackage + "/migration_runner_multiprocess_test.go", Symbol: "maintenanceBuildFrom", Class: cipherBuilder, Reason: "builds an isolated real-migration fixture source tree; database setup belongs to its runtime caller", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/releases_multiprocess_test.go", Symbol: "releaseBuilds", Class: cipherBuilder, Reason: "builds the selected historical cipherd; does not create a database or start serving", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestTheMergeBaseBrokerServesOnTheHeadSchema$'"},
	{Path: cipherPackage + "/main_test.go", Symbol: "startBroker", Class: cipherStack, Reason: "shared process primitive receives its database from the inventoried owner; refusal callers intentionally pass an empty or unreachable database, so this helper must not migrate", Proof: "go test ./cmd/cipherd -run '^TestMainLogsRealBoundAddress$'"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "newBrokerFleet", Class: cipherCommand, Reason: "prepares an empty fleet database without starting a process; startBrokerFleet or the two-explicit-migrators row owns migration", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestTwoBrokers$'"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "TestTwoBrokers", Class: cipherStack, Reason: "ordinary rows use startBrokerPair's migrated database; the migration race explicitly migrates newBrokerFleet's empty database with two commands before Start adds serving processes", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestTwoBrokers$'"},
	{Path: "packages/envoy/scripts/dev-broker.test.sh", Symbol: "packages/envoy/scripts/dev-broker.test.sh", Class: cipherFake, Reason: "a broker stand-in distinguishes migrate from serving and checks environment-only database settings; starts no real database", Proof: "bash packages/envoy/scripts/dev-broker.test.sh"},
	{Path: cipherPackage + "/multiprocess_test.go", Symbol: "launch", Class: cipherStack, Reason: "starts or replaces a fleet member on startBrokerFleet's database; migration belongs to that fresh-database owner", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestTwoBrokers$'"},
	{Path: cipherPackage + "/restricted_member_test.go", Symbol: "restrictedMemberEnv", Class: cipherStack, Reason: "passes the restricted-member test's database to both builds; TestARestrictedMembersMachineLoginEnrollsNothing owns its explicit migration", Proof: "go test ./cmd/cipherd -run '^TestARestrictedMembersMachineLoginEnrollsNothing$'"},
	{Path: cipherPackage + "/migration_runner_multiprocess_test.go", Symbol: "runLongConcurrentBuild", Class: cipherStack, Reason: "starts the old release on prepareMaintenance's explicitly migrated transactional prefix, not a new database", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/migration_runner_multiprocess_test.go", Symbol: "prepareMaintenance", Class: cipherTemplate, Reason: "clones the migrated template, then the probe source's transactional-only build runs its explicit migrate, so the full probe build's concurrent-index file stays pending", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/migration_runner_multiprocess_test.go", Symbol: "startProbeServing", Class: cipherStack, Reason: "starts a probe build's serving process on prepareMaintenance's prepared prefix, where it must refuse the pending concurrent-index file before listening, or after that build's explicit migrate applied it", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/lock_classes_multiprocess_test.go", Symbol: "excludeMigrationLock", Class: cipherStack, Reason: "uses the immutable baseline's actual migrating serving boot as M with startup cipher_migrate, including releases without migrate; head and no-DDL baselines use their explicit M command, while head serving stays S beside the held migration key", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass$'"},
	{Path: cipherPackage + "/lock_classes_multiprocess_test.go", Symbol: "headServesWhileMigrationHeld", Class: cipherStack, Reason: "starts head serving on excludeProductionLock's migrated-template clone while the merge base's migration key is held, and requires it to listen and answer health", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass$'"},
	{Path: cipherPackage + "/migrate_multiprocess_test.go", Symbol: "previousReleaseOnExpandedSchema", Class: cipherStack, Reason: "the baseline initializes Empty's schema as M, then head's actual M command expands it; recorded historical A covers only pre-rights data or an immutable boot-migrating baseline, and post-head no-DDL baseline serving uses S", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestThePreviousReleaseServesOnTheExpandedSchema$'"},
	{Path: cipherPackage + "/migrate_multiprocess_test.go", Symbol: "initializeThroughBaseline", Class: cipherStack, Reason: "creates the historical schema through the baseline's explicit migration LOGIN with startup owner; only a baseline with no migrate command uses its own migrating boot for this M-only schema setup", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestThePreviousReleaseServesOnTheExpandedSchema$'"},
	{Path: cipherPackage + "/result_entry_digest_test.go", Symbol: "startEntryBroker", Class: cipherStack, Reason: "uses newResultsEnvironment's migrated fixture", Proof: "go test ./cmd/cipherd -run '^TestABrokerOfAnotherResultsEntryServesNoGrant$'"},
	{Path: cipherPackage + "/result_entry_start_test.go", Symbol: "TestABrokerWithNoResultEntriesHoldsTheResultsEntryToTheDestinationsOneHost", Class: cipherStack, Reason: "uses newResultsEnvironment's migrated fixture", Proof: "go test ./cmd/cipherd -run '^TestABrokerWithNoResultEntriesHoldsTheResultsEntryToTheDestinationsOneHost$'"},
	{Path: cipherPackage + "/approval_page_test.go", Symbol: "baseEnv", Class: cipherStack, Reason: "passes the approval fixture caller's migrated URL, or the maintenance fixture's explicitly prepared schema", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryApprovesASecretOnItsOwnPage$'"},
	{Path: cipherPackage + "/approval_page_test.go", Symbol: "start", Class: cipherStack, Reason: "starts an approval fixture on its caller's storetest.URL database", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryApprovesASecretOnItsOwnPage$'"},
	{Path: cipherPackage + "/hold_compiled_test.go", Symbol: "boot", Class: cipherStack, Reason: "uses newHoldRig's migrated-template database", Proof: "go test ./cmd/cipherd -run '^TestTheCompiledBrokerHoldsAHeldPerson$'"},
	{Path: cipherPackage + "/main_test.go", Symbol: "refusedSecretEnv", Class: cipherStack, Reason: "passes the logging/refusal fixture's storetest.URL database; the secret refusal is not an empty-schema test", Proof: "go test ./cmd/cipherd -run '^TestMainLogsRealBoundAddress$'"},
	{Path: cipherPackage + "/proxy_chain_test.go", Symbol: "localProxyEnv", Class: cipherStack, Reason: "proxy fixture callers supply storetest.URL databases", Proof: "go test ./cmd/cipherd -run '^TestABrokerOnAPoolIsNotReadyUntilItHoldsAnIntermediate$'"},
	{Path: cipherPackage + "/token_exchange_test.go", Symbol: "exchangeEnv", Class: cipherStack, Reason: "exchange fixtures supply storetest.URL databases", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryExchangesAPodsTokenIntrospectsItAndRenewsIt$'"},
	{Path: cipherPackage + "/named_issuers_fixture_test.go", Symbol: "namedIssuersEnv", Class: cipherStack, Reason: "passes the named-issuer fixture caller's storetest.URL database, including restarts on the same migrated-template clone", Proof: "go test ./cmd/cipherd -run '^TestTheBrokerTrustsEachNamedIssuer$'"},
	{Path: cipherPackage + "/token_exchange_test.go", Symbol: "startPairedRegistrar", Class: cipherStack, Reason: "the paired-registrar caller supplies its migrated-template URL", Proof: "go test ./cmd/cipherd -run '^TestAPairedAccountsPodExchangesUnderTheNameItsPairHolds$'"},
	{Path: cipherPackage + "/result_write_test.go", Symbol: "start", Class: cipherStack, Reason: "uses newResultsEnvironment's migrated-template database", Proof: "go test ./cmd/cipherd -run '^TestAResultWriteLeavesTheProxyWithTheRunsTokenAndAProofOfThePodsKey$'"},
	{Path: cipherPackage + "/second_prefix_test.go", Symbol: "start", Class: cipherStack, Reason: "uses one of the store-move test's three migrated-template databases", Proof: "go test ./cmd/cipherd -run '^TestSecondPrefixCarriesGrantsAcrossAStoreMove$'"},
	{Path: cipherPackage + "/revoke_dispatch_signins_test.go", Symbol: "runRevokeDispatchSignIns", Class: cipherCommand, Reason: "runs revoke-dispatch-signins only, never a serving broker", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryRevokeDispatchSignInsEndsEverySignInAndItsTokens$'"},
	{Path: cipherPackage + "/roles_test.go", Symbol: "TestDatabaseRightsCommandIsOffline", Class: cipherCommand, Reason: "builds and runs the canonical offline inventory command with no database or serving process", Proof: "go test ./cmd/cipherd -run '^TestDatabaseRightsCommandIsOffline$'"},
	{Path: cipherPackage + "/roles_test.go", Symbol: "TestDatabaseCommandsRequireOnlyTheirOwnRoleConfiguration", Class: cipherCommand, Reason: "refuses serving, versions and end-sessions before database use when the serving declaration is absent or wrong, then runs explicit migrate and the offline inventory without it", Proof: "go test ./cmd/cipherd -run '^TestDatabaseCommandsRequireOnlyTheirOwnRoleConfiguration$'"},
	{Path: cipherPackage + "/roles_test.go", Symbol: "TestMigrateCommandUsesPreparedAuthority", Class: cipherCommand, Reason: "runs the real explicit migrate under a prepared migration LOGIN and retains its refusal controls; starts no server", Proof: "go test ./cmd/cipherd -run '^TestMigrateCommandUsesPreparedAuthority$'"},
	{Path: cipherPackage + "/roles_test.go", Symbol: "TestEveryDatabaseCommandHasAnAuthorityClass", Class: cipherStack, Reason: "its real migrate prepares an isolated capability fixture before serving and operator rows; PostgreSQL observes their identities and its remaining command rows are read-only, offline or usage refusals", Proof: "go test ./cmd/cipherd -run '^TestEveryDatabaseCommandHasAnAuthorityClass$'"},
	{Path: cipherPackage + "/roles_test.go", Symbol: "serveUntilExitOrListening", Class: cipherStack, Reason: "starts only its caller's explicitly migrated capability fixture, either a safe serving LOGIN that must answer health or an intentionally unsafe authority-refusal row", Proof: "go test ./cmd/cipherd -run '^TestServeRefusesARoleThatMayChangeTheSchema$'"},
	{Path: "packages/envoy/internal/cipher/store/roles_test.go", Symbol: "TestDatabaseRightsCommandMatchesTheMigrationPolicy", Class: cipherCommand, Reason: "builds and executes the real offline inventory CLI, then compares the prepared migration and fixture catalogs; never serves a broker", Proof: "go test ./internal/cipher/store -run '^TestDatabaseRightsCommandMatchesTheMigrationPolicy$'"},
	{Path: cipherPackage + "/audit_export_test.go", Symbol: "verify", Class: cipherCommand, Reason: "runs audit-export verify against archive storage only; never opens a database or starts serving", Proof: "go test ./cmd/cipherd -run '^TestTheArchiveVerifierReadsContentWithoutOpeningTheDatabase$'"},
	{Path: cipherPackage + "/audit_facts_test.go", Symbol: "TestBackfillDoesNotRequireServingConfiguration", Class: cipherCommand, Reason: "runs database-only backfill as M on a migrated-template clone and deliberately refuses Empty's unmigrated schema without changing it; never serves", Proof: "go test ./cmd/cipherd -run '^TestBackfillDoesNotRequireServingConfiguration$'"},
	{Path: cipherPackage + "/audit_resources_rig_test.go", Symbol: "newResourceRig", Class: cipherCommand, Reason: "creates an empty isolated fixture and requires the supplied target's explicit M migrate before returning its S URL; start owns the later serving process", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeReaderResources$'"},
	{Path: cipherPackage + "/audit_runtime_backfill_corpus_test.go", Symbol: "copiedTiming", Class: cipherStack, Reason: "logically restores the prior writer's schema into Empty's destination, boots only that historical schema owner, then explicitly migrates the destination as M before head serving; backfill uses the destination M LOGIN", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeBackfill$'"},
	{Path: cipherPackage + "/audit_runtime_export_rig_test.go", Symbol: "newExportRig", Class: cipherCommand, Reason: "prepares Empty or a second-cluster history fixture with distinct M/S/A capabilities, then requires the supplied target's explicit M migrate before returning; starts no serving process", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeExport$'"},
	{Path: cipherPackage + "/audit_runtime_export_rig_test.go", Symbol: "start", Class: cipherStack, Reason: "starts only on newExportRig's explicitly migrated fixture, using S through its own PostgreSQL relay; supplied history fixtures retain their separate cluster", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeExport$'"},
	{Path: cipherPackage + "/audit_runtime_export_rig_test.go", Symbol: "exportRunCommand", Class: cipherCommand, Reason: "runs caller-selected migrate, rotation, archive-verifier or agent-secrets CLI arguments; serving processes use exportRig.start instead", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeExport$'"},
	{Path: cipherPackage + "/audit_runtime_export_rig_test.go", Symbol: "rotate", Class: cipherCommand, Reason: "runs audit-generation rotate as the already prepared fixture's M LOGIN, never serving", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeExport$'"},
	{Path: cipherPackage + "/audit_runtime_export_test.go", Symbol: "exportRotation", Class: cipherStack, Reason: "uses newExportRig's explicitly migrated fixture; serving uses S, owner-only fixture fences use A, and the queued real rotation uses M", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeExport$'"},
	{Path: cipherPackage + "/audit_runtime_fields_fixture_test.go", Symbol: "fieldsMigrate", Class: cipherCommand, Reason: "runs the supplied target's explicit M migrate on the writer fixture, including expansion while the historical writer still serves; never starts a process in serving mode", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeBackfill$'"},
	{Path: cipherPackage + "/audit_runtime_generation_lock_test.go", Symbol: "TestAuditRuntimeGenerationLock", Class: cipherStack, Reason: "requires the supplied target's explicit M migrate on Empty before its shared partition fixture starts serving as S; generation commands retain M", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeGenerationLock$'"},
	{Path: cipherPackage + "/audit_runtime_partition_helpers_test.go", Symbol: "newPartitionProcessFixture", Class: cipherStack, Reason: "starts only on the database explicitly migrated by runPartitionRuntimeCase or TestAuditRuntimeGenerationLock; owns no new database and performs no migration", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimePartitions$'"},
	{Path: cipherPackage + "/audit_runtime_partitions_test.go", Symbol: "runPartitionRuntimeCase", Class: cipherStack, Reason: "explicitly migrates Empty as M before the first shared-fixture broker starts as S, then restarts the same database after the isolated partition conversion", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimePartitions$'"},
	{Path: cipherPackage + "/audit_runtime_writer_credentials_test.go", Symbol: "credentialFlows", Class: cipherCommand, Reason: "runs revoke-dispatch-signins as the writer fixture's S LOGIN; writerRun.rig owns schema preparation and this subcommand starts no listener", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/audit_runtime_writer_credentials_test.go", Symbol: "brokerMovedFlows", Class: cipherStack, Reason: "adds another public origin on writerRun.rig's already prepared database; the additional broker owns no new schema", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/audit_runtime_writer_judged_test.go", Symbol: "writerJudgedRig", Class: cipherStack, Reason: "restarts writerRun.rig's prepared database through an observing relay; the restart does not create or migrate a database", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/audit_runtime_writer_test.go", Symbol: "rig", Class: cipherStack, Reason: "creates Empty so the tested head explicitly migrates as M before boot serves as S; only immutable historical captures initialize their own historical schema through the separate migration LOGIN and startup owner", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/audit_runtime_writer_test.go", Symbol: "boot", Class: cipherStack, Reason: "head serves writerRun.rig's explicitly migrated or expanded schema as S; immutable boot-migrating captures alone receive baselineMigrationURL's M LOGIN and startup owner", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/audit_runtime_writer_test.go", Symbol: "sourceInvariant", Class: cipherCommand, Reason: "executes the supplied canonical Go source-invariant test binary, not a broker; opens no database and starts no listener", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeWriter$'"},
	{Path: cipherPackage + "/roles_multiprocess_test.go", Symbol: "roleMigrate", Class: cipherCommand, Reason: "runs only the staged target's explicit migrate, including isolated bootstrap and history refusals; never starts serving", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherMigrationBootstrapProcesses$'"},
	{Path: cipherPackage + "/roles_bootstrap_multiprocess_test.go", Symbol: "roleHistoryProcess", Class: cipherCommand, Reason: "runs the separately staged historical producer's immutable SQL sets through the real migration runner before any caller serves; starts no broker listener", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherMigrationBootstrapProcesses$'"},
	{Path: cipherPackage + "/roles_bootstrap_multiprocess_test.go", Symbol: "roleAsyncMigrate", Class: cipherCommand, Reason: "starts only the real explicit migrate process; the caller owns its isolated database, window fence and terminal refusal", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherMigrationBootstrapProcesses$'"},
	{Path: cipherPackage + "/roles_commands_multiprocess_test.go", Symbol: "roleCommandClasses", Class: cipherCommand, Reason: "offline, versions and operator subprocesses run on the explicitly migrated command fixture, including deliberate unsafe-role refusals; none serves", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherRoleProcessesPreserveOperations$'"},
	{Path: cipherPackage + "/roles_commands_multiprocess_test.go", Symbol: "roleVersionsReadOnly", Class: cipherCommand, Reason: "versions connects read-only to the caller's explicitly migrated database and binds no listener", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherRoleProcessesPreserveOperations$'"},
	{Path: cipherPackage + "/roles_operations_multiprocess_test.go", Symbol: "roleOperator", Class: cipherCommand, Reason: "runs end-sessions or revoke-dispatch-signins only on a caller-owned migrated database, including named authority refusals", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherRoleProcessesPreserveOperations$'"},
	{Path: cipherPackage + "/roles_runtime_multiprocess_test.go", Symbol: "roleStart", Class: cipherStack, Reason: "starts the supplied staged executable only on its caller's explicitly migrated or deliberately unsafe authority fixture; migration never occurs in this shared serving primitive", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherRoleProcessesPreserveOperations$'"},
	{Path: cipherPackage + "/roles_runtime_multiprocess_test.go", Symbol: "roleAssertCommandNoDDL", Class: cipherCommand, Reason: "observes only operator and read-only command classes against the caller's explicitly migrated fixture; starts no serving listener", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherRoleProcessesPreserveOperations$'"},
	{Path: "packages/envoy/scripts/testdata/database-roles-storetest/bootstrap_test.go", Symbol: "TestRoleStoretestBootstrap", Class: cipherTemplate, Reason: "the separate executable calls the actual storetest.URL to create or clone its migrated restricted template and checks bootstrap authority; it never serves a broker", Proof: "go test -tags multiprocess,databaseroles ./cmd/cipherd -run '^TestCipherMigrationBootstrapProcesses$'"},

	{Path: "packages/envoy/scripts/dev-airlock.sh", Symbol: "packages/envoy/scripts/dev-airlock.sh", Class: cipherCommand, Reason: "prepares its own fresh database from the selected broker's offline rights inventory; start_broker owns explicit migration and serving", Proof: "bash packages/envoy/scripts/dev-airlock.test.sh"},
	{Path: "packages/envoy/scripts/dev-stack.sh", Symbol: "packages/envoy/scripts/dev-stack.sh", Class: cipherBuilder, Reason: "build table and database URL selection; start_broker owns migration before serving", Proof: "bash packages/envoy/scripts/dev-stack.test.sh options"},
	{Path: "packages/envoy/scripts/dev-stack.sh", Symbol: "cleanup", Class: cipherCommand, Reason: "runs bootstrap LOGIN cleanup SQL as administrator before dropping the broker database; starts no broker", Proof: "bash packages/envoy/scripts/dev-stack.test.sh options"},
	{Path: "packages/dispatch/e2e/run-broker.sh", Symbol: "packages/dispatch/e2e/run-broker.sh", Class: cipherBuilder, Reason: "artifact build outside exec_broker; issuer mode starts no Cipher server", Proof: "bun test packages/dispatch/e2e/__tests__/psql-password.test.ts"},
	{Path: "scripts/e2e/issue-create-receiver.sh", Symbol: "scripts/e2e/issue-create-receiver.sh", Class: cipherBuilder, Reason: "builds the broker it hands to TestIssueCreateReceiverLive as ISSUE_CREATE_BROKER_BIN; that test owns the broker's database", Proof: "bash scripts/e2e/issue-create-receiver.sh"},
	{Path: "packages/envoy/scripts/approve-check.sh", Symbol: "packages/envoy/scripts/approve-check.sh", Class: cipherBuilder, Reason: "builds the planted-token control; both ordinary and patched broker startup delegate through start_stack to dev-stack", Proof: "bash packages/envoy/scripts/approve-check.sh"},
	{Path: "packages/envoy/scripts/lib/check-stack.sh", Symbol: "start_extra_broker", Class: cipherStack, Reason: "copies the running dev-airlock broker's environment and already-migrated database", Proof: "bash packages/envoy/scripts/proxy-chain-check.sh k27"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "start_extra_broker", Class: cipherStack, Reason: "adds a replica on dev-airlock's migrated database", Proof: "bash packages/envoy/scripts/airlock-check.sh"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "k7_broker", Class: cipherStack, Reason: "copies the existing airlock broker environment onto an extra proxy-chain replica", Proof: "bash packages/envoy/scripts/airlock-check.sh k7"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "k8_start_broker", Class: cipherStack, Reason: "configuration probes use the existing dev-airlock database, not a new one", Proof: "bash packages/envoy/scripts/airlock-check.sh k8"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "check_k8", Class: cipherCommand, Reason: "profiles check validates files and binds no listener", Proof: "bash packages/envoy/scripts/airlock-check.sh k8"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "check_k47", Class: cipherCommand, Reason: "profiles check validates policy files; extra serving replicas use start_extra_broker's existing database", Proof: "bash packages/envoy/scripts/airlock-check.sh k47"},
	{Path: "packages/envoy/scripts/airlock-check.sh", Symbol: "k47_control_broker", Class: cipherBuilder, Reason: "builds a policy-control broker used on the existing stack database", Proof: "bash packages/envoy/scripts/airlock-check.sh k47"},
	{Path: "packages/envoy/scripts/judge-check.sh", Symbol: "k10_tag_control", Class: cipherBuilder, Reason: "builds a judge-control artifact; start_extra_broker owns its existing stack database", Proof: "bash packages/envoy/scripts/judge-check.sh k10"},
	{Path: "packages/envoy/scripts/judge-check.sh", Symbol: "check_k10g", Class: cipherBuilder, Reason: "builds the admin-refusal control for an already-running stack", Proof: "bash packages/envoy/scripts/judge-check.sh k10g"},
	{Path: "packages/envoy/scripts/judge-check.sh", Symbol: "check_k43", Class: cipherBuilder, Reason: "builds the judge batching control for an already-running stack", Proof: "bash packages/envoy/scripts/judge-check.sh k43"},
	{Path: "packages/envoy/scripts/audit-check.sh", Symbol: "packages/envoy/scripts/audit-check.sh", Class: cipherBuilder, Reason: "builds immutable head and mutant inputs; runtime test drivers own database preparation", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: "packages/envoy/scripts/audit-check.sh", Symbol: "extract_previous_image", Class: cipherBuilder, Reason: "extracts the archived broker and records its immutable image/source provenance; never executes the broker or owns a database", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeStartup$'"},
	{Path: "packages/envoy/scripts/database-roles-extract-compatible.sh", Symbol: "packages/envoy/scripts/database-roles-extract-compatible.sh", Class: cipherBuilder, Reason: "extracts the archived compatible broker binary and records immutable image/source provenance in CI; never executes the broker or opens a database", Proof: "bash packages/envoy/scripts/database-roles-check.sh --help"},
	{Path: cipherFreshProof, Symbol: "build_head", Class: cipherBuilder, Reason: "builds the tested broker from --source-root for the launchers' prebuilt-binary options; starts nothing and owns no database", Proof: `TEST_PG_DSN="$LEGION_TEST_PG_DSN" bash packages/envoy/scripts/fresh-broker-check.sh --source-root "$PWD" --artifacts "$TMPDIR/fresh" --launcher dev-broker --control none`},
	{Path: cipherFreshProof, Symbol: cipherFreshProof, Class: cipherText, Reason: "holds the RUN_BROKER_MIGRATE pattern matched for omit-migrate control editing; starts no broker", Proof: `go test ./internal/textcheck -run '^TestEveryFreshDatabaseBrokerLauncherHasAnExplicitMigration$'`},
	{Path: "docs/site/scripts/build-binaries.sh", Symbol: "docs/site/scripts/build-binaries.sh", Class: cipherBuilder, Reason: "builds the docs generation artifacts without starting a server", Proof: `bash docs/site/scripts/build-binaries.sh "$TMPDIR/docs-bin"`},
	{Path: "docs/site/BUILD.bazel", Symbol: "docs/site/BUILD.bazel", Class: cipherText, Reason: "commands_go_srcs declares source dependencies for docs generation; go_srcs compiles and serves no broker", Proof: "go test ./internal/textcheck -run '^TestEveryFreshDatabaseBrokerLauncherHasAnExplicitMigration$'"},
	{Path: "packages/envoy/docker/Dockerfile", Symbol: "packages/envoy/docker/Dockerfile", Class: cipherBuilder, Reason: "packages cipherd as an artifact; its entrypoint is envoy-listener, not a fresh-database broker harness", Proof: "docker build -f packages/envoy/docker/Dockerfile ."},
	{Path: "docs/site/src/content/docs/broker/operate.md", Symbol: "docs/site/src/content/docs/broker/operate.md", Class: cipherText, Reason: "operator examples and database settings, not an executable harness creating a database", Proof: "go test ./internal/textcheck -run '^TestEveryFreshDatabaseBrokerLauncherHasAnExplicitMigration$'"},
	{Path: cipherPackage + "/migration_runner_multiprocess_test.go", Symbol: "startExplicitRunner", Class: cipherCommand, Reason: "starts only the explicit migration runner on the maintenance fixture's database", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/profilescheck_test.go", Symbol: "TestTheBinaryRoutesEachSubcommandWord", Class: cipherCommand, Reason: "routes profiles/check and invalid subcommand words without starting a server", Proof: "go test ./cmd/cipherd -run '^TestTheBinaryRoutesEachSubcommandWord$'"},
	{Path: cipherPackage + "/result_entry_start_test.go", Symbol: "refusedWithin", Class: cipherStack, Reason: "refusal primitive uses newResultsEnvironment's migrated database; the refusal concerns result-entry configuration", Proof: "go test ./cmd/cipherd -run '^TestABrokerWithNoResultEntriesHoldsTheResultsEntryToTheDestinationsOneHost$'"},
	{Path: cipherPackage + "/test_time_unit_refusal_test.go", Symbol: "runAtStart", Class: cipherText, Reason: "runs configuration-refusal probes before database use", Proof: "go test ./cmd/cipherd -run '^TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction$'"},
	{Path: "packages/envoy/scripts/proxy-chain-check.sh", Symbol: "check_k21", Class: cipherStack, Reason: "probes certificate-chain refusal against the existing airlock stack database", Proof: "bash packages/envoy/scripts/proxy-chain-check.sh k21"},
	{Path: "packages/envoy/infra/scripts/operator-token-minters.test.sh", Symbol: "fence_world_build", Class: cipherFake, Reason: "writes a fake Kubernetes pod whose broker database env reference tests credential fencing", Proof: "bash packages/envoy/infra/scripts/operator-token-minters.test.sh"},
	{Path: "packages/envoy/scripts/github-profile-check.sh", Symbol: "packages/envoy/scripts/github-profile-check.sh", Class: cipherCommand, Reason: "profiles check validates the already-running stack's profiles file and binds no listener", Proof: "bash packages/envoy/scripts/github-profile-check.sh"},
	{Path: ".github/scripts/dispatch-browser-samples.test.sh", Symbol: ".github/scripts/dispatch-browser-samples.test.sh", Class: cipherFake, Reason: "runs sleep copied to the name cipherd to distinguish a broker-shaped process from the Dispatch CPU sample", Proof: "bash .github/scripts/dispatch-browser-samples.test.sh"},
	{Path: cipherPackage + "/grant_protocol_test.go", Symbol: "protocolBroker", Class: cipherStack, Reason: "starts the broker on its rig's migrated-template database (newGrantProtocolRig's storetest.URL); never migrates", Proof: "go test ./cmd/cipherd -run '^TestConcurrentReplacementsMakeOneSuccessor$'"},
	{Path: cipherPackage + "/lock_classes_multiprocess_test.go", Symbol: "excludeBudgetSpend", Class: cipherStack, Reason: "an empty database the head's explicit migrate command prepares before either release's budget spend; starts no serving broker", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass$'"},
	{Path: cipherPackage + "/lock_classes_multiprocess_test.go", Symbol: "excludeMixedMigration", Class: cipherStack, Reason: "an empty database the head reaches only through its explicit migrate command; the merge base's own boot is the release flow under test", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass$'"},
	{Path: cipherPackage + "/migration_closed_set_multiprocess_test.go", Symbol: "startClosedServing", Class: cipherStack, Reason: "starts an earlier release's serving boot on pendingClosedSet's migrated-template database with 0061/0062 pending; head's serving runs no migration", Proof: "go test -tags multiprocess ./cmd/cipherd -run '^TestAuditRuntimeMaintenancePrerequisite$'"},
	{Path: cipherPackage + "/released_scalar_client_test.go", Symbol: "candidateBroker", Class: cipherBuilder, Reason: "builds the candidate cipherd; its callers serve it on migrated-template databases", Proof: "go test ./cmd/cipherd -run '^TestThePreviousScalarProducerResponse$'"},
	{Path: "packages/daemon/internal/daemon/broker_boot_recovery_infra_live_test.go", Symbol: "newBootInfrastructure", Class: cipherStack, Reason: "both brokers serve the database cipherServingDatabase role-bootstraps and explicitly migrates before either starts", Proof: "bash scripts/e2e/broker-boot-recovery.sh"},
	{Path: "packages/daemon/internal/daemon/controller_exchange_live_test.go", Symbol: "startBroker", Class: cipherStack, Reason: "the broker pod serves the database cipherServingDatabase role-bootstraps and explicitly migrates before the pod is created", Proof: "bash scripts/e2e/controller-exchange.sh"},
	{Path: "packages/daemon/internal/daemon/cipher_serving_database_live_test.go", Symbol: "cipherServingDatabase", Class: cipherCommand, Reason: "runs only the broker's offline database-rights and its explicit migrate command; its callers start serving", Proof: "bash scripts/e2e/controller-exchange.sh"},
	{Path: "scripts/e2e/controller-exchange.sh", Symbol: "scripts/e2e/controller-exchange.sh", Class: cipherBuilder, Reason: "builds the head cipherd its driver migrates and its broker pod serves (controller_exchange_live_test.go's cipherServingDatabase)", Proof: "bash scripts/e2e/controller-exchange.sh"},
	{Path: "scripts/e2e/dispatch-browser-timing/job-build.sh", Symbol: "scripts/e2e/dispatch-browser-timing/job-build.sh", Class: cipherBuilder, Reason: "builds the timing job's broker binary; packages/dispatch/e2e/run-broker.sh migrates before serving it", Proof: "bash scripts/e2e/dispatch-browser-timing/job-build.sh"},
	{Path: "scripts/e2e/issue-create-clients.sh", Symbol: "scripts/e2e/issue-create-clients.sh", Class: cipherBuilder, Reason: "builds the broker TestIssueCreateClientsLive serves on a migrated-template database", Proof: "bash scripts/e2e/issue-create-clients.sh"},
},
	cipherRows(cipherText, "configuration-refusal tests use an unreachable URL and stop before database access", "go test ./cmd/cipherd -run '^TestMainRefusesAnAirlockTestSettingInProduction$'", cipherPackage+"/main_test.go", "TestMainRefusesAnAirlockTestSettingInProduction TestMainRefusesPortZeroPublicURLInProduction TestMainRefusesAnHTTPEdgeURLInProduction TestMainRefusesAnIAMURLThatDoesNotVerifyItsHost TestMainMintsTokensBeforeOpeningTheDatabase TestTheBrokerRefusesABadSessionAccountPair TestMainRefusesAProfilesFileItCannotServe TestTheBootRefusesTheRemovedRulesSetting TestMainRefusesAnAirlockCertificateItCannotRead"),
	cipherRows(cipherText, "in-process configuration tests supply a placeholder URL and start no broker", "go test ./cmd/cipherd -run '^TestTheRequestMachineCarriesTheServicesByAccount$'", cipherPackage+"/main_test.go", "TestTheRequestMachineCarriesTheServicesByAccount TestTheAnthropicMinterMintsAtTheLocalStacksStandIns"),
	cipherRows(cipherText, "rejects invalid cluster range configuration before touching the placeholder database", "go test ./cmd/cipherd -run '^TestMainRefusesToStartInAClusterWithoutItsRanges$'", cipherPackage+"/airlock_cluster_ranges_test.go", "TestMainRefusesToStartInAClusterWithoutItsRanges"),
	cipherRows(cipherText, "rejects missing airlock settings before database use", "go test ./cmd/cipherd -run '^TestMainRefusesAKindWithoutTheAirlocksSettings$'", cipherPackage+"/airlock_settings_test.go", "TestMainRefusesAKindWithoutTheAirlocksSettings"),
	cipherRows(cipherText, "deliberately refuses development settings before database use", "go test ./cmd/cipherd -run '^TestDevelopmentSettings$'", cipherPackage+"/development_settings_test.go", "TestDevelopmentSettings"),
	cipherRows(cipherText, "rejects a judge account without a judge before database use", "go test ./cmd/cipherd -run '^TestTheBinaryRefusesAJudgeAccountWithNoJudge$'", cipherPackage+"/judge_boot_test.go", "TestTheBinaryRefusesAJudgeAccountWithNoJudge"),
	cipherRows(cipherText, "rejects destination-host configuration before database use", "go test ./cmd/cipherd -run '^TestTheBootHoldsEveryDPoPBlockToItsOwnDestinationsHost$'", cipherPackage+"/minted_boot_test.go", "TestTheBootHoldsEveryDPoPBlockToItsOwnDestinationsHost"),
	cipherRows(cipherText, "rejects the missing operator before database use", "go test ./cmd/cipherd -run '^TestTheStartRefusesTheHoldReadWithoutItsOperator$'", cipherPackage+"/nats_hold_test.go", "TestTheStartRefusesTheHoldReadWithoutItsOperator"),
	cipherRows(cipherText, "tests the in-process secret configuration with a placeholder URL", "go test ./cmd/cipherd -run '^TestASecretOwnedByAMappedAccountsLoginServiceIsRefusedAtLoad$'", cipherPackage+"/person_pod_test.go", "TestASecretOwnedByAMappedAccountsLoginServiceIsRefusedAtLoad"),
	cipherRows(cipherText, "audience configuration checks stop before database use or construct only an in-process verifier", "go test ./cmd/cipherd -run '^TestTheBrokerBinaryRefusesAPodAudienceListAtStart$'", cipherPackage+"/pod_audiences_test.go", "TestTheBrokerBinaryRefusesAPodAudienceListAtStart TestTheBrokerBuildsOnePodVerifierForTheListAndKeepsTheNATSAudienceApart"),
	cipherRows(cipherText, "test-clock refusal cases stop before reaching the placeholder database", "go test ./cmd/cipherd -run '^TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction$'", cipherPackage+"/test_time_unit_refusal_test.go", "assertBrokerRefusesRows"),
	cipherRows(cipherText, "VM settings are parsed in-process or refused before reaching the placeholder database", "go test ./cmd/cipherd -run '^TestDeviceSignInWithNoVMServicesIsRefusedAtBoot$'", cipherPackage+"/vm_identity_test.go", "vmConfigWith TestDeviceSignInWithNoVMServicesIsRefusedAtBoot TestAGoogleAudienceWithNoGoogleCallerIsRefusedAtBoot"),
	cipherRows(cipherText, "placeholder environment for config parsing; opens no database", "go test ./internal/cipher/config -run '^TestLoadRequiresDatabaseURL$'", "packages/envoy/internal/cipher/config/config_test.go", "validEnv"),
	cipherRows(cipherText, "documents the role-settings source with a placeholder instead of running a process", "go test ./internal/cipher/config -run '^TestEveryBrokerSettingLoadReadsIsMarked$'", "packages/envoy/internal/cipher/config/role_settings_test.go", "settingRoles"),
	cipherRows(cipherText, "placeholder environment for identity configuration; opens no database", "go test ./internal/cipher/identity/boot -run '^TestEachProviderLoadsItsVariablesAsConfigDid$'", "packages/envoy/internal/cipher/identity/boot/config_variables_test.go", "baseEnv"),
	cipherRows(cipherFake, "shell command stand-ins log or inherit a dummy URL; no real broker/database is started", "bash packages/envoy/scripts/dev-stack.test.sh options", "packages/envoy/scripts/dev-stack.test.sh", "packages/envoy/scripts/dev-stack.test.sh"),
	cipherRows(cipherFake, "fake broker logs environment-only credential handling", "bash packages/envoy/scripts/dev-airlock.test.sh", "packages/envoy/scripts/dev-airlock.test.sh", "packages/envoy/scripts/dev-airlock.test.sh"),
	cipherRows(cipherFake, "stand-in process uses a dummy URL to test inherited environment and argv safety", "bash packages/envoy/scripts/airlock-check.test.sh", "packages/envoy/scripts/airlock-check.test.sh", "packages/envoy/scripts/airlock-check.test.sh"),
	cipherRows(cipherFake, "stand-in processes test broker environment inheritance without a database", "bash packages/envoy/scripts/judge-check.test.sh", "packages/envoy/scripts/judge-check.test.sh", "packages/envoy/scripts/judge-check.test.sh"),
	cipherRows(cipherFake, "writes a broker stand-in that reads its environment; tests no real schema", "bun test packages/dispatch/e2e/__tests__/psql-password.test.ts", "packages/dispatch/e2e/__tests__/psql-password.test.ts", "packages/dispatch/e2e/__tests__/psql-password.test.ts"),
	cipherRows(cipherStack, "edge-repository route tests use newEdgeRig's migrated-template database", "go test ./cmd/cipherd -run '^TestTheBrokerBinaryRelaysAnEdgeListenersRepositories$'", cipherPackage+"/project_repositories_test.go", "TestTheBrokerBinaryAnswersAGoogleEdgeListener TestTheBrokerBinaryAnswersAnEdgeListenerWithNoAuthService TestTheBrokerBinaryAnswersEdgeListenersBesideAPodAudienceList TestTheBrokerBinaryRelaysAnEdgeListenersRepositories"),
	cipherTemplates("packages/envoy/cmd/cipher-devrelay/main_test.go", "newDevrelayTestServer"),
	cipherTemplates(cipherPackage+"/account_powers_test.go", "TestAListedAccountReachesOnlyItsOwnRoutes"),
	cipherTemplates(cipherPackage+"/airlock_cluster_ranges_test.go", "TestMainInAClusterStartsWithItsRangesAndItsProxyRefusesThem TestMainOutsideAClusterStartsWithoutTheRanges"),
	cipherTemplates(cipherPackage+"/airlock_reread_test.go", "startAirlockRereadWith"),
	cipherTemplates(cipherPackage+"/airlock_settings_test.go", "TestMainServesAGitHubProfileWithoutTheAirlock"),
	cipherTemplates(cipherPackage+"/answer_record_test.go", "TestTheBinaryKeepsARefusalsNameThatHoldsAByteItEscapes TestTheBinaryRecordsARefusalAndCountsEveryAnswer"),
	cipherTemplates(cipherPackage+"/approval_page_test.go", "TestTheBinaryApprovesASecretOnItsOwnPage TestTheBinaryEndSessionsEndsAMixedCaseLogin"),
	cipherTemplates(cipherPackage+"/approve_capability_test.go", "TestABrokerWithoutTheApproveBlockRefusesThePlaceholder TestTheBootServesTheApproveCapabilityOfItsDPoPBlock"),
	cipherTemplates(cipherPackage+"/audit_export_test.go", "TestTheArchiveVerifierReadsContentWithoutOpeningTheDatabase"),
	cipherTemplates(cipherPackage+"/audit_facts_test.go", "TestBackfillRefusesRestrictedFixtureLogin TestBackfillCancellationCannotReportCompletion"),
	cipherTemplates(cipherPackage+"/audit_generation_test.go", "TestTheRotationExitsTellTheCallerWhatChanged"),
	cipherTemplates(cipherPackage+"/audit_resources_fixture_test.go", "TestAuditRunReplayCandidateRequiresNativeRewind"),
	cipherTemplates(cipherPackage+"/audit_runtime_judged_test.go", "startJudgedRig"),
	cipherTemplates(cipherPackage+"/audit_runtime_maintenance_test.go", "runtimeGrantLogCapacity"),
	cipherTemplates(cipherPackage+"/broker_moved_test.go", "TestAPendingRequestFollowsItsSessionToTheNewBroker"),
	cipherTemplates(cipherPackage+"/cross_daemon_exchange_test.go", "TestAPodAnotherDaemonRegisteredCannotTradeForASessionThisDaemonsPodHolds"),
	cipherTemplates(cipherPackage+"/device_grant_test.go", "TestAListenerOnAVMIntrospectsWithItsGoogleIdentity TestTheBinaryWithAMachineLoginURLServesTheDeviceGrant TestTheBinaryWithNoMachineLoginURLServesNoDeviceGrant"),
	cipherTemplates(cipherPackage+"/edge_server_test.go", "TestTheBinaryWritesAnAccessLogLineForEachEdgeRequest"),
	cipherTemplates(cipherPackage+"/edge_test.go", "TestTheEdgeIsAbsentFromABrokerWithoutItsSettings TestTheEdgeServesTheDeviceLoginFromTheBinary TestTheEdgesGateRefusalsAreCountedAndWriteNoLine"),
	cipherTemplates(cipherPackage+"/google_api_caller_test.go", "startGoogleCallerBroker"),
	cipherTemplates(cipherPackage+"/hold_compiled_test.go", "newHoldRig"),
	cipherTemplates(cipherPackage+"/judge_boot_test.go", "TestTheBinaryLogsWhichJudgeItBooted judgeBootEnv"),
	cipherTemplates(cipherPackage+"/lock_classes_multiprocess_test.go", "excludeProductionLock"),
	cipherTemplates(cipherPackage+"/main_test.go", "TestMainLogsRealBoundAddress TestMainSignsInToALocalPasswordlessURLAsGiven TestMainStartsWithAFileOfProxyBlocks TestMainStartsWithAProfilesFile TestMainStartsWithAProxyHostWrittenAsTheProxyReadsIt TestTheBinaryLogsOneJSONObjectPerLine TestTheBrokerLogsTheSessionAccountPairsItRead TestTheBrokerRefusesUppercaseNamesWhenTheSwitchIsOff TestTheBrokerServesItsMetricsOnAPortOfItsOwn"),
	cipherTemplates(cipherPackage+"/migrate_test.go", "TestDatabasePoolMetricReadsTheServingPoolConfigurations"),
	cipherTemplates(cipherPackage+"/migration_disposal_multiprocess_test.go", "observeMigrationDisposal"),
	cipherTemplates(cipherPackage+"/minted_boot_test.go", "TestTheBootTakesDPoPBlocksOfTheDestinationsHost"),
	cipherTemplates(cipherPackage+"/multiprocess_test.go", "TestAFixedSessionNameAcrossARollout"),
	cipherTemplates(cipherPackage+"/named_issuers_audiences_test.go", "TestTheSecondNamedIssuersTokenOfAListedAudienceEnrolsAPod"),
	cipherTemplates(cipherPackage+"/named_issuers_backfill_test.go", "TestARowFromBeforeTheIssuerColumnKeepsItsFirstIssuer"),
	cipherTemplates(cipherPackage+"/named_issuers_hang_routes_test.go", "TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute"),
	cipherTemplates(cipherPackage+"/named_issuers_hang_test.go", "TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503"),
	cipherTemplates(cipherPackage+"/named_issuers_test.go", "TestTheBrokerTrustsEachNamedIssuer TestTheBrokerBootsWithAnIssuerItCannotRead TestAKeySetTheBrokerCannotReadIsAnswered503 TestARegistrationTokenIsCheckedByTheIssuerItNames TestTheExchangeTakesTheIssuersItNames TestAnAccountIsAcceptedFromTheIssuersItsEntryNames TestAPairedAccountsPodTakesNoNameWithATokenOfAnIssuerItsEntryDoesNotName TestAPersonsPodLogsInThroughTheIssuersItsLoginNames"),
	cipherTemplates(cipherPackage+"/nats_hold_test.go", "TestTheBrokerStartsWithNoVerifiedRow"),
	cipherTemplates(cipherPackage+"/natscallout_issuers_test.go", "TestANatsServiceIsAdmittedFromTheIssuersItsEntryNames"),
	cipherTemplates(cipherPackage+"/oauth_secret_timeout_test.go", "TestOAuthProviderSecretUnderATwoPodBootIsFarInsideItsTimeout"),
	cipherTemplates(cipherPackage+"/ordering_test.go", "TestBootLoadsThePolicyAgainAfterTheFirstListen"),
	cipherTemplates(cipherPackage+"/outage_test.go", "TestABrokerOutageLongerThanALease"),
	cipherTemplates(cipherPackage+"/person_pod_test.go", "TestAPersonsPodNamesItsProjectsThroughTheBinaries TestAPersonsPodReadsThePersonsAgentSecretWithNoApproval"),
	cipherTemplates(cipherPackage+"/person_signin_test.go", "TestASignInTradeNamesTheProjectsItsSessionWorksOn TestTheBinaryGivesASignInApproveOnlyThroughDispatchsBrowserFlag TestTheBinaryTakesAPersonsSignInOnAMachine"),
	cipherTemplates(cipherPackage+"/person_subject_test.go", "TestTheBinaryRevokesAReplacedAccountBySubject"),
	cipherTemplates(cipherPackage+"/pod_audiences_test.go", "TestEveryPodTokenReaderTakesEachListedAudience"),
	cipherTemplates(cipherPackage+"/private_secret_test.go", "TestThePrivateSecretGoesOnlyToTheSessionThatNamesIt"),
	cipherTemplates(cipherPackage+"/project_repositories_test.go", "newEdgeRig"),
	cipherTemplates(cipherPackage+"/proxy_chain_test.go", "TestABrokerOnAPoolIsNotReadyUntilItHoldsAnIntermediate TestABrokerStartsOnAMountedIntermediateAndItsChain TestABrokerWithADpopBlockIsReadyUnderTheLocalCAPolicy startRenewalRig"),
	cipherTemplates(cipherPackage+"/requester_rule_e2e_test.go", "TestRequesterRuleEndToEnd"),
	cipherTemplates(cipherPackage+"/result_grant_test.go", "TestAPlaceholderExchangeNeedsNoRouteToTheBrokersOwnPublicURL TestTheBinaryTakesTheResultWorkflowAtTheDefaultBranchAlone"),
	cipherTemplates(cipherPackage+"/result_write_test.go", "newResultsEnvironment"),
	cipherTemplates(cipherPackage+"/revoke_dispatch_signins_test.go", "TestTheBinaryRevokeDispatchSignInsEndsEverySignInAndItsTokens"),
	cipherTemplates(cipherPackage+"/second_prefix_test.go", "TestSecondPrefixCarriesGrantsAcrossAStoreMove"),
	cipherTemplates(cipherPackage+"/service_account_scope_test.go", "TestAnAccountProvesOnlyTheServiceItIsListedFor"),
	cipherTemplates(cipherPackage+"/service_accounts_test.go", "TestOneServicesTwoAccountsEachGetItsSecret"),
	cipherTemplates(cipherPackage+"/service_enrollers_test.go", "TestADaemonLoginEnrolsAWorkerPodThatAsksAsItsService"),
	cipherTemplates(cipherPackage+"/service_login_test.go", "TestTheBinaryLogsTheDaemonInWithItsTokenAndOnlyAPersonDecidesTheirOwnLogin"),
	cipherTemplates(cipherPackage+"/serving_start_test.go", "TestABrokerThatDiesBeforeServingRecordsNoServingBeat TestAnUndiscoverableExchangeIssuerRefusesTheBootBeforeTheBind"),
	cipherTemplates(cipherPackage+"/session_carry_test.go", "TestAPairedAccountsPodEnrolsUnderItsPairsNameAndReadsItsGrant TestASessionsGrantFollowsItToANewBox"),
	cipherTemplates(cipherPackage+"/session_handover_test.go", "TestTheBinaryHandsOverOnlyDeclaredRegisteredSessionNames TestTheBrokerBootsOnlyWithAWellFormedHandoverList"),
	cipherTemplates(cipherPackage+"/signin_off_test.go", "TestTheBinaryWithSignInOffServesNoApprovalPageAndRefusesWhatAPersonWouldApprove"),
	cipherTemplates(cipherPackage+"/signin_status_test.go", "TestClientCheckLogsAChangeOfStateNotEachPass TestClientCheckLogsAFailedWriteOnceUntilItWritesAgain TestClientCheckLogsNoCredentialOfTheIssuer TestClientCheckWritesWhatTheProviderAnsweredAboutTheClient TestTheBinaryAnswersSignInStatusFromPostgres TestTheBinaryEndSessionsEndsALiveSession"),
	cipherTemplates(cipherPackage+"/test_time_unit_refusal_test.go", "TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction"),
	cipherTemplates(cipherPackage+"/test_page_bound_refusal_test.go", "TestTheAuditTestGrantLogPageBoundAllowsAbsenceAndLocalTaggedValues"),
	cipherTemplates(cipherPackage+"/token_exchange_test.go", "TestAPairIsRefusedANameAnExchangeEntryFixesThatItsPairHolds TestAPairedAccountsPodExchangesUnderTheNameItsPairHolds TestAPairedAccountsPodThatExchangedFirstEnrolsAndReadsItsPairsGrant TestAPodWritesOnlyUnderASessionRegisteredForIt TestAPodsEntryNamingAPrivateProjectIsHeldToItsPerson TestATradeNamesOnlyProjectsItsPersonSees TestAnExactWorkflowTokenCarriesNoCI TestTheBinaryExchangesAJobPodTokenForOneThatNamesItsAccount TestTheBinaryExchangesAMachinesGoogleIdentityToken TestTheBinaryExchangesAPersonlessAccountEntrysPodToken TestTheBinaryExchangesAPodsTokenIntrospectsItAndRenewsIt TestTheBinaryExchangesAReadEntrysPodTokenForOneThatOnlyReads TestTheBinaryNarrowsATradeOnRequest TestTheProjectsClaimSurvivesTheStore"),
	cipherTemplates(cipherPackage+"/token_revocation_test.go", "TestTheBinaryRevokesAMachineLoginsAccessTokenAndLeavesItsLogin TestTheBinaryRevokesOneOfItsOwnAccessTokens"),
	cipherTemplates(cipherPackage+"/unreadable_key_set_test.go", "TestTheBinaryAnswersAnUnreadableKeySet503WithItsRetryAfter"),
	cipherTemplates(cipherPackage+"/vm_identity_test.go", "TestTheSettingsNameOnlyAnAudienceAMachineCanTradeFor TestWithNoGoogleAudienceTheBootLogHoldsNoGoogleLine"),
	cipherTemplates(cipherPackage+"/workflow_exchange_test.go", "TestTheBinaryExchangesAWorkflowRunsGitHubToken TestTheBinaryRefusesAWorkflowRunOfAnotherRef"),
	cipherTemplates("packages/envoy/cmd/dispatch/twobuild_forward_repair_test.go", "startForwardRepairCallout"),
	cipherTemplates("packages/envoy/cmd/dispatch/issue_create_receiver_e2e_test.go", "TestIssueCreateReceiverLive"),
	cipherTemplates("packages/envoy/internal/cipher/api/api_test.go", "newTestServerOf"),
	cipherTemplates("packages/envoy/internal/cipher/auditexport/export_test.go", "exportDB"),
	cipherTemplates("packages/envoy/internal/cipher/api/grantlog_test.go", "TestGrantLogPagesByPrimaryKey"),
	cipherTemplates("packages/envoy/internal/cipher/api/nats_hold_test.go", "newHoldRig"),
	cipherTemplates("packages/envoy/internal/cipher/approval/rig_test.go", "newRig"),
	cipherTemplates("packages/envoy/internal/cipher/ciphertest/rig.go", "NewRig"),
	cipherTemplates("packages/envoy/internal/cipher/e2e/e2e_test.go", "newE2EServerWith"),
	cipherTemplates("packages/envoy/internal/cipher/enroll/enroll_test.go", "newService"),
	cipherTemplates("packages/envoy/internal/cipher/enroll/enrolltest/enrolltest.go", "NewService"),
	cipherTemplates("packages/envoy/internal/cipher/hold/bounds_test.go", "TestTheAskOfAHangingDispatchEndsAtTheGatesStatedBounds"),
	cipherTemplates("packages/envoy/internal/cipher/hold/deadline_test.go", "TestHeldWordsFollowTheDeadlineRule TestHoldGateDeadlineSurvivesARestart TestHoldGateEnforcesNotHeldUntil TestHoldGateKeepsAHeldAnswerPastItsDeadline TestHoldGateReadsAnUnavailableAnswerByDispatchsTimes TestHoldGateRequiresADeadlineUnderIAP"),
	cipherTemplates("packages/envoy/internal/cipher/hold/hold_test.go", "TestACallerWithNoTimeToAskIsServedFromTheCache TestADispatchThatAnswersNoHeldIsLoggedOnceAMinuteForEveryone TestAHangingDispatchIsAnsweredFromTheKeptRowWithinTheCalloutsBudget TestAHangingDispatchServesALaterCheckAtOnce TestHeldWhenDispatchCannotBeAsked TestHoldGateChecksTheCanonicalLogin TestHoldGateKeepsAnswerThirtySeconds TestHoldGateKeepsTheHeldAnswerAgainstAnOlderNotHeld TestHoldGateKeepsTheLatestAnswer TestHoldGateReadsEachFailureAsCannotBeAsked TestHoldGateRefusesWhenAHeldAnswerCannotBeWritten TestHoldGateRemembersNoFailureOfACallerThatHungUp TestHoldGateUsesTheClientsFailureMemory TestTheHoldGatesAnswerLeavesItsKeptKindServed"),
	cipherTemplates("packages/envoy/internal/cipher/machine/machine_test.go", "newFixture"),
	cipherTemplates("packages/envoy/internal/cipher/natscallout/hold_budget_test.go", "TestAHangingDispatchAdmitsAKeptNotHeldSessionWithinTheDecisionsBudget"),
	cipherTemplates("packages/envoy/internal/cipher/natscallout/holdview_test.go", "holdPool proxiedHoldPool"),
	cipherTemplates("packages/envoy/internal/cipher/natshold/read_test.go", "testPool"),
	cipherTemplates("packages/envoy/internal/cipher/oauth/bounded_reads_test.go", "newSilentDispatch"),
	cipherTemplates("packages/envoy/internal/cipher/oauth/held_test.go", "newHoldDispatch"),
	cipherTemplates("packages/envoy/internal/cipher/oauth/provider_test.go", "newFixtureWith"),
	cipherTemplates("packages/envoy/internal/cipher/oauth/second_signin_test.go", "TestASecondSignInProviderIsHeldToTheHolderRule"),
	cipherTemplates("packages/envoy/internal/cipher/oauthstore/store_test.go", "newStore"),
	cipherTemplates("packages/envoy/internal/cipher/projectaccess/kept_project_test.go", "TestAKeptNoProjectAnswerExpiresWhileDispatchIsDown TestAKeptNoSuchProjectIsNotServedBesideALaterAnswerThatItExists TestAKeptPublicIsNotServedBesideALaterAnswerThatItIsPrivate TestAPrivateAnswerNoWriteKeptEndsTheKeptPublic TestAProjectAnswerNoWriteKeptStandsOverTheKeptOne TestAProjectChangeTakesEffectWhenDispatchAnswersAgain TestAProjectReadUnderOrKeptIsAnsweredFromTheKeptAnswer TestAPublicKeptProjectAnswerExpiresWhileDispatchIsDown TestARefusalIsNotAnsweredFromTheKeptProjectAnswer TestAVisibleKeptProjectAnswerExpiresWhileDispatchIsDown TestAnExistenceAnswerNoWriteKeptEndsTheKeptNoSuchProject TestAnOlderProjectAnswerDoesNotReplaceTheKeptOne TestTheKeptProjectAnswerSurvivesARestart"),
	cipherTemplates("packages/envoy/internal/cipher/projectaccess/kept_test.go", "TestADemotionAnsweredWithHeldLeftOutIsKeptAndRefusedOnceItIsDown TestADemotionDispatchAnswersIsKeptAndRefusedOnceItIsDown TestADemotionNoWriteKeptStandsOverTheKeptFull TestAFullKeptAnswerExpiresWhileDispatchIsDown TestAMemberKindReadDispatchDoesNotAnswerIsAnsweredFromTheKeptKind TestAnOlderAnswerDoesNotReplaceTheKeptKind TestEveryOutageStatusIsAnsweredFromTheKeptKind TestOneAnswerIsKeptInBothRowsOrNeither TestOnlyAReadDispatchDidNotAnswerReadsTheKeptKind TestTheKeptKindSurvivesARestart"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/anthropic_kind_test.go", "newAnthropicRig"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/dpop_test.go", "TestAMintedConnectionCarryingAnotherMintedPlaceholderIsRefusedAsOnMain"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/held_test.go", "newHeldRigWith"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/minted_installations_test.go", "TestTheProxySwapsInTheStoredTokenOfAMintedInstallationsProfile"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/profile_test.go", "newProfileRig"),
	cipherTemplates("packages/envoy/internal/cipher/proxy/slack_test.go", "newSlackBroker"),
	cipherTemplates("packages/envoy/internal/cipher/requests/airlock_test.go", "newAirlockFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/grant_readers_test.go", "TestGrantReadersReadOnlyTheGrantsTheyAnswerFor"),
	cipherTemplates("packages/envoy/internal/cipher/requests/groups_test.go", "newGroupFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/machine_read_test.go", "TestPendingForApproverAvoidsSequentialScans"),
	cipherTemplates("packages/envoy/internal/cipher/requests/machine_test.go", "newAppFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/profile_check_project_test.go", "newPrivateProfileCheckFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/profile_check_test.go", "newProfileFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/project_access_test.go", "newProfiledProjectFixture"),
	cipherTemplates("packages/envoy/internal/cipher/requests/release_give_back_test.go", "newGiveBackFixtureOf"),
	cipherTemplates("packages/envoy/internal/cipher/requests/reuse_lookup_test.go", "TestReuseLiveGrantLookupReadsOnlyLiveGrantsThroughItsIndex"),
	cipherTemplates("packages/envoy/internal/cipher/requests/target_test.go", "TestATargetNeverWidensAWord"),
	cipherTemplates("packages/envoy/internal/cipher/store/account_writes_test.go", "TestTheDatabaseRefusesAnyChangeOfARecordedAccount"),
	cipherTemplates("packages/envoy/internal/cipher/store/audit_append_only_test.go", "TestTheAuditTableRefusesEveryChangeToItsRows"),
	cipherTemplates("packages/envoy/internal/cipher/store/auditpartitiontest/partition.go", "expandedURL"),
	cipherTemplates("packages/envoy/internal/cipher/store/browser_sessions_test.go", "TestAHoldOnAPageSessionAnswersOnlyALiveOneOfItsPersonAndTakesTheirLock TestASignInToThePageRecordsItsAccountAndRefusesAReplacedOne TestBrowserSessionIsFoundByItsHashUntilItsLogout TestBrowserSessionPastItsExpiryIsAbsent TestDeleteBrowserSessionsForLoginEndsThatLoginsSessionsAlone TestDeleteExpiredBrowserSessionsDeletesOnlyTheExpired"),
	cipherTemplates("packages/envoy/internal/cipher/store/dispatch_scopes_writes_test.go", "TestTheDatabaseRefusesAnyChangeOfACredentialsDispatchScopes"),
	cipherTemplates("packages/envoy/internal/cipher/store/grantlog_test.go", "TestGrantLogAnswersThePeriodWhateverPageTheCallerNames TestGrantLogPagingAnswersEveryRowOnceAndNoneTwice TestGrantLogReadsEveryRowOfThePeriodWithItsOwnIdentity TestGrantLogReadsNothingOutsideItsPeriod TestGrantLogRefusesAPageOfNoSize"),
	cipherTemplates("packages/envoy/internal/cipher/store/guards_search_path_test.go", "TestASessionOperatorDoesNotLowerTheAppliedGeneration TestEveryRecordedAccountTriggerRunsUnderItsOwnSearchPath"),
	cipherTemplates("packages/envoy/internal/cipher/store/person_signin_fold_test.go", "TestAKelvinLoginIsRefusedNotFoldedOntoAnother"),
	cipherTemplates("packages/envoy/internal/cipher/store/person_signin_test.go", "TestAPersonSigningInOnASecondBoxGetsASignInOfItsOwn TestAPersonsFirstTradeRecordsTheSignInAndEachLaterOneUsesIt TestARevokedSignInIsRefusedForeverAndLeavesTheOthersWorking TestASignInOpensOneApproveRequestAtMost TestASignInRevokeCountsTheReadTokensItEnds TestASignInsBoxKeyPresentedFromAnotherMachineIsRefused TestATradeRacingTheRevokeThatCommitsFirstIsRefused TestATradeUnderARowRecordingNoAccountEndsItAndRecordsItsOwn TestAnApproveCodeIsNoCodeAMachineLoginHolds TestExistingSignInsReadApproveFalseAfterTheMigration TestMigrationTwentyFiveHoldsOneSignInPerPersonAndBoxKey TestPersonSignInsRefusesAValueOutsideItsVocabulary TestRevokingASignInEndsTheTokensMintedUnderIt TestRevokingASignInThatIsNotThePersonsIsAnUnknownId TestTheDatabaseHoldsASignInsApproveToItsOwnDecision"),
	cipherTemplates("packages/envoy/internal/cipher/store/person_standing_test.go", "TestKeepPersonAnswerWritesBothRowsOrNeither TestMemberKindKeepsTheLaterAnswer TestPersonStandingKeepsTheDeadlineWithItsAnswer TestPersonStandingKeepsTheLaterAnswerOfACanonicalLogin"),
	cipherTemplates("packages/envoy/internal/cipher/store/person_subject_test.go", "TestAReplacedAccountWithNoGenerationIsRefused TestATradeOfAReplacedAccountIsRefusedOnEveryBoxKey TestATradeRecordsTheAccountItsPersonTokenNames TestThePersonSubjectsMigrationHoldsAnAccountWholeOrNotAtAll TestTheReplacedSubjectRowsMoveOnlyAsTheRevokeMovesThem"),
	cipherTemplates("packages/envoy/internal/cipher/store/project_standing_test.go", "TestANoSuchProjectAnswerDeletesEveryEarlierAnswerOfItsProject TestProjectStandingKeepsANoPersonAnswerForNoPersonAlone TestProjectStandingKeepsTheLaterAnswer TestProjectStandingNoSuchProjectEndsAtAnAnswerThatItExists TestProjectStandingPublicEndsAtAnAnswerThatItIsPrivate TestTheBrokerKeepsAtMostMaxKeptMissingProjectsNoSuchProjectAnswers"),
	cipherTemplates("packages/envoy/internal/cipher/store/signin_status_test.go", "TestEachSignInStatusWriterTouchesOnlyItsOwnFact TestSignInStatusHoldsOneRowAndOnlyOne TestSignInStatusIsAbsentUntilSomethingHappens TestSignInStatusRefusesAWordOutsideItsVocabulary"),
	cipherTemplates("packages/envoy/internal/cipher/store/token_issuer_test.go", "TestTheFirstIssuerIsRecordedOnEachKubernetesRowThatRecordsNone"),
	cipherTemplates("packages/envoy/internal/dispatch/api/contract_test.go", "newContractRig"),
	cipherTemplates("packages/envoy/internal/holdrecord/holdrecordtest/holdrecordtest.go", "Start"),
	cipherTemplates(cipherPackage+"/grant_protocol_test.go", "newGrantProtocolRig"),
	cipherTemplates(cipherPackage+"/migration_closed_observation_multiprocess_test.go", "TestClosedMonitorReadsRealLocksAndTheRelayReadsARefusedTry"),
	cipherTemplates(cipherPackage+"/migration_closed_set_multiprocess_test.go", "pendingClosedSet"),
	cipherTemplates(cipherPackage+"/migration_disposal_multiprocess_test.go", "observeMixedMigrationDisposal"),
	cipherTemplates(cipherPackage+"/migration_sample_gaps_selftest_multiprocess_test.go", "TestEachInjectedStallLandsInItsPartOfTheGapRecord"),
	cipherTemplates(cipherPackage+"/project_profile_test.go", "TestTheBrokerBinaryHoldsAProjectProfileToItsProjectsRepositories"),
	cipherTemplates(cipherPackage+"/released_scalar_client_test.go", "TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer TestThePreviousScalarProducerResponse"),
	cipherTemplates(cipherPackage+"/token_exchange_test.go", "TestTheBinaryGrantsIssueCreateToMarkedControllerAcrossDynamicSessions"),
	cipherTemplates(cipherPackage+"/token_revocation_test.go", "TestTheBinaryBoundsScalarValidity"),
	cipherTemplates("packages/envoy/cmd/dispatch/issue_create_clients_e2e_test.go", "TestIssueCreateClientsLive"),
	cipherTemplates("packages/envoy/internal/cipher/requests/project_repositories_test.go", "newTaskFixtureServing"),
	cipherTemplates("packages/envoy/internal/cipher/requests/scope_token_test.go", "newScopeFixture"),
	cipherTemplates("packages/envoy/internal/cipher/secretstore/onepassword/budget_test.go", "newBudgetRig"),
	cipherTemplates("packages/envoy/internal/cipher/secretstore/onepassword/ceiling_isolation_test.go", "TestOneDayStaysInTheBudgetAcrossIsolationDefaults"),
	cipherTemplates("packages/envoy/internal/cipher/store/person_signin_plan_test.go", "TestSignInRevokeUsesTokenLookupIndexes"),
	cipherTemplates("packages/envoy/internal/cipher/store/refresh_tokens_redeemable_test.go", "TestMigration0063LeavesItsOwnValidIndexWhateverAnEarlierBuildLeft"),
)

func cipherRows(class, reason, proof, file, symbols string) []FreshDatabaseCaller {
	var rows []FreshDatabaseCaller
	for _, symbol := range strings.Fields(symbols) {
		rows = append(rows, FreshDatabaseCaller{Path: file, Symbol: symbol, Class: class, Reason: reason, Proof: proof})
	}
	return rows
}

func cipherTemplates(file, symbols string) []FreshDatabaseCaller {
	return cipherRows(cipherTemplate, "storetest.URL/Open clones the migrated template; this fixture requires no serving-boot migration", cipherTemplatePackage+"/url_test.go::TestEachURLIsAMigratedDatabaseOfItsOwn", file, symbols)
}

func TestEveryFreshDatabaseBrokerLauncherHasAnExplicitMigration(t *testing.T) {
	t.Parallel()
	scan := scanCipherDatabaseCallers(t)
	tests := newTestIndex(t)
	rows := map[string]FreshDatabaseCaller{}
	for _, row := range cipherDatabaseCallers {
		key := row.Path + "::" + row.Symbol
		if _, duplicate := rows[key]; duplicate {
			t.Errorf("%s: duplicate inventory row", key)
		}
		rows[key] = row
		if row.Class == "" || row.Proof == "" || (row.Class != cipherFresh && row.Reason == "") {
			t.Errorf("%s: row needs a class, proof and a specific non-launcher reason", key)
		}
		if test := cipherGoProof(row.Proof); test.name != "" && !tests.has(test) {
			t.Errorf("%s: named Go proof test %q does not exist in %s", key, test.name, test.where)
		}
		if len(scan.sites[key]) == 0 {
			t.Errorf("%s: stale inventory row: path/symbol no longer exists or matches a database producer, builder, launcher or storetest call", key)
		}
		if row.Class == cipherTemplate {
			templateCall := false
			for _, site := range scan.sites[key] {
				templateCall = templateCall || site.kind == "storetest.URL call" || site.kind == "storetest.Open call"
				if site.kind == "storetest.Empty call" {
					t.Errorf("%s:%d: unclassified empty database in migrated-template row %s", site.file, site.line, row.Symbol)
				}
			}
			if !templateCall {
				t.Errorf("%s: stale migrated-template row: no storetest.URL/Open call", key)
			}
		}
	}
	var keys []string
	for key := range scan.sites {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if _, listed := rows[key]; !listed {
			for _, site := range scan.sites[key] {
				t.Errorf("%s:%d: unlisted %s in %s", site.file, site.line, site.kind, site.symbol)
			}
		}
	}
	proof, proofErr := os.ReadFile(filepath.Join(repository, cipherFreshProof))
	for _, row := range cipherDatabaseCallers {
		if row.Class != cipherFresh {
			continue
		}
		key := row.Path + "::" + row.Symbol
		target := key
		if row.Delegate != "" {
			delegate, exists := rows[row.Delegate]
			if !exists || delegate.Class != cipherFresh {
				t.Errorf("%s: missing fresh-launcher delegate row %s", key, row.Delegate)
				continue
			}
			target = row.Delegate
			if !cipherCallsDelegate(scan.bodies[key], delegate) {
				t.Errorf("%s: no longer calls its delegate %s", key, row.Delegate)
			}
		}
		migration, serving := -1, -1
		for _, site := range scan.sites[target] {
			if site.kind == "migrate invocation" && (migration < 0 || site.offset < migration) {
				migration = site.offset
			}
			if site.kind == "serving invocation" && (serving < 0 || site.offset < serving) {
				serving = site.offset
			}
		}
		if migration < 0 || serving < 0 || migration >= serving {
			t.Errorf("%s: missing explicit broker migrate before first serving invocation in %s", key, target)
		}
		if row.Proof != cipherFreshProof || row.Launcher == "" || proofErr != nil || !cipherLauncherProof(string(proof), row.Launcher) {
			t.Errorf("%s: missing real-startup proof: %s --launcher %s (script must exist and accept this launcher)", key, cipherFreshProof, row.Launcher)
		}
		if strings.HasSuffix(row.Path, ".go") && (row.GoTest == "" || !tests.has(goTest(path.Dir(row.Path), row.GoTest))) {
			t.Errorf("%s: named Go startup test %q does not exist in %s", key, row.GoTest, path.Dir(row.Path))
		}
	}
}

type cipherDatabaseSite struct {
	file, symbol, kind string
	line, offset       int
}

type cipherDatabaseScan struct {
	sites  map[string][]cipherDatabaseSite
	bodies map[string]string
}

func (scan *cipherDatabaseScan) add(file, symbol, kind string, line, offset int) {
	key := file + "::" + symbol
	site := cipherDatabaseSite{file: file, symbol: symbol, kind: kind, line: line, offset: offset}
	if !slices.Contains(scan.sites[key], site) {
		scan.sites[key] = append(scan.sites[key], site)
	}
}

// The index, not a directory walk, bounds this to tracked regular files: generated output,
// symlinked directories, submodules, .git, node_modules and vendor cannot expand it. Git
// gets no pod credentials or repository-selection variables and always runs at this root, the
// checkout's own (testcheckout.In) where Bazel runs the test from runfiles that hold no index.
func scanCipherDatabaseCallers(t *testing.T) cipherDatabaseScan {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "-z", "--format=%(objectmode) %(path)")
	cmd.Dir = testcheckout.In(t, repository)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list tracked repository files: %v", err)
	}
	scan := cipherDatabaseScan{sites: map[string][]cipherDatabaseSite{}, bodies: map[string]string{}}
	read := 0
	for entry := range strings.SplitSeq(string(out), "\x00") {
		mode, file, found := strings.Cut(entry, " ")
		if !found || (mode != "100644" && mode != "100755") {
			continue
		}
		if file == "" || strings.Contains("/"+file+"/", "/node_modules/") || strings.Contains("/"+file+"/", "/vendor/") {
			continue
		}
		ext := path.Ext(file)
		doc := strings.HasPrefix(file, "docs/") && !slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".mp4", ".mov", ".pdf", ".woff", ".woff2"}, ext)
		ci := strings.HasPrefix(file, ".github/") && slices.Contains([]string{".py", ".yaml", ".yml"}, ext)
		if ext != "" && !doc && !ci && !strings.Contains(path.Base(file), "Dockerfile") && !slices.Contains([]string{".go", ".sh", ".ts", ".tsx"}, ext) {
			continue
		}
		text, err := os.ReadFile(filepath.Join(repository, filepath.FromSlash(file)))
		if err != nil {
			t.Errorf("%s: read tracked source: %v", file, err)
			continue
		}
		if ext == "" && !doc && !strings.Contains(path.Base(file), "Dockerfile") {
			first, _, _ := strings.Cut(string(text), "\n")
			if !strings.HasPrefix(first, "#!") || (!strings.Contains(first, "sh") && !(strings.HasPrefix(file, ".github/") && strings.Contains(first, "python"))) {
				continue
			}
		}
		read++
		if strings.HasSuffix(file, "/cipher_fresh_database_callers_test.go") {
			continue
		}
		if ext == ".go" {
			scan.readCipherGo(t, file, text)
		} else {
			scan.readCipherText(file, string(text))
		}
	}
	if read == 0 {
		t.Fatal("the tracked-source scan read no files")
	}
	return scan
}

func (scan *cipherDatabaseScan) readCipherGo(t *testing.T, file string, text []byte) {
	t.Helper()
	// Most repository Go files concern neither Cipher nor a database owner. Parse candidates,
	// not fixture snippets in unrelated packages, and resolve the storetest import, not its name.
	if !strings.HasPrefix(file, cipherPackage+"/") && !bytes.Contains(text, []byte("BROKER_DATABASE_URL")) && !bytes.Contains(text, []byte("internal/cipher/store/storetest")) && !bytes.Contains(text, []byte("cmd/cipherd")) && !bytes.Contains(text, []byte("startBroker(")) {
		return
	}
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, file, text, parser.SkipObjectResolution)
	if err != nil {
		t.Errorf("%s: parse candidate source: %v", file, err)
		return
	}
	storeNames := importNames(parsed, "github.com/sjawhar/envoy/internal/cipher/store/storetest")
	cmdNames := importNames(parsed, "github.com/sjawhar/envoy/internal/cmdtest")
	for _, decl := range parsed.Decls {
		symbol := file
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if fn.Body == nil {
				continue
			}
			symbol = fn.Name.Name
			scan.bodies[file+"::"+symbol] = string(text[files.Position(fn.Body.Pos()).Offset:files.Position(fn.Body.End()).Offset])
		}
		if gen, ok := decl.(*ast.GenDecl); ok && len(gen.Specs) == 1 {
			if value, ok := gen.Specs[0].(*ast.ValueSpec); ok && len(value.Names) > 0 {
				symbol = value.Names[0].Name
			}
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			if node == nil {
				return true
			}
			pos := files.Position(node.Pos())
			add := func(kind string) { scan.add(file, symbol, kind, pos.Line, pos.Offset) }
			switch n := node.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					value, _ := strconv.Unquote(n.Value)
					if strings.HasPrefix(value, "BROKER_DATABASE_URL=") {
						add("BROKER_DATABASE_URL producer")
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.BasicLit); ok && key.Value == `"BROKER_DATABASE_URL"` {
					add("BROKER_DATABASE_URL producer/config")
				}
				if types.ExprString(n.Key) == "Name" && types.ExprString(n.Value) == `"BROKER_DATABASE_URL"` {
					add("BROKER_DATABASE_URL producer/config")
				}
			case *ast.CallExpr:
				name := types.ExprString(n.Fun)
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok {
						if storeNames[pkg.Name] && slices.Contains([]string{"Empty", "URL", "Open"}, sel.Sel.Name) {
							add("storetest." + sel.Sel.Name + " call")
						}
						if cmdNames[pkg.Name] && strings.HasPrefix(sel.Sel.Name, "Build") {
							source := string(text[pos.Offset:files.Position(n.End()).Offset])
							if strings.Contains(source, "cmd/cipherd") || (path.Dir(file) == cipherPackage && !strings.Contains(source, "Dir:")) {
								add("cipherd builder")
							}
						}
					}
				}
				if strings.HasSuffix(name, ".Setenv") && len(n.Args) > 0 && types.ExprString(n.Args[0]) == `"BROKER_DATABASE_URL"` {
					add("BROKER_DATABASE_URL producer/config")
				}
				if name == "startBroker" || (symbol == "startBrokerFleet" && name == "fleet.launch") {
					add("serving invocation")
				}
				if name == "startBrokerFleet" && symbol == "startBrokerPair" {
					add("launcher delegation")
				}
				brokerCommand := name == "migrationCommand" || name == "runBrokerCommand"
				if name == "exec.Command" || name == "exec.CommandContext" {
					first := 0
					if name == "exec.CommandContext" {
						first = 1
					}
					if len(n.Args) > first {
						bin := types.ExprString(n.Args[first])
						brokerCommand = strings.Contains(strings.ToLower(bin), "broker") || (path.Dir(file) == cipherPackage && (bin == "binary" || bin == "binPath"))
						if brokerCommand {
							add("cipherd command invocation")
							if len(n.Args) == first+1 {
								add("serving invocation")
							}
						}
					}
				}
				if brokerCommand && slices.ContainsFunc(n.Args, func(arg ast.Expr) bool {
					value := types.ExprString(arg)
					return value == `"migrate"` || value == "migrateCommand"
				}) {
					add("migrate invocation")
				}
			}
			return true
		})
	}
}

// A quoted executable must end its quote before its arguments. This does not treat a
// prose argument such as "envoy-broker and dispatch" as a broker invocation.
const cipherShellExecutable = `(?:\$\{?(?:EXTRA_BROKER_BIN|BROKER_BIN|broker_bin)[^ \t;()\"']*|(?:\$[A-Za-z_][A-Za-z_0-9]*|\$\{[^}]+\}|\.{1,2}|/)[^ \t\"'();]*?/(?:envoy-broker|cipherd|broker)|envoy-broker|cipherd)`

var (
	cipherShellFunction   = regexp.MustCompile(`^([A-Za-z_][A-Za-z_0-9]*)\(\)[ \t]*\{`)
	cipherTSFunction      = regexp.MustCompile(`^(?:export[ \t]+)?(?:async[ \t]+)?function[ \t]+([A-Za-z_][A-Za-z_0-9]*)\(`)
	cipherURLProducer     = regexp.MustCompile(`\bBROKER_DATABASE_URL[ \t]*(?:=|:)|\bname:[ \t]*["']BROKER_DATABASE_URL["']`)
	cipherBuildLine       = regexp.MustCompile(`\bgo\b[^\n]*\bbuild\b[^\n]*[./]cmd/cipherd\b|\bbroker=(?:\./cmd/)?cipherd\b|\bbuild_with_patch\b[^\n]*[./]cmd/cipherd\b|packages:[^\n]*[./]cmd/cipherd\b`)
	cipherShellBinary     = regexp.MustCompile(`"` + cipherShellExecutable + `"|'` + cipherShellExecutable + `'|` + cipherShellExecutable + `(?:[ \t;>&|)]|$)`)
	cipherCommandPrefix   = regexp.MustCompile(`(?:^|[;(]|\$\(|&&|\|\|)[ \t]*(?:[A-Za-z_][A-Za-z_0-9]*=(?:"[^"]*"|'[^']*'|[^ \t]+)[ \t]+)*(?:exec[ \t]+|with_broker_env[ \t]+(?:timeout[ \t]+[0-9]+[ \t]+)?|timeout[ \t]+[0-9]+[ \t]+)?$|--[ \t]+$|with_broker_env[^\n]*[ \t]+$`)
	cipherMigrateArgument = regexp.MustCompile(`^(?:["']?migrate["']?)(?:[ \t;>&|)]|$)`)
	cipherOtherArgument   = regexp.MustCompile(`^(?:database-rights|profiles|versions|end-sessions|revoke-dispatch-signins)(?:[ \t;>&|)]|$)`)
	cipherTSInvocation    = regexp.MustCompile(`(?:Bun\.spawn|spawnLogged)\(\s*\[\s*path\.join\(\s*bin,\s*["']cipherd["']\s*\)\s*(?:,\s*["']([^"']+)["'])?`)
)

func (scan *cipherDatabaseScan) readCipherText(file, text string) {
	// Every lexical detector below contains one of these tokens. Avoid a per-line regex
	// pass over unrelated web source and documentation without dropping a possible site.
	if !slices.ContainsFunc([]string{"BROKER_DATABASE_URL", "cipherd", "BROKER_BIN", "broker_bin", "/broker", "envoy-broker", "start_broker", "dev-stack.sh"}, func(word string) bool { return strings.Contains(text, word) }) {
		return
	}
	symbol := file
	functionStart := 0
	offset := 0
	number := 0
	for line := range strings.SplitSeq(text, "\n") {
		number++
		trimmed := strings.TrimSpace(line)
		// Only column-zero declarations/closers delimit the repository's shell and TS
		// functions. An inline function ends on its own line, not at the next declaration.
		for _, pattern := range []*regexp.Regexp{cipherShellFunction, cipherTSFunction} {
			if match := pattern.FindStringSubmatch(line); match != nil {
				symbol = match[1]
				functionStart = offset
			}
		}
		key := file + "::" + symbol
		if symbol != file {
			scan.bodies[key] = text[functionStart : offset+len(line)]
		}
		comment := strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*")
		add := func(kind string, at int) { scan.add(file, symbol, kind, number, offset+at) }
		if !comment {
			if cipherURLProducer.MatchString(line) || (strings.Contains(line, "BROKER_DATABASE_URL") && (strings.Contains(line, "=") || strings.HasSuffix(file, ".test.ts"))) {
				add("BROKER_DATABASE_URL producer/config", 0)
			}
			if cipherBuildLine.MatchString(line) {
				add("cipherd builder", 0)
			}
			shell := path.Ext(file) == ".sh" || path.Ext(file) == "" && strings.HasPrefix(text, "#!") || strings.HasPrefix(file, "docs/")
			if shell && !cipherBuildLine.MatchString(line) {
				if match := cipherShellBinary.FindStringIndex(line); match != nil && cipherCommandPrefix.MatchString(line[:match[0]]) {
					rest := cipherCommandTail(text, offset+match[1])
					kind := "serving invocation"
					if cipherMigrateArgument.MatchString(rest) {
						kind = "migrate invocation"
					} else if cipherOtherArgument.MatchString(rest) {
						kind = "non-serving invocation"
					}
					add(kind, match[0])
				}
			}
			if strings.Contains(line, "spawn") {
				if match := cipherTSInvocation.FindStringSubmatchIndex(text[offset:]); match != nil && match[0] < len(line) {
					kind := "serving invocation"
					if match[2] >= 0 {
						if text[offset+match[2]:offset+match[3]] == "migrate" {
							kind = "migrate invocation"
						} else {
							kind = "non-serving invocation"
						}
					}
					add(kind, match[0])
				}
			}
			if (symbol == "callout_after_first_broker" && strings.HasPrefix(trimmed, "start_broker ")) || (file == "packages/envoy/scripts/approve-check.sh" && symbol == "start_stack" && strings.Contains(line, "dev-stack.sh")) {
				add("launcher delegation", 0)
			}
		}
		offset += len(line) + 1
		if strings.HasPrefix(line, "}") || ((cipherShellFunction.MatchString(line) || cipherTSFunction.MatchString(line)) && strings.HasSuffix(strings.TrimSpace(strings.SplitN(line, "#", 2)[0]), "}")) {
			symbol = file
		}
	}
}

// Read only this invocation's logical line, joining shell continuations before testing
// its first argument. A comment or another command's word migrate is never an argument.
func cipherCommandTail(text string, start int) string {
	end := start
	for end < len(text) {
		if text[end] == '\n' && (end == start || text[end-1] != '\\') {
			break
		}
		end++
	}
	return strings.TrimSpace(strings.ReplaceAll(text[start:end], "\\\n", " "))
}

func cipherCallsDelegate(body string, delegate FreshDatabaseCaller) bool {
	if strings.HasSuffix(delegate.Path, ".go") {
		return strings.Contains(body, delegate.Symbol+"(")
	}
	if strings.Contains(body, "dev-stack.sh") {
		return delegate.Path == "packages/envoy/scripts/dev-stack.sh"
	}
	return regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(delegate.Symbol) + `\s+`).MatchString(body)
}

// A launcher name counts only as a shell case arm or an element of a launcher list,
// never a comment or prose mention. The runtime driver still has to run the proof.
func cipherLauncherProof(script, launcher string) bool {
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		if closing := strings.Index(line, ")"); closing >= 0 {
			arm := strings.TrimPrefix(strings.TrimSpace(line[:closing]), "(")
			for _, name := range strings.Split(arm, "|") {
				if strings.Trim(strings.TrimSpace(name), "\"'") == launcher {
					return true
				}
			}
		}
		if strings.Contains(strings.ToLower(line), "launchers=") || strings.HasPrefix(line, "for launcher in ") {
			for _, word := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t=()\"';", r) }) {
				if word == launcher {
					return true
				}
			}
		}
	}
	return false
}

// Proofs name either a source test (file::TestName) or one exact Go -run command.
// Reading both forms prevents a renamed proof from silently leaving a classified caller.
func cipherGoProof(proof string) namedTest {
	if file, name, found := strings.Cut(proof, "::"); found && strings.HasSuffix(file, "_test.go") {
		return goTest(path.Dir(file), name)
	}
	words := strings.Fields(proof)
	if len(words) < 2 || words[0] != "go" || words[1] != "test" {
		return namedTest{}
	}
	var dir, name string
	for i, word := range words {
		if strings.HasPrefix(word, "./") {
			dir = path.Join("packages/envoy", strings.TrimPrefix(word, "./"))
		}
		if word == "-run" && i+1 < len(words) {
			name = strings.Trim(words[i+1], "'\"^$")
		}
	}
	return goTest(dir, name)
}
