package searchkit

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	SearchDefaultLimit = 20
	SearchMaxLimit     = 50

	searchFusionK       = 60
	searchKeywordWeight = 1.0
	searchMeaningWeight = 0.4
	searchOwnKeyLead    = 1.0

	searchHitRankChars     = 65536
	searchEmbedTimeout     = 3 * time.Second
	searchEmbedWaitReserve = 1700 * time.Millisecond
	searchEmbedBudget      = 900 * time.Millisecond
	searchMeaningFloor     = 0.25
	headlineOptions        = "MaxWords=24, MinWords=12, MaxFragments=1"
	searchWindowCandidates = 10 * contracts.SearchKindDepth
)

//carry:part search_scope.go

//carry:part search_filters.go

//carry:part search_kinds.go

//carry:part search_filters.go

//carry:part search_page.go

//carry:part search_filters.go

//carry:part search_scope.go

//carry:part search_kinds.go

//carry:part search_statements.go

//carry:part search_page.go

//carry:part search_bounds.go

//carry:part search_reads.go

//carry:part search_bounds.go

//carry:part search_meaning_page.go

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

const searchShapeVectors = "+vectors"

const searchFallbackKeyword = searchShapeKeyword

func (p SearchParameters) noteShape(ctx context.Context, shape string) {
	SearchTraceOf(ctx).noteShape(shape)
	if p.LogKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.LogKey, shape)
}

func (s *Server) RunSearch(ctx context.Context, origin searchorigin.Origin, parameters SearchParameters) (displaymodel.SearchResponse, error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters, err := s.StartSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	trace := SearchTraceOf(ctx)
	if trace == nil {
		trace = NewSearchTrace()
		ctx = WithSearchTrace(ctx, trace)
		defer func() {
			trace.TotalUS = time.Since(trace.Started).Microseconds()
			s.StoreSearchRecord(ctx, trace)
		}()
	}
	trace.take(origin, parameters)
	response, err := s.runSearchStages(ctx, trace, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	if err := s.readAfterPage(ctx, s.SearchReads(parameters).afterPage(), parameters, response.Results); err != nil {
		err = SearchFailed(ctx, SearchEndedAt(err, s.SearchSpan(ctx)))
		trace.fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

func (s *Server) runSearchStages(ctx context.Context, trace *SearchTrace, parameters SearchParameters) (response displaymodel.SearchResponse, err error) {
	reads := s.SearchReads(parameters)
	defer func() {
		err = s.searchReadFailed(ctx, err)
		trace.settle(ctx, response, err)
	}()
	if parameters.namesProjects() && len(parameters.readableProjects()) == 0 {
		return parameters.findNothing(ctx), nil
	}
	step := trace.start(searchStepKeys)
	keys, _ := searchKeyForms(parameters.Text)
	named, answered, err := s.searchIssueKey(ctx, parameters, keys)
	if key := parameters.onlyKey(keys); key != "" {
		named, answered, err = s.searchReferences(ctx, parameters, key, &step)
	}
	step.endWith(ctx, err)
	if answered || err != nil {
		return named, err
	}
	if parameters.Versions == nil {
		indexStep := trace.start(searchStepIndexes)
		read, err := s.searchRead(ctx, reads)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		parameters.builtin, parameters.missingIndexes = read.Builtin, read.Missing
		parameters.lists, parameters.wideRows, parameters.lookedRows = s.searchKeywordLists(ctx, read), s.KeywordListWideRows, s.KeywordListLookedRows
		parameters.liveMean, parameters.conditionStops = s.Deps.SearchLiveMean, s.Deps.SearchConditionStops
		if read.Missing.LeavesOut() {
			indexStep.end(contracts.SearchDegradedIndexesBuilding)
		}
		if parameters.Engine == nil {
			engine, err := s.ReadSearchEngineOf(ctx, reads, parameters)
			if err != nil {
				return displaymodel.SearchResponse{}, err
			}
			parameters.Engine = &engine
		}
	}
	parameters.rerank = s.searchMayRerank(parameters) && !parameters.Engine.keysAlone
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', " + searchWebsearchText + "))"
		var nodes int
		step := trace.start(searchStepNumnode)
		if parameters.Versions == nil {
			nodes = parameters.Engine.nodes
		} else {
			var lexemes bool
			err = reads.QueryRow(ctx,
				nodesSQL+", exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				parameters.Text, parameters.queryReading().words).Scan(&nodes, &lexemes)
			parameters.stopWordsOnly = !lexemes
		}
		step.endWith(ctx, err)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if nodes == 0 {
			if parameters.rerank {
				skipSearchRerank(ctx)
			}
			return parameters.findNothing(ctx), nil
		}
	}
	page, err := s.runSearchPath(ctx, trace, parameters)
	if err != nil || !parameters.rerank {
		return page.SearchResponse, err
	}
	if page.keysAlone {
		page.cut(parameters)
		return page.SearchResponse, nil
	}
	reranking := s.Deps.SearchReranking
	reranking.Timeout = min(reranking.Timeout, reads.left()-searchAfterPageBound)
	if err := finishRerankPage(ctx, reranking, parameters, &page); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return page.SearchResponse, nil
}

func (s *Server) runSearchPath(ctx context.Context, trace *SearchTrace, parameters SearchParameters) (searchPage, error) {
	run := s.runKeywordOnlyDegraded
	busy := false
	switch {
	case parameters.KeywordsOnly:
		run = s.runKeywordsOnly
	case parameters.wordsAloneAtACut():
		run = s.runKeywordsOnly
	case s.Deps.Embedder == nil:
		trace.noteNoEmbedder()
	default:
		slots := s.MeaningSearchSlots()
		held := true
		switch {
		case parameters.WaitForMeaning:
			if err := slots.WaitForAnswerer(ctx); err != nil {
				return searchPage{}, err
			}
		case !parameters.Kinds.hasMeaningArm() && !s.meaningVectorFormArmsRun(ctx, s.SearchReads(parameters), parameters):
			if !slots.TryInteractive() {
				held = false
				run = s.runKeywordsOnly
			}
		case !slots.TryInteractive():
			step := trace.start(searchStepMeaningSlot)
			err := slots.WaitInteractive(ctx, s.MeaningSlotWaitBound())
			switch {
			case errors.Is(err, core.ErrMeaningSlotsBusy):
				step.end(core.SearchOutcomeTimedOut)
				busy, held = true, false
				run = s.runKeywordBusy
			case err != nil:
				step.endWith(ctx, err)
				return searchPage{}, err
			default:
				step.end(core.SearchOutcomeOK)
			}
		}
		if held {
			defer slots.Release()
			embedding := s.startQueryEmbedding(ctx, parameters)
			defer embedding.finish()
			run = func(ctx context.Context, parameters SearchParameters) (searchPage, error) {
				return s.runMeaningSearchWithFallback(ctx, parameters, embedding)
			}
		}
	}
	trace.startStatement(searchStepStatement)
	page, err := run(ctx, parameters)
	if err != nil {
		err = SearchFailed(ctx, err)
	}
	trace.endStatement(ctx, err)
	if err != nil {
		return searchPage{}, err
	}
	if busy && page.Total == 0 {
		return searchPage{}, searchBusyError()
	}
	if parameters.missingIndexes.LeavesOut() && page.Degraded == "" {
		page.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	return page, nil
}

func answersByKeywords(ctx context.Context, err error) bool {
	var lost *lostMeaningTransaction
	return errors.As(err, &lost) || errors.Is(SearchFailed(ctx, err), ErrSearchTimedOut)
}

func (s *Server) searchMayRerank(parameters SearchParameters) bool {
	reranking := s.Deps.SearchReranking
	return reranking.Client != nil && (parameters.RerankAsked || reranking.EverySearch) && !parameters.KeywordsOnly &&
		parameters.Versions == nil && parameters.Offset < SearchRerankDepth && !parameters.listsWordsFirst()
}

func (s *Server) runMeaningSearchWithFallback(ctx context.Context, parameters SearchParameters, embedding *QueryEmbedding) (searchPage, error) {
	started := time.Now()
	response, err := s.RunMeaningSearch(ctx, parameters, embedding)
	if !answersByKeywords(ctx, err) || embedding.unavailable() {
		return response, err
	}

	_, budget := s.SearchBounds(ctx)
	fallbackCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := fallbackCtx.Deadline()
	bound := time.Until(deadline)
	shape := logMeaningStatementEnded(ctx, parameters, err)
	if bound < time.Millisecond {
		return searchPage{}, err
	}
	if parameters.LogKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := SearchTraceOf(ctx)
	trace.endStatement(ctx, SearchFailed(ctx, err))
	fallback := trace.start(searchStepKeywordFallback)
	response, fallbackErr := s.RunKeywordSearch(fallbackCtx, parameters, bound)
	outcome := searchKeywordFallbackOutcome(ctx, fallbackCtx, fallbackErr)
	fallback.end(outcome)
	trace.noteMeaningTimeout()
	if outcome == core.SearchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", fallbackErr, "search_key", parameters.LogKey, "search_shape", shape)
	}
	if fallbackErr != nil || !response.holdsCallersPage(parameters) {
		return searchPage{}, err
	}
	response.Degraded = contracts.SearchDegradedMeaningTimeout
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func logMeaningStatementEnded(ctx context.Context, parameters SearchParameters, err error) string {
	shape := ""
	if parameters.LogKey != "" {
		shape = accesslog.SearchShape(ctx)
	}
	slog.WarnContext(ctx, "dispatch search: meaning statement ended", "error", err, "search_key", parameters.LogKey, "search_shape", shape)
	return shape
}

func (s *Server) runKeywordOnlyDegraded(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *Server) runKeywordBusy(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

func (s *Server) runKeywordFallback(ctx context.Context, parameters SearchParameters, shape string) (searchPage, error) {
	parameters.noteShape(ctx, shape)
	response, err := s.RunKeywordSearch(ctx, parameters, s.StatementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

func (s *Server) runKeywordsOnly(ctx context.Context, parameters SearchParameters) (searchPage, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearchOn(ctx, parameters, s.StatementBound(), parameters.sharesItsWordsAtACut())
}

func (s *Server) RunKeywordSearch(ctx context.Context, parameters SearchParameters, bound time.Duration) (searchPage, error) {
	return s.runKeywordSearchOn(ctx, parameters, bound, false)
}

func (s *Server) runKeywordSearchOn(ctx context.Context, parameters SearchParameters, bound time.Duration, beside bool) (searchPage, error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return searchPage{}, err
	}
	apart := ctx
	if beside {
		var err error
		if apart, err = poolguard.ForConcurrentRead(ctx); err != nil {
			return searchPage{}, err
		}
	}
	started := time.Now()
	tx, snapshot, err := s.beginKeywordSearch(ctx, parameters, bound, beside)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters, err = s.searchReaderIn(ctx, tx, parameters); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	keysAlone, err := parameters.keysAloneReadable(ctx, tx)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	trace := SearchTraceOf(ctx)
	clock := parameters.boundClock()
	outcome := func(err error) string { return searchOutcome(ctx, SearchFailed(ctx, SearchEndedAt(err, bound))) }
	statement := parameters.keywordStatement()
	arguments := searchQueryArguments(ctx, parameters)
	var read searchBM25Read
	if parameters.Versions == nil {
		step := SearchTraceOf(ctx).startRead(searchStepBM25Read)
		read, err = readBM25(ctx, tx, parameters, bound)
		step.finishRead(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
		arguments = searchBM25StatementArguments(arguments, parameters.beforeCount(read), s.Deps.SearchAddedIssues)
	}
	var words rankedWords
	var shared *sharedReads
	if snapshot != "" {
		until := clock.Now().Add(bound)
		if shared, err = s.shareKeywordReads(ctx, apart, snapshot, parameters, arguments, func() time.Duration { return until.Sub(clock.Now()) }); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	if shared != nil {
		defer shared.end(ctx)
		step := trace.startRead(SearchStepWordsRead)
		words, err = s.rankWordsAtACut(ctx, tx, parameters, parameters.Kinds|1<<searchDocumentKind)
		step.finishRead(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), "")
		if err == nil {
			err = shared.readOn(ctx, tx, nil)
		}
		if err == nil {
			tx, err = shared.join(ctx, tx)
		}
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	pageStarted := clock.Now()
	var rows pgx.Rows
	switch {
	case shared != nil:
		rows, err = shared.readPage(ctx, words)
	case parameters.Versions != nil:
		rows, err = s.queryAtACut(ctx, tx, bound, statement, arguments)
	default:
		rows, err = querySearchPage(ctx, tx, parameters, read, statement, arguments, 0)
	}
	if err != nil {
		trace.recordPart(searchStepPage, clock.Now().Sub(pageStarted), outcome(err))
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := scanSearchPage(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees, parameters.rerank)
	rows.Close()
	trace.recordPart(searchStepPage, clock.Now().Sub(pageStarted), outcome(err))
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response.Query.Broadened, response.Query.WordsLeftOut, response.keysAlone = read.broadened, read.engine.leftOut, keysAlone
	if err := countAfterPage(ctx, tx, parameters, read, &response, outcome); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func (p SearchParameters) keywordStatement() string {
	if p.wordsAloneAtACut() && !p.KeywordsOnly {
		return searchAsOfKeywordQuery(*p.Versions, p.ranksFirstAtACut(), p.Kinds, true)
	}
	if p.Versions != nil {
		return searchAsOfQuery(*p.Versions, p.ranksFirstAtACut(), p.Kinds)
	}
	statements := p.pageStatements()
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		return statements.keywordSeveralUntil
	case several:
		return statements.keywordSeveral
	case until:
		return statements.keywordUntil
	}
	return statements.keyword
}

func (s *Server) RunMeaningSearch(ctx context.Context, parameters SearchParameters, embedding *QueryEmbedding) (response searchPage, err error) {
	if err := requireSearchViewer(parameters.Viewer); err != nil {
		return searchPage{}, err
	}
	apart, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	bound, keywordBound := s.SearchBounds(ctx)
	boundClock := parameters.boundClock()
	deadline := boundClock.Now().Add(bound)
	fill := core.FillNotDone
	if parameters.Versions == nil {
		fills := searchReads{pool: s.Deps.Store.Pool, deadline: deadline, clock: boundClock}.within(core.FillRecordReadBound)
		fill = s.meaningVectorArmsFill(ctx, fills, parameters.VectorArms)
	}
	var queueArms []*meaningVectorArmKind
	if fill != core.FillNotDone {
		queueArms = meaningQueueArms(parameters, s.meaningVectorArms(parameters.VectorArms))
	}
	var marks []context.Context
	if len(queueArms) > 0 {
		marks = s.meaningHelperMarks(ctx, parameters)
	}
	ranksFirst := parameters.Versions != nil && parameters.ranksFirstAtACut()
	remaining := func() time.Duration { return deadline.Sub(boundClock.Now()) }
	tx, snapshot, err := s.beginMeaningSearch(ctx, parameters, remaining, len(marks) > 0 || ranksFirst)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters, err = s.searchReaderIn(ctx, tx, parameters); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	keysAlone, err := parameters.keysAloneReadable(ctx, tx)
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	outcome := func(err error) string { return searchOutcome(ctx, SearchFailed(ctx, SearchEndedAt(err, bound))) }
	identity := s.Deps.Embedder.Identity()
	var statement, shape string
	var read searchBM25Read
	var queue *meaningQueue
	if parameters.Versions != nil {
		shape = meaningShapeAtACut(parameters)
	} else {
		filtered := parameters.filtered()
		set := parameters.pageStatements()
		statements := &set.searchMeaningForms
		if len(queueArms) > 0 {
			statements = set.bound
			queue = s.newMeaningQueue(parameters, queueArms, meaningVectorReadProjects(parameters), deadline, identity)
		}
		several := parameters.projectScope() == searchSeveralProjects
		statement, shape = meaningStatementFor(statements, parameters.Project, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filtered)
		}
		if parameters.Until != nil {
			statement, shape = statements.meaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.meaningSeveralJoinedUntil
			}
		}
	}
	if queue != nil {
		queue.fillUnread = fill == core.FillUnread
		shape += searchShapeVectors
		defer func() {
			queue.stop()
			queue.recordHelpers(SearchTraceOf(ctx), outcome(err))
		}()
	}
	parameters.noteShape(ctx, shape)
	if queue != nil && snapshot != "" {
		queue.startHelpers(marks, snapshot, embedding)
	}
	embeddedBy := deadline.Add(-searchEmbedWaitReserve)
	var words rankedWords
	var shared *sharedReads
	if ranksFirst {
		kinds, until := parameters.Kinds, deadline
		if snapshot != "" {
			left := func() time.Duration { return cmp.Or(s.MeaningStatementBound, until.Sub(boundClock.Now())) }
			if shared, err = s.shareSearchReads(ctx, apart, snapshot, parameters, embedding, identity, left); err != nil {
				return searchPage{}, SearchEndedAt(err, bound)
			}
		}
		if shared != nil {
			defer shared.end(ctx)
			kinds |= 1 << searchDocumentKind
		}
		step := SearchTraceOf(ctx).startRead(SearchStepWordsRead)
		words, err = s.rankWordsAtACut(ctx, tx, parameters, kinds)
		step.finishRead(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), "")
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	if shared != nil {
		err := shared.readOn(ctx, tx, func(context.Context) ([]float32, error) {
			if vector, _, err := embedding.collect(embeddedBy); err == nil {
				return vector, nil
			}
			return nil, errNoSearchVector
		})
		if err != nil && !errors.Is(err, errNoSearchVector) {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	if parameters.Versions == nil {
		step := SearchTraceOf(ctx).startRead(searchStepBM25Read)
		read, err = readBM25By(ctx, tx, parameters, deadline, searchBM25ReadPlanReset+"; "+core.SearchCustomPlans)
		step.finishRead(ctx, SearchFailed(ctx, SearchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	degraded := ""
	var arguments []any
	vector, waited, err := embedding.collect(embeddedBy)
	meaning := err == nil
	if !meaning {
		if shared != nil {
			shared.end(ctx)
			if _, err := tx.Exec(ctx, core.SearchCustomPlans); err != nil {
				return searchPage{}, SearchEndedAt(err, bound)
			}
		}
		slog.Warn(searchEmbeddingUnavailableLine, "error", err)
		statement, shape, degraded = parameters.keywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
		arguments = searchQueryArguments(ctx, parameters)
		parameters.noteShape(ctx, shape)
		if parameters.Versions != nil {
			bound, deadline = bound+keywordBound, deadline.Add(keywordBound)
		}
	} else {
		SearchTraceOf(ctx).noteVectorSet(identity)
		if shared == nil {
			arguments = searchMeaningQueryArguments(ctx, parameters, vector, identity)
			if parameters.Versions != nil {
				statement, _ = meaningStatementAtACut(parameters)
			}
			if ranksFirst {
				arguments = append(arguments, words.encoded())
			}
		}
		if queue != nil {
			joined := boundClock.Now()
			err := queue.join(ctx, tx, vector)
			queue.recordRounds(SearchTraceOf(ctx), joined, outcome(err))
			if err != nil {
				return searchPage{}, SearchEndedAt(err, bound)
			}
		}
	}
	if parameters.Versions == nil {
		arguments = searchBM25StatementArguments(arguments, parameters.beforeCount(read), s.Deps.SearchAddedIssues)
	}
	if meaning && queue != nil {
		arguments = searchMeaningUnreadBound(statement, meaningPageBindings(arguments, queue))
	}
	if meaning && shared != nil {
		if tx, err = shared.join(ctx, tx); err != nil {
			return searchPage{}, SearchEndedAt(err, bound)
		}
	}
	pageStarted := boundClock.Now()
	left := deadline.Sub(pageStarted)
	if meaning && s.MeaningStatementBound > 0 {
		left = s.MeaningStatementBound
	}
	var rows pgx.Rows
	switch {
	case meaning && shared != nil:
		rows, err = shared.readPage(ctx, words)
	case parameters.Versions != nil:
		rows, err = s.queryAtACut(ctx, tx, left, statement, arguments)
	default:
		var statementLimit time.Duration
		if meaning {
			statementLimit = s.MeaningStatementBound
		}
		if waited || queue != nil || statementLimit > 0 {
			if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(left)); err != nil {
				return searchPage{}, SearchEndedAt(err, bound)
			}
		}
		rows, err = querySearchPage(ctx, tx, parameters, read, statement, arguments, statementLimit)
	}
	if err != nil {
		SearchTraceOf(ctx).recordPart(searchStepPage, boundClock.Now().Sub(pageStarted), outcome(err))
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response, err = scanSearchPage(rows, parameters.Text, parameters.Limit, parameters.Offset, parameters.Trees, parameters.rerank)
	rows.Close()
	SearchTraceOf(ctx).recordPart(searchStepPage, boundClock.Now().Sub(pageStarted), outcome(err))
	if err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	response.Query.Broadened, response.Query.WordsLeftOut, response.keysAlone = read.broadened, read.engine.leftOut, keysAlone
	s.Hooks.AfterSearchScan(response.SearchResponse)
	if err := countAfterPage(ctx, tx, parameters, read, &response, outcome); err != nil {
		return searchPage{}, SearchEndedAt(err, bound)
	}
	if meaning && queue != nil {
		queue.markMoved(ctx, tx)
		for _, cause := range queue.degraded() {
			degraded = contracts.SearchDegradedMeaningPartial
			SearchTraceOf(ctx).noteDegraded(contracts.SearchDegradedMeaningPartial, cause)
		}
	}
	response.Degraded = degraded
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func (s *Server) queryAtACut(ctx context.Context, tx pgx.Tx, bound time.Duration, statement string, arguments []any) (pgx.Rows, error) {
	batch := &pgx.Batch{}
	batch.Queue(store.StatementTimeoutSetting(bound))
	batch.Queue(statement, arguments...)
	results := s.SendInOneTrip(ctx, tx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, err
	}
	return &searchReadRows{Rows: rows, results: results}, nil
}

func meaningPageBindings(arguments []any, queue *meaningQueue) []any {
	arguments = append(arguments, meaningVectorBindings(queue.reach())...)
	return append(append(arguments, true), queue.answers(meaningVectorArmKinds)...)
}

func meaningStatementFor(statements *searchMeaningForms, project string, filtered bool) (statement, shape string) {
	switch {
	case filtered:
		return statements.meaningJoined, searchShapeMeaningJoined
	case project == "":
		return statements.meaningEvery, searchShapeMeaningEvery
	default:
		return statements.meaningScoped, searchShapeMeaningScoped
	}
}

func meaningStatementForSeveral(statements *searchMeaningForms, filtered bool) (statement, shape string) {
	if filtered {
		return statements.meaningSeveralJoined, searchShapeMeaningJoined
	}
	return statements.meaningSeveral, searchShapeMeaningScoped
}

func meaningShapeAtACut(parameters SearchParameters) string {
	if parameters.Project != "" {
		return searchShapeMeaningAsOfScoped
	}
	return searchShapeMeaningAsOf
}

func meaningStatementAtACut(parameters SearchParameters) (statement, shape string) {
	versions, ranksFirst, shape := *parameters.Versions, parameters.ranksFirstAtACut(), meaningShapeAtACut(parameters)
	if parameters.Project != "" {
		return searchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.Kinds), shape
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.Kinds), shape
}

//carry:part search_rows.go

//carry:part query_embedding.go

//carry:part search_rows.go
