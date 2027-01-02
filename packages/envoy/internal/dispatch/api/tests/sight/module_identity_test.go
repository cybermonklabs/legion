//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/credential-grants":          "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/credential-requests":        "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/machine-logins":             "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/me/agent-tokens":            "the caller's own tokens alone, which name a project by its key",
	"GET /api/v2/me/signins":                 "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/settings/credential-broker": "the server's own setup, the same for every caller: no project's row",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"DELETE /api/v2/credential-grants/{id}":      false,
	"DELETE /api/v2/machine-logins/{id}":         false,
	"DELETE /api/v2/me/agent-tokens/{id}":        false,
	"DELETE /api/v2/me/signins/{id}":             false,
	"DELETE /api/v2/tokens/{id}":                 false,
	"GET /api/v2/credential-grants":              false,
	"GET /api/v2/credential-requests":            false,
	"GET /api/v2/machine-logins":                 false,
	"GET /api/v2/me":                             false,
	"GET /api/v2/me/agent-tokens":                false,
	"GET /api/v2/me/signins":                     false,
	"GET /api/v2/me: a person's token":           false,
	"GET /api/v2/users":                          false,
	"PATCH /api/v2/me/agent-tokens/{id}":         false,
	"POST /api/internal/access/logins":           true,
	"POST /api/v2/machine-login-lookups":         false,
	"POST /api/v2/me/agent-tokens":               false,
	"POST /api/v2/session-moves":                 false,
	"POST /api/v2/session-moves/assign":          false,
	"POST /api/v2/session-moves/consume":         false,
	"PUT /api/v2/credential-requests/{id}/state": false,
	"PUT /api/v2/credential-requests/{id}/state: approved already by its approver": false,
	"PUT /api/v2/credential-requests/{id}/state: denied":                           false,
	"PUT /api/v2/credential-requests/{id}/state: dismissed":                        false,
})
