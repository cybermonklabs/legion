package specwriter

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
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
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(census), roots...), want...)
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
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(stale), "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A check of a spec's writer that is not declared is reported at api's clause; a route the table
// declares twice, at the second declaration, since the rule reads one route for each method and
// pattern (the deleted rule's count of the routes it read against the routes the server mounts);
// and a route table the reader cannot read whole at the root's own package clause (its // want
// row), where the function the reader misses has no place of its own.
func TestAnUndeclaredCheckIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "nocheck"), newAnalyzer(Census{}), "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:19: specwriter: GET /api/v1/read is mounted by a second declaration, beside the one at internal/dispatch/api/api.go:17:",
		"cmd/server: internal/dispatch/api/api.go:3: specwriter: api.refuseSpecWriter, the check every route that writes a checked document calls, is not declared")
}

// A table that declares no route gives the rule nothing to judge, so it would pass by seeing
// nothing: that is reported at api's clause.
func TestATableWithNoRouteIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "empty"), Analyzer, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:2: specwriter: the rule reads no route off api's route table")
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package, or in a file of its own that a package of the run shares with it.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each other diagnostic as "<pass>: <file>:<line>: <message>",
// the pass named by its package's ID and the file by its path in the module, each less the
// module's path, sorted. A diagnostic no // want row matches is one analysistest calls
// unexpected; each such complaint is taken as that diagnostic, and any other complaint fails the
// test. api's own test variant, a root, reports in api's files, which the plain api pass of the
// same run reads too, so those rows are held here rather than by // want rows the plain pass would
// miss.
func reported(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	unexpected := map[string]int{}
	for _, complaint := range complaints.complaints {
		unexpected[complaint]++
	}
	var got []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			gopath := filepath.ToSlash(strings.TrimPrefix(at.Filename, filepath.Join(dir, "src")+string(filepath.Separator)))
			complaint := fmt.Sprintf("%s:%d:%d: unexpected diagnostic: %s", gopath, at.Line, at.Column, diagnostic.Message)
			if unexpected[complaint] == 0 {
				continue
			}
			unexpected[complaint]--
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
		}
	}
	for complaint, count := range unexpected {
		if count > 0 {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	slices.Sort(got)
	return got
}

// expect holds got to want, line by line, each line of want the start of its line of got.
func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	matches := len(got) == len(want)
	for index := range want {
		if !matches {
			break
		}
		matches = strings.HasPrefix(got[index], want[index])
	}
	if !matches {
		t.Errorf("the roots report\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}
