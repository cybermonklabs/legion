package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SearchPlanRequest names a search of the present as GET /api/v2/search-results takes it, by a
// caller who sees every project and draws no display trees, with no project, filter or date, at
// the default limit and offset 0.
type SearchPlanRequest struct {
	Words string
	// Kind is "" for every kind, or one of issue, document, comment, ask and message.
	Kind         string
	KeywordsOnly bool
	// Vector is the query embedding the meaning statement binds, and nil for KeywordsOnly.
	Vector []float32
	// Embedder is the identity of the embedder that made Vector, which the meaning statement binds
	// as the model of the vectors it reads, and "" for KeywordsOnly.
	Embedder string
	// MeaningVectorArms is whether the server whose search this explains has its meaning arms on
	// (DISPATCH_MEANING_VECTOR_ARMS=on). Where it does, the search's arms run as its meaning queue,
	// every arm once the meaning_vectors fill is done and the document and comment arms before it,
	// and this explains each item; where it does not, the issue, ask and message arms read every
	// project exactly from embeddings in the one statement and the document and comment arms do not
	// run, as before the fill.
	MeaningVectorArms bool
}

// SearchPlan is the statement such a search sends and its executed plan.
type SearchPlan struct {
	// Shape is the shape the search's record names (search_records.shape).
	Shape string
	// Settings are the settings the search's transaction opens with, in the order it sets them. Its
	// BM25 read then sets its own plan settings back and bounds the rest of the transaction to what
	// the read left of the bound (readBM25), in ExplainSearch's transaction as in the search's.
	Settings  []string
	Statement string
	Arguments []any
	// Plan is EXPLAIN (ANALYZE, FORMAT JSON) of Statement with Arguments.
	Plan json.RawMessage
	// Items is each item of the search's meaning queue in the order it ran on one connection, the
	// candidate statements last (meaningQueue), where its arms run as one.
	Items []SearchPlanItem
}

// SearchPlanItem is one item of a search's meaning queue: its kind (walk, exact, short, none or
// candidates), its graph kind and project, the settings its batch sets before it as name = value,
// its statement and arguments, and EXPLAIN (ANALYZE, FORMAT JSON) of it under those settings.
type SearchPlanItem struct {
	Kind      string
	Graph     string
	Project   string
	Settings  []string
	Statement string
	Arguments []any
	Plan      json.RawMessage
}

// SearchPlanBeginner opens the transaction ExplainSearch runs in, as a pool or a connection does.
type SearchPlanBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// errSearchPlanNoStatement is ExplainSearch's refusal of words the search answers with no
// statement (runSearch).
var errSearchPlanNoStatement = errors.New("explain a search: its words give Postgres no lexeme and name no issue, so the search sends no statement")

// ExplainSearch answers the statement the search request names sends, the arguments it binds, the
// settings its transaction opens with and the shape its record names, with EXPLAIN (ANALYZE,
// FORMAT JSON) of that statement as Postgres executes it, and of each item of its meaning queue. It
// is for a reader outside the server process, such as a production check, that reads the plans of
// what a search ran: the statements' texts and their arguments are built here by the search's own
// code, so the reader copies neither.
//
// In one REPEATABLE READ, READ ONLY transaction on db, as the search's own is (presentSearchTx),
// rolled back at the end, it makes the reads the search makes before its statement, Postgres's
// reading of the words (readSearchEngine) and the issues they name by key (searchOwnIssueKeys),
// then sets the settings the search's transaction sets, runs the search's BM25 read and its capped
// count (countBM25), runs its meaning queue on that one transaction, as a search whose helpers have
// no connection runs it, explaining each item under its batch's settings, and explains the page
// with their answers bound; a read-only login serves. Words that give Postgres no lexeme and name
// no issue are refused, since the search answers them with no statement. A search of documents, of
// comments or of both sends the meaning statement explained here while a meaning slot is free, and
// the keyword statement, which KeywordsOnly explains, while every slot is held.
//
// Its arms take the search's test of the switch and the fill (meaningQueueArms): with
// request.MeaningVectorArms off, or before the fill, the issue, ask and message arms read every
// project exactly from embeddings in the page. The statement is the one a server whose search
// indexes are all built sends: a search answered degraded indexes_building reads around the
// missing ones in another statement (searchParameters.statements). The plans are the ones Postgres
// makes for these arguments.
func ExplainSearch(ctx context.Context, db SearchPlanBeginner, request SearchPlanRequest) (SearchPlan, error) {
	parameters, err := searchPlanParameters(request)
	if err != nil {
		return SearchPlan{}, err
	}
	tx, err := db.BeginTx(ctx, presentSearchTx)
	if err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: begin its transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: %w", err)
	}
	parameters.engine = &engine
	keys, err := searchOwnIssueKeysOn(ctx, tx, parameters.text, parameters.numberScope())
	if err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: read the issues its words name: %w", err)
	}
	parameters.ownKeys = keys
	if len(keys) == 0 && engine.nodes == 0 {
		return SearchPlan{}, errSearchPlanNoStatement
	}
	// A server with no test's seams runs the queue, on this transaction alone.
	explaining := &server{}
	filled := false
	var arms []*meaningVectorArmKind
	if !request.KeywordsOnly {
		if filled, err = store.ReadMeaningVectorsFillDone(ctx, tx); err != nil {
			return SearchPlan{}, fmt.Errorf("explain a search: %w", err)
		}
		parameters.meaningVectorsBeforeFill = !filled || !request.MeaningVectorArms
		arms = meaningQueueArms(parameters, request.MeaningVectorArms, filled)
	}
	statements := parameters.statements()
	var plan SearchPlan
	var scan []string
	if request.KeywordsOnly {
		scan, plan.Statement, plan.Shape = searchKeywordScan, statements.keyword, searchShapeKeyword
		plan.Arguments = searchQueryArguments(ctx, parameters)
	} else {
		// A search of every project, narrowed by no filter, reads no fill progress (runMeaningSearch).
		scan = searchMeaningScan
		forms := &statements.searchMeaningForms
		if len(arms) > 0 {
			forms = statements.vectors
			if filled {
				forms = statements.bound
			}
		}
		plan.Statement, plan.Shape = meaningStatementFor(forms, "", false, false)
		if len(arms) > 0 {
			plan.Shape += searchShapeVectors
		}
		plan.Arguments = searchMeaningQueryArguments(ctx, parameters, request.Vector, request.Embedder)
	}
	// A search of the present's settings: its scan's, then what the search adds to it, after its
	// bound (searchParameters.readScan, searchScanSettings), sent in one statement as
	// beginSearchScan sends them.
	plan.Settings = searchScanSettings(parameters.readScan(scan), SearchStatementBound)
	if _, err := tx.Exec(ctx, strings.Join(plan.Settings, "; ")); err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: set its transaction's settings: %w", err)
	}
	deadline := parameters.boundClock().Now().Add(SearchStatementBound)
	read, err := readBM25By(ctx, tx, parameters, deadline)
	if err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: run its BM25 read: %w", err)
	}
	if read, err = countBM25(ctx, tx, parameters, read); err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: run its capped count: %w", err)
	}
	plan.Arguments = searchBM25StatementArguments(plan.Arguments, read)
	if !request.KeywordsOnly {
		var queue *meaningQueue
		if len(arms) > 0 {
			queue = explaining.newMeaningQueue(parameters, arms, meaningVectorReadProjects(parameters), meaningVectorReadsNoProject(parameters), deadline, request.Embedder, nil)
			queue.explain = true
			if err := queue.join(ctx, tx, request.Vector); err != nil {
				return SearchPlan{}, fmt.Errorf("explain a search: run its meaning queue: %w", err)
			}
			plan.Items = queue.plans
		}
		inline, err := meaningInlineReach(ctx, tx, parameters, queue, filled)
		if err != nil {
			return SearchPlan{}, fmt.Errorf("explain a search: %w", err)
		}
		plan.Arguments = searchMeaningUnreadBound(plan.Statement, meaningPageBindings(plan.Arguments, queue, false, filled, inline))
	}
	var explained []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) "+plan.Statement, plan.Arguments...).Scan(&explained); err != nil {
		return SearchPlan{}, fmt.Errorf("explain a search: explain its statement: %w", err)
	}
	plan.Plan = explained
	return plan, nil
}

// searchPlanParameters is the search request names, as searchParametersV2 reads one, by the
// server's own reader, which sees every project (model.ServerReader); or the refusal of a request
// whose search the route would not take, or whose statement binds no such value.
func searchPlanParameters(request SearchPlanRequest) (searchParameters, error) {
	text := strings.TrimSpace(request.Words)
	if problem := searchTextProblem(text); problem != nil {
		return searchParameters{}, fmt.Errorf("explain a search: %w", problem)
	}
	var kinds searchKinds
	if request.Kind != "" {
		asked, ok := parseSearchKinds([]string{request.Kind})
		if !ok {
			return searchParameters{}, fmt.Errorf("explain a search: kind %q is none of %s", request.Kind, strings.Join(searchIndexedKinds[:], ", "))
		}
		kinds = asked
	}
	switch {
	case request.KeywordsOnly && (request.Vector != nil || request.Embedder != ""):
		return searchParameters{}, errors.New("explain a search: a search by keywords alone binds no vector and no embedder")
	case !request.KeywordsOnly && (len(request.Vector) == 0 || request.Embedder == ""):
		return searchParameters{}, errors.New("explain a search: a search by meaning binds a vector and the identity of the embedder that made it")
	}
	reading := readSearchQuery(text)
	return searchParameters{
		text: text, kinds: kinds, limit: searchDefaultLimit, keywordsOnly: request.KeywordsOnly, reading: &reading,
		who: model.ServerReader.Recorded(), viewer: *model.ServerViewer,
	}, nil
}
