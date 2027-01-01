//go:build testhooks

package issues_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/answers": {also: []string{"/api/v2/answers", "/api/v2/answers?ask=$ask", "/api/v2/answers?artifact=$notes"},
		why: "the drive reads the answers on an issue, and each other form of the call lists its answers through a read of its own"},
})
