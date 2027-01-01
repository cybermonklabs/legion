//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"issues": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v1/issues/{key}/map": "/api/v1/issues/" + c.issue + "/map",
		}
	},
})
