//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/credential-grants":          "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/credential-requests":        "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin holds that name to the caller's",
	"GET /api/v2/machine-logins":             "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/me/agent-tokens":            "the caller's own tokens alone, which name a project by its key",
	"GET /api/v2/me/credential-requests":     "the secrets broker's own list for the name that Dispatch asks with, relayed as it comes; TestMyCredentialRequestsAreAskedForInTheCallersCanonicalLogin holds that name to the caller's",
	"GET /api/v2/me/grants":                  "the secrets broker's own lists for the name that Dispatch asks with: the caller's own grants, no project's row",
	"GET /api/v2/me/signins":                 "the caller's own sign-ins and devices, no project's row",
	"GET /api/v2/settings/credential-broker": "the server's own setup, the same for every caller: no project's row",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/credential-grants/{id}",
	"DELETE /api/v2/machine-logins/{id}",
	"DELETE /api/v2/me/agent-tokens/{id}",
	"DELETE /api/v2/me/grants/{id}",
	"DELETE /api/v2/me/signins/{id}",
	"DELETE /api/v2/tokens/{id}",
	"GET /api/v2/credential-grants",
	"GET /api/v2/credential-requests",
	"GET /api/v2/machine-logins",
	"GET /api/v2/me",
	"GET /api/v2/me/agent-tokens",
	"GET /api/v2/me/credential-requests",
	"GET /api/v2/me/credential-requests: counted",
	"GET /api/v2/me/grants",
	"GET /api/v2/me/signins",
	"GET /api/v2/me: a person's token",
	"GET /api/v2/users",
	"PATCH /api/v2/me/agent-tokens/{id}",
	"PATCH /api/v2/me/credential-requests/{id}",
	"PATCH /api/v2/me/credential-requests/{id}: approved already by its approver",
	"PATCH /api/v2/me/credential-requests/{id}: denied",
	"PATCH /api/v2/me/credential-requests/{id}: dismissed",
	"POST /api/v2/machine-login-lookups",
	"POST /api/v2/me/agent-tokens",
	"POST /api/v2/session-moves",
	"POST /api/v2/session-moves/assign",
	"POST /api/v2/session-moves/consume",
	"PUT /api/v2/credential-requests/{id}/state",
	"PUT /api/v2/credential-requests/{id}/state: approved already by its approver",
	"PUT /api/v2/credential-requests/{id}/state: denied",
	"PUT /api/v2/credential-requests/{id}/state: dismissed",
})
