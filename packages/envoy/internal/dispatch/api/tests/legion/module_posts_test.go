//go:build testhooks

package legion_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(delegationOperationRows, "delegationOperationRows", map[string]bool{
	"POST /api/v2/issues/{key}/comments":        true,
	"POST /api/v2/artifacts/{id}/comments":      true,
	"POST /api/v2/comments/{id}/replies":        true,
	"POST /api/v2/comments/{id}/direct-replies": true,
	"POST /api/v2/issues/{key}/messages":        true,
	"POST /api/v2/messages/{id}/replies":        true,
	"PUT /api/v2/comments/{id}/state":           true,
})
