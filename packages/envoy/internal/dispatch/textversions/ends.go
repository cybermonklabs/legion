package textversions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	endsItems    = 200
	endsVersions = 1000
)

const (
	writingEndsMessage = "dispatch: the keyword fill is writing the ends of the versions stored before them"
	wroteEndsMessage   = "dispatch: the keyword fill wrote the ends of the versions stored before them"
)

const (
	endsItemsQuery = `
	select v.kind, v.id, count(*) as versions
	  from public.search_text_versions v
	 where (v.kind, v.id) > ($1, $2)
	 group by v.kind, v.id
	having count(*) > 1
	 order by v.kind, v.id
	 limit $3`
	writeEndsQuery    = `select public.search_text_versions_end($1, $2)`
	recordEndsWritten = `update public.search_text_versions_fill set ends_written = true where id = 1`
)

type itemKey struct{ Kind, ID string }

type endsPass struct {
	done            bool
	after           itemKey
	batches         int
	items           int
	rows            int64
	began, loggedAt time.Time
}

type endsResult struct {
	reset, done bool
	last        itemKey
	items       int
	rows        int64
	took        time.Duration
}

func (r *runner) ends(held context.Context, pass *endsPass, until time.Time) (fillFirst bool, err error) {
	f := r.fill
	for !pass.done {
		if f.pause != nil {
			if err := f.pause(held); err != nil {
				return false, err
			}
		}
		started := f.clock.Now()
		if pass.batches == 0 {
			pass.began, pass.loggedAt = started, started
		}
		result, err := f.endsBatch(held, pass.after)
		if err != nil {
			if !errors.Is(err, duty.ErrHoldLost) {
				if rested := f.rest(held, f.clock.Now().Sub(started)); rested != nil {
					return false, rested
				}
			}
			return false, err
		}
		if result.reset {
			return false, nil
		}
		pass.done, pass.after = result.done, result.last
		pass.batches++
		pass.items += result.items
		pass.rows += result.rows
		r.logEnds(pass)
		if fillFirst, err := r.restThenFill(held, result.took, until); fillFirst || err != nil {
			return fillFirst, err
		}
	}
	return false, nil
}

func (r *runner) logEnds(pass *endsPass) {
	now, message := r.fill.clock.Now(), writingEndsMessage
	if pass.done {
		message = wroteEndsMessage
	}
	if pass.items == 0 || !pass.done && now.Sub(pass.loggedAt) < progressEvery {
		return
	}
	pass.loggedAt = now
	r.fill.logger.Info(message, "batches", pass.batches, "items", pass.items, "rows", pass.rows,
		"ends_ms", now.Sub(pass.began).Milliseconds())
}

func (f *filler) endsBatch(ctx context.Context, after itemKey) (endsResult, error) {
	started := f.clock.Now()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: begin a batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sweepBoundsQuery, statementTimeout(0)); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: bound the batch: %w", err)
	}
	cursor, err := f.lockCursor(ctx, tx)
	if err != nil {
		return endsResult{}, err
	}
	_, reset, err := f.checkHoldAndLog(ctx, tx, cursor, "keyword version ends")
	if err != nil || reset || cursor.endsWritten {
		return endsResult{reset: reset, done: cursor.endsWritten, last: after}, err
	}
	rows, err := tx.Query(ctx, endsItemsQuery, after.Kind, after.ID, f.maxEndsItems)
	if err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: read the items after %s %s: %w", after.Kind, after.ID, err)
	}
	result := endsResult{done: true, last: after}
	var kinds, ids []string
	var item itemKey
	var versions, taken int
	_, err = pgx.ForEachRow(rows, []any{&item.Kind, &item.ID, &versions}, func() error {
		if taken >= f.maxEndsVersions {
			result.done = false
			return nil
		}
		kinds, ids = append(kinds, item.Kind), append(ids, item.ID)
		taken += versions
		result.last = item
		return nil
	})
	if err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: read the items after %s %s: %w", after.Kind, after.ID, err)
	}
	result.items = len(kinds)
	result.done = result.done && len(kinds) < f.maxEndsItems
	if err := tx.QueryRow(ctx, writeEndsQuery, kinds, ids).Scan(&result.rows); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: write those of %d items after %s %s: %w", len(kinds), after.Kind, after.ID, err)
	}
	if result.done {
		if _, err := tx.Exec(ctx, recordEndsWritten); err != nil {
			return endsResult{}, fmt.Errorf("keyword version ends: record that they are written: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: commit the batch: %w", err)
	}
	result.took = f.clock.Now().Sub(started)
	return result, nil
}
