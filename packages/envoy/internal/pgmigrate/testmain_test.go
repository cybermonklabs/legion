package pgmigrate

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

// TestMain parses one statement with the runner's parser before any test runs. That parser is
// libpg_query run as WebAssembly (github.com/wasilibs/go-pgquery/parser), which compiles its
// module on the process's first parse (wasmInitOnce.Do(initWASM) in getABI), about 1.7 s of CPU
// (set.go, the doc of LoadBuilt). The compile is setup that every test that parses shares: without
// this parse the process pays it inside whichever test parses first, and a test that parses
// beside that one waits on the same sync.Once, so a test's time would hold setup that is not its
// own. Here the package's time holds it once and no test's does. A parse that fails here would fail
// every test that parses, so it ends the binary before any test runs, naming the parser's error.
//
// It runs the tests through cmdtest.Run, which makes the directory the trap test's build goes into
// and removes it once the tests end.
func TestMain(m *testing.M) {
	if _, err := pgparser.ParseToJSON("select 1"); err != nil {
		panic("parse a statement with libpg_query before the tests: " + err.Error())
	}
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(cmdtest.Run(func() int { return testwait.Run(m) }))
}
