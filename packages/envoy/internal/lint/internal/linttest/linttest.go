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

type Recorder struct {
	Complaints []string
}

func (r *Recorder) Errorf(format string, args ...any) {
	r.Complaints = append(r.Complaints, fmt.Sprintf(format, args...))
}

var (
	expectation = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\]|\\\\.)*\"")
	missing     = regexp.MustCompile(`^(\S+):(\d+): no diagnostic was reported matching `)
)

func RunTestPass(t *testing.T, dir string, a *analysis.Analyzer, path string) {
	t.Helper()
	runTestPass(t, dir, a, path)
}

type testPassTesting interface {
	Errorf(string, ...any)
	Fatal(...any)
}

func runTestPass(t testPassTesting, dir string, a *analysis.Analyzer, path string) {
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
			_, after, found := strings.Cut(line, "// want")
			if !found {
				continue
			}
			for range expectation.FindAllString(after, -1) {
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
		t.Errorf("the expectations no pass matched are %q, want each expectation of a non-test file once, which the plain pass alone leaves: %q", got, want)
	}
}

type Filter func(pass *analysis.Pass, diagnostic analysis.Diagnostic, unmatched bool) bool

func Unmatched(_ *analysis.Pass, _ analysis.Diagnostic, unmatched bool) bool {
	return unmatched
}

func Elsewhere(pass *analysis.Pass, diagnostic analysis.Diagnostic, _ bool) bool {
	name := pass.Fset.Position(diagnostic.Pos).Filename
	return !slices.ContainsFunc(pass.Files, func(file *ast.File) bool { return pass.Fset.File(file.Pos()).Name() == name })
}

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
