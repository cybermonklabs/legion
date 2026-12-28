package decisionblock

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/linttest"
)

var census = Census{
	Sees: []string{"POST /api/v1/comments", "POST /api/v2/messages", "POST /api/v2/broadcasts"},
}

var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

func unchecked(root string, line int, route string) string {
	return fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:%d: decisionblock: %s takes a body string a person reads and never reaches api.blockBoundError(itemblocks.Check(...)), so it stores an ask block unrefused", root, line, route)
}

func declared(root string) []string {
	return []string{
		fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:87: decisionblock: POST /api/v1/handoffs reaches api.blockBoundError(itemblocks.Check(...)), so its declaration's DecisionBlockExempt (a handoff's body is JSON) is false", root),
		fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:87: decisionblock: POST /api/v2/handoffs reaches api.blockBoundError(itemblocks.Check(...)), so its declaration's DecisionBlockExempt (a handoff's body is JSON) is false", root),
		fmt.Sprintf("%s: internal/dispatch/api/routes_table.go:91: decisionblock: GET /api/v1/comments states DecisionBlockExempt (a read), but the server keys no route its declaration serves", root),
	}
}

// If this test fails because it is brittle, delete it.
func TestEachKeyedRouteThatTakesABodyAndReachesNoCheckIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want,
			unchecked(root, 60, "PATCH /api/v1/comments/{id}"),
			unchecked(root, 60, "PATCH /api/v2/comments/{id}"),
			unchecked(root, 75, "PUT /api/v2/marks/{id}"),
			unchecked(root, 97, "POST /api/v1/_test/seed"),
			unchecked(root, 97, "POST /api/v2/_test/seed"),
			unchecked(root, 101, "POST /api/v1/wordings"),
			unchecked(root, 103, "DELETE /api/v2/notes/{id}"),
		)
		want = append(want, declared(root)...)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, roots...), want...)
}
