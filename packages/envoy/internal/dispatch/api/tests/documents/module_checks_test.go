//go:build testhooks

package documents_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/issues/{key}/checks": answerLive,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/issues/{key}/checks": sentAt(issueDocument, issueTarget("v2", "/checks"), nil),
})
