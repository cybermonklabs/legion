package api

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/poolguard"
)



func searchKeywordLegs(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(rank, searchroutes.SearchOneProject, searchroutes.SearchSince, 0)
}

func buildSearchKeywordLegs(rank func(string) string, projects searchroutes.SearchProjectScope, window searchroutes.SearchWindow, kinds searchroutes.SearchKinds) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("i.search") + ` as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ` + projects.OfReadable("i.project_key") +
		searchroutes.SearchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("i.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.OfReadable("i.project_key") +
		searchroutes.SearchRowFilters("i.status", "i.created_by", "i.updated_at", window)
	document := searchDocumentKeywordLegIn(rank, projects, window)
	comment := `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank("c.search") + `
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ` + projects.OfOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchroutes.SearchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + searchroutes.AskBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ` + projects.OfOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchroutes.SearchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ` + projects.OfReadable("i.project_key") +
		searchroutes.SearchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
	return searchroutes.JoinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

func searchDocumentKeywordLegIn(rank func(searchColumn string) string, projects searchroutes.SearchProjectScope, window searchroutes.SearchWindow) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + projects.OfReadable("p.key") +
		searchroutes.SearchRowFilters("i.status", "a.created_by", "v.created_at", window)
}

func parseSearchKinds(values []string) (searchroutes.SearchKinds, bool) {
	if len(values) == 0 {
		return 0, true
	}
	var asked searchroutes.SearchKinds
	for _, value := range values {
		index := slices.Index(searchroutes.SearchIndexedKinds[:], value)
		if index < 0 {
			return 0, false
		}
		asked |= 1 << index
	}
	return searchroutes.SearchNoKind &^ asked, true
}

func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchroutes.SearchQueryBodyReading(keywordLegs, fused, exclude, searchroutes.SearchPresentTexts, "", seen)
}

var searchKeywordScan = []string{
	searchroutes.SearchClientConnectionCheck,
}

// SearchStatementBound is the 15-second bound on each regular search statement, as every
// deployment runs it: cmd/dispatch refuses a DISPATCH_SEARCH_HEDGE_AFTER that does not start the
// hedge inside it (Deps.SearchHedgeAfter).
const SearchStatementBound = 15 * time.Second

const searchStatementBound = SearchStatementBound

func (s *server) statementBound() time.Duration {
	return cmp.Or(s.searchBound, searchStatementBound)
}

const searchTimeoutFallbackBudget = time.Second

const searchKeywordBudgetAtACut = 6 * time.Second

func (s *server) searchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := cmp.Or(s.cutStatementBound, s.statementBound())
	keyword = cmp.Or(s.searchCutKeywordBudget, searchKeywordBudgetAtACut)
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

func (s *server) searchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.searchBoundsAtACut()
	}
	return s.statementBound(), s.searchFallbackAllowance()
}

func (s *server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.searchFallbackBudget, searchTimeoutFallbackBudget)
}

func searchStatementEnded(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

const searchTimeoutMessage = "the search did not finish within its %s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound"

type endedSearchStatement struct {
	bound time.Duration
	err   error
}

func (e *endedSearchStatement) Error() string { return e.err.Error() }
func (e *endedSearchStatement) Unwrap() error { return e.err }

func searchEndedAt(err error, bound time.Duration) error {
	if !searchStatementEnded(err) {
		return err
	}
	return &endedSearchStatement{bound: bound, err: err}
}

func searchFailed(ctx context.Context, err error) error {
	switch store.ReadCancellation(ctx, err) {
	case store.TimedOut:
		return fmt.Errorf("dispatch search: %w: %w", searchroutes.ErrSearchTimedOut, err)
	case store.CallerLeft:
		return fmt.Errorf("dispatch search: %w: %w", ctx.Err(), err)
	default:
		return err
	}
}

func (s *server) beginMeaningScan(ctx context.Context) (pgx.Tx, error) {
	bound, _ := s.searchBounds(ctx)
	return s.beginSearchScan(ctx, searchroutes.SearchMeaningScan, bound)
}

func (s *server) beginKeywordRead(ctx context.Context, parameters searchroutes.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, parameters.ReadScan(searchKeywordScan), bound)
}

func (s *server) beginMeaningRead(ctx context.Context, parameters searchroutes.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, parameters.ReadScan(searchroutes.SearchMeaningScan), bound)
}

func (s *server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	settings := searchroutes.SearchScanSettings(scan, bound)
	if _, atCut := asof.CutFrom(ctx); atCut {
		tx, err := s.deps.Store.Pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, setting); err != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				return nil, err
			}
		}
		return tx, nil
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

func searchQueryMeaningBody(keywordLegs, fused, exclude string, seen int, scope searchroutes.MeaningProjectScope) string {
	return buildSearchMeaningBody(keywordLegs, fused, exclude, seen, scope, searchroutes.SearchSince, 0)
}

func buildSearchMeaningBody(keywordLegs, fused, exclude string, seen int, scope searchroutes.MeaningProjectScope, window searchroutes.SearchWindow, kinds searchroutes.SearchKinds) string {
	arms := kinds | searchroutes.SearchMeaningUnindexedKinds
	return searchroutes.SearchMeaningArms(seen, scope, window, arms) +
		searchroutes.SearchMeaningRankedPageOver(keywordLegs, fused, exclude, searchroutes.SearchPresentTexts, "", seen, arms, searchroutes.SearchOwnWindowLegs(kinds, seen))
}

const (
	searchShapeKeyword           = "keyword"
	searchShapeKeywordDegraded   = "keyword-degraded"
	searchShapeKeywordBusy       = "keyword-busy"
	searchShapeMeaningEvery      = "meaning-every"
	searchShapeMeaningScoped     = "meaning-scoped"
	searchShapeMeaningJoined     = "meaning-joined"
	searchShapeMeaningAsOf       = "meaning-as-of"
	searchShapeMeaningAsOfScoped = "meaning-as-of-scoped"
	searchShapeNone              = "none"
)

const (
	searchFallbackKeyword          = searchShapeKeyword
	searchFallbackKeywordCancelled = "keyword-cancelled"
)

const searchRequestKeyHex = 16

func (s *server) searchRequestKey(parameters searchroutes.SearchParameters) string {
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
	mac := hmac.New(sha256.New, s.searchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	origin := searchorigin.FromRoute(r, searchRouteOf(r))

	query := r.URL.Query()
	searchText := strings.TrimSpace(query.Get("q"))
	if problem := searchTextProblem(searchText); problem != nil {
		writeError(w, r, problem.code, problem.message)
		return
	}
	project := strings.TrimSpace(query.Get("project"))
	if project != "" && !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
		return
	}
	numberProject := strings.TrimSpace(query.Get("number_project"))
	if numberProject != "" && !projectKeyPattern.MatchString(numberProject) {
		writeError(w, r, apicode.InvalidNumberProject,
			projectKeyProblem("number_project", numberProject))
		return
	}
	keywordsOnly := false
	if parsed, present, valid := parseQueryBool(query, "keywords_only", true, false); present {
		if !valid {
			writeError(w, r, apicode.InvalidKeywordsOnly, "keywords_only must be true or false")
			return
		}
		keywordsOnly = parsed
	}
	status, author, since, ok := parseSearchFilters(w, r, query)
	if !ok {
		return
	}

	limit := searchroutes.SearchDefaultLimit
	if parsed, present, valid := parseQueryInt(query, "limit", searchroutes.SearchMinLimit, searchroutes.SearchMaxLimit); present {
		if !valid {
			writeError(w, r, apicode.InvalidLimit, fmt.Sprintf("limit must be an integer from %d to %d", searchroutes.SearchMinLimit, searchroutes.SearchMaxLimit))
			return
		}
		limit = parsed
	}
	offset := 0
	if parsed, present, valid := parseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			writeError(w, r, apicode.InvalidOffset, "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}
	kinds, known := parseSearchKinds(query["kind"])
	if !known {
		writeError(w, r, apicode.InvalidQuery, "kind must be one of "+strings.Join(searchroutes.SearchIndexedKinds[:], ", "))
		return
	}

	reading := searchroutes.ReadSearchQuery(searchText)
	parameters := searchroutes.SearchParameters{Text: searchText, Project: project, NumberProject: numberProject,
		Status: status, Author: author, Since: since, Kinds: kinds, Limit: limit, Offset: offset,
		KeywordsOnly: keywordsOnly, Trees: wantsDisplayTrees(r), Reading: &reading, Who: who, Viewer: viewer}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		versions, err := s.deps.Store.TextVersionsAt(asof.WithoutCut(r.Context()), cut.Time())
		var notReached *store.TextVersionsNotReachedError
		switch {
		case errors.As(err, &notReached):
			writeSearchNotFilled(w, r, cut, notReached)
			return
		case err != nil:
			s.writeHandlerError(w, r, err)
			return
		}
		parameters.Versions = &versions
	}
	parameters.LogKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response.Filters = searchAppliedFilters(parameters)
	WriteJSON(w, http.StatusOK, response)
}

func searchTextProblem(searchText string) *apiError {
	if utf8.RuneCountInString(searchText) < 2 && !searchIssueNumberPattern.MatchString(searchText) {
		return errorf(apicode.InvalidQuery, "q must be at least 2 characters")
	}
	if length := text.Units16(searchText); length > contracts.SearchQueryMax {
		tooLong := capExceededError("q", length, contracts.SearchQueryMax)
		tooLong.message += "; " + contracts.SearchQueryHint
		return tooLong
	}
	return nil
}

func searchQueryTooComplex(err error) bool {
	s := store.ReadSQLState(err)
	return s.Is(pgerrcode.InternalError) && s.PgError().Message == "tsquery stack too small" ||
		s.Is(pgerrcode.ProgramLimitExceeded) && s.PgError().Message == "tsquery is too complex"
}

func (s *server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters searchroutes.SearchParameters) (displaymodel.SearchResponse, error) {
	ctx := r.Context()
	engine, err := readSearchEngine(asof.WithoutCut(ctx), s.deps.Store.Pool, parameters.Text)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters.Engine = &engine
	response, err := s.runSearch(ctx, origin, parameters)
	if errors.Is(err, searchroutes.ErrSearchTimedOut) {
		bound := s.statementBound()
		var ended *endedSearchStatement
		if errors.As(err, &ended) {
			bound = ended.bound
		}
		return displaymodel.SearchResponse{}, errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	trace := searchroutes.SearchTraceOf(ctx)
	response.Query.Operators = engine.Operators()
	response.SearchID = trace.RecordID()
	if len(response.Results) == 0 {
		return response, nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		step := trace.Start(searchroutes.SearchStepAsksAtCut)
		err := s.searchAsksAtTheCut(ctx, response.Results, parameters.Trees)
		step.EndWith(ctx, err)
		if err != nil {
			trace.Fail(ctx, err)
			return displaymodel.SearchResponse{}, err
		}
	}
	started := time.Now()
	step := trace.Start(searchroutes.SearchStepDisplay)
	err = s.readSearchDisplay(ctx, response.Results, parameters.Trees)
	step.EndWith(ctx, err)
	if err != nil {
		trace.Fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

func (s *server) readSearchDisplay(ctx context.Context, results []displaymodel.SearchResult, trees bool) error {
	reader := s.readDisplayTrees(ctx, trees)
	if s.beforeSearchAskStates != nil {
		if err := s.beforeSearchAskStates(ctx); err != nil {
			return err
		}
	}
	if err := s.attachAskStates(ctx, s.deps.Store.Pool, results, reader); err != nil {
		return err
	}
	if err := attachItemAuthors(ctx, s.deps.Store.Pool, results); err != nil {
		return err
	}
	reader.resolve()
	return nil
}

func (s *server) runSearch(ctx context.Context, origin searchorigin.Origin, parameters searchroutes.SearchParameters) (response displaymodel.SearchResponse, err error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if parameters.Clock == nil {
		parameters.Clock = s.clock()
	}
	trace := searchroutes.SearchTraceOf(ctx)
	if trace == nil {
		trace = newSearchTrace()
		ctx = withSearchTrace(ctx, trace)
		defer func() {
			trace.TotalUS = time.Since(trace.Started).Microseconds()
			s.storeSearchRecord(ctx, trace)
		}()
	}
	trace.Take(origin, parameters)
	defer func() { trace.Settle(ctx, response, err) }()
	if parameters.Versions == nil {
		indexStep := trace.Start(searchroutes.SearchStepIndexes)
		missing, err := s.prepareSearchOfThePresent(ctx)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		parameters.MissingIndexes = missing
		if missing != 0 {
			indexStep.End(contracts.SearchDegradedIndexesBuilding)
		}
		if parameters.Engine == nil {
			engine, err := readSearchEngine(ctx, s.deps.Store.Pool, parameters.Text)
			if err != nil {
				return displaymodel.SearchResponse{}, err
			}
			parameters.Engine = &engine
		}
	}
	step := trace.Start(searchroutes.SearchStepKeys)
	keys, err := s.searchOwnIssueKeys(ctx, parameters.Text, parameters.NumberScope())
	step.EndWith(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters.OwnKeys = keys
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', " + searchroutes.SearchWebsearchText + "))"
		var nodes int
		step := trace.Start(searchroutes.SearchStepNumnode)
		if parameters.Versions == nil {
			nodes = parameters.Engine.Nodes
		} else {
			var lexemes bool
			err = s.deps.Store.Pool.QueryRow(ctx,
				nodesSQL+", exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				parameters.Text, parameters.QueryReading().Words).Scan(&nodes, &lexemes)
			parameters.StopWordsOnly = !lexemes
		}
		step.EndWith(ctx, err)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if nodes == 0 {
			parameters.NoteShape(ctx, searchShapeNone)
			return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.Limit, Offset: parameters.Offset}, nil
		}
	}
	run := s.runKeywordOnlyDegraded
	busy := false
	switch {
	case parameters.KeywordsOnly:
		run = s.runKeywordsOnly
	case parameters.WordsAloneAtACut():
		run = s.runKeywordsOnly
	case s.deps.Embedder == nil:
		trace.NoteNoEmbedder()
	default:
		slots := s.meaningSearchSlots()
		held := true
		switch {
		case parameters.WaitForMeaning:
			if err := slots.waitForAnswerer(ctx); err != nil {
				return displaymodel.SearchResponse{}, err
			}
		case !parameters.Kinds.HasMeaningArm():
			if !slots.tryInteractive() {
				held = false
				run = s.runKeywordsOnly
			}
		case !slots.tryInteractive():
			step := trace.Start(searchroutes.SearchStepMeaningSlot)
			err := slots.waitInteractive(ctx, s.meaningSlotWaitBound())
			switch {
			case errors.Is(err, errMeaningSlotsBusy):
				step.End(searchroutes.SearchOutcomeTimedOut)
				busy, held = true, false
				run = s.runKeywordBusy
			case err != nil:
				step.EndWith(ctx, err)
				return displaymodel.SearchResponse{}, err
			default:
				step.End(searchroutes.SearchOutcomeOK)
			}
		}
		if held {
			defer slots.release()
			var embedding *queryEmbedding
			if parameters.Versions == nil {
				embedding = s.startQueryEmbedding(ctx, parameters.Text)
				defer embedding.finish()
			} else if vector, err := s.embedQuery(ctx, parameters.Text); err != nil {
				slog.Warn(searchEmbeddingUnavailableLine, "error", err)
			} else {
				trace.NoteVectorSet(s.deps.Embedder.Identity())
				embedding = readyEmbedding(vector)
			}
			if embedding != nil {
				run = func(ctx context.Context, parameters searchroutes.SearchParameters) (displaymodel.SearchResponse, error) {
					return s.runMeaningSearchWithFallback(ctx, parameters, embedding)
				}
			}
		}
	}
	trace.StartStatement(searchroutes.SearchStepStatement)
	response, err = run(ctx, parameters)
	if err != nil {
		err = searchFailed(ctx, err)
	}
	trace.EndStatement(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if busy && response.Total == 0 {
		return displaymodel.SearchResponse{}, searchBusyError()
	}
	if parameters.MissingIndexes != 0 && response.Degraded == "" {
		response.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	step = trace.Start(searchroutes.SearchStepPostMarks)
	err = s.stampSearchPostMarks(ctx, response.Results)
	step.EndWith(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

func (s *server) runMeaningSearchWithFallback(ctx context.Context, parameters searchroutes.SearchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut && s.deps.SearchHedgeAfter > 0 {
		return s.runHedgedMeaningSearch(ctx, parameters, embedding)
	}
	started := time.Now()
	response, err := s.runMeaningSearch(ctx, parameters, embedding)
	if !errors.Is(searchFailed(ctx, err), searchroutes.ErrSearchTimedOut) || embedding.unavailable() {
		return response, err
	}

	_, budget := s.searchBounds(ctx)
	fallbackCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := fallbackCtx.Deadline()
	bound := time.Until(deadline)
	shape := logMeaningStatementEnded(ctx, parameters, err)
	if bound < time.Millisecond {
		return displaymodel.SearchResponse{}, err
	}
	if parameters.LogKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := searchroutes.SearchTraceOf(ctx)
	fallback := trace.HandOffStatement(searchroutes.SearchOutcomeTimedOut, searchroutes.SearchStepKeywordFallback)
	response, fallbackErr := s.runKeywordSearch(fallbackCtx, parameters, bound)
	fallback.End(searchKeywordFallbackOutcome(ctx, fallbackCtx, fallbackErr))
	trace.NoteMeaningTimeout()
	if fallbackErr != nil && fallbackCtx.Err() == nil && !searchStatementEnded(fallbackErr) {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", fallbackErr, "search_key", parameters.LogKey, "search_shape", shape)
	}
	if fallbackErr != nil || len(response.Results) == 0 || fallbackCtx.Err() != nil {
		return displaymodel.SearchResponse{}, err
	}
	response.Degraded = contracts.SearchDegradedMeaningTimeout
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func logMeaningStatementEnded(ctx context.Context, parameters searchroutes.SearchParameters, err error) string {
	shape := ""
	if parameters.LogKey != "" {
		shape = accesslog.SearchShape(ctx)
	}
	slog.WarnContext(ctx, "dispatch search: meaning statement ended", "error", err, "search_key", parameters.LogKey, "search_shape", shape)
	return shape
}

func (s *server) runHedgedMeaningSearch(ctx context.Context, parameters searchroutes.SearchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	meaningCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	keywordRead, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	deadline := started.Add(cmp.Or(s.searchFallbackBudget, s.statementBound()))
	read := make(chan hedgedKeywordRead, 1)
	var start sync.Once
	var cancelKeyword context.CancelFunc
	startKeyword := func() {
		start.Do(func() {
			bound := time.Until(deadline)
			if bound < time.Millisecond {
				return
			}
			keywordCtx, cancel := context.WithDeadline(keywordRead, deadline)
			cancelKeyword = cancel
			go func() {
				response, err := s.runKeywordSearch(withSearchTrace(keywordCtx, nil), parameters, bound)
				read <- hedgedKeywordRead{response: response, err: err, outcome: searchKeywordFallbackOutcome(ctx, keywordCtx, err)}
			}()
		})
	}
	hedge := time.AfterFunc(s.deps.SearchHedgeAfter, startKeyword)
	response, err := s.runMeaningSearch(meaningCtx, parameters, embedding)
	hedge.Stop()
	if !errors.Is(searchFailed(ctx, err), searchroutes.ErrSearchTimedOut) || embedding.unavailable() {
		start.Do(func() {})
		if cancelKeyword != nil {
			if parameters.LogKey != "" {
				accesslog.NoteSearchFallback(ctx, searchFallbackKeywordCancelled)
			}
			if !s.keepLosingKeywordRead {
				cancelKeyword()
			}
		}
		return response, err
	}

	shape := logMeaningStatementEnded(ctx, parameters, err)
	startKeyword()
	if cancelKeyword == nil {
		return displaymodel.SearchResponse{}, err
	}
	defer cancelKeyword()
	if parameters.LogKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := searchroutes.SearchTraceOf(ctx)
	fallback := trace.HandOffStatement(searchroutes.SearchOutcomeTimedOut, searchroutes.SearchStepKeywordFallback)
	keyword := <-read
	fallback.End(keyword.outcome)
	trace.NoteMeaningTimeout()
	if keyword.outcome == searchroutes.SearchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", keyword.err, "search_key", parameters.LogKey, "search_shape", shape)
	}
	if keyword.err != nil || len(keyword.response.Results) == 0 {
		return displaymodel.SearchResponse{}, err
	}
	keyword.response.Degraded = contracts.SearchDegradedMeaningTimeout
	keyword.response.TookMS = time.Since(started).Milliseconds()
	return keyword.response, nil
}

type hedgedKeywordRead struct {
	response displaymodel.SearchResponse
	err      error
	outcome  string
}

func (s *server) stampSearchPostMarks(ctx context.Context, results []displaymodel.SearchResult) error {
	var comments, messages []string
	for _, result := range results {
		switch result.Kind {
		case "comment":
			comments = append(comments, result.ID)
		case "message":
			messages = append(messages, result.ID)
		}
	}
	if len(comments) == 0 && len(messages) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by from comments c
		where c.id = any($1::uuid[]) and (c.edited_at is not null or c.deleted_at is not null)
		union all
		select 'message', m.id::text, m.edited_at, m.deleted_at, m.deleted_by from messages m
		where m.id = any($2::uuid[]) and (m.edited_at is not null or m.deleted_at is not null)`, comments, messages)
	if err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	defer rows.Close()
	type postMarks struct {
		editedAt, deletedAt *time.Time
		deletedBy           *model.Actor
	}
	marked := make(map[[2]string]postMarks)
	for rows.Next() {
		var kind, id string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&kind, &id, &editedAt, &deletedAt, &deletedBy); err != nil {
			return fmt.Errorf("scan the marks of a search's post: %w", err)
		}
		marks := postMarks{editedAt: editedAt}
		if marks.deletedAt, marks.deletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("the %s %s: %w", kind, id, err)
		}
		marked[[2]string{kind, id}] = marks
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	for index := range results {
		if marks, found := marked[[2]string{results[index].Kind, results[index].ID}]; found {
			results[index].EditedAt = marks.editedAt
			results[index].DeletedAt, results[index].DeletedBy = marks.deletedAt, marks.deletedBy
		}
	}
	return nil
}

func (s *server) runKeywordOnlyDegraded(ctx context.Context, parameters searchroutes.SearchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *server) runKeywordBusy(ctx context.Context, parameters searchroutes.SearchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

func (s *server) runKeywordFallback(ctx context.Context, parameters searchroutes.SearchParameters, shape string) (displaymodel.SearchResponse, error) {
	parameters.NoteShape(ctx, shape)
	response, err := s.runKeywordSearch(ctx, parameters, s.statementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

func (s *server) runKeywordsOnly(ctx context.Context, parameters searchroutes.SearchParameters) (displaymodel.SearchResponse, error) {
	parameters.NoteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearch(ctx, parameters, s.statementBound())
}

func (s *server) runKeywordSearch(ctx context.Context, parameters searchroutes.SearchParameters, bound time.Duration) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	tx, err := s.beginKeywordRead(ctx, parameters, bound)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	statement := parameters.KeywordStatement()
	arguments := searchroutes.SearchQueryArguments(ctx, parameters)
	broadened := false
	if parameters.Versions == nil {
		step := searchroutes.SearchTraceOf(ctx).StartBM25()
		read, err := readBM25(ctx, tx, parameters, bound)
		step.FinishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		arguments = searchBM25StatementArguments(arguments, read)
		broadened = read.broadened
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := searchroutes.ScanRows(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = broadened
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func (s *server) runMeaningSearch(ctx context.Context, parameters searchroutes.SearchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	bound, _ := s.searchBounds(ctx)
	tx, err := s.beginMeaningRead(ctx, parameters, bound)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	var statement, shape string
	if parameters.Versions != nil {
		filled := false
		if parameters.Project != "" {
			if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
				return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
			}
		}
		statement, shape = meaningStatementAtACut(parameters, filled)
	} else {
		filtered := parameters.Filtered()
		statements := parameters.Statements()
		several := parameters.ProjectScope() == searchroutes.SearchSeveralProjects
		filled := false
		if !filtered && parameters.NamesProjects() {
			if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
				return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
			}
		}
		statement, shape = meaningStatementFor(statements, parameters.Project, filled, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filled, filtered)
		}
		if parameters.Until != nil {
			statement, shape = statements.MeaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.MeaningSeveralJoinedUntil
			}
		}
	}
	parameters.NoteShape(ctx, shape)
	var read searchBM25Read
	if parameters.Versions == nil {
		step := searchroutes.SearchTraceOf(ctx).StartBM25()
		read, err = readBM25(ctx, tx, parameters, bound)
		step.FinishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
	}
	degraded := ""
	var arguments []any
	vector, waited, err := embedding.collect(read.deadline.Add(-searchroutes.SearchEmbedWaitReserve))
	if err != nil {
		slog.Warn(searchEmbeddingUnavailableLine, "error", err)
		statement, shape, degraded = parameters.KeywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
		arguments = searchroutes.SearchQueryArguments(ctx, parameters)
		parameters.NoteShape(ctx, shape)
	} else {
		searchroutes.SearchTraceOf(ctx).NoteVectorSet(s.deps.Embedder.Identity())
		arguments = searchroutes.SearchMeaningQueryArguments(ctx, parameters, vector, s.deps.Embedder.Identity())
	}
	if waited {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(read.deadline))); err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
	}
	if parameters.Versions == nil {
		arguments = searchBM25StatementArguments(arguments, read)
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := searchroutes.ScanRows(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = read.broadened
	if s.searchScanned != nil {
		s.searchScanned(response)
	}
	response.Degraded = degraded
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func meaningStatementFor(statements *searchroutes.SearchStatements, project string, filled, filtered bool) (statement, shape string) {
	switch {
	case filtered:
		return statements.MeaningJoined, searchShapeMeaningJoined
	case project == "":
		return statements.MeaningEvery, searchShapeMeaningEvery
	case filled:
		return statements.MeaningScoped, searchShapeMeaningScoped
	default:
		return statements.MeaningJoined, searchShapeMeaningJoined
	}
}

func meaningStatementForSeveral(statements *searchroutes.SearchStatements, filled, filtered bool) (statement, shape string) {
	if filled && !filtered {
		return statements.MeaningSeveral, searchShapeMeaningScoped
	}
	return statements.MeaningSeveralJoined, searchShapeMeaningJoined
}

func meaningStatementAtACut(parameters searchroutes.SearchParameters, filled bool) (statement, shape string) {
	versions, ranksFirst := *parameters.Versions, parameters.RanksFirstAtACut()
	if parameters.Project != "" && filled {
		return searchroutes.SearchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.Kinds), searchShapeMeaningAsOfScoped
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.Kinds), searchShapeMeaningAsOf
}

func (s *server) embeddingProjectKeysFilled(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledSavepoint); err != nil {
		return false, err
	}
	var done bool
	_, err := tx.Exec(ctx, embeddingProjectKeysFilledLockWait)
	if err == nil {
		err = tx.QueryRow(ctx, embeddingProjectKeysFilledQuery).Scan(&done)
	}
	if endErr := endEmbeddingProjectKeysFilledRead(ctx, tx); endErr != nil {
		return false, errors.Join(endErr, err)
	}
	if err != nil {
		s.log().Warn("dispatch: a project-scoped meaning search could not read the embeddings project_key fill's progress, so it searched by each arm's own owner",
			"error", err)
		return false, nil
	}
	return done, nil
}

func endEmbeddingProjectKeysFilledRead(ctx context.Context, tx pgx.Tx) error {
	var refused *asof.RefusedError
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledUndo+"; "+embeddingProjectKeysFilledRelease); !errors.As(err, &refused) {
		return err
	}
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledUndo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, embeddingProjectKeysFilledRelease)
	return err
}

const (
	embeddingProjectKeysFilledSavepoint = `savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledUndo      = `rollback to savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledRelease   = `release savepoint embedding_project_keys_filled`
)

const embeddingProjectKeysFilledLockWait = `set local lock_timeout = '200ms'`

const embeddingProjectKeysFilledQuery = `select done from embeddings_project_key_backfill`

const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

func (s *server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	step := searchroutes.SearchTraceOf(ctx).Start(searchroutes.SearchStepEmbed)
	vector, reason, err := s.embedQueryBounded(ctx, q)
	step.EndEmbedding(reason)
	return vector, err
}

func (s *server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.clock().WithTimeout(ctx, searchroutes.SearchEmbedTimeout)
	defer cancel()
	vectors, err := s.deps.Embedder.Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

type queryEmbedding struct {
	trace    *searchroutes.SearchTrace
	step     int
	cancel   context.CancelFunc
	search   context.Context
	done     chan struct{}
	vector   []float32
	reason   string
	err      error
	us       int64
	recorded bool
	panicked any
}

func (s *server) startQueryEmbedding(ctx context.Context, q string) *queryEmbedding {
	trace := searchroutes.SearchTraceOf(ctx)
	embedding := &queryEmbedding{trace: trace, step: trace.ReserveEmbedding(), done: make(chan struct{}), search: ctx}
	ctx, embedding.cancel = context.WithCancel(ctx)
	started := time.Now()
	go func() {
		defer close(embedding.done)
		defer func() { embedding.panicked = recover() }()
		embedding.vector, embedding.reason, embedding.err = s.embedQueryBounded(ctx, q)
		embedding.us = time.Since(started).Microseconds()
	}()
	return embedding
}

func readyEmbedding(vector []float32) *queryEmbedding {
	return &queryEmbedding{vector: vector, recorded: true}
}

func (e *queryEmbedding) collect(deadline time.Time) (vector []float32, waited bool, err error) {
	if e.recorded {
		return e.vector, false, e.err
	}
	wait := e.trace.Start(searchroutes.SearchStepEmbedWait)
	outcome := searchroutes.SearchOutcomeOK
	select {
	case <-e.done:
	default:
		waited = true
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-e.done:
		case <-timer.C:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == searchroutes.SearchFallbackEmbedCancelled && e.search.Err() == nil {
				outcome, e.reason = searchroutes.SearchOutcomeTimedOut, searchroutes.SearchFallbackEmbedTimeout
				e.err = fmt.Errorf("embedding did not answer before %s of the search's bound was left: %w", searchroutes.SearchEmbedWaitReserve, e.err)
			}
		}
		timer.Stop()
	}
	e.cancel()
	e.trace.OutsideStatement(wait.End(outcome))
	e.record()
	e.trace.NoteEmbedding(e.us, e.reason)
	return e.vector, waited, e.err
}

func (e *queryEmbedding) unavailable() bool {
	return e.recorded && e.err != nil
}

func (e *queryEmbedding) finish() {
	if e.recorded {
		return
	}
	ended := false
	select {
	case <-e.done:
		ended = true
	default:
	}
	e.cancel()
	<-e.done
	e.record()
	if e.reason != "" && (ended || e.search.Err() != nil) {
		e.trace.NoteEmbedding(e.us, e.reason)
	}
}

func (e *queryEmbedding) record() {
	e.recorded = true
	if e.panicked != nil {
		panic(e.panicked)
	}
	e.trace.FillEmbedding(e.step, e.us, e.reason)
}

func firstTerm(query string) string {
	return searchroutes.ReadSearchQuery(query).FirstTerm()
}
