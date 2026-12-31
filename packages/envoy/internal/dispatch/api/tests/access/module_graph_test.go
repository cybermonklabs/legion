//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightKnownLeaks, "sightKnownLeaks", map[string][]string{
	"GET /api/v2/reference-reads": {"items[].body.blocked_by[]", "items[].body.needs[]"},
})
