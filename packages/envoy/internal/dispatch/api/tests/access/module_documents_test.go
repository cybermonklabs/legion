//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v1/words": "a person reads their own words alone, and none of the walk's people asked about one: " +
		"TestAnAgentReadsNoWordThatWasAskedAboutInAHiddenProject reads them with an agent's token",
	"GET /api/v2/words": "a person reads their own words alone, and none of the walk's people asked about one: " +
		"TestAnAgentReadsNoWordThatWasAskedAboutInAHiddenProject reads them with an agent's token",
})
