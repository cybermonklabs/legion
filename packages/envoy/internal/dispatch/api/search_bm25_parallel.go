package api

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const searchKindHelpers = KeywordSearchConnections - 1

type searchKindPart struct {
	sql   string
	names bool
}

type searchKindPartsKey struct {
	projects searchProjectScope
	kinds    searchKinds
	missing  store.SearchIndexSet
}

var searchKindPartsCache sync.Map

var searchKindGroups = [KeywordSearchConnections]searchKinds{
	searchNoKind &^ (1<<searchIssueKind | 1<<searchDocumentKind),
	searchNoKind &^ (1<<searchCommentKind | 1<<searchMessageKind),
	searchNoKind &^ (1 << searchAskKind),
}

func searchWideKindParts(p searchParameters) []searchKindPart {
	key := searchKindPartsKey{p.projectScope(), p.kinds.candidateKinds(), p.missingIndexes}
	if cached, ok := searchKindPartsCache.Load(key); ok {
		return cached.([]searchKindPart)
	}
	parts := make([]searchKindPart, 0, len(searchKindGroups))
	for _, group := range searchKindGroups {
		if key.kinds|group == searchNoKind {
			return nil
		}
		sql, names := searchBM25ReadPartSQL(key.projects, searchSince, key.kinds, key.missing, searchBM25Wide, searchBM25ProductionDepths, group)
		parts = append(parts, searchKindPart{sql, names})
	}
	cached, _ := searchKindPartsCache.LoadOrStore(key, parts)
	return cached.([]searchKindPart)
}

type searchKindRead struct {
	s             *server
	group         *errgroup.Group
	own           context.Context
	marks         [searchKindHelpers]context.Context
	deadline      time.Time
	snapshot      string
	wanted        bool
	asked, opened int
	held          atomic.Int64
}

func (s *server) prepareSearchKindRead(ctx context.Context, p searchParameters, deadline time.Time) *searchKindRead {
	if s.deps.KeywordHelperConnections < searchKindHelpers || p.versions != nil || p.builtin || p.filtered() ||
		p.missingIndexes.Has(searchBM25Index) || p.engine != nil && p.engine.conditions != "" || len(searchWideKindParts(p)) == 0 {
		return nil
	}
	group, own := errgroup.WithContext(ctx)
	r := &searchKindRead{s: s, group: group, own: own, deadline: deadline}
	for i := range r.marks {
		mark, err := poolguard.ForConcurrentRead(own)
		if err != nil {
			_ = group.Wait()
			return nil
		}
		r.marks[i] = mark
	}
	return r
}

func (r *searchKindRead) close() {
	if r != nil {
		_ = r.group.Wait()
	}
}

func (r *searchKindRead) take() bool {
	for {
		held := r.s.keywordHelpersHeld.Load()
		if held+searchKindHelpers > int64(r.s.deps.KeywordHelperConnections) {
			return false
		}
		if r.s.keywordHelpersHeld.CompareAndSwap(held, held+searchKindHelpers) {
			return true
		}
	}
}

func (r *searchKindRead) run(ctx context.Context, tx pgx.Tx, p searchParameters, engine searchEngine) (answer searchBM25Read, split bool, err error) {
	r.wanted = true
	if !r.take() {
		return answer, false, nil
	}
	defer r.s.keywordHelpersHeld.Add(-searchKindHelpers)
	left := r.deadline.Sub(p.boundClock().Now())
	if r.snapshot == "" {
		if err := r.export(ctx, tx, left); err != nil {
			return answer, false, err
		}
	}
	helpers, releases, opened := r.openHelpers(p, left)
	if !opened {
		return answer, false, ctx.Err()
	}
	parts, err := r.readParts(tx, helpers, releases, p, engine)
	if err != nil {
		return answer, true, err
	}
	rows, err := tx.Query(ctx, searchKindMergeSQL, parts.lists, parts.kinds, parts.ids, parts.written, parts.first, parts.second)
	if err != nil {
		return answer, true, err
	}
	answer, err = scanBM25Read(rows, engine)
	return answer, true, err
}

func (r *searchKindRead) export(ctx context.Context, tx pgx.Tx, left time.Duration) error {
	batch := &pgx.Batch{}
	batch.Queue(store.AllowIdleSetting(left))
	batch.Queue(meaningArmsExportSQL)
	results := tx.SendBatch(ctx, batch)
	_, err := results.Exec()
	if err == nil {
		err = results.QueryRow().Scan(&r.snapshot)
	}
	return cmp.Or(err, results.Close())
}

func (r *searchKindRead) openHelpers(p searchParameters, left time.Duration) (helpers [searchKindHelpers]meaningConn, releases [searchKindHelpers]func(), opened bool) {
	open := searchHelperOpen{
		clock: p.boundClock(), held: &r.held,
		settings: append(searchScanSettings(p.readScan(searchKeywordScan), left), store.AllowIdleSetting(left)),
		wait:     cmp.Or(r.s.meaningArmsAcquire, meaningArmsAcquireWait), rewrite: r.s.beforeKeywordHelperOpen,
	}
	r.asked = len(r.marks)
	var opening sync.WaitGroup
	for i, mark := range r.marks {
		opening.Go(func() { helpers[i], releases[i], _ = open.open(mark, r.s.deps.Store.Pool, r.snapshot) })
	}
	opening.Wait()
	for _, release := range releases {
		if release != nil {
			r.opened++
		}
	}
	if r.opened == len(releases) {
		return helpers, releases, true
	}
	for _, release := range releases {
		if release != nil {
			release()
		}
	}
	return helpers, releases, false
}

type searchKindRows struct {
	lists, kinds, ids []string
	written           []time.Time
	first, second     []pgtype.Float8
}

func (r *searchKindRead) readParts(tx pgx.Tx, helpers [searchKindHelpers]meaningConn, releases [searchKindHelpers]func(), p searchParameters, engine searchEngine) (searchKindRows, error) {
	parts := searchWideKindParts(p)
	var rows [KeywordSearchConnections]searchKindRows
	var panicked [KeywordSearchConnections]any
	read := func(i int, ctx context.Context, conn meaningConn, release func()) {
		r.group.Go(func() (err error) {
			defer release()
			defer func() {
				if value := recover(); value != nil {
					panicked[i], err = value, context.Canceled
				}
			}()
			rows[i], err = readSearchKindPart(ctx, conn, parts[i], p, engine)
			return err
		})
	}
	read(0, r.own, tx, func() {})
	for i, helper := range helpers {
		read(i+1, r.marks[i], helper, releases[i])
	}
	err := r.group.Wait()
	for _, value := range panicked {
		if value != nil {
			panic(value)
		}
	}
	if err != nil {
		return searchKindRows{}, err
	}
	return searchKindRows{
		lists:   slices.Concat(rows[0].lists, rows[1].lists, rows[2].lists),
		kinds:   slices.Concat(rows[0].kinds, rows[1].kinds, rows[2].kinds),
		ids:     slices.Concat(rows[0].ids, rows[1].ids, rows[2].ids),
		written: slices.Concat(rows[0].written, rows[1].written, rows[2].written),
		first:   slices.Concat(rows[0].first, rows[1].first, rows[2].first),
		second:  slices.Concat(rows[0].second, rows[1].second, rows[2].second),
	}, nil
}

func readSearchKindPart(ctx context.Context, conn meaningConn, part searchKindPart, p searchParameters, engine searchEngine) (searchKindRows, error) {
	rows, err := conn.Query(ctx, part.sql, searchBM25ReadArguments(p, engine, part.names)...)
	if err != nil {
		return searchKindRows{}, err
	}
	defer rows.Close()
	var answer searchKindRows
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var first, second pgtype.Float8
		if err := rows.Scan(&list, &kind, &id, &written, &first, &second); err != nil {
			return searchKindRows{}, err
		}
		answer.lists, answer.kinds, answer.ids = append(answer.lists, list), append(answer.kinds, kind), append(answer.ids, id)
		answer.written = append(answer.written, written)
		answer.first, answer.second = append(answer.first, first), append(answer.second, second)
	}
	return answer, rows.Err()
}

const searchKindMergeSQL = `select list, kind, id, written_at
  from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::float8[], $6::float8[])
       as parts(list, kind, id, written_at, first, second)
 ` + searchBM25ReadOrder

func (r *searchKindRead) record(ctx context.Context, err error) {
	if r == nil || !r.wanted {
		return
	}
	if trace := searchTraceOf(ctx); trace != nil {
		trace.steps = append(trace.steps, searchStep{Name: searchStepKeywordHelpers, Outcome: searchOutcome(ctx, searchFailed(ctx, err)),
			US: time.Duration(r.held.Load()).Microseconds(), Helpers: &searchHelpers{Asked: r.asked, Opened: r.opened}})
	}
}
