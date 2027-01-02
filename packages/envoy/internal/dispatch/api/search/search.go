package search

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	searchMinLimit = 1

	searchMaxLimit = searchkit.SearchMaxLimit

	searchAuthorMax = 320
)

const SearchMessageKindName = "message"

func parseSearchKinds(values []string) (searchkit.SearchKinds, bool) {
	if len(values) == 0 {
		return 0, true
	}
	var asked searchkit.SearchKinds
	for _, value := range values {
		if value == SearchMessageKindName {
			value = searchkit.SearchIndexedKinds[searchkit.SearchCommentKind]
		}
		index := slices.Index(searchkit.SearchIndexedKinds[:], value)
		if index < 0 {
			return 0, false
		}
		asked |= 1 << index
	}
	return searchkit.SearchNoKind &^ asked, true
}

const searchTimeoutMessage = "the search did not finish within its %s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound"

func (s *Server) searchRefusal(ctx context.Context, span time.Duration, err error) error {
	if errors.Is(err, searchkit.ErrSearchDeadlinePassed) {
		return core.Errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(span))
	}
	if !errors.Is(err, searchkit.ErrSearchTimedOut) {
		err = searchkit.SearchFailed(ctx, searchkit.SearchEndedAt(err, span))
	}
	if !errors.Is(err, searchkit.ErrSearchTimedOut) {
		return err
	}
	bound := searchkit.Of(s.Server).StatementBound()
	var ended *searchkit.EndedSearchStatement
	if errors.As(err, &ended) {
		bound = ended.Bound
	}
	return core.Errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
}

const searchRequestKeyHex = 16

const (
	searchCountCapped = "capped"
	searchCountNone   = "none"
)

type uncountedSearchResponse struct {
	displaymodel.SearchResponse
	Total     *int `json:"total"`
	Reachable *int `json:"reachable"`
}

func (s *Server) searchRequestKey(parameters searchkit.SearchParameters) string {
	since := ""
	if parameters.Since != nil {
		since = parameters.Since.UTC().Format(time.RFC3339Nano)
	}
	until := ""
	if parameters.Until != nil {
		until = parameters.Until.UTC().Format(time.RFC3339Nano)
	}
	asOf := ""
	if parameters.Versions != nil {
		asOf = parameters.Versions.Cut.UTC().Format(time.RFC3339Nano)
	}
	members := []any{parameters.Text, parameters.Project, parameters.Projects,
		parameters.NumberProject, parameters.Status, parameters.Author, since, until, parameters.Kinds,
		parameters.Limit, parameters.Offset, parameters.KeywordsOnly, parameters.Trees, asOf}
	if parameters.NamingEveryKindReorders() {
		members = append(members, searchkit.SearchIndexedKinds)
	}
	if parameters.Uncounted {
		members = append(members, searchCountNone)
	}
	normalized, _ := json.Marshal(members)
	mac := hmac.New(sha256.New, s.SearchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	record, admitted := s.startSearchRecord(w, r)
	if !admitted {
		return
	}
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	origin := searchorigin.FromRoute(r, searchRouteOf(r))

	query := r.URL.Query()
	searchText := strings.TrimSpace(query.Get("q"))
	if problem := searchTextProblem(searchText); problem != nil {
		core.WriteError(w, r, problem.Code, problem.Message)
		return
	}
	project := strings.TrimSpace(query.Get("project"))
	if project != "" && !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
		return
	}
	numberProject := strings.TrimSpace(query.Get("number_project"))
	if numberProject != "" && !core.ProjectKeyPattern.MatchString(numberProject) {
		core.WriteError(w, r, apicode.InvalidNumberProject,
			core.ProjectKeyProblem("number_project", numberProject))
		return
	}
	keywordsOnly := false
	if parsed, present, valid := apiform.QueryBool(query, "keywords_only", true, false); present {
		if !valid {
			core.WriteError(w, r, apicode.InvalidKeywordsOnly, "keywords_only must be true or false")
			return
		}
		keywordsOnly = parsed
	}
	count := query["count"]
	if len(count) > 1 || len(count) == 1 && count[0] != searchCountCapped && count[0] != searchCountNone {
		core.WriteError(w, r, apicode.InvalidQuery, "count must be "+searchCountCapped+" or "+searchCountNone)
		return
	}
	status, author, since, ok := parseSearchFilters(w, r, query)
	if !ok {
		return
	}

	limit := searchkit.SearchDefaultLimit
	if parsed, present, valid := apiform.QueryInt(query, "limit", searchMinLimit, searchMaxLimit); present {
		if !valid {
			core.WriteError(w, r, apicode.InvalidLimit, fmt.Sprintf("limit must be an integer from %d to %d", searchMinLimit, searchMaxLimit))
			return
		}
		limit = parsed
	}
	offset := 0
	if parsed, present, valid := apiform.QueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			core.WriteError(w, r, apicode.InvalidOffset, "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}
	kinds, known := parseSearchKinds(query["kind"])
	if !known {
		core.WriteError(w, r, apicode.InvalidQuery, "kind must be one of "+strings.Join(searchkit.SearchIndexedKinds[:], ", ")+", "+SearchMessageKindName)
		return
	}

	reading := searchkit.ReadSearchQuery(searchText)
	parameters := searchkit.SearchParameters{Text: searchText, Project: project, NumberProject: numberProject,
		Status: status, Author: author, Since: since, Kinds: kinds, KindsNamed: len(query["kind"]) > 0, Limit: limit, Offset: offset,
		KeywordsOnly: keywordsOnly, Uncounted: query.Get("count") == searchCountNone, Trees: texttrees.Wanted(r), Reading: &reading, Who: who, Viewer: viewer}
	parameters, err := searchkit.Of(s.Server).StartSearch(r.Context(), parameters)
	if err != nil {
		s.WriteHandlerError(w, r, s.searchRefusal(r.Context(), searchkit.Of(s.Server).SearchSpan(r.Context()), err))
		return
	}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		versions, err := s.Deps.Store.TextVersionsAt(asof.WithoutCut(r.Context()), cut.Time(), parameters.Deadline.Sub(parameters.Clock.Now()))
		var notReached *store.TextVersionsNotReachedError
		switch {
		case errors.As(err, &notReached):
			writeSearchNotFilled(w, r, cut, notReached)
			return
		case err != nil:
			s.WriteHandlerError(w, r, s.searchRefusal(r.Context(), searchkit.Of(s.Server).SearchSpan(r.Context()), err))
			return
		}
		parameters.Versions = &versions
	}
	parameters.LogKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response.Filters = searchAppliedFilters(parameters)
	if parameters.Uncounted {
		response.TotalCapped = false
		routing.WriteJSON(w, http.StatusOK, uncountedSearchResponse{SearchResponse: response})
		return
	}
	routing.WriteJSON(w, http.StatusOK, response)
}

func searchTextProblem(searchText string) *apicode.Refused {
	if _, isNumber := text.WrittenIssueNumber(searchText); utf8.RuneCountInString(searchText) < 2 && !isNumber {
		return core.Errorf(apicode.InvalidQuery, "q must be at least 2 characters")
	}
	if length := text.Units16(searchText); length > contracts.SearchQueryMax {
		tooLong := apiform.CapExceeded("q", length, contracts.SearchQueryMax)
		tooLong.Message += "; " + contracts.SearchQueryHint
		return tooLong
	}
	return nil
}

func searchQueryTooComplex(err error) bool {
	s := store.ReadSQLState(err)
	return s.Is(pgerrcode.InternalError) && s.PgError().Message == "tsquery stack too small" ||
		s.Is(pgerrcode.ProgramLimitExceeded) && s.PgError().Message == "tsquery is too complex"
}

func (s *Server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters searchkit.SearchParameters) (displaymodel.SearchResponse, error) {
	parameters.VectorArms = searchkit.MeaningVectorArmsAsked(r.Header)
	parameters.RerankAsked = r.Header.Get(searchkit.RerankerHeader) == "on"
	ctx := r.Context()
	span := searchkit.Of(s.Server).SearchSpan(ctx)
	parameters, err := searchkit.Of(s.Server).StartSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	reads := searchkit.Of(s.Server).SearchReads(parameters)
	engine, err := searchkit.Of(s.Server).ReadSearchEngineOf(asof.WithoutCut(ctx), reads, parameters)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, core.Errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	parameters.Engine, parameters.Display = &engine, true
	response, err := searchkit.Of(s.Server).RunSearch(ctx, origin, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	response.Query.Operators = engine.Operators()
	response.FileBytesSearched = searchkit.Of(s.Server).FileBytesSearched(parameters)
	trace := searchkit.SearchTraceOf(ctx)
	if trace != nil && trace.Shape == searchkit.SearchShapeIssueKey {
		response.Query.Operators = []string{}
	}
	response.SearchID = trace.RecordID()
	return response, nil
}
