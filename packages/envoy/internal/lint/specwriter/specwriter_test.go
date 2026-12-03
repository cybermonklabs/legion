package specwriter

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// census is the rows' census: the two sinks the testdata's routes call, an exempt route that
// checks its writer all the same, an exempt route that writes unchecked, and an exempt route the
// testdata does not declare.
var census = Census{
	Sinks: []string{"ApplyOps", "RebuildDocument"},
	Exempt: []Exemption{
		{"POST /api/v1/issues/{key}/asks", "a planted exemption whose route checks its writer all the same"},
		{"POST /api/v1/issues/{key}/comments", "an anchored comment"},
		{"POST /api/v1/retired", "a retired route"},
	},
}

// roots are the testdata's roots that hold api: a main package, a test package whose test imports
// api, and api's own test variant, whose test file declares a route.
var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

// rootNames are the roots as reported names their passes.
var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

// rows are the reports over the testdata with the rows' census, at the lines of routes_table.go,
// as root reports them.
func rows(root string) []string {
	at := func(line int, message string) string {
		return fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:%d: specwriter: %s", root, line, message)
	}
	return []string{
		at(4, "specwriter.Exempt names POST /api/v1/retired, which the server declares no route at"),
		at(38, "POST /api/v1/unchecked reaches ApplyOps (internal/dispatch/api/server.go:19) and never checks its writer"),
		at(40, "POST /api/v1/through-docs reaches ApplyOps (internal/dispatch/docs/docs.go:29) and never checks its writer"),
		at(46, "POST /api/v1/issues/{key}/asks: its path calls api.refuseSpecWriter now, so its exemption in specwriter.Exempt (a planted exemption whose route checks its writer all the same) is no longer true"),
		at(54, "GET /api/v2 reaches RebuildDocument (internal/dispatch/api/server.go:44) and never checks its writer"),
	}
}

// The rules of the deleted TestEveryRouteThatWritesADocumentChecksItsWriter and
// TestTheSpecWriterExemptionsStillHold, with the planted routes of the deleted control
// TestTheSpecWriterGuardSeesAPlantedWriter, in each root that holds api: a route that writes
// through docs.API in a function literal of api, one that writes through a plain function of docs
// (as an upload reaches ReplaceText through docs.WriteDocumentText), and GET /api/v2, whose handler
// rebuilds a document through docs.Service (the plant of the deleted rule), are reported at their
// declarations; so is an exempt route whose path calls the check (the plant of the exemption
// test), and, at api's clause, an exempt route the table does not declare. What the rule leaves is
// not: a route whose path checks its writer, under a condition; one that declares the person
// scope; an exempt route that writes unchecked; routes that write nothing; a route that calls a
// method of docs, which the walk does not enter, at both its mounts; and a route api's own test
// file declares.
func TestEachRouteThatWritesADocumentAndChecksNoWriterIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want, rows(root)...)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), roots...), want...)
}

// The rule's census of sinks, which holds it to what it must see: a sink of docs.Service no route
// reaches (SeedText) is reported at its declaration, and one docs.Service no longer has at docs'
// clause.
func TestAStaleSinkIsReported(t *testing.T) {
	t.Parallel()
	stale := census
	stale.Sinks = []string{"ApplyOps", "RebuildDocument", "SeedText", "Gone"}
	want := append(rows("cmd/server"),
		"cmd/server: internal/dispatch/docs/docs.go:20: specwriter: no declared route reaches SeedText (specwriter.Sinks)",
		"cmd/server: internal/dispatch/docs/docs.go:3: specwriter: docs.Service.Gone, a document write the rule looks for, is gone",
	)
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(stale), "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A check of a spec's writer that is not declared is reported at api's clause; a route the table
// declares twice, at the second declaration, since the rule reads one route for each method and
// pattern (the deleted rule's count of the routes it read against the routes the server mounts);
// and a route table the reader cannot read whole at the root's own package clause (its // want
// row), where the function the reader misses has no place of its own.
func TestAnUndeclaredCheckIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nocheck"), newAnalyzer(Census{}), "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:19: specwriter: GET /api/v1/read is mounted by a second declaration, beside the one at internal/dispatch/api/api.go:17:",
		"cmd/server: internal/dispatch/api/api.go:3: specwriter: api.refuseSpecWriter, the check every route that writes a checked document calls, is not declared")
}

// A table that declares no route gives the rule nothing to judge, so it would pass by seeing
// nothing: that is reported at api's clause.
func TestATableWithNoRouteIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "empty"), Analyzer, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:2: specwriter: the rule reads no route off api's route table")
}
