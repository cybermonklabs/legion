package capabilitycensus

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

var mapped = Census{
	StatusAnswerers: answerers,
	Sites: map[string]map[string]SiteStop{
		"api.server.handleUnique": {"PROJECT_EXISTS": {Count: 1, Reason: "a second insert of one key violates rows_key_key, which no judge can read before the insert runs"}},
	},
	Mappings: []Mapping{
		noRowsMapping,
		{In: handlerErrorName, Err: "net/http.MaxBytesError", Code: "REQUEST_TOO_LARGE", Reason: "an entry for a mapping the writer does not make"},
		{In: "api.server.handleUnique", Err: pgErrorName, Constraint: "rows_name_key", Code: "PROJECT_EXISTS", Reason: "an entry for a constraint the test does not name"},
	},
	NotFoundReads: map[string]string{
		"store.batchRow.Scan": "it answers pgx.ErrNoRows where the batch's statement returned no row",
		"store.Lookup":        "an entry for a function that uses no pgx.ErrNoRows as a value",
		"store.gone":          "an entry for a function the program does not hold",
	},
	SameRead: map[string]map[string]SameReadStop{
		"api.guardedAgain": {"fd9d4e115e922a40": {Earlier: map[string]string{"api.server.judgeGuarded": ""},
			Reason: "it reads under the lock, by the same statement, the row the judge read first"}},
	},
}

const (
	mappingsCensus  = "internal/dispatch/api/census.go"
	mappingsRows    = "internal/dispatch/api/rows.go"
	mappingsGuarded = "internal/dispatch/api/rows_guarded.go"
	mappingsStore   = "internal/dispatch/store/store.go"
)

func TestAMappingTheCensusCannotReadOrNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "mappings"), newAnalyzer(held(t, mapped, "mappings")), linttest.Unmatched, apiTree),
		reported(mappingsCensus, 55, "mapping", handlerErrorName, "the census table names its mapping of net/http.MaxBytesError to REQUEST_TOO_LARGE, which the census does not read"),
		reported(mappingsCensus, 69, "mapping", handlerErrorName, "its branch answers 409 ANCHOR_MISSING for an error by a test the census cannot read (a case goneErrors[r.Method] of a switch on err)"),
		reported(mappingsCensus, 77, "mapping", handlerErrorName, "its branch answers 409 PARENT_CONTENDED for an error by a test the census cannot read (err.(interface{Timeout() bool}), an assertion to an interface)"),
		reported(mappingsCensus, 85, "mapping", handlerErrorName, "its branch answers 409 DOC_SCHEMA for an error by a test the census cannot read (retiredErrors[r.Method], the error api.matches tests with errors.Is)"),
		reported(mappingsCensus, 89, "mapping", handlerErrorName, "its branch answers 404 TARGET_NOT_FOUND for an error by a test the census cannot read (os.IsNotExist(err), a function outside the module)"),
		handler(mappingsRows, 102, "POST /api/v2/maps/main", "api.rowLease.refuse", "409 PARENT_CONTENDED"),
		handler(mappingsRows, 43, "POST /api/v2/maps/main", "api.goneRow", "409 ISSUE_CLOSED"),
		handler(mappingsRows, 50, "POST /api/v2/maps/main", "api.lockedRow", "409 PRECONDITION_FAILED"),
		handler(mappingsRows, 57, "POST /api/v2/maps/main", "api.retiredRow", "409 DOCUMENT_RETIRED"),
		handler(mappingsRows, 64, "POST /api/v2/maps/main", "api.aliasedRow", "404 NOT_FOUND"),
		reported(mappingsRows, 85, "mapping", "api.server.handleUnique", "the census table names its unique violation of rows_name_key answered PROJECT_EXISTS, which the census does not read on a route's walk"),
		reported(mappingsRows, 88, "mapping", "api.server.handleUnique", "its unique-violation (23505) test of rows_key_key answers 409 PROJECT_EXISTS, and the census table names no such mapping"),
		handler(mappingsGuarded, 16, "POST /api/v2/maps/guarded", "api.guardedRow", "404 NOT_FOUND"),
		reported(mappingsStore, 18, "rule", "store.Lookup", "POST /api/v2/maps/main: store.Lookup (internal/dispatch/store/store.go:18) 404 NOT_FOUND; beneath it store.Lookup"),
		reported(mappingsStore, 18, "stop", "store.Lookup", "the census table names it a read's own not-found, and it makes no value use of pgx.ErrNoRows"),
		reported(mappingsStore, 26, "rule", "store.Missing", "POST /api/v2/maps/main: store.Missing (internal/dispatch/store/store.go:26) 404 NOT_FOUND; beneath it store.Missing"),
		reported(mappingsStore, 4, "stop", "store.gone", "the census table names it a read's own not-found, and it names no function"),
	)
}
