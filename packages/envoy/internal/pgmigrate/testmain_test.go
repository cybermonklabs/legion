package pgmigrate

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

// TestMain parses one statement with the census's parser before any test runs. That parser is
// libpg_query run as WebAssembly (github.com/wasilibs/go-pgquery/parser), which compiles its
// module on the process's first parse (wasmInitOnce.Do(initWASM) in getABI), about 1.7 s of CPU
// (set.go, the doc of LoadBuilt). The compile is setup that every test that parses shares: without
// this parse the process pays it inside whichever test parses first, and a test that parses
// beside that one waits on the same sync.Once, so a test's time would hold setup that is not its
// own. Here the package's time holds it once and no test's does. A parse that fails here would fail
// every test that parses, so it ends the binary before any test runs, naming the parser's error.
//
// It then takes the binary's slots of the test connection budget of the server
// DISPATCH_TEST_DATABASE_URL names (testdb.MainSlots). This package makes its databases with
// testdb and testpg, not with storetest's Run, which takes the slots for the Dispatch packages
// that run it. Where the take fails it exits 1 and runs no test; with the variable unset it takes
// nothing, and testpg.URL starts a server of the test's own.
//
// It runs the tests through cmdtest.Run, which makes the directory the trap test's build goes into
// and removes it once the tests end, and inside it through runDroppingProductionTemplate, which
// drops the store's production catalog template that the first test asking for it builds, once the
// tests end.
func TestMain(m *testing.M) {
	if _, err := pgparser.ParseToJSON("select 1"); err != nil {
		panic("parse a statement with libpg_query before the tests: " + err.Error())
	}
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(cmdtest.Run(func() int { return runDroppingProductionTemplate(m.Run) }))
}
