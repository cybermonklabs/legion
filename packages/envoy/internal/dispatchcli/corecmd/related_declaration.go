package corecmd

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func relatedToolDeclaration() tools.Declaration {
	return tools.Declaration{
		Tool: "dispatch_related", Right: tools.RightNone,
		Commands: []tools.Command{{Path: []string{"related"}, Examples: []string{"dispatch related --project DSP --title 'Cache miss'"}}},
		Steps: []tools.Step{{Name: "search-related", Role: tools.Main,
			Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/projects/{key}/related-searches", Document: tools.Public, QueryKeys: []string{"include"}, BodyMembers: []string{"title", "text", "exclude_issues", "keywords_only"}},
			Final: []tools.Route{
				{Method: http.MethodPost, Path: "/api/v2/issues", Document: tools.Public, QueryKeys: []string{"dry_run"}},
				{Method: http.MethodPost, Path: "/api/v2/asks", Document: tools.Public, QueryKeys: []string{"dry_run"}},
			},
		}},
	}
}
