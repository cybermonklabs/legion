//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"going": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/going-conversations": "/api/v2/going-conversations?limit=200&offset=0&state=waiting",
		}
	},
})
