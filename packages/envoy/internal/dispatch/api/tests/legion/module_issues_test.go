//go:build testhooks

package legion_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(delegationComputationRows, "delegationComputationRows", map[string]bool{
	"POST /api/v1/projects/{key}/delivery-rank": true,
	"POST /api/v2/projects/{key}/delivery-rank": true,
	"POST /api/v1/delivery-rank":                true,
	"POST /api/v2/delivery-rank":                true,
})
