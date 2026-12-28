package decisionblock

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/linttest"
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

// If this test fails because it is brittle, delete it.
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
