//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const unreadableRowRestrictedProject = "RMEM"

func unreadableStateBearer(token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
	}
}

func unreadableStateAtABrowser(login string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
	}
}
