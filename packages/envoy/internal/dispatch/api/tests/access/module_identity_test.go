//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/credential-requests": "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/users":               "everyone who has signed in, no project's row",
})
