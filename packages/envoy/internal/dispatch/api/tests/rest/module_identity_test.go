//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"identity": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/credential-grants":          "/api/v2/credential-grants?limit=200&offset=0",
			"/api/v2/credential-requests":        "/api/v2/credential-requests?limit=200&offset=0",
			"/api/v2/me":                         "/api/v2/me",
			"/api/v2/me/agent-tokens":            "/api/v2/me/agent-tokens?limit=200&offset=0",
			"/api/v2/me/signins":                 "/api/v2/me/signins",
			"/api/v2/settings/credential-broker": "/api/v2/settings/credential-broker",
		}
	},
})
