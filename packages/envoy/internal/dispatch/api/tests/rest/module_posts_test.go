//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"posts": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/broadcasts":                   "/api/v2/broadcasts",
			"/api/v2/broadcasts/{id}":              "/api/v2/broadcasts/" + c.broadcast,
			"/api/v2/issues/{key}/comment-threads": "/api/v2/issues/" + c.issue + "/comment-threads",
		}
	},
})
