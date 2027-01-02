//go:build testhooks

package documents_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/issues/{key}/checks": answerLive,
	"GET /api/v2/results":             answerLive,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/issues/{key}/checks": sentAt(issueDocument, issueTarget("v2", "/checks"), nil),
	"GET /api/v2/results":             sentAt(issueDocument, resultsListTarget, nil),
})

func resultsListTarget(f *deletedFixture, _ deletedSubject) string {
	return "/api/v2/results?include=standing&issue=" + f.issue
}
