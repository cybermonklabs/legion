package decisionblock

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

// census is the rows' census: the testdata's ask route exempt, its handoff's /api/v2 route exempt
// though it checks its body, a route the testdata does not serve exempt, and the comment, message
// and broadcast writes seen.
var census = Census{
	Exempt: []Exemption{
		{"POST /api/v1/asks", "asks are left alone"},
		{"POST /api/v2/handoffs", "a handoff's body is JSON"},
		{"POST /api/v1/retired", "a retired route"},
	},
	Sees: []string{"POST /api/v1/comments", "POST /api/v2/messages", "POST /api/v2/broadcasts"},
}

// roots are the testdata's roots that hold api: a main package, a test package whose test imports
// api, and api's own test variant, whose test file declares a route.
var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

// rootNames are the roots as reported names their passes.
var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

// unchecked is the report of a route that takes a body string and reaches no check, at the line
// of its declaration in routes_table.go, as root reports it.
func unchecked(root string, line int, route string) string {
	return fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:%d: decisionblock: %s takes a body string a person reads and never reaches api.blockBoundError(itemblocks.Check(...)), so it stores a decision block unrefused", root, line, route)
}

// The rule of the deleted TestEveryRouteThatTakesABodyRefusesADecisionBlock, in each root that
// holds api: a keyed route whose request carries a body string and reaches no check is reported
// at its declaration: the plant of the deleted rule, an edit whose check is gone, at both its
// mounts; an arm of a kind union that a package-level variable holds, whose body is named under
// tag options, at its /api/v2 mount, the one the server keys; a test hook's POST at both its
// mounts; and a route that words a refusal of its own beside a check it does not hand the helper.
// An exemption whose route reaches the check is reported at its declaration, and one whose route
// the server does not serve at api's clause. What the rule leaves is not: a check in the handler,
// in a helper, in a function literal handed to a call, and in a function a field holds; a request
// whose body is read through a pointer or promoted from an embedded struct and checked; the arms
// of a state union that carry no body; a member named body in Go and something else in JSON; a
// body that is no string; an exempt route; a GET; a row of the INFRA-979 tree; and a route api's
// own test file declares. The census's three seen routes hold.
//
// The rows of the deleted TestTheGuardReadsABodyStringOffARequestType are the request types
// here: no body at all (the ask's state), the comment write, the comment edit (a pointer), the
// broadcast (promoted from an embedded struct), a body under tag options (the note), a body in Go
// and reason in JSON, a body that is no string.
func TestEachKeyedRouteThatTakesABodyAndReachesNoCheckIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want,
			fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:3: decisionblock: decisionblock.Exempt names POST /api/v1/retired, which the server does not serve as a keyed route", root),
			unchecked(root, 58, "PATCH /api/v1/comments/{id}"),
			unchecked(root, 58, "PATCH /api/v2/comments/{id}"),
			unchecked(root, 73, "PUT /api/v2/marks/{id}"),
			fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:85: decisionblock: POST /api/v2/handoffs reaches api.blockBoundError(itemblocks.Check(...)), so its exemption in decisionblock.Exempt (a handoff's body is JSON) is false", root),
			unchecked(root, 95, "POST /api/v1/_test/seed"),
			unchecked(root, 95, "POST /api/v2/_test/seed"),
			unchecked(root, 99, "POST /api/v1/wordings"),
		)
	}
	slices.Sort(want)
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(census), roots...), want...)
}

// The rows of the deleted control TestTheDecisionBlockGuardSeesWhatItGuards: a seen route the
// table does not serve, at api's clause; one whose request carries no body string, and one that
// reaches no check (the plant, the edit whose check is gone), at their declarations. With no
// exemption the ask route, which takes a body and checks nothing, is reported as well.
func TestASeenRouteTheRuleDoesNotSeeIsReported(t *testing.T) {
	t.Parallel()
	blind := Census{Sees: []string{"POST /api/v1/gone", "POST /api/v1/reasons", "PATCH /api/v2/comments/{id}"}}
	root := "cmd/server"
	want := []string{
		root + ": internal/dispatch/api/routes_table.go:3: decisionblock: the rule reads no keyed route POST /api/v1/gone (decisionblock.Sees) off api's route table",
		unchecked(root, 58, "PATCH /api/v1/comments/{id}"),
		unchecked(root, 58, "PATCH /api/v2/comments/{id}"),
		root + ": internal/dispatch/api/routes_table.go:58: decisionblock: the rule does not reach api.blockBoundError(itemblocks.Check(...)) from PATCH /api/v2/comments/{id} (decisionblock.Sees), which calls it",
		unchecked(root, 73, "PUT /api/v2/marks/{id}"),
		root + ": internal/dispatch/api/routes_table.go:79: decisionblock: the rule reads no body string on POST /api/v1/reasons (decisionblock.Sees), the route that stores one",
		unchecked(root, 83, "POST /api/v1/asks"),
		unchecked(root, 95, "POST /api/v1/_test/seed"),
		unchecked(root, 95, "POST /api/v2/_test/seed"),
		unchecked(root, 99, "POST /api/v1/wordings"),
	}
	slices.Sort(want)
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(blind), "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A check the rule reads a body route by that is gone, itemblocks.Check, is reported at its
// package's clause, and the rule judges no route without it; a route table the reader cannot read
// whole is reported at the root's own package clause (its // want row), where the function the
// reader misses has no place of its own.
func TestAGoneCheckIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "nocheck"), Analyzer, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/itemblocks/itemblocks.go:3: decisionblock: itemblocks.Check, the check the rule reads a body route by, is gone")
}

// A table that holds no keyed route gives the rule nothing to judge, so it would pass by seeing
// nothing: that is reported at api's clause, and the rule judges no census against it.
func TestATableWithNoKeyedRouteIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "nokeyed"), Analyzer, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:3: decisionblock: the rule reads no keyed route off api's route table")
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
