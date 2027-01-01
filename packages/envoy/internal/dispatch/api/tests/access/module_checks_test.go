//go:build testhooks

package access_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/ci-reconcile-passes": "what each pass over GitHub's CI counted, over all repositories: numbers and no project's row",
	"GET /api/v2/ci-verification":     "it repeats the commit that the call names; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as a missing one, with a naming token as its control",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/ci-reconcile-passes",
})
