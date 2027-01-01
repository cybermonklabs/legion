//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"priorities": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/priorities":           "/api/v2/priorities?limit=200&offset=0&sort=rank",
			"/api/v2/priorities/{id}/acts": "/api/v2/priorities/" + c.priority + "/acts?limit=200&sort=at",
		}
	},
})
