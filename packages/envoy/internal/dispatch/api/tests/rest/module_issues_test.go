//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"issues": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/internal/issues/{key}/map":                            "/api/internal/issues/" + c.issue + "/map",
			"/api/v2/issues":                                            "/api/v2/issues?pinned=true&sort=created&limit=250",
			"/api/v2/issues/{key}":                                      "/api/v2/issues/" + c.issue + "?include=check_in&exclude=artifacts",
			"/api/v2/issues/{key}/subscribers":                          "/api/v2/issues/" + c.issue + "/subscribers?limit=200&offset=0&sort=session_id",
			"/api/v2/issues/{key}?include=milestones&exclude=artifacts": "/api/v2/issues/" + c.issue + "?include=milestones&exclude=artifacts",
			"/api/v2/issues/{key}?include=timeline&exclude=artifacts":   "/api/v2/issues/" + c.issue + "?include=timeline&exclude=artifacts",
		}
	},
})
