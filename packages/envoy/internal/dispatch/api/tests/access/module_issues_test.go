//go:build testhooks

package access_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(sightKnownLeaks, "sightKnownLeaks", map[string][]string{
	"GET /api/v2/issues/{key}":          {"blocked_by[]", "needs[]"},
	"GET /api/v2/projects/{key}/issues": {"items[].blocked_by[]", "items[].needs[]"},
	"GET /api/v1/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
	"GET /api/v2/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
})
