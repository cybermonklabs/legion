//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"delivery": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/settings/delivery": "/api/v2/settings/delivery",
		}
	},
})
