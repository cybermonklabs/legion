package search

import (
	wiresearch "github.com/sjawhar/envoy/dispatchwire/search"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	excludeIssueInvalidRefusal = apicode.Refusal{Condition: apicode.ExcludeIssueInvalid, Code: apicode.ExcludeIssueInput}
)

type relatedSearchV2Query = wiresearch.RelatedQuery

func (s *Server) postRelatedSearchV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireProjectV2(w, r, r.PathValue("key")) {
		return
	}
	request := core.V2Body[RelatedRequest](r)
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		core.CapExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, slices.Contains(core.V2Query[relatedSearchV2Query](r).Include, "other_projects"))
}
