//go:build testhooks

package rest_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"graph": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v2/nodes":           "/api/v2/nodes?person=" + shotPerson + "&limit=50&offset=0",
			"/api/v2/reference-reads": shotReferenceReads(c),
		}
	},
})

func shotReferenceReads(c shotCorpus) string {
	return apitest.ReferenceReadsOf("v2",
		"/api/v1/asks/"+c.ask,
		"/api/v1/issues/"+c.issue+"/summary",
		"/api/v1/references?to=dispatch://"+c.issue,
		"/api/v1/references/questions?id="+c.spec+"&kind=artifact",
		"/api/v2/projects/"+c.project+"/artifacts?include_deleted=true&issue=none&slug="+c.runbookSlug,
	)
}
