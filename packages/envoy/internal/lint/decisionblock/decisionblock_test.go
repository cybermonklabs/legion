package decisionblock

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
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
	return fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:%d: decisionblock: %s takes a body string a person reads and never reaches api.blockBoundError(itemblocks.Check(...)), so it stores an ask block unrefused", root, line, route)
}

// In each root that
// holds api: a keyed route whose request carries a body string and reaches no check is reported
// at its declaration: the plant, an edit whose check is gone, at both its
// mounts; an arm of a kind union that a package-level variable holds, whose body is named under
// tag options, at its /api/v2 mount, the one the server keys; a DELETE at its /api/v2 mount, the
// one the server keys; a test hook's POST at both its mounts; and a route that words a refusal of
// its own beside a check it does not hand the helper. An exemption whose route reaches the check
// is reported at its declaration, and one whose route the server does not serve at api's clause.
// What the rule leaves is not: a check in the handler, in a helper, in a function literal handed
// to a call, in a function a field holds, in the method an interface's call reaches, and under a
// condition; a request whose body is read through a pointer or promoted from an embedded struct
// and checked; a request whose body is a member of an embedded struct a json tag names; the arms
// of a state union that carry no body; a keyed route with no request type; a member named body in
// Go and something else in JSON; a body that is no string; an exempt route; a GET; a row of the
// INFRA-979 tree; and a route api's own test file declares. The census's three seen routes hold.
//
// The request types here: none at all (the pin), no body (the ask's state), the comment write, the
// comment edit (a pointer), the broadcast (promoted from an embedded struct), a body under tag
// options (the note), a body in Go and reason in JSON, a body that is no string, a body under a
// named embedded struct.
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
			unchecked(root, 101, "DELETE /api/v2/notes/{id}"),
		)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, roots...), want...)
}

// A seen route the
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
		unchecked(root, 101, "DELETE /api/v2/notes/{id}"),
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(blind), linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A check the rule reads a body route by that is gone, itemblocks.Check, is reported at its
// package's clause, and the rule judges no route without it; a route table the reader cannot read
// whole is reported at the root's own package clause (its // want row), where the function the
// reader misses has no place of its own.
func TestAGoneCheckIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nocheck"), Analyzer, linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/itemblocks/itemblocks.go:3: decisionblock: itemblocks.Check, the check the rule reads a body route by, is gone")
}

// A table that holds no keyed route gives the rule nothing to judge, so it would pass by seeing
// nothing: that is reported at api's clause, and the rule judges no census against it.
func TestATableWithNoKeyedRouteIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nokeyed"), Analyzer, linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:3: decisionblock: the rule reads no keyed route off api's route table")
}

// A helper that words the check's answer that is gone, api.blockBoundError, is reported at api's
// clause, and the rule judges no route without it.
func TestAGoneRefusalIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "norefusal"), Analyzer, linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:3: decisionblock: api.blockBoundError, the check the rule reads a body route by, is gone")
}

// A route declaration whose method, pattern, handler, test-hook mark, shape, versions, INFRA-979
// mark or body the route reader cannot read is reported at that field, one row each.
func TestAFieldTheReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	at := func(line int, field, why string) string {
		return fmt.Sprintf("cmd/server: internal/dispatch/api/routes_table.go:%d: decisionblock: the route reader cannot read the %s of a route of package api (%s", line, field, why)
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "unread"), newAnalyzer(Census{}), linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		at(67, "Method", "a Method that is no Method constant of net/http"),
		at(69, "Pattern", "a Pattern that is neither a string literal nor a string constant"),
		at(71, "Handler", "a Handler that is no method of package api"),
		at(73, "TestHook", "a TestHook that is no constant"),
		at(75, "Shape", "a Shape that is no routeShape literal"),
		at(78, "Versions", "Versions that are no constant"),
		at(82, "OfINFRA979", "an OfINFRA979 that is no constant"),
		at(86, "Body", "a Body that is no requestBody literal"),
	)
}
