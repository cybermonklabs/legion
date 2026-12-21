package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

// backgroundHows says how each loop's count at phase was made, the loops missing names skipped.
// At the start with the counts before and held, it first raises every re-mark loop by
// multiple × max(B, R) − R, all in one transaction: a raise the copy holds too little done work
// for is an error naming its loop, and no loop is raised.
func backgroundHows(ctx context.Context, conn *pgx.Conn, phase string, multiple float64, before, held *backgroundFile, missing []string) ([]string, error) {
	hows := make([]string, len(backgroundLoops))
	var tx pgx.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.Background())
		}
	}()
	for i, def := range backgroundLoops {
		switch {
		case missing[i] != "":
		case phase == backgroundPhaseBefore:
			hows[i] = "counted before the pre-window phase moved anything (its step 0)"
		case phase == backgroundPhaseHeld:
			hows[i] = "counted with the worker stopped, before the phase's writes (its step 2)"
		case phase == backgroundPhaseEnd:
			hows[i] = "counted at the window's end"
		case def.class == classOut:
			hows[i] = "out of R20, left at its count: " + def.why
		case def.class == classUngated && before == nil:
			hows[i] = "covered, ratio not gated, counted at the window's start with no pre-window phase run (-before, -held): " + def.why
		case def.class == classUngated:
			hows[i] = "covered, ratio not gated, drained and fed by the pre-window phase: " + def.why
		case def.class == classPhase && before == nil:
			hows[i] = "counted at the window's start with no pre-window phase run (-before, -held), so nothing raised it; the phase would: " + def.why
		case def.class == classPhase:
			hows[i] = "loadgen background raised none of it: the pre-window phase raised it: " + def.why
		case before == nil:
			hows[i] = "counted at the window's start with no pre-window phase run (-before, -held), so nothing raised it"
		default:
			if tx == nil {
				var err error
				if tx, err = conn.Begin(ctx); err != nil {
					return nil, fmt.Errorf("begin the raises: %w", err)
				}
			}
			how, err := raiseBackgroundLoop(ctx, tx, def, multiple, before, held)
			if err != nil {
				return nil, fmt.Errorf("%w; no loop was raised", err)
			}
			hows[i] = how
		}
	}
	if tx != nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit the raises: %w", err)
		}
		tx = nil
	}
	return hows, nil
}

// raiseBackgroundLoop raises def by multiple × max(B, R) − R, B and R its counts in before and
// held, in tx, and says what it did. A copy that holds too little done work for the raise is an
// error naming the loop.
func raiseBackgroundLoop(ctx context.Context, tx pgx.Tx, def backgroundLoopDef, multiple float64, before, held *backgroundFile) (string, error) {
	b, err := before.owed(def.name)
	if err != nil {
		return "", fmt.Errorf("-before: %w", err)
	}
	r, err := held.owed(def.name)
	if err != nil {
		return "", fmt.Errorf("-held: %w", err)
	}
	extra := int64(math.Round(multiple*float64(max(b, r)))) - r
	formula := fmt.Sprintf("M × max(B, R) − R = %g × max(%d, %d) − %d = %d", multiple, b, r, r, extra)
	if extra <= 0 {
		return "counted at the window's start: " + formula + ", so nothing was raised", nil
	}
	var owed int64
	if err := tx.QueryRow(ctx, def.count).Scan(&owed); err != nil {
		return "", fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
	}
	raised, how, err := def.raise(ctx, tx, extra)
	if err != nil {
		return "", fmt.Errorf("%s: raise its owed %s by %s: %w", def.name, def.unit, formula, err)
	}
	if raised < extra {
		return "", fmt.Errorf("%s: the raise %s needs %d done %s to mark owed again, and the copy holds %d", def.name, formula, extra, def.unit, raised)
	}
	return fmt.Sprintf("%s: from %d %s owed to %d, %s", how, owed, def.unit, owed+raised, formula), nil
}

// raiseEmbeddings makes up to extra embedded rows, each holding its vector, pending again: their
// embedded hash cleared and their retry state reset as a write's enqueue resets it, so the queue
// claims and embeds each again through the copy's embedder; then wakes the queue.
func raiseEmbeddings(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select kind, id from embeddings
			where embedded_hash = content_hash and not dead and embedding is not null
			order by kind, id
			limit $1
			for update skip locked
		), marked as (
			update embeddings e set embedded_hash = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
			from pick where e.kind = pick.kind and e.id = pick.id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_embeddings', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the embedded hash of %d embedded rows, which the queue embeds again", raised), nil
}

// raiseKeywordFill moves the keyword fill's cursor back over up to extra events below it, as if
// the fill had stopped there: it deletes the keyword rows of the events above the new cursor and
// the spec vector pass's marks of those rows, sets the cursor to the last event left below, and
// lowers the reach to that event's time, so the fill writes those events' rows again and no
// search reads the reach as covering them.
func raiseKeywordFill(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var cursor int64
	if err := tx.QueryRow(ctx, `select event_id from search_text_versions_fill where id = 1 for update`).Scan(&cursor); errors.Is(err, pgx.ErrNoRows) {
		return 0, "the fill has written no event yet, so every event is owed already", nil
	} else if err != nil {
		return 0, "", err
	}
	lowest, newCursor, err := eventsBelow(ctx, tx, cursor, extra)
	if err != nil || lowest == nil {
		return 0, "the fill's cursor stands below every event", err
	}
	var newAt *time.Time
	if err := tx.QueryRow(ctx, `select created_at from events where id = $1`, newCursor).Scan(&newAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}
	var rows int64
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from search_text_versions where event_id > $1 returning id, event_seq
		), marks as (
			delete from search_text_versions_spec s using gone g where s.id = g.id and s.event_seq = g.event_seq
		)
		select count(*) from gone`, newCursor).Scan(&rows); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `
		update search_text_versions_fill
		   set event_id = $1, event_at = $2::timestamptz,
		       reach = case when $2::timestamptz is null then null else least(reach, $2::timestamptz) end,
		       updated_at = now()
		 where id = 1`, newCursor, newAt); err != nil {
		return 0, "", err
	}
	var raised int64
	if err := tx.QueryRow(ctx, `select count(*) from events where id > $1 and id <= $2`, newCursor, cursor).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("moved the fill's cursor back from event %d to %d over %d events, deleting their %d keyword rows", cursor, newCursor, raised, rows), nil
}

// raiseSuggestionSweep moves the suggestion outcome sweep's cursor back over up to extra events at
// or below it, so its passes judge those events again. Each of its rules settles only a suggestion
// still pending (internal/dispatch/api/suggestion_outcomes.go), so a second read of an event
// settles nothing twice (TestASecondReadOfTheSameEventsWritesTheSameOutcomes).
func raiseSuggestionSweep(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var cursor *int64
	if err := tx.QueryRow(ctx, `select event_id from suggestion_outcome_cursor for update`).Scan(&cursor); err != nil {
		return 0, "", fmt.Errorf("read the sweep's cursor: %w", err)
	}
	if cursor == nil {
		return 0, "the sweep has judged no event yet, so its first pass judges every suggestion", nil
	}
	lowest, newCursor, err := eventsBelow(ctx, tx, *cursor, extra)
	if err != nil || lowest == nil {
		return 0, "the sweep's cursor stands below every event", err
	}
	if _, err := tx.Exec(ctx, `update suggestion_outcome_cursor set event_id = $1`, newCursor); err != nil {
		return 0, "", err
	}
	var raised int64
	if err := tx.QueryRow(ctx, `select count(*) from events where id > $1 and id <= $2`, newCursor, *cursor).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("moved the sweep's cursor back from event %d to %d over %d events, which its passes judge again", *cursor, newCursor, raised), nil
}

// eventsBelow finds where a cursor at cursor moves to stand behind up to extra events at or below
// it: lowest, the lowest of those events (nil where no event stands at or below the cursor), and
// newCursor, the event just below lowest, or 0 where none is.
func eventsBelow(ctx context.Context, tx pgx.Tx, cursor, extra int64) (lowest *int64, newCursor int64, err error) {
	if err := tx.QueryRow(ctx, `select coalesce(
			(select id from events where id <= $1 order by id desc offset $2 - 1 limit 1),
			(select min(id) from events where id <= $1))`, cursor, extra).Scan(&lowest); err != nil || lowest == nil {
		return nil, 0, err
	}
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from events where id < $1`, *lowest).Scan(&newCursor); err != nil {
		return nil, 0, err
	}
	return lowest, newCursor, nil
}

// raiseSearchItems queues up to extra stored search items that no queue row names, which the
// worker reads again from their sources and writes again.
func raiseSearchItems(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	tag, err := tx.Exec(ctx, `
		insert into search_items_queue (kind, item_id)
		select s.kind, s.id from search_items s
		where not exists (select 1 from search_items_queue q where q.kind = s.kind and q.item_id = s.id)
		order by s.kind, s.id
		limit $1`, extra)
	if err != nil {
		return 0, "", err
	}
	return tag.RowsAffected(), fmt.Sprintf("queued %d stored search items again, which the worker reads again from their sources", tag.RowsAffected()), nil
}

// raiseReferenceExcerpts clears the excerpt version of up to extra stored excerpts of documents
// that are not retired, the owe the reconciliation cuts each one again from, and wakes it.
func raiseReferenceExcerpts(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with pick as (
			select r.from_kind, r.from_id, r.to_kind, r.to_id from refs r
			where r.from_kind = 'artifact' and r.excerpt_version is not null
			  and not exists (select 1 from artifact_retirements x where x.artifact_id = r.from_id::uuid)
			order by r.from_id, r.to_kind, r.to_id
			limit $1
			for update skip locked
		), marked as (
			update refs r set excerpt_version = null
			from pick p
			where r.from_kind = p.from_kind and r.from_id = p.from_id and r.to_kind = p.to_kind and r.to_id = p.to_id
			returning 1
		)
		select count(*) from marked`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(ctx, `select pg_notify('dispatch_excerpts_owed', '')`); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("cleared the excerpt version of %d stored mentions, which the reconciliation cuts again", raised), nil
}

// raiseCheckStates marks up to extra issues that hold check states, and are owed no settle, owed
// one, through the server's own check_states_owe, which wakes the settler. The marks are made in a
// materialized CTE, so each call is made once whatever the count reads of it.
func raiseCheckStates(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with owed as materialized (
			select i.issue_key, check_states_owe(i.issue_key) from (
				select distinct s.issue_key from check_state_sets s
				where not exists (select 1 from check_states_owed o where o.issue_key = s.issue_key)
				order by s.issue_key
				limit $1
			) i
		)
		select count(*) from owed`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("marked %d issues that hold check states owed a settle again", raised), nil
}
