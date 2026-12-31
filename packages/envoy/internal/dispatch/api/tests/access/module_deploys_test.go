//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/deploys": "deploys of a repository's commits, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
})
