package pgmigrateimports_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/pgmigrateimports"
)

func TestAnImportThatReachesTheCgoParserIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), pgmigrateimports.Analyzer,
		"github.com/sjawhar/envoy/internal/pgmigrate",
		"github.com/sjawhar/envoy/internal/pgmigrate/middle",
		"github.com/pganalyze/pg_query_go/v6",
		"github.com/wasilibs/go-pgquery",
		"github.com/wasilibs/go-pgquery/parser",
		"github.com/wasilibs/go-pgqueryish")
}
