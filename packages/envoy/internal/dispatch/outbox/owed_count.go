package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	owedCountWorkers = 4
	owedCountAcquire = 5 * time.Millisecond
)

type owedCountRange struct {
	first, last int64
	count       int64
}

type owedCountHelper struct {
	tx     pgx.Tx
	cancel context.CancelFunc
	stop   func() bool
}

func rollbackCountHelpers(helpers []owedCountHelper) error {
	var wait sync.WaitGroup
	errorsOf := make([]error, len(helpers))
	for index, helper := range helpers {
		if helper.tx == nil {
			continue
		}
		wait.Go(func() {
			cleanup, cancel := duty.LeaseCall()
			defer cancel()
			errorsOf[index] = helper.tx.Rollback(cleanup)
		})
	}
	wait.Wait()
	for _, helper := range helpers {
		if helper.stop != nil {
			helper.stop()
		}
		if helper.cancel != nil {
			helper.cancel()
		}
	}
	return errors.Join(errorsOf...)
}

func (r *owedReader) admitCountHelpers(ctx context.Context, count int) ([]owedCountHelper, bool, error) {
	helpers := make([]owedCountHelper, count)
	errorsOf := make([]error, count)
	var wait sync.WaitGroup
	for index := range helpers {
		wait.Go(func() {
			call, cancel := context.WithCancel(r.helpers[index])
			helpers[index].cancel = cancel
			helpers[index].stop = context.AfterFunc(ctx, cancel)
			acquire, stop := cmp.Or(r.deps.Clock, clock.Real()).WithTimeout(call, owedCountAcquire)
			defer stop()
			helpers[index].tx, errorsOf[index] = cmp.Or(r.deps.UnsentReads, r.deps.Store.Pool).BeginOptionalReadTx(call, acquire)
		})
	}
	wait.Wait()
	capacity := false
	var failed error
	for _, err := range errorsOf {
		var acquisition *store.OptionalReadAcquireError
		if errors.As(err, &acquisition) && ctx.Err() == nil {
			capacity = true
		} else {
			failed = errors.Join(failed, err)
		}
	}
	if failed != nil || capacity {
		cleanupErr := rollbackCountHelpers(helpers)
		return nil, capacity && failed == nil && cleanupErr == nil, errors.Join(failed, cleanupErr, ctx.Err())
	}
	return helpers, false, nil
}

func (r *owedReader) countRanges(ctx context.Context) ([]owedCountRange, error) {
	rows, err := r.tx.Query(ctx, `
		select min(id), max(id), count(*) from (
			select id, ntile(4) over (order by id) as part from events
			where published_at is null and (payload ->> 'pending') is distinct from 'true'
		) pending group by part order by part`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedCountRange, error) {
		var bounds owedCountRange
		err := row.Scan(&bounds.first, &bounds.last, &bounds.count)
		return bounds, err
	})
}

func countSnapshotID(snapshot string) bool {
	return snapshot != "" && strings.IndexFunc(snapshot, func(r rune) bool {
		return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '-')
	}) < 0
}

func countRemainingStatement(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 {
		return context.DeadlineExceeded
	}
	_, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(deadline)))
	return err
}

func (r *owedReader) parallelKinds(ctx context.Context, ranges []owedCountRange) (result map[string]unsentKind, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	helpers, capacity, err := r.admitCountHelpers(ctx, len(ranges)-1)
	if err != nil {
		return nil, fmt.Errorf("admit count snapshot readers: %w", err)
	}
	if capacity {
		return r.serialKinds(ctx)
	}
	defer func() {
		err = errors.Join(err, rollbackCountHelpers(helpers))
		if err != nil {
			result = nil
		}
	}()
	var snapshot string
	if err := r.tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
		return nil, fmt.Errorf("export the count snapshot: %w", err)
	}
	if !countSnapshotID(snapshot) {
		return nil, fmt.Errorf("the count snapshot has an invalid identifier")
	}
	results := make([]map[string]unsentKind, len(ranges))
	errorsOf := make([]error, len(ranges))
	var workers sync.WaitGroup
	for index, bounds := range ranges {
		workers.Go(func() {
			reader := *r
			reader.counting, reader.bounded = true, true
			reader.first, reader.last = bounds.first, bounds.last
			if index > 0 {
				reader.tx = helpers[index-1].tx
				if _, err := reader.tx.Exec(ctx, "set transaction snapshot "+store.QuoteLiteral(snapshot)); err != nil {
					errorsOf[index] = fmt.Errorf("import the count snapshot: %w", err)
					cancel()
					return
				}
			}
			reader.deps.snapshot = reader.tx
			if err := countRemainingStatement(ctx, reader.tx); err != nil {
				errorsOf[index] = err
				cancel()
				return
			}
			results[index], errorsOf[index] = reader.eventKinds(ctx)
			if errorsOf[index] == nil && index == 0 {
				errorsOf[index] = reader.addPendingKinds(ctx, results[index])
			}
			if errorsOf[index] != nil {
				cancel()
			}
		})
	}
	workers.Wait()
	if err := errors.Join(append(errorsOf, ctx.Err())...); err != nil {
		return nil, err
	}
	result = map[string]unsentKind{}
	for _, kinds := range results {
		for name, kind := range kinds {
			result[name] = result[name].with(kind.count, kind.since)
		}
	}
	return result, nil
}

func (r *owedReader) eventKinds(ctx context.Context) (map[string]unsentKind, error) {
	kinds := map[string]unsentKind{}
	if err := r.each(ctx, owedReadPage, func(owed owedEvent) bool {
		var counted []string
		for _, to := range owed.destinations {
			if !slices.Contains(counted, to.Kind) {
				counted = append(counted, to.Kind)
				kinds[to.Kind] = kinds[to.Kind].with(1, owed.event.event.CreatedAt)
			}
		}
		return true
	}); err != nil {
		return nil, err
	}
	return kinds, nil
}

func (r *owedReader) serialKinds(ctx context.Context) (map[string]unsentKind, error) {
	r.counting = true
	kinds, err := r.eventKinds(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.addPendingKinds(ctx, kinds); err != nil {
		return nil, err
	}
	return kinds, nil
}
