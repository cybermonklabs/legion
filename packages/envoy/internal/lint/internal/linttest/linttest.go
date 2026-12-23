// Package linttest runs analyzer fixtures and checks the diagnostics across package variants.
package linttest

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Recorder takes analysistest's complaints in place of a *testing.T, so a test can judge them.
type Recorder struct {
	Complaints []string
}

func (r *Recorder) Errorf(format string, args ...any) {
	r.Complaints = append(r.Complaints, fmt.Sprintf(format, args...))
}

var missing = regexp.MustCompile(`^(\S+):(\d+): no diagnostic was reported matching `)

// RunTestPass runs a over the package path of the tree at dir, and holds that its rule is judged
// in the package's test pass alone. analysistest checks each pass against the // want rows of its
// own files, so the test pass, whose files are the package's and its test files, matches every
// row, and the plain pass, which reports nothing, leaves each row of a non-test file unmatched
// once: exactly those complaints, and no other, are what a right answer gives.
func RunTestPass(t *testing.T, dir string, a *analysis.Analyzer, path string) {
	t.Helper()
	var complaints Recorder
	results := analysistest.Run(&complaints, dir, a, path)
	testPasses := 0
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		test := slices.ContainsFunc(result.Pass.Files, func(file *ast.File) bool {
			return strings.HasSuffix(result.Pass.Fset.File(file.Pos()).Name(), "_test.go")
		})
		if test {
			testPasses++
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			t.Errorf("the plain pass reports %s: %s", result.Pass.Fset.Position(diagnostic.Pos), diagnostic.Message)
		}
	}
	if testPasses != 1 {
		t.Errorf("analysistest ran %d passes whose files hold a test file, want 1", testPasses)
	}

	var want []string
	source := filepath.Join(dir, "src", filepath.FromSlash(path))
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for index, line := range strings.Split(string(text), "\n") {
			if strings.Contains(line, "// want") {
				want = append(want, path+"/"+entry.Name()+":"+strconv.Itoa(index+1))
			}
		}
	}
	var got []string
	for _, complaint := range complaints.Complaints {
		match := missing.FindStringSubmatch(complaint)
		if match == nil {
			t.Errorf("analysistest: %s", complaint)
			continue
		}
		got = append(got, match[1]+":"+match[2])
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the rows no pass matched are %q, want each row of a non-test file once, which the plain pass alone leaves: %q", got, want)
	}
}

// A Filter picks the diagnostics of a pass that Reported answers: unmatched is whether no // want
// row of the pass's own files matches the diagnostic, so that analysistest takes it for
// unexpected.
type Filter func(pass *analysis.Pass, diagnostic analysis.Diagnostic, unmatched bool) bool

// Unmatched picks each diagnostic no // want row matches. It is the filter of a root that reports
// in a file a package of the same run reads too (api's own test variant and the plain api pass),
// held here rather than by // want rows the other pass would miss.
func Unmatched(_ *analysis.Pass, _ analysis.Diagnostic, unmatched bool) bool {
	return unmatched
}

// Elsewhere picks each diagnostic in a file of another package than the pass's: analysistest
// matches a diagnostic to the // want rows of the reporting pass's own files alone, so it takes
// each of those for unexpected.
func Elsewhere(pass *analysis.Pass, diagnostic analysis.Diagnostic, _ bool) bool {
	name := pass.Fset.Position(diagnostic.Pos).Filename
	return !slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return pass.Fset.File(file.Pos()).Name() == name })
}

// Reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each diagnostic keep picks as "<pass>: <file>:<line>:
// <message>", the pass named by its package's ID and the file by its path in the module, each
// less the module's path, sorted. analysistest's complaint of each such diagnostic, when it makes
// one, is taken as that diagnostic, and any other complaint fails the test.
func Reported(t *testing.T, dir string, a *analysis.Analyzer, keep Filter, patterns ...string) []string {
	t.Helper()
	var complaints Recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath))
	unexpected := map[string]int{}
	for _, complaint := range complaints.Complaints {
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
			if !keep(result.Pass, diagnostic, unexpected[complaint] > 0) {
				continue
			}
			if unexpected[complaint] > 0 {
				unexpected[complaint]--
			}
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, report.ModulePath+"/", "")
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

// Expect holds got to want, line by line, each line of want the start of its line of got.
func Expect(t *testing.T, got []string, want ...string) {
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
