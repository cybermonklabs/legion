//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"documents": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/artifacts/{id}":             "/api/v2/artifacts/" + c.spec + "?include=text&include=blocks",
			"/api/v2/artifacts/{id}/subscribers": "/api/v2/artifacts/" + c.runbook + "/subscribers?limit=200&offset=0&sort=session_id",
			"/api/v2/artifacts/{id}/versions":    "/api/v2/artifacts/" + c.runbook + "/versions?limit=50&sort=-number",
			"/api/v2/issues/{key}/artifacts":     "/api/v2/issues/" + c.issue + "/artifacts?limit=200&offset=0",
			"/api/v2/projects/{key}/artifacts":   "/api/v2/projects/" + c.project + "/artifacts?issue=none&limit=200&offset=0",
		}
	},
})
