//go:build testhooks

package documents_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/search-results":                   answerListed,
	"GET /api/v2/search":                           answerListed,
	"POST /api/v2/projects/{key}/related-searches": answerListed,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/search-results":                   sentAt(bothDocuments, nil, nil),
	"GET /api/v2/search":                           sentAt(bothDocuments, nil, nil),
	"POST /api/v2/projects/{key}/related-searches": sentAt(bothDocuments, projectTarget("v2", "/related-searches"), fixed(relatedText)),
})

var _ = apitest.AddRows(deletedListings, "deletedListings", map[string]deletedListing{
	"GET /api/v2/search-results":                   {documentHit, true},
	"GET /api/v2/search":                           {documentHit, true},
	"POST /api/v2/projects/{key}/related-searches": {documentHit, true},
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"search": {
		{route: "/api/v2/search-results", kinds: scopedEveryKind(),
			target: scopedFixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50"), texts: []scopedTextAt{{path: "items[]"}}, expect: scopedSearched()},
		{route: "/api/v2/search-results", form: "one kind", kinds: []string{"comment"},
			target: scopedFixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50&kind=comment"), texts: []scopedTextAt{{path: "items[]"}},
			expect: scopedSearchedComments()},
		{route: "/api/v2/search", kinds: scopedEveryKind(),
			target: scopedFixed("/api/v2/search?q=" + scopedReadTerm + "&limit=50"), texts: []scopedTextAt{{path: "items[]"}}, expect: scopedSearched()},
		{route: "/api/v2/search", form: "one kind", kinds: []string{"comment"},
			target: scopedFixed("/api/v2/search?q=" + scopedReadTerm + "&limit=50&kind=comment"), texts: []scopedTextAt{{path: "items[]"}},
			expect: scopedSearchedComments()},
	},
})
