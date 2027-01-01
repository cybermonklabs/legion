//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

const writeMissingID = "c0ffee00-0000-4000-8000-0000000000ff"

func callArguments(targets map[string]string, policy map[string]any) map[string]any {
	arguments := map[string]any{}
	for name, value := range targets {
		arguments[name] = value
	}
	for name, value := range policy {
		arguments[name] = value
	}
	return arguments
}

func deployRecorderCaller(t *testing.T, rig testserver.WriteRig) apitest.CredentialClass {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	const token = "deploys-only"
	rig.Broker.Says(token, apitest.DeploysOnlyToken(caller.Jkt))
	return apitest.CredentialClass{Name: "deploys-only", Session: apitest.DeploysTokenSession,
		Request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.Presenting(t, method, path, token, body)
		}}
}
