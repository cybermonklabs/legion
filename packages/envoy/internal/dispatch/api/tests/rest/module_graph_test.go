//go:build testhooks

package rest_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = shotReadPathsByModule.Add("shotReadPathsByModule", map[string]func(c shotCorpus) map[string]string{
	"graph": func(c shotCorpus) map[string]string {
		return map[string]string{
			"/api/v1/reference-reads": shotReferenceReads(c),
			"/api/v2/nodes":           "/api/v2/nodes?person=" + shotPerson + "&limit=50&offset=0",
		}
	},
})

func shotReferenceReads(c shotCorpus) string {
	return apitest.ReferenceReadsOf("v1",
		"/api/v1/asks/"+c.ask,
		"/api/v1/issues/"+c.issue+"/summary",
		"/api/v1/references?to=dispatch://"+c.issue,
		"/api/v1/references/questions?id="+c.spec+"&kind=artifact",
		"/api/v1/projects/"+c.project+"/artifacts/"+c.runbookSlug+"/summary",
	)
}
