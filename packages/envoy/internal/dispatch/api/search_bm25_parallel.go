package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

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

var searchKindGroups = [...]searchKinds{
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
	ctx           context.Context
	marks         [KeywordSearchConnections - 1]context.Context
	deadline      time.Time
	snapshot      string
	asked, opened int
	wanted        bool
	held          atomic.Int64
}

func (s *server) prepareSearchKindRead(ctx context.Context, p searchParameters, deadline time.Time) *searchKindRead {
	if s.deps.KeywordHelperConnections < KeywordSearchConnections-1 || p.versions != nil || p.builtin || p.filtered() ||
		p.missingIndexes.Has(searchBM25Index) || p.engine != nil && p.engine.conditions != "" || len(searchWideKindParts(p)) == 0 {
		return nil
	}
	group, groupCtx := errgroup.WithContext(ctx)
	r := &searchKindRead{s: s, group: group, ctx: groupCtx, deadline: deadline}
	for i := range r.marks {
		mark, err := poolguard.ForConcurrentRead(groupCtx)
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
		if held+int64(len(r.marks)) > int64(r.s.deps.KeywordHelperConnections) {
			return false
		}
		if r.s.keywordHelpersHeld.CompareAndSwap(held, held+int64(len(r.marks))) {
			return true
		}
	}
}

type searchKindRows struct {
	lists, kinds, ids []string
	written           []time.Time
	first, second     []pgtype.Float8
}

func readSearchKindPart(ctx context.Context, conn meaningConn, part searchKindPart, p searchParameters, engine searchEngine, deadline time.Time) (searchKindRows, error) {
	var answer searchKindRows
	if _, err := conn.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(p.boundClock().Now()))); err != nil {
		return answer, err
	}
	rows, err := conn.Query(ctx, part.sql, searchBM25ReadArguments(p, engine, part.names)...)
	if err != nil {
		return answer, err
	}
	defer rows.Close()
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var first, second pgtype.Float8
		if err := rows.Scan(&list, &kind, &id, &written, &first, &second); err != nil {
			return searchKindRows{}, err
		}
		answer.lists = append(answer.lists, list)
		answer.kinds = append(answer.kinds, kind)
		answer.ids = append(answer.ids, id)
		answer.written = append(answer.written, written)
		answer.first = append(answer.first, first)
		answer.second = append(answer.second, second)
	}
	return answer, rows.Err()
}

const searchKindMergeSQL = `select list, kind, id, written_at
  from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::float8[], $6::float8[])
       as parts(list, kind, id, written_at, first, second)
 order by list, first, second, written_at desc, kind, id`

func (r *searchKindRead) run(ctx context.Context, tx pgx.Tx, p searchParameters, engine searchEngine) (answer searchBM25Read, split bool, err error) {
	r.wanted = true
	if !r.take() {
		return answer, false, nil
	}
	defer r.s.keywordHelpersHeld.Add(-int64(len(r.marks)))
	left := r.deadline.Sub(p.boundClock().Now())
	if r.snapshot == "" {
		batch := &pgx.Batch{}
		batch.Queue(store.AllowIdleSetting(left))
		batch.Queue(meaningArmsExportSQL)
		results := tx.SendBatch(ctx, batch)
		if _, err = results.Exec(); err == nil {
			err = results.QueryRow().Scan(&r.snapshot)
		}
		if closed := results.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return answer, false, err
		}
	}
	parts := searchWideKindParts(p)
	var connections [KeywordSearchConnections - 1]meaningConn
	var releases [KeywordSearchConnections - 1]func()
	var opening sync.WaitGroup
	r.asked += len(r.marks)
	for i, mark := range r.marks {
		opening.Add(1)
		go func() {
			defer opening.Done()
			open := searchHelperOpen{clock: p.boundClock(), held: &r.held, wait: meaningArmsAcquireWait,
				settings: append(searchScanSettings(p.readScan(searchKeywordScan), r.deadline.Sub(p.boundClock().Now())), store.AllowIdleSetting(left)),
				rewrite:  r.s.beforeKeywordHelperOpen}
			connections[i], releases[i], _ = open.open(mark, r.s.deps.Store.Pool, r.snapshot)
		}()
	}
	opening.Wait()
	for _, conn := range connections {
		if conn != nil {
			r.opened++
		}
	}
	if r.opened != len(connections) {
		for _, release := range releases {
			if release != nil {
				release()
			}
		}
		return answer, false, ctx.Err()
	}
	answers := make([]searchKindRows, len(parts))
	panics := make([]any, len(parts))
	for i, conn := range connections {
		r.group.Go(func() (err error) {
			defer releases[i]()
			defer func() {
				if value := recover(); value != nil {
					panics[i+1], err = value, context.Canceled
				}
			}()
			answers[i+1], err = readSearchKindPart(r.marks[i], conn, parts[i+1], p, engine, r.deadline)
			return err
		})
	}
	r.group.Go(func() (err error) {
		defer func() {
			if value := recover(); value != nil {
				panics[0], err = value, context.Canceled
			}
		}()
		answers[0], err = readSearchKindPart(r.ctx, tx, parts[0], p, engine, r.deadline)
		return err
	})
	err = r.group.Wait()
	for _, value := range panics {
		if value != nil {
			panic(value)
		}
	}
	if err != nil {
		return answer, true, err
	}
	total := 0
	for _, rows := range answers {
		total += len(rows.ids)
	}
	merged := searchKindRows{
		lists: make([]string, 0, total), kinds: make([]string, 0, total), ids: make([]string, 0, total),
		written: make([]time.Time, 0, total), first: make([]pgtype.Float8, 0, total), second: make([]pgtype.Float8, 0, total),
	}
	for _, rows := range answers {
		merged.lists = append(merged.lists, rows.lists...)
		merged.kinds = append(merged.kinds, rows.kinds...)
		merged.ids = append(merged.ids, rows.ids...)
		merged.written = append(merged.written, rows.written...)
		merged.first = append(merged.first, rows.first...)
		merged.second = append(merged.second, rows.second...)
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(r.deadline.Sub(p.boundClock().Now()))); err != nil {
		return answer, true, err
	}
	rows, err := tx.Query(ctx, searchKindMergeSQL, merged.lists, merged.kinds, merged.ids, merged.written, merged.first, merged.second)
	if err != nil {
		return answer, true, err
	}
	answer, err = scanBM25Read(rows, engine)
	return answer, true, err
}

func (r *searchKindRead) record(ctx context.Context, err error) {
	if r == nil || !r.wanted {
		return
	}
	if trace := searchTraceOf(ctx); trace != nil {
		trace.steps = append(trace.steps, searchStep{Name: "bm25_helpers", Outcome: searchOutcome(ctx, searchFailed(ctx, err)),
			US: time.Duration(r.held.Load()).Microseconds(), Helpers: &searchHelpers{Asked: r.asked, Opened: r.opened}})
	}
}
