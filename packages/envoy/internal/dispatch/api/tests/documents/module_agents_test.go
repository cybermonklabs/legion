//go:build testhooks

package documents_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadExclusions, "scopedReadExclusions", map[string]string{
	"GET /api/v2/agents/{session_id}/answers": "the /api/v2 sibling of GET /api/v1/agents/{session_id}/answers, which no page reads",
})
