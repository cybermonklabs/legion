//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"agents": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v1/agents/pods":   "/api/v1/agents/pods?id=planner",
			"/api/v1/agents/states": "/api/v1/agents/states?id=planner",
		}
	},
})
