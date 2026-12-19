package writingcheckroute

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// root is the testdata's root that holds api: a main package.
const root = "github.com/sjawhar/envoy/cmd/server"

// census is the rows' census: the comment, the comment-body PUT and the message seen, the ask
// write exempt from the decision-block rule, and the handoff plain.
var census = Census{
	Sees:                []string{"POST /api/v1/issues/{key}/comments", "PUT /api/v2/comments/{id}/body", "POST /api/v2/issues/{key}/messages"},
	Asks:                []string{"POST /api/v1/issues/{key}/asks"},
	Plain:               []string{"POST /api/v1/issues/{key}/handoffs/{phase}"},
	DecisionBlockExempt: []string{"POST /api/v1/issues/{key}/asks"},
}

// at is a report at the line of a declaration in routes_table.go, as the root reports it.
func at(line int, message string) string {
	return fmt.Sprintf("cmd/server: internal/dispatch/api/routes_table.go:%d: writingcheckroute: %s", line, message)
}

// unchecked is the report of a route that writes prose and reaches no check.
func unchecked(line int, route string) string {
	return at(line, fmt.Sprintf("%s writes prose (its Writing names the reader rule \"comment\") and never reaches api.server.writingCheck, so it stores prose the check never read", route))
}

// reported is what the rule reports at the rows' plants: a write whose prose policy names a
// reader rule and that checks nothing, at both its mounts; one that calls a method of the check's
// name that is not the server's check; and a test hook whose dry-run reason is false because it
// reaches the check, at both its mounts.
func reported() []string {
	falseDryRun := func(route string) string {
		return at(96, route+" reaches api.server.writingCheck, so the dry-run reason its Writing gives (a dry run stores none of its text) is false")
	}
	return []string{
		unchecked(92, "PATCH /api/v1/comments/{id}"),
		unchecked(92, "PATCH /api/v2/comments/{id}"),
		falseDryRun("POST /api/v1/drafts/dry-run"),
		falseDryRun("POST /api/v2/_test/drafts/dry-run"),
		unchecked(98, "POST /api/v1/notes"),
	}
}

// The plants are reported, each at its declaration. What the rule leaves is not: a check in the
// handler, in a helper, in a function literal handed to a call, and in the method an interface's
// call reaches, each at both mounts of a row; a dry run that gives its reason and reaches no
// check; a write that names no prose policy; and a GET and a DELETE whose policy names a reader
// rule, which are no writes. The census's routes hold.
func TestEachWriteOfProseThatReachesNoCheckIsReported(t *testing.T) {
	t.Parallel()
	want := reported()
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, root), want...)
}

// A census entry the rule does not see as it says is reported: a seen, ask or plain route the table
// does not serve, at api's clause; a seen route that names no reader rule, and one that reaches no
// check, at their declarations; an ask route that names no reader rule, and one the decision-block
// rule does not exempt; and a plain route that names a prose policy.
func TestACensusEntryTheRuleDoesNotSeeIsReported(t *testing.T) {
	t.Parallel()
	blind := Census{
		Sees:  []string{"POST /api/v1/gone", "POST /api/v1/issues/{key}/handoffs/{phase}", "PATCH /api/v2/comments/{id}"},
		Asks:  []string{"POST /api/v1/issues/{key}/asks", "POST /api/v1/issues/{key}/handoffs/{phase}"},
		Plain: []string{"POST /api/v1/issues/{key}/comments", "POST /api/v1/retired"},
	}
	want := append(reported(),
		at(3, "the rule reads no POST, PATCH or PUT route POST /api/v1/gone (writingcheckroute.Sees) off api's route table"),
		at(3, "the rule reads no POST, PATCH or PUT route POST /api/v1/retired (writingcheckroute.Plain) off api's route table"),
		at(68, "POST /api/v1/issues/{key}/comments (writingcheckroute.Plain) names a prose policy, but it carries no prose a person reads"),
		at(78, "POST /api/v1/issues/{key}/asks (writingcheckroute.Asks) is not in decisionblock.Exempt"),
		at(84, "the rule reads no reader rule on POST /api/v1/issues/{key}/handoffs/{phase} (writingcheckroute.Sees)"),
		at(84, "the rule reads no reader rule on POST /api/v1/issues/{key}/handoffs/{phase} (writingcheckroute.Asks)"),
		at(92, "the rule does not reach api.server.writingCheck from PATCH /api/v2/comments/{id} (writingcheckroute.Sees)"),
	)
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(blind), linttest.Unmatched, root), want...)
}

// The check the rule reads a prose route by that is gone, api.server.writingCheck, is reported at
// api's clause, and the rule judges no route without it.
func TestAGoneCheckIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nocheck"), newAnalyzer(Census{}), linttest.Unmatched, root),
		"cmd/server: internal/dispatch/api/api.go:3: writingcheckroute: api.server.writingCheck, the check the rule reads a prose route by, is gone")
}

// A table that holds no POST, PATCH or PUT route gives the rule nothing to judge, so it would pass
// by seeing nothing: that is reported at api's clause.
func TestATableWithNoWriteIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "nowrites"), newAnalyzer(Census{}), linttest.Unmatched, root),
		"cmd/server: internal/dispatch/api/api.go:3: writingcheckroute: the rule reads no POST, PATCH or PUT route off api's route table")
}

// A prose policy the route reader cannot read is reported at that field, and the route is not
// judged on it: its handler checks nothing, and no other report names it.
func TestAPolicyTheReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "unread"), newAnalyzer(Census{}), linttest.Unmatched, root),
		"cmd/server: internal/dispatch/api/api.go:33: writingcheckroute: the route reader cannot read the Writing of a route of package api (a Writing that is no writingRoute literal")
}
