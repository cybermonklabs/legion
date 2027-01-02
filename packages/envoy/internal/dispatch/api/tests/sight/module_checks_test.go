//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/ci-reconcile-passes": "what each pass over GitHub's CI counted, over all repositories: numbers and no project's row",
	"GET /api/v2/ci-verification":     "it repeats the commit that the call names; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as a missing one, with a naming token as its control",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/results",
	"GET /api/v2/results: with the standing of each row",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/ci-reconcile-passes",
})

var _ = apitest.AddRows(sightWriteReasons, "sightWriteReasons", map[string]string{
	"POST /api/v2/results": "the result that the call wrote, or would write",
})

var _ = apitest.AddRows(sightWriteParts, "sightWriteParts", map[string]int{
	"POST /api/v2/results": 3,
})
