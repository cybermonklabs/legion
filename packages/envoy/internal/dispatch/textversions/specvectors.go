package textversions

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	sweepRows       = 200
	sweepBytes      = 2 << 20
	sweepKeysRead   = 5000
	sweepStaleMarks = 5000
	changedShown    = 10
)

const sweepBoundsQuery = `select set_config('lock_timeout', '1s', true),
       set_config('idle_in_transaction_session_timeout', '10s', true),
       set_config('statement_timeout', $1, true)`

const (
	sweepMessage     = "dispatch: the keyword spec vector pass wrote a batch"
	sweepingMessage  = "dispatch: the keyword spec vector sweep is under way"
	sweptMessage     = "dispatch: the keyword spec vectors swept"
	staleMessage     = "dispatch: the keyword spec vector sweep deleted the marks of a keyword table a reset emptied"
	changedMessage   = "dispatch: a keyword version names a spec vector that changed"
	sweepHeldMessage = "dispatch: the keyword spec vector pass writes nothing while a process of a build that reads no narrowed keyword version serves"
)

var specVectorParts = store.TextVersionPartsOf("v.search", versions.SearchOf("av"))

var specVectorSourceSQL = `
	  left join public.artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
	  cross join lateral (select ` + specVectorParts.Head + ` as head, ` + specVectorParts.Spec + ` as spec offset 0) w`

var specVectorWholeSQL = store.TextVersionParts{Head: "w.head", Spec: "w.spec"}.Whole()

const specVectorNarrowedSQL = `w.head || strip(w.spec)`

var specVectorDecisionSQL = `case
	         when ` + specVectorLeftSQL + ` then null
	         when ` + versions.IsFile("av") + ` then 'row'
	         when length(w.spec) = 0 or ` + specVectorBoundSQL + ` then 'row'
	         when v.search = (` + specVectorWholeSQL + `) then 'version'
	         else 'row'
	       end`

var specVectorLeftSQL = versions.IsDocument("av") + ` and ` + versions.SearchOf("av") + ` is null`

const specVectorBoundSQL = `pg_column_size(w.head) + pg_column_size(w.spec) >= 1000000`

var sweepCandidatesSQL = `
	  left join lateral (
	    select s.spec_vector, s.spec_vector_bytes from public.search_text_versions_spec s
	     where s.id = k.id and s.event_seq = k.event_seq
	    offset 0) m on true
	  cross join lateral (
	    select m.spec_vector is null
	       and exists (select from public.search_text_versions l
	                    where l.kind = 'issue' and l.id = k.id and l.event_seq > k.event_seq) as candidate
	    offset 0) c
	  cross join lateral (
	    select case when c.candidate
	             then pg_column_size(k.search)
	                  + coalesce((select ` + versions.SearchSizeOf("a") + ` from public.artifact_versions a
	                               where a.artifact_id = k.spec_artifact_id and a.number = k.spec_version), 0)
	           end as bytes
	    offset 0) b`

var sweepFromQuery = `
	select k.id, k.event_seq, c.candidate, coalesce(b.bytes, 0),
	       case when m.spec_vector = 'version' then m.spec_vector_bytes end,
	       case when m.spec_vector = 'version'
	         then (select ` + versions.SearchSizeOf("a") + ` from public.artifact_versions a
	                where a.artifact_id = k.spec_artifact_id and a.number = k.spec_version)
	       end
	  from (select t.id, t.event_seq, t.search, t.spec_artifact_id, t.spec_version
	          from public.search_text_versions t
	         where t.kind = 'issue' and (t.kind, t.id, t.event_seq) > ('issue', $1::text, $2::integer)
	         order by t.kind, t.id, t.event_seq
	         limit $3) k` + sweepCandidatesSQL + `
	 order by k.id, k.event_seq`

var sweepKeysQuery = `
	select k.id, k.event_seq, coalesce(b.bytes, 0)
	  from public.search_text_versions k` + sweepCandidatesSQL + `
	 where k.kind = 'issue' and k.id = any($1::text[]) and c.candidate
	   and not exists (select from public.artifact_versions av
	                    where av.artifact_id = k.spec_artifact_id and av.number = k.spec_version and ` + specVectorLeftSQL + `)
	 order by k.id, k.event_seq
	 limit $2`

var sweepNarrowQuery = `
	with decided as materialized (
	  select v.id, v.event_seq, x.spec_vector, pg_column_size(v.search) as whole_bytes,
	         ` + versions.SearchSizeOf("av") + ` as spec_bytes,
	         case when x.spec_vector = 'version' then ` + specVectorNarrowedSQL + ` end as narrowed
	    from unnest($1::text[], $2::integer[]) as r (id, event_seq)
	    join public.search_text_versions v on v.kind = 'issue' and v.id = r.id and v.event_seq = r.event_seq` +
	specVectorSourceSQL + `
	    cross join lateral (select ` + specVectorDecisionSQL + ` as spec_vector offset 0) x
	   where not exists (select from public.search_text_versions_spec s where s.id = v.id and s.event_seq = v.event_seq)
	),
	narrowed as (
	  update public.search_text_versions v
	     set search = d.narrowed
	    from decided d
	   where d.spec_vector = 'version' and v.kind = 'issue' and v.id = d.id and v.event_seq = d.event_seq
	  returning pg_column_size(v.search) as bytes
	),
	marked as (
	  insert into public.search_text_versions_spec (id, event_seq, spec_vector, spec_vector_bytes, fill_token)
	  select d.id, d.event_seq, d.spec_vector, case when d.spec_vector = 'version' then d.spec_bytes end, $3::uuid
	    from decided d where d.spec_vector is not null
	  returning spec_vector
	)
	select (select count(*) from decided), (select count(*) from narrowed),
	       (select count(*) from marked m where m.spec_vector = 'version'),
	       (select count(*) from decided d where d.spec_vector = 'row'),
	       coalesce((select sum(d.whole_bytes) from decided d where d.spec_vector = 'version'), 0),
	       coalesce((select sum(n.bytes) from narrowed n), 0),
	       (select count(*) from decided d where d.spec_vector is null)`

const sweepStaleMarksQuery = `
	delete from public.search_text_versions_spec s
	 using (select t.id, t.event_seq from public.search_text_versions_spec t where t.fill_token <> $1::uuid limit $2) d
	 where s.id = d.id and s.event_seq = d.event_seq`

// ErrSpecVectorsHeld is a batch of the pass that wrote nothing because a process of a build
// before processes.KeywordSpecVectors is in the fleet (processes.EarlierKeywordSpecVectors): such
// a build reads a narrowed row's stored vector as its whole one. SweepToEnd answers it, wrapped,
// with what it did before.
var ErrSpecVectorsHeld = errors.New("a process of a build that reads no narrowed keyword version is in the fleet")

// SpecVectorSweep is what a sweep of the pass did, the counts its end line carries: the issue rows
// it examined, of those the rows it narrowed, the rows it kept whole (marked 'row') and the rows
// it left for a later sweep (their spec version has markdown and no vector), the bytes of the
// narrowed rows' vectors before and after (pg_column_size), the rows marked 'version' whose spec
// vector its check found gone or changed since the pass compared them (changedMessage), and the
// marks of a table a reset emptied that it deleted (sweepStaleMarksQuery).
type SpecVectorSweep struct {
	Examined, Narrowed, KeptWhole, Left int
	BytesBefore, BytesAfter             int64
	Changed, Stale                      int
}

func (s *SpecVectorSweep) add(r sweepResult) {
	s.Examined += r.examined
	s.Narrowed += r.narrowed
	s.KeptWhole += r.keptWhole
	s.Left += r.left
	s.BytesBefore += r.bytesBefore
	s.BytesAfter += r.bytesAfter
	s.Changed += r.changed
	s.Stale += r.stale
}

// SweepToEnd runs one whole first sweep of the pass, from the first issue row to the last, in its
// batches, with no hold and no pause or rest, and answers what it did: for tests and tools, as
// FillToHorizon is for the fill. Each batch takes the lock on the fill's cursor row and reads the
// event log and the fleet as a serving process's pass does, so a sweep and a fill that run at once
// take turns on the cursor row. A batch that finds a process of an earlier build in the fleet ends
// the sweep with ErrSpecVectorsHeld, and one that finds the event log reset under the cursor ends
// it with an error, both having written nothing; a fill batch then empties the table. A sweep that
// reaches the last issue row logs the rows whose spec vector changed, as the pass does
// (filler.reportChanged), to the default logger, where FillToHorizon logs too. The pass reads the
// spec versions' vectors in the head schema's form (specVectorParts), so it runs on a migrated
// database, and its filler takes versions.HeadForm.
func SweepToEnd(ctx context.Context, db *store.Store) (SpecVectorSweep, error) {
	f := newFiller(db.Pool, nil, clock.Real(), db.TextVersionsReachMargin, versions.HeadForm)
	var swept SpecVectorSweep
	var changed []changedSpecVector
	var after sweepKey
	for {
		result, err := f.sweepFrom(ctx, after)
		switch {
		case err != nil:
			return swept, err
		case result.held:
			return swept, fmt.Errorf("keyword spec vector sweep: %w", ErrSpecVectorsHeld)
		case result.reset:
			return swept, errors.New("keyword spec vector sweep: the event log was reset under the keyword fill's cursor, and the next fill batch empties the table")
		}
		swept.add(result)
		changed = firstChanged(changed, result.changedRows)
		if result.done {
			f.reportChanged(swept.Changed, changed)
			return swept, nil
		}
		after = result.next
	}
}

type sweepKey struct {
	ID  string
	Seq int32
}

type sweepResult struct {
	keys                                int
	examined, narrowed, keptWhole, left int
	bytesRead, bytesBefore, bytesAfter  int64
	changed                             int
	changedRows                         []changedSpecVector
	next                                sweepKey
	done, full                          bool
	stale                               int
	staleDone                           bool
	held, reset                         bool
	took                                time.Duration
}

type changedSpecVector struct {
	key    sweepKey
	marked int32
	stored *int32
}

// String is how the line that names the row names it: its key, and the spec vector's bytes then
// and now.
func (c changedSpecVector) String() string {
	if c.stored == nil {
		return fmt.Sprintf("%s/%d: compared with a spec vector of %d bytes, which is gone", c.key.ID, c.key.Seq, c.marked)
	}
	return fmt.Sprintf("%s/%d: compared with a spec vector of %d bytes, which now holds %d", c.key.ID, c.key.Seq, c.marked, *c.stored)
}

func firstChanged(rows, more []changedSpecVector) []changedSpecVector {
	return append(rows, more[:min(len(more), changedShown-len(rows))]...)
}

func (f *filler) reportChanged(count int, rows []changedSpecVector) {
	if count == 0 {
		return
	}
	named := make([]string, len(rows))
	for index, row := range rows {
		named[index] = row.String()
	}
	f.logger.Error(changedMessage, "count", count, "rows", named)
}

type sweepRow struct {
	key   sweepKey
	bytes int64
}

func (f *filler) batchFull(rows int, bytesRead, bytes int64) bool {
	return rows == f.maxSweepRows || (rows > 0 && bytesRead+bytes > f.maxSweepBytes)
}

func (f *filler) sweepFrom(ctx context.Context, after sweepKey) (sweepResult, error) {
	return f.sweep(ctx, after == sweepKey{}, func(ctx context.Context, tx pgx.Tx, result *sweepResult) ([]sweepRow, error) {
		var taken []sweepRow
		next, cut := after, false
		for {
			page := min(f.maxSweepRows+1, sweepKeysRead-result.keys)
			rows, err := tx.Query(ctx, sweepFromQuery, next.ID, next.Seq, page)
			if err != nil {
				return nil, fmt.Errorf("keyword spec vector pass: read the issue rows after %s/%d: %w", after.ID, after.Seq, err)
			}
			read := 0
			for rows.Next() {
				var row sweepRow
				var candidate bool
				var marked, stored *int32
				if err := rows.Scan(&row.key.ID, &row.key.Seq, &candidate, &row.bytes, &marked, &stored); err != nil {
					rows.Close()
					return nil, fmt.Errorf("keyword spec vector pass: read the issue rows after %s/%d: %w", after.ID, after.Seq, err)
				}
				read++
				if marked != nil && (stored == nil || *stored != *marked) {
					result.changed++
					result.changedRows = firstChanged(result.changedRows, []changedSpecVector{{key: row.key, marked: *marked, stored: stored}})
				}
				if candidate {
					if f.batchFull(len(taken), result.bytesRead, row.bytes) {
						cut = true
						break
					}
					taken = append(taken, row)
					result.bytesRead += row.bytes
				}
				next = row.key
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, fmt.Errorf("keyword spec vector pass: read the issue rows after %s/%d: %w", after.ID, after.Seq, err)
			}
			result.keys += read
			if cut || read < page || result.keys == sweepKeysRead {
				break
			}
		}
		result.next, result.done = next, !cut && result.keys < sweepKeysRead
		return taken, nil
	})
}

func (f *filler) sweepKeys(ctx context.Context, keys []string) (sweepResult, error) {
	return f.sweep(ctx, false, func(ctx context.Context, tx pgx.Tx, result *sweepResult) ([]sweepRow, error) {
		rows, err := tx.Query(ctx, sweepKeysQuery, keys, f.maxSweepRows+1)
		if err != nil {
			return nil, fmt.Errorf("keyword spec vector pass: read the replaced rows of %d issues: %w", len(keys), err)
		}
		defer rows.Close()
		var taken []sweepRow
		for rows.Next() {
			var row sweepRow
			if err := rows.Scan(&row.key.ID, &row.key.Seq, &row.bytes); err != nil {
				return nil, fmt.Errorf("keyword spec vector pass: read the replaced rows of %d issues: %w", len(keys), err)
			}
			if result.full {
				continue
			}
			if f.batchFull(len(taken), result.bytesRead, row.bytes) {
				result.full = true
				continue
			}
			taken = append(taken, row)
			result.bytesRead += row.bytes
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("keyword spec vector pass: read the replaced rows of %d issues: %w", len(keys), err)
		}
		return taken, nil
	})
}

func (f *filler) sweep(ctx context.Context, first bool, pick func(context.Context, pgx.Tx, *sweepResult) ([]sweepRow, error)) (sweepResult, error) {
	started := f.clock.Now()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return sweepResult{}, fmt.Errorf("keyword spec vector pass: begin a batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sweepBoundsQuery, statementTimeout(0)); err != nil {
		return sweepResult{}, fmt.Errorf("keyword spec vector pass: bound the batch: %w", err)
	}
	cursor, err := f.lockCursor(ctx, tx)
	if err != nil {
		return sweepResult{}, err
	}
	_, reset, err := f.checkHoldAndLog(ctx, tx, cursor, "keyword spec vector pass")
	switch {
	case err != nil:
		return sweepResult{}, err
	case reset:
		return sweepResult{reset: true}, nil
	}
	earlier, err := processes.EarlierKeywordSpecVectors(ctx, tx)
	if err != nil {
		return sweepResult{}, fmt.Errorf("keyword spec vector pass: %w", err)
	}
	if earlier {
		return sweepResult{held: true}, nil
	}
	var result sweepResult
	if first {
		tag, err := tx.Exec(ctx, sweepStaleMarksQuery, cursor.token, f.maxStaleMarks)
		if err != nil {
			return sweepResult{}, fmt.Errorf("keyword spec vector pass: delete the marks of a table a reset emptied: %w", err)
		}
		result.stale = int(tag.RowsAffected())
		result.staleDone = result.stale < f.maxStaleMarks
	}
	if !first || result.staleDone {
		taken, err := pick(ctx, tx, &result)
		if err != nil {
			return sweepResult{}, err
		}
		if len(taken) > 0 {
			if err := f.narrow(ctx, tx, cursor.token, taken, &result); err != nil {
				return sweepResult{}, err
			}
		}
	}
	if f.sweepWritten != nil {
		f.sweepWritten(ctx, tx, result)
	}
	if err := tx.Commit(ctx); err != nil {
		return sweepResult{}, fmt.Errorf("keyword spec vector pass: commit the batch: %w", err)
	}
	result.took = f.clock.Now().Sub(started)
	f.logger.Debug(sweepMessage,
		"keys", result.keys, "examined", result.examined, "narrowed", result.narrowed, "kept_whole", result.keptWhole,
		"left", result.left, "changed", result.changed, "stale", result.stale, "bytes_read", result.bytesRead,
		"bytes_before", result.bytesBefore, "bytes_after", result.bytesAfter, "next_id", result.next.ID,
		"next_seq", result.next.Seq, "done", result.done, "full", result.full, "batch_ms", result.took.Milliseconds())
	return result, nil
}

func (f *filler) narrow(ctx context.Context, tx pgx.Tx, token uuid.UUID, taken []sweepRow, result *sweepResult) error {
	if _, err := tx.Exec(ctx, batchStatementQuery, statementTimeout(result.bytesRead)); err != nil {
		return fmt.Errorf("keyword spec vector pass: bound the batch's statements: %w", err)
	}
	ids, seqs := make([]string, len(taken)), make([]int32, len(taken))
	for index, row := range taken {
		ids[index], seqs[index] = row.key.ID, row.key.Seq
	}
	var marked int
	if err := tx.QueryRow(ctx, sweepNarrowQuery, ids, seqs, token).Scan(&result.examined, &result.narrowed, &marked,
		&result.keptWhole, &result.bytesBefore, &result.bytesAfter, &result.left); err != nil {
		return fmt.Errorf("keyword spec vector pass: narrow %d issue rows from %s/%d: %w", len(taken), ids[0], seqs[0], err)
	}
	if marked != result.narrowed {
		return fmt.Errorf("keyword spec vector pass: narrowed %d issue rows and marked %d", result.narrowed, marked)
	}
	return nil
}

func (f *filler) keep(versions []version) {
	if f.kept == nil {
		return
	}
	for _, v := range versions {
		if v.Kind == kindIssue {
			f.kept[v.ID] = struct{}{}
		}
	}
}

func (f *filler) takeKept() []string {
	keys := slices.Sorted(maps.Keys(f.kept))
	clear(f.kept)
	return keys
}

type specVectorPass struct {
	after           sweepKey
	swept           bool
	sweep           SpecVectorSweep
	batches         int
	changed         []changedSpecVector
	began, loggedAt time.Time
	keys            []string
	held            bool
}

func (r *runner) specVectors(held context.Context, pass *specVectorPass, until time.Time) (bool, error) {
	f := r.fill
	for {
		if pass.swept && len(pass.keys) == 0 {
			if pass.keys = f.takeKept(); len(pass.keys) == 0 {
				return false, nil
			}
		}
		if f.pause != nil {
			if err := f.pause(held); err != nil {
				return false, err
			}
		}
		var result sweepResult
		var err error
		var round []string
		started := f.clock.Now()
		if !pass.swept {
			if pass.batches == 0 {
				clear(f.kept)
				pass.began = f.clock.Now()
				pass.loggedAt = pass.began
			}
			result, err = f.sweepFrom(held, pass.after)
		} else {
			round = pass.keys[:min(len(pass.keys), f.maxSweepRows)]
			result, err = f.sweepKeys(held, round)
		}
		switch {
		case err != nil:
			if !errors.Is(err, duty.ErrHoldLost) {
				if rested := f.rest(held, f.clock.Now().Sub(started)); rested != nil {
					return false, rested
				}
			}
			return false, err
		case result.held:
			if !pass.held {
				f.logger.Info(sweepHeldMessage, "holder", f.holder)
			}
			pass.held = true
			return false, nil
		case result.reset:
			pass.held = false
			return false, nil
		}
		pass.held = false
		switch {
		case !pass.swept:
			r.sweptBatch(pass, result)
		case !result.full:
			pass.keys = pass.keys[len(round):]
		}
		if pass.swept && len(pass.keys) == 0 && len(f.kept) == 0 {
			return false, nil
		}
		if err := f.rest(held, result.took); err != nil {
			return false, err
		}
		select {
		case <-r.cfg.Events:
			return true, nil
		default:
		}
		if !until.IsZero() && !f.clock.Now().Before(until) {
			return true, nil
		}
	}
}

func (r *runner) sweptBatch(pass *specVectorPass, result sweepResult) {
	pass.sweep.add(result)
	pass.batches++
	pass.changed = firstChanged(pass.changed, result.changedRows)
	pass.after = result.next
	now, swept := r.fill.clock.Now(), pass.sweep
	if result.staleDone && swept.Stale > 0 {
		r.fill.logger.Info(staleMessage, "deleted", swept.Stale, "batches", pass.batches)
	}
	if !result.done {
		if now.Sub(pass.loggedAt) >= progressEvery {
			pass.loggedAt = now
			r.fill.logger.Info(sweepingMessage,
				"batches", pass.batches, "examined", swept.Examined, "narrowed", swept.Narrowed, "kept_whole", swept.KeptWhole,
				"left", swept.Left, "changed", swept.Changed, "next_id", pass.after.ID, "next_seq", pass.after.Seq)
		}
		return
	}
	pass.swept = true
	r.fill.logger.Info(sweptMessage,
		"batches", pass.batches, "examined", swept.Examined, "narrowed", swept.Narrowed, "kept_whole", swept.KeptWhole,
		"left", swept.Left, "bytes_before", swept.BytesBefore, "bytes_after", swept.BytesAfter, "changed", swept.Changed,
		"stale", swept.Stale, "sweep_ms", now.Sub(pass.began).Milliseconds())
	r.fill.reportChanged(swept.Changed, pass.changed)
}
