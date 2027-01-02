//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/priorities":                   true,
	"DELETE /api/v2/priorities/{id}":           false,
	"GET /api/v2/priorities/{id}/acts":         false,
	"GET /api/v2/priorities: the counts alone": false,
	"PATCH /api/v2/priorities/{id}":            false,
	"POST /api/v2/priorities":                  false,
})
