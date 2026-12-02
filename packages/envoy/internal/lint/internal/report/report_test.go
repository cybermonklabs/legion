package report_test

import (
	"errors"
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// siteFact carries the site of a package's variable plantedSite to the passes of the packages
// that import it, as a program rule carries a site to the root package's pass.
type siteFact struct {
	Site report.Site
}

func (*siteFact) AFact() {}

func (f *siteFact) String() string { return f.Site.String() }

// siteAt reports, in the pass of a main package, the site of each plantedSite that a package it
// imports declares.
var siteAt = &analysis.Analyzer{
	Name:      "siteat",
	Doc:       "reports, in a main package's pass, the plantedSite of each package it imports",
	FactTypes: []analysis.Fact{new(siteFact)},
	Run: func(pass *analysis.Pass) (any, error) {
		if planted := pass.Pkg.Scope().Lookup("plantedSite"); planted != nil {
			site, ok := report.SiteOf(pass, planted.Pos())
			if !ok {
				return nil, fmt.Errorf("%s gives no site for %s", pass.Pkg.Path(), planted)
			}
			pass.ExportPackageFact(&siteFact{Site: site})
		}
		if pass.Pkg.Name() != "main" {
			return nil, nil
		}
		for _, imported := range pass.Pkg.Imports() {
			var fact siteFact
			if !pass.ImportPackageFact(imported, &fact) {
				continue
			}
			if err := report.At(pass, fact.Site, "the planted site of %s", imported.Path()); err != nil {
				return nil, err
			}
		}
		return nil, nil
	},
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want comment: one in a file that is not the
// reporting pass's own.
type recorder struct {
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestASiteInAnotherPackagesFileIsReportedAtItsLine(t *testing.T) {
	t.Parallel()
	testdata := analysistest.TestData()
	helperFile := filepath.Join(testdata, "src", "github.com", "sjawhar", "envoy", "internal", "helper", "helper.go")
	line, column := placeOf(t, helperFile, "plantedSite")

	var complaints recorder
	results := analysistest.Run(&complaints, testdata, siteAt, "github.com/sjawhar/envoy/cmd/root")

	var got []string
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			got = append(got, result.Pass.Fset.Position(diagnostic.Pos).String()+": "+diagnostic.Message)
		}
	}
	want := fmt.Sprintf("%s:%d:%d: siteat: the planted site of github.com/sjawhar/envoy/internal/helper", helperFile, line, column)
	if !slices.Equal(got, []string{want}) {
		t.Errorf("the root package's pass reports\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
	// analysistest matches a diagnostic only to the // want comments of the reporting pass's own
	// files, so it takes this one, in the helper's file, for unexpected. Anything else it says is
	// a fault of the test.
	for _, complaint := range complaints.errors {
		if !strings.Contains(complaint, "unexpected diagnostic: siteat: the planted site of ") {
			t.Errorf("analysistest: %s", complaint)
		}
	}
}

// nameFirst reports through each helper of package report, in the pass of package named.
var nameFirst = &analysis.Analyzer{
	Name: "namefirst",
	Doc:  "reports through Reportf, At and Absence in package named",
	Run: func(pass *analysis.Pass) (any, error) {
		if pass.Pkg.Path() != "github.com/sjawhar/envoy/internal/named" {
			return nil, nil
		}
		scope := pass.Pkg.Scope()
		report.Reportf(pass, scope.Lookup("reported").Pos(), "%s names 100%% of it", "reported")
		site, ok := report.SiteOf(pass, scope.Lookup("placed").Pos())
		if !ok {
			return nil, errors.New("package named gives no site for placed")
		}
		if err := report.At(pass, site, "placed sits at %s", site); err != nil {
			return nil, err
		}
		report.Absence(pass, scope.Lookup("holder").Pos(), "holder lacks its check")
		report.Absence(pass, token.NoPos, "the package declares no %s", "gone")
		return nil, nil
	},
}

// The // want comments of testdata/src/github.com/sjawhar/envoy/internal/named hold each message
// whole, from its start: Reportf's, At's at a site of the pass's own package, Absence's at a
// declaration, and Absence's where the declaration is gone, at the package clause of a.go, the
// first non-test file by name, in the package's pass and in its test variant's pass, whose first
// file by name is 0_test.go.
func TestEveryMessageStartsWithTheAnalyzersName(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), nameFirst, "github.com/sjawhar/envoy/internal/named")
}

// placeOf returns the line and column, each from 1, of the one occurrence of word in the file.
func placeOf(t *testing.T, file, word string) (line, column int) {
	t.Helper()
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(text), word); n != 1 {
		t.Fatalf("%s holds %q %d times; want once", file, word, n)
	}
	before, _, _ := strings.Cut(string(text), word)
	line = strings.Count(before, "\n") + 1
	column = len(before) - strings.LastIndex(before, "\n")
	return line, column
}
