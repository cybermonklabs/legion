//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func sightRequest(route api.ApiRouteForTest, path, login string) *http.Request {
	request := httptest.NewRequest(route.Method, path, strings.NewReader(testserver.RouteProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}
