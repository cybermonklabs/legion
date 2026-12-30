//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"api": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/me/inbox":           "/api/v2/me/inbox",
			"/api/v2/me/inbox/dismissed": "/api/v2/me/inbox/dismissed",
		}
	},
})
