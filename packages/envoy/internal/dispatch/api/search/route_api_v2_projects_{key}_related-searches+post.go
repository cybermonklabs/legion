package search

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/related-searches", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: fmt.Sprintf("Run the related-item check an issue create runs over a title and a text as long "+
			"as an issue's spec (checked as the title, a "+
			"newline and the text; either alone is enough), writing no issue, ask, suggestion or related_checks "+
			"record and waiting at most 5 seconds. The check weighs each word by how many of the project's items "+
			"hold it: it reads the word counts the database keeps, or counts over the items where those do not "+
			"cover the project yet, and changes neither. "+
			"A title over %d characters is 400 CAP_EXCEEDED, "+
			"and the text is held to the body's 1 MiB bound. exclude_issue leaves that issue of the project and "+
			"everything it holds out of the results and out of the word statistics; exclude_issues leaves each of up to "+
			"%d issues of the project out of the results alone (400 EXCLUDE_ISSUE_INPUT for a key the project does not "+
			"hold, or a longer list); keywords_only true skips meaning search. %s "+
			"Answers the create's advice.suggestions "+
			"shape: outcome found, none or not_made (a blank text is not_made, the reason in missing), search, "+
			"search_note, search_query and related, with up to 3 open issues before any item of another kind and "+
			"everything a done issue owns last. include=other_projects adds other_projects beside related where the "+
			"check searched by meaning (never with keywords_only true, nor where it fell back to keywords): at most 2 "+
			"answered question asks of other projects the caller may read, each with its state, a link to the ask and its project, "+
			"ranked by meaning alone and offered with no claim that they answer the question. 404 PROJECT_NOT_FOUND for "+
			"a project that does not exist, and for a private project the caller may not read, with one body for both. It answers for the forms of /api/v1/projects/{key}/related, so the Link of "+
			"that route's GET names this POST: the GET's query fields go in this route's JSON body.",
			contracts.IssueTitleMax, relatedExcludeLimit, SearchOwnWindowBudgetDescription(core.RelatedVectorArmsLead)),
		Handler:  (&Server{Server: s}).postRelatedSearchV2,
		Resource: "related-searches", Kind: routing.KindComputation, DelegationRead: true,
		Query: relatedSearchV2Query{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: RelatedRequest{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: displaymodel.Suggestions{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.ValuePastBoundRefusal, excludeIssueInvalidRefusal},
		Going:    goingapi.Declared{LeftOut: "it runs the related-item check over the text its body holds and changes nothing"},
	}
})
