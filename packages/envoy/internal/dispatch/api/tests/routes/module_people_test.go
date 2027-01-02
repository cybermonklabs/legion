//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"PATCH /api/v2/people/{email}": {
		{Name: "a kind that is none", Change: refusalBody("registration", "guest"), Code: apicode.InvalidInput},
	},
})
