package searchkit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchTextParam    = 1
	searchTermParam    = 4
	searchVectorParam  = 9
	searchOwnKeysParam = 12
	searchNearestParam = searchWordsParam + 1

	searchKeywordOwnKeysParam = 9

	searchBesideWait = 10 * time.Millisecond

	searchDocumentsAlone = SearchNoKind &^ (1 << searchDocumentKind)
)

var (
	searchTypedParams        = []int{searchTextParam, searchTermParam, searchOwnKeysParam}
	searchKeywordTypedParams = []int{searchTextParam, searchTermParam, searchKeywordOwnKeysParam}
)

var errNoSearchVector = errors.New("no vector came for the search's text")

type sharedReads struct {
	server     *Server
	parameters SearchParameters
	arguments  []any
	typed      []int
	scan       []string
	heldPage   func(versions store.TextVersions, kinds SearchKinds) string
	held       []int
	left       func() time.Duration

	mu        sync.Mutex
	reads     []sharedRead
	documents rankedWords
	nearest   json.RawMessage
	page      *store.PlannedStatement
	pageTx    pgx.Tx

	beside   pgx.Tx
	second   duty.Work
	failed   error
	panicked any
	stop     context.CancelFunc
}

type (
	searchVector func(context.Context) ([]float32, error)
	sharedRead   func(ctx context.Context, tx pgx.Tx, vector searchVector) error
)

func (s *Server) shareSearchReads(ctx, apart context.Context, snapshot string, parameters SearchParameters, embedding *QueryEmbedding, identity string, left func() time.Duration) (*sharedReads, error) {
	shared := &sharedReads{server: s, parameters: parameters, left: left, arguments: searchMeaningQueryArguments(ctx, parameters, nil, identity),
		typed: searchTypedParams, scan: searchMeaningScan, heldPage: searchAsOfHeldPageQuery, held: []int{searchWordsParam, searchNearestParam}}
	if parameters.Kinds&(1<<searchDocumentKind) == 0 {
		shared.reads = append(shared.reads, shared.readDocuments)
	}
	for _, kinds := range searchNearestParts(parameters.Kinds) {
		shared.reads = append(shared.reads, shared.nearestRead(kinds))
	}
	shared.reads = append(shared.reads, shared.planPage)
	return shared.open(ctx, apart, snapshot, func(ctx context.Context) ([]float32, error) {
		vector, err := embedding.vectorFor(ctx)
		if err != nil && !errors.Is(err, ctx.Err()) {
			return nil, errNoSearchVector
		}
		return vector, err
	})
}

func (s *Server) shareKeywordReads(ctx, apart context.Context, snapshot string, parameters SearchParameters, arguments []any, left func() time.Duration) (*sharedReads, error) {
	shared := &sharedReads{server: s, parameters: parameters, left: left, arguments: arguments,
		typed: searchKeywordTypedParams, scan: searchSharedKeywordScan(left()), heldPage: searchAsOfHeldKeywordQuery, held: []int{searchKeywordWordsParam}}
	shared.reads = []sharedRead{shared.readDocuments, shared.planPage}
	return shared.open(ctx, apart, snapshot, nil)
}

func (r *sharedReads) open(ctx, apart context.Context, snapshot string, vector searchVector) (*sharedReads, error) {
	r.stop = func() {}
	handedOver := false
	defer func() {
		if !handedOver {
			r.end(ctx)
		}
	}()
	trace := SearchTraceOf(ctx)
	step := trace.startRead(SearchStepSecondConn)
	outcome, err := r.begin(apart, cmp.Or(r.server.SearchBesideWait, searchBesideWait), snapshot)
	trace.outsideStatement(step.end(outcome))
	if outcome != core.SearchOutcomeOK {
		return nil, err
	}
	apart, r.stop = context.WithCancel(apart)
	r.second.Go(func() {
		defer func() { r.panicked = recover() }()
		r.failed = r.readOn(apart, r.beside, vector)
	})
	handedOver = true
	return r, nil
}

func (r *sharedReads) begin(ctx context.Context, wait time.Duration, snapshot string) (outcome string, err error) {
	acquire, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if r.beside, err = asof.BeginImportAtOnce(ctx, acquire, r.server.Deps.Store.Pool, snapshot); err == nil {
		err = r.server.setSearchScanAtACut(ctx, r.beside, searchScanSettings(r.scan, r.left()))
	}
	switch {
	case err == nil:
		return core.SearchOutcomeOK, nil
	case ctx.Err() != nil:
		return core.SearchOutcomeCanceled, ctx.Err()
	case errors.Is(err, store.ErrAcquireWait), errors.Is(err, context.DeadlineExceeded):
		return core.SearchOutcomeTimedOut, nil
	default:
		slog.WarnContext(ctx, "dispatch search: a search at a past time got no second connection and reads on one", "error", err)
		return core.SearchOutcomeFailed, nil
	}
}

func (r *sharedReads) next() sharedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reads) == 0 {
		return nil
	}
	read := r.reads[0]
	r.reads = r.reads[1:]
	return read
}

func (r *sharedReads) keep(result func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result()
}

func (r *sharedReads) readOn(ctx context.Context, tx pgx.Tx, vector searchVector) error {
	for read := r.next(); read != nil; read = r.next() {
		if err := read(ctx, tx, vector); err != nil {
			r.keep(func() { r.reads = nil })
			return err
		}
	}
	return nil
}

func (r *sharedReads) plan(ctx context.Context, tx pgx.Tx, statement string, arguments []any, late ...int) (*store.PlannedStatement, error) {
	return r.server.Deps.Store.Pool.PlanTxStatement(ctx, tx, r.left(), statement, arguments, slices.Concat(late, r.typed)...)
}

func (r *sharedReads) run(ctx context.Context, planned *store.PlannedStatement, late ...any) (pgx.Rows, error) {
	late = slices.Clone(late)
	for _, number := range r.typed {
		late = append(late, r.arguments[number-1])
	}
	return planned.Query(ctx, r.left(), late...)
}

func (r *sharedReads) readDocuments(ctx context.Context, tx pgx.Tx, _ searchVector) error {
	documents, err := r.server.rankWordsAtACut(ctx, tx, r.parameters, searchDocumentsAlone)
	r.keep(func() { r.documents = documents })
	return err
}

func (r *sharedReads) nearestRead(kinds []string) sharedRead {
	return func(ctx context.Context, tx pgx.Tx, vector searchVector) error {
		scope := meaningEveryProject
		if r.parameters.Project != "" {
			scope = meaningOneProject
		}
		statement := searchAsOfNearestQuery(*r.parameters.Versions, scope, r.parameters.Kinds, kinds)
		planned, err := r.plan(ctx, tx, statement, r.arguments, searchVectorParam)
		if err != nil {
			return err
		}
		found, err := vector(ctx)
		if err != nil {
			return err
		}
		rows, err := r.run(ctx, planned, embed.Literal(found))
		if err != nil {
			return err
		}
		nearest, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[json.RawMessage])
		r.keep(func() { r.nearest = joinedJSON(r.nearest, nearest) })
		return err
	}
}

func (r *sharedReads) planPage(ctx context.Context, tx pgx.Tx, _ searchVector) error {
	page, err := r.plan(ctx, tx, r.heldPage(*r.parameters.Versions, r.parameters.Kinds),
		slices.Concat(r.arguments, make([]any, len(r.held))), r.held...)
	r.keep(func() { r.page, r.pageTx = page, tx })
	return err
}

func (r *sharedReads) awaitSecond() error {
	r.second.Wait()
	if r.panicked != nil {
		panic(r.panicked)
	}
	return r.failed
}

func (r *sharedReads) join(ctx context.Context, own pgx.Tx) (page pgx.Tx, err error) {
	if err := r.awaitSecond(); err != nil {
		return own, err
	}
	unused := r.beside
	if r.pageTx == r.beside {
		unused = own
	}
	if err := store.RollbackDetached(ctx, unused); err != nil {
		slog.WarnContext(ctx, "dispatch search: a search at a past time did not end the connection that its page does not need", "error", err)
	}
	return r.pageTx, nil
}

func (r *sharedReads) readPage(ctx context.Context, words rankedWords) (pgx.Rows, error) {
	held := []any{words.with(r.documents).encoded(), r.nearest}
	return r.run(ctx, r.page, held[:len(r.held)]...)
}

func (r *sharedReads) end(ctx context.Context) {
	if r.beside == nil {
		return
	}
	defer func() {
		store.RollbackDetached(ctx, r.beside)
		r.beside = nil
	}()
	r.stop()
	if err := r.awaitSecond(); err != nil && !errors.Is(err, errNoSearchVector) && !errors.Is(err, context.Canceled) && !SearchStatementEnded(err) {
		slog.WarnContext(ctx, "dispatch search: the second connection of a search at a past time failed", "error", err)
	}
}

func searchNearestParts(kinds SearchKinds) [][]string {
	var messages, others []string
	for index, kind := range SearchIndexedKinds {
		switch {
		case (kinds.candidateKinds()|searchMeaningUnindexedKinds)&(1<<index) != 0:
		case index == searchMessageKind:
			messages = append(messages, kind)
		default:
			others = append(others, kind)
		}
	}
	return slices.DeleteFunc([][]string{messages, others}, func(part []string) bool { return len(part) == 0 })
}

func searchAsOfNearestQuery(versions store.TextVersions, scope meaningProjectScope, kinds SearchKinds, read []string) string {
	lists := make([]string, len(read))
	for at, kind := range read {
		lists[at] = `
         '` + kind + `', (select coalesce(json_agg(n), '[]') from (select * from meaning_` + kind + ` found(` + meaningArmColumnNames + `)) n)`
	}
	return searchQOpener(searchOwnKeysParam, true) + "text_versions as not materialized " + versions.SQL() + ",\n" +
		searchAsOfMeaningArms(searchAsOfLiteral(versions), scope, searchMeaningSeenParam, kinds.candidateKinds()) + `nearest as not materialized (
  select json_build_object(` + strings.Join(lists, ",") + `) as held
)
select held from nearest where ` + searchParam(searchVectorParam) + ` is not null`
}

func searchAsOfHeldPageQuery(versions store.TextVersions, kinds SearchKinds) string {
	var held strings.Builder
	for _, read := range searchNearestParts(kinds) {
		for _, kind := range read {
			held.WriteString("meaning_" + kind + ` as (
  select n.* from json_to_recordset(` + searchParam(searchNearestParam) + `::json->'` + kind + `') as n(` + meaningArmColumns + `)
),
`)
		}
	}
	return searchQOpener(searchOwnKeysParam, true) + searchAsOfMeaningTexts(versions, true, kinds) + held.String() +
		searchAsOfMeaningPage(searchAsOfLiteral(versions), true, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}
