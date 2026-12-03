// Package linttest holds what the code-rule analyzers' tests share: a recorder that takes
// analysistest's complaints in place of a *testing.T, the run of a rule judged in a package's test
// pass alone, and the runs that judge a diagnostic a root reports in a file analysistest cannot
// match to a // want row.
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
)

// modulePath is the import path of the module the analyzers' testdata lay their packages under.
const modulePath = "github.com/sjawhar/envoy"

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

// Reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each other diagnostic as "<pass>: <file>:<line>: <message>",
// the pass named by its package's ID and the file by its path in the module, each less the
// module's path, sorted. A diagnostic no // want row matches is one analysistest calls
// unexpected; each such complaint is taken as that diagnostic, and any other complaint fails the
// test. A root that reports in a file a package of the same run reads too (api's own test variant
// and the plain api pass) is held here rather than by // want rows the other pass would miss.
func Reported(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints Recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", filepath.FromSlash(modulePath))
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
			if unexpected[complaint] == 0 {
				continue
			}
			unexpected[complaint]--
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, modulePath+"/", "")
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

// ReportedElsewhere runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each diagnostic a pass reports in a file of another package
// as "<pass>: <file>:<line>: <message>", the pass named by its package's ID and the file by its
// path in the module, each less the module's path, sorted. analysistest matches a diagnostic to
// the // want rows of the reporting pass's own files alone, so it takes each of those for
// unexpected; anything else it says fails the test.
func ReportedElsewhere(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints Recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", filepath.FromSlash(modulePath))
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
			pass := strings.ReplaceAll(result.Action.Package.ID, modulePath+"/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
			elsewhere = append(elsewhere, fmt.Sprintf(":%d:%d: unexpected diagnostic: %s", at.Line, at.Column, diagnostic.Message))
		}
	}
	for _, complaint := range complaints.Complaints {
		if !slices.ContainsFunc(elsewhere, func(suffix string) bool { return strings.HasSuffix(complaint, suffix) }) {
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
