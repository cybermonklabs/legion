package pgmigrate

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

func TestMain(m *testing.M) {
	if _, err := pgparser.ParseToJSON("select 1"); err != nil {
		panic("parse a statement with libpg_query before the tests: " + err.Error())
	}
	server, _, err := testdb.Server()
	if _, ok := testdb.MainSlots(server, err, 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(cmdtest.Run(func() int { return testwait.Run(m) }))
}
