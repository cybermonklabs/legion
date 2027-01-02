package docs

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// BlockTextCompactionLease keeps one process scanning past block texts at a time.
const BlockTextCompactionLease = "block-text-compaction"

const leastCompactionDuty = 0.05

// RunBlockTextCompaction shortens past block texts at pacing's time and WAL bounds, in two kinds of
// pass. One reads only the documents that changed, and one reads the whole table and gives way to
// the first between two of its batches. The database holds the operator's pause, when each kind is
// due and the place of an unfinished pass, so another process goes on where this one stops. The
// lease records no served period, since a period would hold the next process off work that is due.
// The WAL bound counts every writer, and more writes also bring more texts to shorten, so that bound
// leaves the pass leastCompactionDuty of the time.
// A paused pass gives its lease back until it looks again, retry later: a lease kept for as long as
// the pause would take one connection of the lease pool from the callers that share it. So a rest
// between two batches that is longer than retry looks for the pause each retry.
// A list of changed documents that fails is asked for again retry after the pause that follows it, so
// the pass over the whole table goes on in between, however long the failed list took.
func (s *Service) RunBlockTextCompaction(ctx context.Context, leases duty.Leases, pacing duty.FillPacing, retry time.Duration) {
	pacing.LeastDuty = leastCompactionDuty
	s.runBlockTextCompaction(ctx, clock.Real(), leases, pacing, retry)
}

func (s *Service) runBlockTextCompaction(ctx context.Context, c clock.Clock, leases duty.Leases, pacing duty.FillPacing, retry time.Duration) {
	retry = cmp.Or(retry, time.Minute)
	saidPaused := false
	for ctx.Err() == nil {
		wait := retry
		duty.ExclusiveFenced(ctx, s.logger, leases, BlockTextCompactionLease, time.Time{}, 0, func(ctx context.Context) {
			run := blockTextCompactionRun{service: s, clock: c, pacing: pacing, retry: retry, saidPaused: saidPaused}
			wait = run.untilIdle(ctx)
			saidPaused = run.saidPaused
		})
		if err := c.Sleep(ctx, wait); err != nil {
			return
		}
	}
}

type blockTextCompactionRun struct {
	service        *Service
	clock          clock.Clock
	pacing         duty.FillPacing
	retry          time.Duration
	changed, whole *blockTextCompactionProgress
	listAgain      time.Time
	saidPaused     bool
}

func (r *blockTextCompactionRun) untilIdle(ctx context.Context) time.Duration {
	for ctx.Err() == nil {
		wait, idle := r.step(ctx)
		if idle {
			return wait
		}
		for ; wait > 1000*time.Hour; wait -= r.retry {
			if r.clock.Sleep(ctx, r.retry) != nil {
				return r.retry
			}
			if state, err := refs.ReadBlockTextCompactionState(ctx, r.service.store.Pool); err == nil && state.Paused {
				return r.paused()
			}
		}
		if r.clock.Sleep(ctx, wait) != nil {
			break
		}
	}
	return r.retry
}

func (r *blockTextCompactionRun) step(ctx context.Context) (wait time.Duration, idle bool) {
	state, err := refs.ReadBlockTextCompactionState(ctx, r.service.store.Pool)
	now := r.clock.Now()
	nextChanged := state.ChangedDue
	if nextChanged.Before(r.listAgain) {
		nextChanged = r.listAgain
	}
	changedDue, wholeDue := !now.Before(nextChanged), !now.Before(state.WholeDue)
	switch {
	case err != nil:
		return r.failed(ctx, err), false
	case state.Paused:
		return r.paused(), true
	case wholeDue && (state.ChangedDue.IsZero() || !changedDue):
		if r.whole == nil {
			r.whole = &blockTextCompactionProgress{pass: "whole table", logged: now, cursor: refs.BlockTextCompactionCursor{Began: now}}
		}
		return r.batch(ctx, &r.whole)
	case changedDue && r.changed == nil:
		cursor, err := refs.ChangedBlockTexts(ctx, r.service.store.Pool, now)
		listed := r.clock.Now()
		pause := r.pacing.Pause(listed.Sub(now), 0)
		if err != nil {
			r.listAgain = listed.Add(pause + r.failed(ctx, err))
		} else {
			r.changed = &blockTextCompactionProgress{pass: "changed documents", logged: now, cursor: cursor}
		}
		return pause, false
	case changedDue:
		return r.batch(ctx, &r.changed)
	}
	return min(nextChanged.Sub(now), state.WholeDue.Sub(now)), true
}

func (r *blockTextCompactionRun) batch(ctx context.Context, at **blockTextCompactionProgress) (wait time.Duration, idle bool) {
	progress := *at
	began := r.clock.Now()
	progress.cursor.Now = began
	batch, err := refs.CompactBlockTextsBatch(ctx, r.service.store.Pool, progress.cursor)
	now := r.clock.Now()
	switch {
	case err != nil:
		return r.failed(ctx, err, progress.fields()...), false
	case batch.Paused:
		return r.paused(), true
	case batch.Busy:
		return r.retry, false
	}
	r.saidPaused = false
	progress.add(batch)
	if batch.Skipped != nil {
		r.skipped(*batch.Skipped, batch.SkippedRows)
	}
	switch {
	case batch.Done:
		r.service.log().Info("dispatch: block text compaction pass finished",
			append(progress.fields(), "took", now.Sub(progress.cursor.Began))...)
		*at = nil
	case now.Sub(progress.logged) >= 30*time.Second:
		r.service.log().Info("dispatch: block text compaction progress", progress.fields()...)
		progress.logged = now
	}
	if batch.Unmeasured != nil {
		return r.failed(ctx, batch.Unmeasured, progress.fields()...), false
	}
	return r.pacing.Pause(now.Sub(began), batch.WALBytes), false
}

func (r *blockTextCompactionRun) skipped(texts refs.SkippedBlockTexts, rows int) {
	fields := []any{slog.String("skipped_document", texts.Artifact), slog.Int("version", texts.Number), slog.Int("rows_skipped", rows)}
	switch {
	case texts.Damage != nil:
		r.service.log().Error("dispatch: block text compaction skipped a version that cannot be rebuilt", append(fields, "error", texts.Damage)...)
	case texts.Block != "":
		r.service.log().Warn("dispatch: block text compaction skipped a text whose update ran out of time",
			append(fields, slog.String("skipped_block", texts.Block))...)
	default:
		r.service.log().Warn("dispatch: block text compaction skipped a version whose rebuild ran out of time", fields...)
	}
}

func (r *blockTextCompactionRun) failed(ctx context.Context, err error, fields ...any) time.Duration {
	if ctx.Err() == nil {
		r.service.log().Error("dispatch: block text compaction failed", append(fields, "error", err)...)
	}
	return r.retry
}

func (r *blockTextCompactionRun) paused() time.Duration {
	if !r.saidPaused {
		r.service.log().Info("dispatch: block text compaction is paused")
		r.saidPaused = true
	}
	return r.retry
}

type blockTextCompactionProgress struct {
	pass                                    string
	cursor                                  refs.BlockTextCompactionCursor
	logged                                  time.Time
	scanned, rowsSkipped, versions, damaged int
	shortened, batches                      int64
}

func (p *blockTextCompactionProgress) add(batch refs.BlockTextCompactionBatch) {
	p.cursor = batch.Next
	p.scanned += batch.Scanned
	p.shortened += batch.Shortened
	p.rowsSkipped += batch.SkippedRows
	p.batches++
	switch {
	case batch.Skipped == nil || batch.Skipped.Block != "":
	case batch.Skipped.Damage != nil:
		p.damaged++
	default:
		p.versions++
	}
}

func (p *blockTextCompactionProgress) fields() []any {
	return []any{"pass", p.pass, "shortened", p.shortened, "rows_skipped", p.rowsSkipped, "versions_skipped", p.versions,
		"versions_damaged", p.damaged,
		"scanned", p.scanned, "batches", p.batches,
		"artifact", p.cursor.Artifact, "block", p.cursor.Block, "version", p.cursor.Version}
}
