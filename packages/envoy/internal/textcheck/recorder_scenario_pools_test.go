package textcheck

//ci:reads packages/envoy/**/*.go !packages/envoy/infra/** !packages/envoy/**/testdata/** readScenarioPoolFiles walks ../.., passing over infra, a directory holding a go.mod of its own, testdata, node_modules, vendor and dot directories, and parses every .go file it finds, test files included (TestEveryRecorderScenarioIsListedWithThePoolsItOpens)

import (
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// recorderScenarios are the module's setunset.Run calls, by file from the module's root and test:
// the envoy module's 19 of the plan's Appendix D ("The recorder scenarios").
var recorderScenarios = []string{
	"internal/cipher/store/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/cipher/store/storetest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/cipher/store/storetest/setunset_test.go TestTheTemplateDropReturnsTheSameFailureAndLeavesTheSameBuildWithTheRecorderSetAndUnset",
	"internal/dispatch/api/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/delivery/deliverytest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/embedqueue/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/graphstore/graphseedtest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/legion/legiontest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/legion/metrics/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/refs/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/store/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/store/setunset_test.go TestTheTemplateBuildReturnsTheSameSchemaWithTheRecorderSetAndUnset",
	"internal/dispatch/store/setunset_test.go TestTheTemplateDropsReturnTheSameErrorsWithTheRecorderSetAndUnset",
	"internal/dispatch/store/storetest/setunset_rows_test.go TestTheRowHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/store/storetest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/dispatch/textversions/textversionstest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/pgmigrate/pgmigratetest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"internal/testpg/testdb/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
	"loadtest/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset",
}

// scenarioPoolRoutes is the routes table of the plan's K5 step 2 for this module: each pool a
// scenario opens, by file and function, with how it takes the copy policy (a ShouldPing that
// answers true, set before pgxpool.NewWithConfig and its first acquire). A pool counts only where
// the walk also finds the policy applied to its configuration on the path the scenario takes.
var scenarioPoolRoutes = map[string]scenarioPoolRoute{
	"internal/dispatch/store/store.go open": {how: "store.OpenConfiguredForTest(ctx, url, configure) applies configure before the pool opens: " +
		"store.PingEveryAcquireForTest from the metrics, textversionstest and deliverytest bodies, storeTests.pools from the store " +
		"package's in-package openers (openEmptyTestStore, templateLadder.build, openDatabaseCopy, localeDatabase), shared.pools " +
		"from storetest (throughStore, clone), and embedqueue's corpus callback"},
	"internal/dispatch/store/storetest/storetest.go fillThroughStore": {how: "the Fill's second pool copies the configuration of the " +
		"store throughStore opened with shared.pools (store.OpenConfiguredForTest), its ShouldPing included", copies: "opened.Pool.Config()"},
	"internal/testpg/testdb/testdb.go OpenAdminPoolConfiguredForTest": {how: "testdb.OpenAdminPoolConfiguredForTest(adminURL, configure): " +
		"the testdb body passes PingEveryAcquireForTest, Dispatch storetest's admin pool (openAdmin) shared.pools, the cipher " +
		"storetest's admin pool its harness's ShouldPing"},
	"internal/cipher/store/store.go Open": {how: "cipher store.Open(ctx, url, opts...) runs its options before the pool opens: the " +
		"cipher store body passes WithShouldPing(always true) through migrationSchema, the cipher storetest harness " +
		"WithShouldPing(shared.start()) (migrateTemplate, Open)"},
	"testpool/testpool.go NewPoolConfiguredForTest": {how: "testpool.NewPoolConfiguredForTest(ctx, dsn, configure): loadtest's " +
		"loopTestDBAt passes its caller's configure to its admin, database and dropper pools, and the loadtest body passes " +
		"testdb.PingEveryAcquireForTest"},
}

// scenarioPoolHarness are the harness policies, by the directory and the expression that reads
// them: each is set once, before the harness starts, from setunset.InCopy, and is nil outside the
// copies.
var scenarioPoolHarness = map[string]string{
	"internal/dispatch/store storeTests.pools": "the store package's TestMain sets it (storeTests.setCopyPolicy) to " +
		"PingEveryAcquireForTest where setunset.InCopy, before m.Run",
	"internal/dispatch/store/storetest shared.pools": "runPackage sets it (SetCopyPolicy) to store.PingEveryAcquireForTest " +
		"where setunset.InCopy, before the eager setup and run",
	"internal/cipher/store/storetest shared.start()": "Main sets the harness's ShouldPing (SetCopyPolicy) to one that answers " +
		"true where setunset.InCopy, before m.Run; start answers it",
}

// scenarioPoolsExempt are the functions the name-level walk reaches from a scenario that no
// scenario runs, each with why and the pools it would open; the walk enters none of them.
var scenarioPoolsExempt = map[string]scenarioPoolExemption{
	"internal/cipher/store/store.go Store.listenerPool": {
		why: "the cipher store's LISTEN pool, which Store.Listener alone opens. Only the api scenario reaches it, by name: an " +
			"x.Listener call of the api package's test rigs, which the scenario never builds, matches the cipher store's " +
			"method; the scenario opens no cipher store at all (storetest.Open's Dispatch store alone), and the walk from " +
			"the two cipher scenarios reaches no Listener call",
		by:    []string{"internal/dispatch/api/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/cipher/store/store.go Store.listenerPool"},
	},
	"internal/dispatch/store/pool.go Pool.openSeparateLocked": {
		why: "the Dispatch store's separate pools (Rooms, RoomAppends, Leases, Outbox, Compaction, TextTrees, Horizon, the " +
			"health probe's), which a server or a worker opens on demand from a copy of the shared pool's configuration. " +
			"Only the api scenario reaches it, by name, through method calls of rigs it never builds (an answerer's Run " +
			"matched by its t.Run); its store work (undoDocumentSearch, applyStoreMigration, copySeededRows, " +
			"fillNewestEventPairs and its reads) runs on the shared pool's Exec, CopyFrom, Query and QueryRow, which open " +
			"no separate pool",
		by:    []string{"internal/dispatch/api/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/dispatch/store/pool.go Pool.openSeparateLocked"},
	},
	"internal/dispatch/store/storetest/traced.go reopenedPool": {
		why: "storetest's second pool on a test's database, for Traced, Reopened, SingleConnection and SecondProcess. Only " +
			"the api scenario reaches it, by name, through buildTestServer, which the walk enters through method calls of " +
			"rigs the scenario never builds; the scenario starts no server and calls none of those four",
		by:    []string{"internal/dispatch/api/setunset_test.go TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset"},
		opens: []string{"internal/dispatch/store/storetest/traced.go reopenedPool"},
	},
}

// scenarioPoolFiles is the module's parse, made once for the test binary.
var scenarioPoolFiles = sync.OnceValues(func() ([]*scenarioPoolFile, error) { return readScenarioPoolFiles("../..") })

// Each setunset.Run call of the module is a scenario of the plan's Appendix D, and every pool the
// scenario opens, as the name-level walk finds it (recorder_scenario_walk_test.go), is a pool of a
// route of scenarioPoolRoutes opened with the copy policy, or is in a function of
// scenarioPoolsExempt that no scenario runs. The subtests after the tree's own plant a route call
// changed back to plain store.Open, and a scenario the list does not hold, and fail unless the
// inventory names each.
func TestEveryRecorderScenarioIsListedWithThePoolsItOpens(t *testing.T) {
	t.Parallel()
	files, err := scenarioPoolFiles()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	t.Run("the module", func(t *testing.T) {
		t.Parallel()
		requireScenarioPools(t, scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/envoy", files),
			scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt))
	})
	t.Run("a route call of legion/metrics changed back to store.Open", func(t *testing.T) {
		t.Parallel()
		file := "internal/dispatch/legion/metrics/setunset_test.go"
		planted := plantScenarioPoolFile(t, files, file, func(source string) string {
			return replaceOnce(t, replaceOnce(t, source, "store.OpenConfiguredForTest(ctx,", "store.Open(ctx,"),
				`"metrics_setunset"), store.PingEveryAcquireForTest)`, `"metrics_setunset"))`)
		})
		inv := scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/envoy", planted), scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt)
		requireScenarioPoolOffence(t, inv, file+" TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset: pgxpool.NewWithConfig internal/dispatch/store/store.go open",
			"is a route's pool reached without the copy policy")
	})
	t.Run("a scenario the list does not hold", func(t *testing.T) {
		t.Parallel()
		file := "internal/dispatch/legion/metrics/planted_setunset_test.go"
		planted := addScenarioPoolFile(t, files, file, "package metrics\n\nimport (\n\t\"testing\"\n\n\t\"github.com/sjawhar/envoy/testdbcost/setunset\"\n)\n\n"+
			"func TestAPlantedScenario(t *testing.T) {\n\tsetunset.Run(t, setunset.Scenario{Run: func(t *testing.T) {}})\n}\n")
		inv := scenarioPoolsOf(newScenarioPoolModule("github.com/sjawhar/envoy", planted), scenarioPoolRoutes, scenarioPoolHarness, scenarioPoolsExempt)
		if extra := scenarioPoolDifference(inv.listed, recorderScenarios); !slices.Equal(extra, []string{file + " TestAPlantedScenario"}) {
			t.Fatalf("the planted scenario lists as %q beyond recorderScenarios; want exactly it", extra)
		}
	})
}

// requireScenarioPools fails t on each difference between inv and this file's tables.
func requireScenarioPools(t *testing.T, inv *scenarioPoolInventory) {
	t.Helper()
	if missing, extra := scenarioPoolDifference(recorderScenarios, inv.listed), scenarioPoolDifference(inv.listed, recorderScenarios); len(missing)+len(extra) > 0 {
		t.Errorf("the module's setunset.Run calls are not the plan's Appendix D scenarios:\n\tlisted, not called:\n\t\t%s\n\tcalled, not listed:\n\t\t%s",
			strings.Join(missing, "\n\t\t"), strings.Join(extra, "\n\t\t"))
	}
	if len(inv.offences) > 0 {
		t.Errorf("%d pools a scenario reaches are in no route that passes the copy policy and in no exemption:\n\t%s\n"+
			"open each through a route of scenarioPoolRoutes with the copy policy, or, only where no scenario runs it, list the function the walk reaches it through in scenarioPoolsExempt with why",
			len(inv.offences), strings.Join(inv.offences, "\n\t"))
	}
	for site, route := range scenarioPoolRoutes {
		if len(inv.usedRoutes[site]) == 0 {
			t.Errorf("route %s (%s) is opened with the copy policy by no scenario: drop it from scenarioPoolRoutes", site, route.how)
		}
	}
	for key := range scenarioPoolHarness {
		if !inv.usedHarness[key] {
			t.Errorf("harness policy %s passes the copy policy to no route a scenario reaches: drop it from scenarioPoolHarness", key)
		}
	}
	for site, exemption := range scenarioPoolsExempt {
		if len(inv.usedExempt[site]) == 0 {
			t.Errorf("exemption %s is reached by no scenario: drop it from scenarioPoolsExempt", site)
			continue
		}
		if got := inv.usedExempt[site]; !slices.Equal(got, exemption.by) {
			t.Errorf("exemption %s is reached by the scenarios %q, not %q: name exactly those whose walk reaches it", site, got, exemption.by)
		}
		if got := inv.exemptOpens[site]; !slices.Equal(got, exemption.opens) {
			t.Errorf("exemption %s hides the pools %q, not %q: name exactly the pools it exempts", site, got, exemption.opens)
		}
	}
}

// requireScenarioPoolOffence fails t unless inv holds an offence that begins with prefix and says
// why.
func requireScenarioPoolOffence(t *testing.T, inv *scenarioPoolInventory, prefix, why string) {
	t.Helper()
	for _, offence := range inv.offences {
		if strings.HasPrefix(offence, prefix) && strings.Contains(offence, why) {
			return
		}
	}
	t.Fatalf("the planted defect is not named: no offence begins %q and says %q; the inventory found:\n\t%s", prefix, why, strings.Join(inv.offences, "\n\t"))
}

// scenarioPoolDifference is each of a not in b, as a multiset.
func scenarioPoolDifference(a, b []string) []string {
	rest := slices.Clone(b)
	var out []string
	for _, item := range a {
		if i := slices.Index(rest, item); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		out = append(out, item)
	}
	return out
}

// replaceOnce is source with old replaced by new, failing t unless old occurs exactly once.
func replaceOnce(t *testing.T, source, old, new string) string {
	t.Helper()
	if n := strings.Count(source, old); n != 1 {
		t.Fatalf("the planted defect replaces %q, which the source holds %d times, not once", old, n)
	}
	return strings.Replace(source, old, new, 1)
}

// plantScenarioPoolFile is files with relative's source changed by change.
func plantScenarioPoolFile(t *testing.T, files []*scenarioPoolFile, relative string, change func(string) string) []*scenarioPoolFile {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("../..", filepath.FromSlash(relative)))
	if err != nil {
		t.Fatal(err)
	}
	planted, err := parseScenarioPoolFile(token.NewFileSet(), relative, []byte(change(string(source))))
	if err != nil {
		t.Fatal(err)
	}
	out := slices.Clone(files)
	for i, file := range out {
		if file.relative == relative {
			out[i] = planted
			return out
		}
	}
	t.Fatalf("the module holds no %s", relative)
	return nil
}

// addScenarioPoolFile is files with a file relative of source added.
func addScenarioPoolFile(t *testing.T, files []*scenarioPoolFile, relative, source string) []*scenarioPoolFile {
	t.Helper()
	added, err := parseScenarioPoolFile(token.NewFileSet(), relative, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(files), added)
}
