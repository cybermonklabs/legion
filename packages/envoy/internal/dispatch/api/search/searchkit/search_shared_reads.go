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
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	searchNearestParam = searchWordsParam + 1

	searchDocumentsAlone = SearchNoKind &^ (1 << searchDocumentKind)
)

type sharedReads struct {
	server     *core.Server
	parameters SearchParameters
	arguments  []any
	left       func() time.Duration

	mu        sync.Mutex
	reads     []core.SharedRead
	documents core.RankedWords
	nearest   json.RawMessage
	page      *store.PlannedStatement
	pageTx    pgx.Tx

	beside   pgx.Tx
	second   errgroup.Group
	panicked any
	stop     context.CancelFunc
}

func (s *Server) shareSearchReads(ctx, apart context.Context, snapshot string, parameters SearchParameters, embedding *QueryEmbedding, identity string, left func() time.Duration) (*sharedReads, error) {
	shared := &sharedReads{server: s.Server, parameters: parameters, left: left, stop: func() {}}
	handedOver := false
	defer func() {
		if !handedOver {
			shared.end(ctx)
		}
	}()
	trace := SearchTraceOf(ctx)
	step := trace.startRead(core.SearchStepSecondConn)
	outcome, err := shared.begin(apart, cmp.Or(s.SearchBesideWait, core.SearchBesideWait), snapshot)
	trace.outsideStatement(step.end(outcome))
	if outcome != core.SearchOutcomeOK {
		return nil, err
	}
	shared.arguments = searchMeaningQueryArguments(ctx, parameters, nil, identity)
	if parameters.Kinds&(1<<searchDocumentKind) == 0 {
		shared.reads = append(shared.reads, shared.readDocuments)
	}
	for _, kinds := range searchNearestParts(parameters.Kinds) {
		shared.reads = append(shared.reads, shared.nearestRead(kinds))
	}
	shared.reads = append(shared.reads, shared.planPage)
	apart, shared.stop = context.WithCancel(apart)
	shared.second.Go(func() error {
		defer func() { shared.panicked = recover() }()
		return shared.readOn(apart, shared.beside, func(ctx context.Context) ([]float32, error) {
			vector, err := embedding.vectorFor(ctx)
			if err != nil && !errors.Is(err, ctx.Err()) {
				return nil, core.ErrNoSearchVector
			}
			return vector, err
		})
	})
	handedOver = true
	return shared, nil
}

func (r *sharedReads) begin(ctx context.Context, wait time.Duration, snapshot string) (outcome string, err error) {
	acquire, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if r.beside, err = asof.BeginImportAtOnce(ctx, acquire, r.server.Deps.Store.Pool, snapshot); err == nil {
		err = Of(r.server).setSearchScanAtACut(ctx, r.beside, searchScanSettings(r.parameters.readScan(searchMeaningScan), r.left()))
	}
	switch {
	case err == nil:
		return core.SearchOutcomeOK, nil
	case ctx.Err() != nil:
		return SearchOutcomeCanceled, ctx.Err()
	case errors.Is(err, store.ErrAcquireWait), errors.Is(err, context.DeadlineExceeded):
		return core.SearchOutcomeTimedOut, nil
	default:
		slog.WarnContext(ctx, "dispatch search: a search at a past time got no second connection and reads on one", "error", err)
		return SearchOutcomeFailed, nil
	}
}

func (r *sharedReads) next() core.SharedRead {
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

func (r *sharedReads) readOn(ctx context.Context, tx pgx.Tx, vector core.SearchVector) error {
	for read := r.next(); read != nil; read = r.next() {
		if err := read(ctx, tx, vector); err != nil {
			r.keep(func() { r.reads = nil })
			return err
		}
	}
	return nil
}

func (r *sharedReads) plan(ctx context.Context, tx pgx.Tx, statement string, arguments []any, late ...int) (*store.PlannedStatement, error) {
	return r.server.Deps.Store.Pool.PlanTxStatement(ctx, tx, r.left(), statement, arguments, append(late, core.SearchTypedParams...)...)
}

func (r *sharedReads) run(ctx context.Context, planned *store.PlannedStatement, late ...any) (pgx.Rows, error) {
	for _, number := range core.SearchTypedParams {
		late = append(late, r.arguments[number-1])
	}
	return planned.Query(ctx, r.left(), late...)
}

func (r *sharedReads) readDocuments(ctx context.Context, tx pgx.Tx, _ core.SearchVector) error {
	documents, err := Of(r.server).rankWordsAtACut(ctx, tx, r.parameters, searchDocumentsAlone)
	r.keep(func() { r.documents = documents })
	return err
}

func (r *sharedReads) nearestRead(kinds []string) core.SharedRead {
	return func(ctx context.Context, tx pgx.Tx, vector core.SearchVector) error {
		scope := meaningEveryProject
		if r.parameters.Project != "" {
			scope = meaningOneProject
		}
		statement := searchAsOfNearestQuery(*r.parameters.Versions, scope, r.parameters.Kinds, kinds)
		planned, err := r.plan(ctx, tx, statement, r.arguments, core.SearchVectorParam)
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
		r.keep(func() { r.nearest = core.JoinedJSON(r.nearest, nearest) })
		return err
	}
}

func (r *sharedReads) planPage(ctx context.Context, tx pgx.Tx, _ core.SearchVector) error {
	page, err := r.plan(ctx, tx, searchAsOfHeldPageQuery(*r.parameters.Versions, r.parameters.Kinds),
		append(slices.Clone(r.arguments), nil, nil), searchWordsParam, searchNearestParam)
	r.keep(func() { r.page, r.pageTx = page, tx })
	return err
}

func (r *sharedReads) awaitSecond() error {
	err := r.second.Wait()
	if r.panicked != nil {
		panic(r.panicked)
	}
	return err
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

func (r *sharedReads) readPage(ctx context.Context, words core.RankedWords) (pgx.Rows, error) {
	return r.run(ctx, r.page, words.With(r.documents).Encoded(), r.nearest)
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
	if err := r.awaitSecond(); err != nil && !errors.Is(err, core.ErrNoSearchVector) && !errors.Is(err, context.Canceled) && !SearchStatementEnded(err) {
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
	return searchQOpener(core.SearchOwnKeysParam, true) + "text_versions as not materialized " + versions.SQL() + ",\n" +
		searchAsOfMeaningArms(searchAsOfLiteral(versions), scope, searchMeaningSeenParam, kinds.candidateKinds()) + `nearest as not materialized (
  select json_build_object(` + strings.Join(lists, ",") + `) as held
)
select held from nearest where ` + searchParam(core.SearchVectorParam) + ` is not null`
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
	return searchQOpener(core.SearchOwnKeysParam, true) + searchAsOfMeaningTexts(versions, true, kinds) + held.String() +
		searchAsOfMeaningPage(searchAsOfLiteral(versions), true, kinds.exclusion(), searchMeaningSeenParam, kinds.candidateKinds())
}
