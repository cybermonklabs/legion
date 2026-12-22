// Package linttest holds what the code-rule analyzers' tests share: a recorder that takes
// analysistest's complaints in place of a *testing.T, the run of a rule judged in a package's test
// pass alone, the run that answers the diagnostics a root reports in a file analysistest cannot
// match to a // want row, the run of a tree that holds no // want row, the checks that each
// package a rule reads is a package of the module and each file a census names is a file of it,
// the path, from an analyzer's test, of a file or directory of the module (FromTest), and the
// path in the module of a file a census names less internal/dispatch/.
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

// missing is analysistest's complaint for a // want row no diagnostic matched: the row's file,
// from the tree's src, and its line.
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

// Diagnostics runs a under a recorder over the packages of the tree at dir that pattern names, a
// tree that holds no // want row, and answers each diagnostic of each pass as "<package id> <file
// relative to the module directory>:<line>: <message>", sorted, and the number of distinct
// positions it reports at in each file it names. It fails the test on any complaint of
// analysistest but an unexpected diagnostic of a, which a diagnostic in a file the build leaves
// out is too, since analysistest reads no // want row of such a file.
func Diagnostics(t *testing.T, dir string, a *analysis.Analyzer, pattern string) (found []string, counts map[string]int) {
	t.Helper()
	unexpected := regexp.MustCompile(`^\S+:\d+:\d+: unexpected diagnostic: ` + regexp.QuoteMeta(a.Name) + `: `)
	moduleDir := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath))
	var complaints Recorder
	results := analysistest.Run(&complaints, dir, a, pattern)
	for _, complaint := range complaints.Complaints {
		if !unexpected.MatchString(complaint) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	counts = map[string]int{}
	positions := map[string]bool{}
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			position := result.Pass.Fset.Position(diagnostic.Pos)
			file, err := filepath.Rel(moduleDir, position.Filename)
			if err != nil {
				t.Fatal(err)
			}
			file = filepath.ToSlash(file)
			found = append(found, fmt.Sprintf("%s %s:%d: %s", result.Action.Package.ID, file, position.Line, diagnostic.Message))
			if key := position.String(); !positions[key] {
				positions[key] = true
				counts[file]++
			}
		}
	}
	slices.Sort(found)
	return found, counts
}

// FromTest is the path, from an analyzer's test, of a file or directory of the module,
// packages/envoy, given by its path in the module: go test runs an analyzer's tests in its
// package's directory, internal/lint/<name>.
func FromTest(path string) string {
	return filepath.Join("..", "..", "..", filepath.FromSlash(path))
}

// PackageDir is the directory of the module's package at path, from the directory of an
// analyzer's package. Where path is no package path of the module it fails the test, and ok is
// false.
func PackageDir(t *testing.T, path string) (dir string, ok bool) {
	t.Helper()
	within, ok := strings.CutPrefix(path, report.ModulePath+"/")
	if !ok {
		t.Errorf("the rule names %s, which is no package of the module", path)
		return "", false
	}
	return FromTest(within), true
}

// RequirePackages holds that each of paths, the packages a rule reads, is a package of the module,
// packages/envoy, whose directory holds a non-test Go file, so a package that was moved or deleted
// fails the test: a rule that returns for any other package would pass by reading nothing. Under
// Bazel a package is there only where the test's data holds its go_files.
func RequirePackages(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		dir, ok := PackageDir(t, path)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Errorf("the rule reads %s, which is no directory of the module, or whose go_files the test's data does not hold: %v", path, err)
			continue
		}
		if !slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
			return !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go")
		}) {
			t.Errorf("the rule reads %s, whose directory holds no non-test Go file, or whose go_files the test's data does not hold", path)
		}
	}
}

// RequireFiles holds that each of paths, the files or directories a census names by their path in
// the module, packages/envoy, is one of the module, so an entry whose file was moved or deleted
// fails the test rather than leaving the rule a file it never reads. census names the census, or
// its entry, in each failure. Under Bazel a file is there only where the test's data holds it: the
// go_files of its package, in the test's BUILD.bazel.
func RequireFiles(t *testing.T, census string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(FromTest(path)); err != nil {
			t.Errorf("%s names %s, which is no file of the module, or one the test's data does not hold (its package's go_files): %v", census, path, err)
		}
	}
}

// DispatchOrModule is the path in the module, packages/envoy, of a file or directory a census
// names less internal/dispatch/ where it is under it: its path under internal/dispatch where that
// is one of the module, and name otherwise.
func DispatchOrModule(name string) string {
	under := "internal/dispatch/" + name
	if _, err := os.Stat(FromTest(under)); err == nil {
		return under
	}
	return name
}
