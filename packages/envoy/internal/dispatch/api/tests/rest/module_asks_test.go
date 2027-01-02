//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"asks": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/asks/{id}":                         "/api/v2/asks/" + c.ask + "?include=thread",
			"/api/v2/me/asks/by-session":                "/api/v2/me/asks/by-session",
			"/api/v1/projects/{key}/asks/waiting-count": "/api/v1/projects/" + c.project + "/asks/waiting-count",
		}
	},
})
