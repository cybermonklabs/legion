//go:build testhooks

package legion_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(delegationComputationRows, "delegationComputationRows", map[string]bool{
	"POST /api/v2/projects/{key}/related-searches": true,
})
