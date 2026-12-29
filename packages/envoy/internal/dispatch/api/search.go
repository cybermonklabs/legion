package api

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	searchMinLimit = 1

	searchMaxLimit = 50

	searchAuthorMax = 320
)

func parseSearchKinds(values []string) (core.SearchKinds, bool) {
	if len(values) == 0 {
		return 0, true
	}
	var asked core.SearchKinds
	for _, value := range values {
		index := slices.Index(core.SearchIndexedKinds[:], value)
		if index < 0 {
			return 0, false
		}
		asked |= 1 << index
	}
	return core.SearchNoKind &^ asked, true
}

const searchTimeoutMessage = "the search did not finish within its %s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound"

const searchRequestKeyHex = 16

func (s *server) searchRequestKey(parameters core.SearchParameters) string {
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
	normalized, _ := json.Marshal([]any{parameters.Text, parameters.Project, parameters.Projects,
		parameters.NumberProject, parameters.Status, parameters.Author, since, until, parameters.Kinds,
		parameters.Limit, parameters.Offset, parameters.KeywordsOnly, parameters.Trees, asOf})
	mac := hmac.New(sha256.New, s.SearchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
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
	status, author, since, ok := parseSearchFilters(w, r, query)
	if !ok {
		return
	}

	limit := core.SearchDefaultLimit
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
		core.WriteError(w, r, apicode.InvalidQuery, "kind must be one of "+strings.Join(core.SearchIndexedKinds[:], ", "))
		return
	}

	reading := core.ReadSearchQuery(searchText)
	parameters := core.SearchParameters{Text: searchText, Project: project, NumberProject: numberProject,
		Status: status, Author: author, Since: since, Kinds: kinds, Limit: limit, Offset: offset,
		KeywordsOnly: keywordsOnly, Trees: texttrees.Wanted(r), Reading: &reading, Who: who, Viewer: viewer}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		versions, err := s.Deps.Store.TextVersionsAt(asof.WithoutCut(r.Context()), cut.Time())
		var notReached *store.TextVersionsNotReachedError
		switch {
		case errors.As(err, &notReached):
			writeSearchNotFilled(w, r, cut, notReached)
			return
		case err != nil:
			s.WriteHandlerError(w, r, err)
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
	core.WriteJSON(w, http.StatusOK, response)
}

func searchTextProblem(searchText string) *apicode.Refused {
	if utf8.RuneCountInString(searchText) < 2 && !core.SearchIssueNumberPattern.MatchString(searchText) {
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

func (s *server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters core.SearchParameters) (displaymodel.SearchResponse, error) {
	ctx := r.Context()
	engine, err := core.ReadSearchEngine(asof.WithoutCut(ctx), s.Deps.Store.Pool, parameters.Text)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, core.Errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters.Engine = &engine
	response, err := s.RunSearch(ctx, origin, parameters)
	if errors.Is(err, core.ErrSearchTimedOut) {
		bound := s.StatementBound()
		var ended *core.EndedSearchStatement
		if errors.As(err, &ended) {
			bound = ended.Bound
		}
		return displaymodel.SearchResponse{}, core.Errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	trace := core.SearchTraceOf(ctx)
	response.Query.Operators = engine.Operators()
	response.SearchID = trace.RecordID()
	if len(response.Results) == 0 {
		return response, nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		step := trace.Start(searchStepAsksAtCut)
		err := s.searchAsksAtTheCut(ctx, response.Results, parameters.Trees)
		step.EndWith(ctx, err)
		if err != nil {
			trace.Fail(ctx, err)
			return displaymodel.SearchResponse{}, err
		}
	}
	started := time.Now()
	step := trace.Start(searchStepDisplay)
	err = s.readSearchDisplay(ctx, parameters.Who, response.Results, parameters.Trees)
	step.EndWith(ctx, err)
	if err != nil {
		trace.Fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

func (s *server) readSearchDisplay(ctx context.Context, who model.Actor, results []displaymodel.SearchResult, trees bool) error {
	reader := s.ReadDisplayTrees(ctx, trees)
	if s.BeforeSearchAskStates != nil {
		if err := s.BeforeSearchAskStates(ctx); err != nil {
			return err
		}
	}
	nameSearchHitDocuments(results)
	if err := s.attachAskStates(ctx, s.Deps.Store.Pool, who, results, reader); err != nil {
		return err
	}
	if err := attachItemAuthors(ctx, s.Deps.Store.Pool, who, results); err != nil {
		return err
	}
	reader.Resolve()
	return nil
}

func firstTerm(query string) string {
	return core.ReadSearchQuery(query).FirstTerm()
}
