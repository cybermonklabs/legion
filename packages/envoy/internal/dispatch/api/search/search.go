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

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const (
	searchMinLimit = 1

	searchMaxLimit = core.SearchMaxLimit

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

func (s *Server) searchRefusal(ctx context.Context, span time.Duration, err error) error {
	if errors.Is(err, core.ErrSearchDeadlinePassed) {
		return core.Errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(span))
	}
	if !errors.Is(err, core.ErrSearchTimedOut) {
		err = core.SearchFailed(ctx, core.SearchEndedAt(err, span))
	}
	if !errors.Is(err, core.ErrSearchTimedOut) {
		return err
	}
	bound := s.StatementBound()
	var ended *core.EndedSearchStatement
	if errors.As(err, &ended) {
		bound = ended.Bound
	}
	return core.Errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
}

const searchRequestKeyHex = 16

func (s *Server) searchRequestKey(parameters core.SearchParameters) string {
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
		members = append(members, core.SearchIndexedKinds)
	}
	normalized, _ := json.Marshal(members)
	mac := hmac.New(sha256.New, s.SearchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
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
		Status: status, Author: author, Since: since, Kinds: kinds, KindsNamed: len(query["kind"]) > 0, Limit: limit, Offset: offset,
		KeywordsOnly: keywordsOnly, Trees: texttrees.Wanted(r), Reading: &reading, Who: who, Viewer: viewer}
	parameters, err := s.StartSearch(r.Context(), parameters)
	if err != nil {
		s.WriteHandlerError(w, r, s.searchRefusal(r.Context(), s.SearchSpan(r.Context()), err))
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
			s.WriteHandlerError(w, r, s.searchRefusal(r.Context(), s.SearchSpan(r.Context()), err))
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

func (s *Server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters core.SearchParameters) (displaymodel.SearchResponse, error) {
	parameters.VectorArms = parameters.Versions == nil && r.Header.Get(core.MeaningVectorArmsHeader) == "on"
	ctx := r.Context()
	span := s.SearchSpan(ctx)
	parameters, err := s.StartSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	reads := s.SearchReads(parameters)
	engine, err := core.ReadSearchEngine(asof.WithoutCut(ctx), reads, parameters.Text)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, core.Errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	parameters.Engine, parameters.Display = &engine, true
	response, err := s.RunSearch(ctx, origin, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	response.Query.Operators = engine.Operators()
	trace := core.SearchTraceOf(ctx)
	if trace != nil && trace.Shape == core.SearchShapeIssueKey {
		response.Query.Operators = []string{}
	}
	response.SearchID = trace.RecordID()
	return response, nil
}

func firstTerm(query string) string {
	return core.ReadSearchQuery(query).FirstTerm()
}
