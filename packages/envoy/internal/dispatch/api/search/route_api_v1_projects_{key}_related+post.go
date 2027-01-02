package search

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/related",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, OnRequestPool: true,
	Description: fmt.Sprintf("Run the related-item check an issue create runs over a title and a text as long as an issue's spec (checked as the title, a newline and the text; either alone is enough; the body's %[1]d MiB bound; a title over %[2]d characters is 400 CAP_EXCEEDED), writing no issue, ask, suggestion or related_checks record and waiting at most 5 seconds. The check weighs each word by how many of the project's items hold it: it reads the word counts the database keeps, or counts over the items where those do not cover the project yet, and changes neither. exclude_issue leaves that issue of the project and everything it holds out of the results and out of the word statistics (400 EXCLUDE_ISSUE_INPUT when it is not an issue of the project); exclude_issues, a list of issue keys, leaves each of up to %[4]d issues of the project out of the results alone, so a draft can leave out a whole subtree without changing how rare its words are (400 EXCLUDE_ISSUE_INPUT for a longer list or for a key the project does not hold); keywords_only true skips meaning search. %[5]s It answers the create's advice.suggestions shape: outcome found, none or not_made (a blank text is 200 not_made, the reason in missing), search, search_note, search_query and related, with up to 3 open issues before any item of another kind and everything a done issue owns last. It answers other_projects beside related: at most 2 answered question asks of other projects, each with its state, a link to the ask and the project it stands in (owner.project), ranked by meaning alone and offered with no claim that they answer the question."+
		" The other_projects answers include only projects the caller may read. A private project the caller "+
		"may not read is 404 PROJECT_NOT_FOUND, as an unknown project is."+
		" POST reads {title, text, exclude_issue, exclude_issues, keywords_only} from a JSON body. The title "+
		"limit is %[3]s UTF-16 code units. text can use the remaining space in the %[1]d MiB JSON body. An "+
		"invalid project key returns 400 INVALID_PROJECT. An unknown project returns 404 PROJECT_NOT_FOUND. "+
		"The v2 successor is POST /api/v2/projects/{key}/related-searches. It takes the same fields in its "+
		"JSON body.",
		core.MaxJSONRequestBytes>>20, contracts.IssueTitleMax, core.RouteDescriptionNumbers.Sprintf("%d", contracts.IssueTitleMax),
		relatedExcludeLimit, SearchOwnWindowBudgetDescription(core.RelatedVectorArmsLead),
	),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).postRelated(arg0, arg1)
	},
	OwnerRules:     []store.OwnerRule{store.OwnerWeighsRelatedTerms, store.OwnerPicksSearchCandidates, store.OwnerWalksMeaningVectors},
	GoingExempt:    core.GoingWriteNoToolYet,
	Successor:      core.SuccessorIs(http.MethodPost, "/projects/{key}/related-searches"),
	WriteClass:     routing.ScopeProject,
	DelegationRead: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.Suggestions{}, Request: RelatedRequest{},
	},
})
