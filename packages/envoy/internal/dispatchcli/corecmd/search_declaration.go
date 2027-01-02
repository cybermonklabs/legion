package corecmd

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func searchToolDeclaration() tools.Declaration {
	queryKeys := []string{"q", "project", "limit", "offset", "kind"}
	historicalKeys := []string{"q", "project", "limit", "offset", "kind", "as_of"}
	final := []tools.Route{{Method: http.MethodGet, Path: "/api/v2/search", Document: tools.Public, QueryKeys: historicalKeys}}
	return tools.Declaration{
		Tool: "dispatch_search", Right: tools.RightNone,
		Commands: []tools.Command{{Path: []string{"search"}, Operands: []tools.Operand{{Name: "WORDS", Binding: "query"}}, Examples: []string{"dispatch search cache miss --project DSP"}}},
		Steps: []tools.Step{
			{Name: "search-result", Role: tools.Main, Route: tools.Route{Method: http.MethodGet, Path: "/api/v2/search-results", Document: tools.Public, QueryKeys: queryKeys}, Final: final, Condition: "When --as-of is absent."},
			{Name: "search-result-at-cut", Role: tools.Main, Route: tools.Route{Method: http.MethodGet, Path: "/api/v1/search/results", Document: tools.Unlisted, QueryKeys: historicalKeys}, Final: final, Condition: "When --as-of is given."},
		},
	}
}
