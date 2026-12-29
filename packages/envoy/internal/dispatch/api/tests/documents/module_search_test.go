//go:build testhooks

package documents_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/search-results": {"", "one kind"},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"search": func() []scopedRead {
		comment := []string{"comment"}
		every := scopedEveryKind
		return []scopedRead{
			{route: "/api/v2/search-results", kinds: every(),
				target: scopedFixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50"), texts: []scopedTextAt{{path: "items[]"}}, expect: scopedSearched()},
			{route: "/api/v2/search-results", form: "one kind", kinds: comment,
				target: scopedFixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50&kind=comment"), texts: []scopedTextAt{{path: "items[]"}},
				expect: scopedSearchedComments()},
		}
	},
})
