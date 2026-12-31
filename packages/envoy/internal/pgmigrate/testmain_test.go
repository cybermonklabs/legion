package pgmigrate

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

func TestMain(m *testing.M) {
	PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt())
	if _, err := pgparser.ParseToJSON("select 1"); err != nil {
		panic("parse a statement with libpg_query before the tests: " + err.Error())
	}
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(cmdtest.Run(func() int { return testwait.Run(m) }))
}
