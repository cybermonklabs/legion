//go:build testhooks

package rest_test

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"projects": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/projects":              "/api/v2/projects?include=default_assignee&limit=200&offset=0",
			"/api/v2/projects/{key}/access": "/api/v2/projects/" + c.project + "/access",
		}
	},
})
