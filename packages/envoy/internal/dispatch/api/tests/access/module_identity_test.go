//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/credential-grants":          "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/credential-requests":        "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/machine-logins":             "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/me/agent-tokens":            "the caller's own tokens alone, which name a project by its key",
	"GET /api/v2/me/signins":                 "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/settings/credential-broker": "the server's own setup, the same for every caller: no project's row",
})
