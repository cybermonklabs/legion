package fixtureimports

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

// The rule of the deleted TestNoServerPackageImportsTheFixtureWriters: the server's own import of
// the fixture, the plant of the deleted test, is reported at cmd/dispatch's import, by the pass
// of the package and by its test variant's; an import by another package of the server program of
// a package below the fixture's directory is reported at that package's import, by both; an import
// of a package there that declares no function, the server's test file's import, another main
// package's and a test helper's are not.
func TestTheServerProgramImportsNoFixtureWriter(t *testing.T) {
	t.Parallel()
	plant := "fixtureimports: the server program imports internal/dispatch/delivery/deliveryseed/sub, which declares functions in the directory of internal/dispatch/delivery/deliveryseed/deliveryseed.go"
	expect(t, reported(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/cmd/other", "github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"),
		"cmd/dispatch [cmd/dispatch.test]: internal/dispatch/api/api.go:6: "+plant,
		"cmd/dispatch: internal/dispatch/api/api.go:6: "+plant,
	)
}

// The census exempts one writer as imported by no package of the server, the fixture; a census
// that exempts none or two is reported at the server's package clause, since the rule would hold
// none of the exemptions it was written for, or one it was not.
func TestTheCensusExemptsTheOneFixture(t *testing.T) {
	t.Parallel()
	exempt := func(path string) issuecolumns.Writer {
		return issuecolumns.Writer{Path: path, Reason: "a fixture, " + issuecolumns.ServerImportsNone}
	}
	for _, writers := range [][]issuecolumns.Writer{
		nil,
		{exempt("internal/dispatch/delivery/deliveryseed/deliveryseed.go"), exempt("internal/dispatch/legion/legiontest/legiontest.go")},
	} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), "count"), newAnalyzer(writers), "github.com/sjawhar/envoy/cmd/dispatch")
	}
	if count := len(slices.DeleteFunc(slices.Clone(issuecolumns.Writers), func(writer issuecolumns.Writer) bool {
		return !strings.HasSuffix(writer.Reason, issuecolumns.ServerImportsNone)
	})); count != 1 {
		t.Errorf("issuecolumns.Writers exempts %d writers as imported by no package of the server, and the rule's rows hold one", count)
	}
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each diagnostic a pass reports in a file of another package
// as "<pass>: <file>:<line>: <message>", the pass named by its package's ID and the file by its
// path in the module, each less the module's path, sorted.
func reported(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	var got, elsewhere []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		own := map[string]bool{}
		for _, file := range result.Pass.Files {
			own[result.Pass.Fset.File(file.Pos()).Name()] = true
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			if own[at.Filename] {
				continue
			}
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
			elsewhere = append(elsewhere, fmt.Sprintf(":%d:%d: unexpected diagnostic: %s", at.Line, at.Column, diagnostic.Message))
		}
	}
	// analysistest matches a diagnostic to the // want rows of the reporting pass's own files
	// alone, so it takes each of those for unexpected. Anything else it says is a fault.
	for _, complaint := range complaints.complaints {
		if !slices.ContainsFunc(elsewhere, func(suffix string) bool { return strings.HasSuffix(complaint, suffix) }) {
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
		t.Errorf("the roots report in other packages' files\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}
