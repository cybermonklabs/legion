//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/check-ins/_test/clock", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: pattern, body: map[string]any{"offset_seconds": 0}}
	}),
)
