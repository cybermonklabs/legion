//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"legion": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v1/projects/{key}/legion/daemon": "/api/v1/projects/" + c.project + "/legion/daemon",
			"/api/v2/issues/{key}/handoffs":        "/api/v2/issues/" + c.issue + "/handoffs?limit=200&offset=0",
		}
	},
})
