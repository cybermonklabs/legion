//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"platform": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/me/push": "/api/v2/me/push",
		}
	},
})
