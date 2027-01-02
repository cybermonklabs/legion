package search

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/search"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// Operations binds the search to a handler that runs on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(search.List, func(ctx context.Context, in *search.ListInput) (*search.ListAnswer, error) {
			return (&Server{Server: server()}).recordedSearch(ctx, in)
		}, routing.Hooks{}),
	}
}

func (s *Server) recordedSearch(ctx context.Context, in *search.ListInput) (*search.ListAnswer, error) {
	ctx, record, err := s.openSearchRecord(ctx)
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	defer func() { record.finish(ctx, status) }()
	page, err := s.hitPage(ctx, in)
	if err != nil {
		problem := searchProblem(ctx, err)
		status = problem.GetStatus()
		return nil, problem
	}
	return &search.ListAnswer{Body: page}, nil
}

func searchProblem(ctx context.Context, err error) *routing.Problem {
	if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.InvalidQuery {
		err = apicode.RefuseInput("q", apicode.InvalidInput, "%s", refused.Message)
	}
	problem := routing.ProblemFor(ctx, "GET /search", err)
	if notFilled, ok := errors.AsType[*searchNotFilledError](err); ok && notFilled.through != "" {
		problem.GetHeaders().Set(contracts.DispatchAsOfFilledThroughHeader, notFilled.through)
	}
	return problem
}

func (s *Server) hitPage(ctx context.Context, in *search.ListInput) (search.HitPage, error) {
	page, err := openHitPage(in.Address(), in.Limit)
	if err != nil {
		return search.HitPage{}, err
	}
	parameters, err := hitParameters(in, page)
	if err != nil {
		return search.HitPage{}, err
	}
	for _, unserved := range []error{
		apiform.RefuseFormAtCut(ctx, in.To.Set, "to", "a search at a past time reads each item as it stood then, and keeps those last written from a time on, not before one"),
		apiform.RefuseFormAtCut(ctx, len(parameters.Projects) > 1, "second project", "a search at a past time reads one project, or every project that the caller may read"),
	} {
		if unserved != nil {
			return search.HitPage{}, unserved
		}
	}
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return search.HitPage{}, err
	}
	viewer, err := in.Callers().Viewer(ctx)
	if err != nil {
		return search.HitPage{}, err
	}
	request, _ := routing.RequestOf(ctx)
	parameters.Who, parameters.Viewer, parameters.Trees = caller.(model.Actor), viewer.(model.Viewer), request.Headers.Get(texttrees.Header) == "1"
	if parameters, err = s.startSearchAtItsTime(ctx, parameters); err != nil {
		return search.HitPage{}, err
	}
	origin := searchorigin.At(ctx, searchorigin.V2Search, request.Headers.Get("User-Agent"))
	found, err := s.searchAnswer(ctx, request.Headers, origin, parameters)
	if err != nil {
		return search.HitPage{}, err
	}
	filters := search.HitFilters{Project: []string{}, Status: parameters.Status, Author: parameters.Author, From: parameters.Since, To: parameters.Until}
	if parameters.Project != "" {
		filters.Project = []string{parameters.Project}
	} else if parameters.Projects != nil {
		filters.Project = parameters.Projects
	}
	return search.HitPage{
		Items: found.Results, Total: found.Total, Next: nextHitPage(page, parameters.Offset, found.Reachable), Offset: parameters.Offset,
		Reachable: found.Reachable, TotalCapped: found.TotalCapped,
		TookMS: found.TookMS, Degraded: found.Degraded, RerankFallback: found.RerankFallback, FileBytesSearched: found.FileBytesSearched,
		Query: found.Query, Filters: filters, SearchID: found.SearchID,
	}, nil
}

func hitParameters(in *search.ListInput, page keyset.Page) (searchkit.SearchParameters, error) {
	refuse := func(input, message string) (searchkit.SearchParameters, error) {
		return searchkit.SearchParameters{}, apicode.RefuseInput(input, apicode.InvalidInput, "%s", message)
	}
	text := strings.TrimSpace(in.Q)
	if problem := searchTextProblem(text); problem != nil {
		return searchkit.SearchParameters{}, problem
	}
	var projects []string
	for _, value := range in.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			return refuse("project", core.ProjectKeyProblem("project", project))
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	numberProject := strings.TrimSpace(in.NumberProject)
	if numberProject != "" && !core.ProjectKeyPattern.MatchString(numberProject) {
		return refuse("number_project", core.ProjectKeyProblem("number_project", numberProject))
	}
	author := strings.TrimSpace(in.Author)
	if in.Author != "" && !searchAuthorTaken(author) {
		return refuse("author", searchAuthorRefusal().Message)
	}
	if in.From.Set && in.To.Set && !in.From.Value.Before(in.To.Value) {
		return refuse("from", "from must be before to")
	}
	reading := searchkit.ReadSearchQuery(text)
	kinds, _ := parseSearchKinds(in.Kind)
	parameters := searchkit.SearchParameters{Text: text, NumberProject: numberProject, Status: in.Status, Author: author,
		Kinds: kinds, KindsNamed: len(in.Kind) > 0, Limit: page.Limit, Offset: hitsBefore(page), KeywordsOnly: in.KeywordsOnly,
		Reading: &reading, HitsPointer: "/items"}
	if in.From.Set {
		since := in.From.Value.UTC()
		parameters.Since = &since
	}
	if in.To.Set {
		until := in.To.Value.UTC()
		parameters.Until = &until
	}
	if len(projects) == 1 {
		parameters.Project = projects[0]
	} else {
		parameters.Projects = projects
	}
	return parameters, nil
}

// hitOrder holds no place of a hit, since each page ranks anew: its one value is how many hits came before.
var hitOrder = keyset.Order{Name: "hits before", Columns: []keyset.Column{{Type: keyset.Integer}}}

func openHitPage(address *url.URL, limit int) (keyset.Page, error) {
	page, err := keyset.Open(hitOrder, address.EscapedPath(), address.Query(), limit)
	switch {
	case errors.Is(err, keyset.ErrToken) || err == nil && page.After != nil && hitsBefore(page) < 0:
		return page, apicode.RefuseInput("page_token", apicode.PageTokenInvalid,
			"page_token is no token of this list: send the address in the next of the page before it as it stands, or search again from the first page")
	case errors.Is(err, keyset.ErrFilters):
		return page, apicode.RefuseInput("page_token", apicode.PageTokenFilters,
			"page_token was made with other words or other filters: send the address in the next of the page before it as it stands, or search with these from the first page")
	}
	return page, err
}

func hitsBefore(page keyset.Page) int {
	if page.After == nil {
		return 0
	}
	before, _ := hitOrder.Arguments(page.After)[0].(int64)
	return int(before)
}

func nextHitPage(page keyset.Page, before, reachable int) *string {
	places := make([]int, max(0, min(reachable-before, page.Fetch())))
	for index := range places {
		places[index] = before + index + 1
	}
	_, next := keyset.Cut(page, places, func(place int) keyset.Place { return keyset.Place{keyset.IntegerValue(int64(place))} })
	return next
}
