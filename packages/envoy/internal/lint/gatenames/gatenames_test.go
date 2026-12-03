package gatenames_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/gatenames"
)

// The packages each tree of testdata holds.
const (
	apiPackage  = "github.com/sjawhar/envoy/internal/dispatch/api"
	rootPackage = "github.com/sjawhar/envoy/cmd/dispatch"
)

// recorder takes analysistest's complaints in place of a *testing.T.
type recorder struct {
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// matchedElsewhere is each complaint analysistest makes of a diagnostic judged in another pass
// than the one whose files hold its line: one cmd/dispatch's pass reports at a line of api's file
// is "unexpected" there, and a row of api's file is unmatched in each pass of api that does not
// judge it.
var matchedElsewhere = regexp.MustCompile(`: unexpected diagnostic: |: no diagnostic was reported matching `)

// row is one diagnostic a // want comment of a testdata file asks for.
type row struct {
	file    string
	line    int
	pattern *regexp.Regexp
}

// runRows runs the analyzer over the packages of the tree at dir and holds that the diagnostics of
// all its passes together are the tree's // want rows: each row matched by exactly one diagnostic
// of one pass, and each diagnostic by a row. analysistest matches a pass's diagnostics only to
// the rows of that pass's own files, and reads no row of a file the build leaves out, so a
// citation of api's non-test file, which cmd/dispatch's pass judges, and an absence that only
// api's test pass judges, are matched here instead; analysistest's own complaints are held to
// those two shapes, and its checks of the facts' rows stand.
func runRows(t *testing.T, dir string, patterns ...string) {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, gatenames.Analyzer, patterns...)
	for _, complaint := range complaints.errors {
		if !matchedElsewhere.MatchString(complaint) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	type diagnostic struct {
		file    string
		line    int
		message string
		matched bool
	}
	var got []*diagnostic
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		for _, reported := range result.Diagnostics {
			position := result.Pass.Fset.Position(reported.Pos)
			got = append(got, &diagnostic{file: filepath.Clean(position.Filename), line: position.Line, message: reported.Message})
		}
	}
	for _, want := range rows(t, dir) {
		found := false
		for _, diagnostic := range got {
			if !diagnostic.matched && diagnostic.file == want.file && diagnostic.line == want.line && want.pattern.MatchString(diagnostic.message) {
				diagnostic.matched, found = true, true
				break
			}
		}
		if !found {
			t.Errorf("%s:%d: no pass reported a diagnostic matching %#q", want.file, want.line, want.pattern)
		}
	}
	for _, diagnostic := range got {
		if !diagnostic.matched {
			t.Errorf("%s:%d: a diagnostic no row asks for, or a second of one row: %s", diagnostic.file, diagnostic.line, diagnostic.message)
		}
	}
}

// rows is each diagnostic row of the .go files of the tree at dir: each quoted pattern after a
// "// want" of a line, but one named as a fact's (package:"...").
func rows(t *testing.T, dir string) []row {
	t.Helper()
	var wants []row
	err := filepath.WalkDir(filepath.Join(dir, "src"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for index, line := range strings.Split(string(text), "\n") {
			_, rest, ok := strings.Cut(line, "// want ")
			for ok {
				rest = strings.TrimSpace(rest)
				if rest == "" {
					break
				}
				name, after, named := strings.Cut(rest, ":")
				if named && !strings.ContainsAny(name, "\"` ") {
					rest = after
				} else {
					name = ""
				}
				quoted, err := strconv.QuotedPrefix(rest)
				if err != nil {
					return fmt.Errorf("%s:%d: a // want row the test cannot read: %v", path, index+1, err)
				}
				rest = rest[len(quoted):]
				if name != "" {
					continue
				}
				pattern, _ := strconv.Unquote(quoted)
				wants = append(wants, row{file: filepath.Clean(path), line: index + 1, pattern: regexp.MustCompile(pattern)})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return wants
}

// The Go part of the deleted TestEveryGateNameACommentNamesExists: a citation in a comment line of
// api that names a check no package of its judging pass's build declares is reported at its line.
// Of api's non-test files, judged in cmd/dispatch's pass: the plant refusePlantedMissingGate, a
// check only a test file of api declares, and a citation in a file the build leaves out. Of its
// test files, judged in api's test pass: a check declared nowhere, a check of cmd/dispatch, which
// api's test build does not reach, and a citation in a test file the build leaves out. A check of
// api's own, each kind of declaration of a package api imports (a function, a method, a field, a
// variable, a constant), one of a package it reaches through another, cmd/dispatch's own check in
// a non-test file, a test file's check in a test file, a declared name that runs on past the cited
// one, a word that is no such name, a comment after code and a block comment are not.
func TestACitationOfACheckDeclaredNowhereIsReported(t *testing.T) {
	t.Parallel()
	runRows(t, analysistest.TestData(), apiPackage, rootPackage)
}

// A package api whose comments cite no check, and whose test build declares none, is reported at
// its first file's package clause, each once; a cmd/dispatch that imports no package api is
// reported at its own.
func TestARuleThatReadsNothingIsReported(t *testing.T) {
	t.Parallel()
	runRows(t, filepath.Join(analysistest.TestData(), "empty"), apiPackage, rootPackage)
	runRows(t, filepath.Join(analysistest.TestData(), "noapi"), rootPackage)
}

// A name gatenames.TSGateNames admits, which a .ts or .tsx file declares, is not reported.
func TestANameATSFileDeclaresIsAdmitted(t *testing.T) {
	// Not parallel: it adds an entry to gatenames.TSGateNames, which every other test's run reads,
	// and Go runs the package's parallel tests only after its serial ones end.
	gatenames.TSGateNames["refuseFromTS"] = "web/src/gate.ts"
	t.Cleanup(func() { delete(gatenames.TSGateNames, "refuseFromTS") })
	runRows(t, filepath.Join(analysistest.TestData(), "ts"), apiPackage, rootPackage)
}
