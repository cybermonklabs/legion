//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"agents": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/agents":        "/api/v2/agents?limit=200&offset=0&sort=session_id",
			"/api/v2/agents/pods":   "/api/v2/agents/pods?id=planner",
			"/api/v2/agents/states": "/api/v2/agents/states?id=planner",
		}
	},
})
