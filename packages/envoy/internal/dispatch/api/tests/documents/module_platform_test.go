//go:build testhooks

package documents_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadExclusions, "scopedReadExclusions", map[string]string{
	"GET /api/v2/events": "the /api/v2 sibling of GET /api/v1/events/log, which no page reads",
})
