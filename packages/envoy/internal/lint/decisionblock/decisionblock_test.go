package decisionblock

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

var census = Census{
	Exempt: []Exemption{
		{"POST /api/v1/asks", "asks are left alone"},
		{"POST /api/v2/handoffs", "a handoff's body is JSON"},
		{"POST /api/v1/retired", "a retired route"},
	},
	Sees: []string{"POST /api/v1/comments", "POST /api/v2/messages", "POST /api/v2/broadcasts"},
}

var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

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
