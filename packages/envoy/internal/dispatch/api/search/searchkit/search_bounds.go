package searchkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchMeaningScan = []string{
	searchClientConnectionCheck,
	searchIndexCacheOff,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
	core.SearchCustomPlans,
}

var searchKeywordScan = []string{
	searchClientConnectionCheck,
	searchIndexCacheOff,
}

const searchIndexCacheOff = `set local pg_textsearch.memtable_cache_enabled = off`

const SearchStatementBound = dispatchsettings.SearchStatementLimit

const SearchStatementBoundForAPI = SearchStatementBound

func (s *Server) StatementBound() time.Duration {
	return cmp.Or(s.SearchBound, SearchStatementBoundForAPI)
}

const SearchTimeoutFallbackBudget = time.Second

const searchKeywordBudgetAtACut = 6 * time.Second

func (s *Server) SearchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := cmp.Or(s.CutStatementBound, s.StatementBound())
	keyword = cmp.Or(s.SearchCutKeywordBudget, searchKeywordBudgetAtACut)
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

func (s *Server) SearchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.SearchBoundsAtACut()
	}
	return s.StatementBound(), s.searchFallbackAllowance()
}

func (s *Server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.SearchFallbackBudget, SearchTimeoutFallbackBudget)
}

const SearchClientConnectionCheckInterval = time.Second

var searchClientConnectionCheck = `set local client_connection_check_interval = '` + SearchClientConnectionCheckInterval.String() + `'`

func SearchStatementEnded(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || errors.Is(err, errSearchOutOfTime)
}

var ErrSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

var errSearchOutOfTime = errors.New("the search's time ran out between two of its statements")

type EndedSearchStatement struct {
	Bound time.Duration `json:"-" dispatch:"private"`
	err   error
}

func (e *EndedSearchStatement) Error() string { return e.err.Error() }
func (e *EndedSearchStatement) Unwrap() error { return e.err }

func SearchEndedAt(err error, bound time.Duration) error {
	if !SearchStatementEnded(err) {
		return err
	}
	return &EndedSearchStatement{Bound: bound, err: err}
}

func SearchFailed(ctx context.Context, err error) error {
	ended := store.ReadCancellation(ctx, err)
	if errors.Is(err, errSearchOutOfTime) {
		ended = store.TimedOut
		if ctx.Err() != nil {
			ended = store.CallerLeft
		}
	}
	switch ended {
	case store.TimedOut:
		return fmt.Errorf("dispatch search: %w: %w", ErrSearchTimedOut, err)
	case store.CallerLeft:
		return fmt.Errorf("dispatch search: %w: %w", ctx.Err(), err)
	default:
		return err
	}
}

func searchWithinBound(ctx context.Context, parameters SearchParameters, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !parameters.boundClock().Now().Before(deadline) {
		return errSearchOutOfTime
	}
	return nil
}

func setSearchRemainingBound(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, statementLimit time.Duration) error {
	if err := searchWithinBound(ctx, parameters, deadline); err != nil {
		return err
	}
	left := deadline.Sub(parameters.boundClock().Now())
	if statementLimit > 0 {
		left = min(left, statementLimit)
	}
	_, err := tx.Exec(ctx, store.StatementTimeoutSetting(left))
	return err
}

func (s *Server) SearchSpan(ctx context.Context) time.Duration {
	meaning, fallback := s.SearchBounds(ctx)
	return meaning + fallback
}

func (s *Server) StartSearch(ctx context.Context, parameters SearchParameters) (SearchParameters, error) {
	if parameters.Clock == nil {
		parameters.Clock = s.Clock()
	}
	if !parameters.Deadline.IsZero() {
		return parameters, nil
	}
	if _, atCut := asof.CutFrom(ctx); !atCut && parameters.Versions == nil {
		if err := s.DrainSearchItemsBeforeSearch(ctx); err != nil {
			return parameters, err
		}
	}
	now := parameters.Clock.Now()
	if deadline, set := ctx.Deadline(); set {
		parameters.Deadline = now.Add(time.Until(deadline))
	} else {
		parameters.Deadline = now.Add(s.SearchSpan(ctx))
	}
	return parameters, nil
}

func (s *Server) BeginMeaningScan(ctx context.Context) (pgx.Tx, searchSeen, error) {
	bound, _ := s.SearchBounds(ctx)
	return s.beginSearchScan(ctx, searchMeaningScan, bound, true)
}

func (s *Server) BeginKeywordRead(ctx context.Context, parameters SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.BeginSearchScan(ctx, parameters.readScan(searchKeywordScan), bound)
}

func (s *Server) BeginMeaningRead(ctx context.Context, parameters SearchParameters, bound time.Duration) (pgx.Tx, searchSeen, error) {
	return s.beginSearchScan(ctx, append(slices.Clip(parameters.readScan(searchMeaningScan)), store.AllowIdleSetting(bound)), bound, true)
}

func (p SearchParameters) readScan(scan []string) []string {
	if p.Versions != nil {
		return scan
	}
	if p.builtin {
		return append(slices.Clip(scan), core.SearchCustomPlans)
	}
	return append(slices.Clip(scan), searchBM25ReadPlanSettings)
}

func (p SearchParameters) countScan() (set, reset []string) {
	switch {
	case p.countsAuthorFirst() && p.builtin:
		return searchAuthorCountScan, []string{searchCountWorkMemReset}
	case p.countsAuthorFirst():
		return searchAuthorCountScan, searchAuthorCountReset
	case p.lists == SearchOneKeywordList:
		set, reset = []string{core.SearchCustomPlans}, []string{core.SearchDefaultPlans}
		if p.namesProjects() {
			set, reset = append(set, searchCountWorkMem), append(reset, searchCountWorkMemReset)
		}
		return set, reset
	case p.namesProjects():
		return []string{searchCountWorkMem}, []string{searchCountWorkMemReset}
	}
	return nil, nil
}

const searchCountWorkMemSize = "16MB"

const (
	searchCountWorkMem      = `set local work_mem = '` + searchCountWorkMemSize + `'`
	searchCountWorkMemReset = `set local work_mem to default`
)

func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

func (s *Server) setSearchScanAtACut(ctx context.Context, tx pgx.Tx, settings []string, seen *searchSeen) error {
	batch := &pgx.Batch{}
	for _, setting := range settings {
		if setting != searchIndexCacheOff {
			batch.Queue(setting)
		}
	}
	if seen != nil {
		queueSearchSeen(batch, seen)
	}
	err := s.SendInOneTrip(ctx, tx, batch).Close()
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
	}
	return err
}

func (s *Server) BeginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	tx, _, err := s.beginSearchScan(ctx, scan, bound, false)
	return tx, err
}

func (s *Server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration, seeing bool) (pgx.Tx, searchSeen, error) {
	settings := searchScanSettings(scan, bound)
	tx, err := s.StoreOf(ctx).Pool.Snapshot(ctx)
	if err != nil {
		return nil, searchSeen{}, err
	}
	var seen *searchSeen
	if seeing && store.RunsAsRequest(tx) {
		seen = &searchSeen{}
	}
	read := func() searchSeen {
		if seen == nil {
			return searchSeen{}
		}
		return *seen
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		if err := s.setSearchScanAtACut(ctx, tx, settings, seen); err != nil {
			return nil, searchSeen{}, err
		}
		return tx, read(), nil
	}
	if seen == nil {
		_, err = tx.Exec(ctx, strings.Join(settings, "; "))
	} else {
		batch := &pgx.Batch{}
		for _, setting := range settings {
			for _, one := range strings.Split(setting, ";") {
				if one = strings.TrimSpace(one); one != "" {
					batch.Queue(one)
				}
			}
		}
		queueSearchSeen(batch, seen)
		err = tx.SendBatch(ctx, batch).Close()
	}
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, searchSeen{}, err
	}
	return tx, read(), nil
}
