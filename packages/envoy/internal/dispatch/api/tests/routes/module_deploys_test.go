//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/deploys": {postCall: noObject},
})
