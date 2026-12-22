package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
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
			hows[i] = "counted with the worker stopped, before the phase's writes (its step 2)" + def.drainedLast()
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
			hows[i] = how + def.drainedLast()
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

// drainedLast says, of a re-mark loop whose drain is last, that R, its count at step 2, was read
// after step 1's drain of it read its own count at 0 twice, and why the hold does not stop it; ""
// for any other loop. The drain's count can be narrower than the loop's (phaseDrain.drained), so
// R can be above 0.
func (def backgroundLoopDef) drainedLast() string {
	if def.drain == nil || !def.drain.last {
		return ""
	}
	return "; R was read after step 1's drain of it, after every other loop's, read the work that drain counts at 0 and at 0 again a poll later, since " + def.why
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
		return "", &raiseShortError{def: def, message: fmt.Sprintf("%s: the raise %s needs %d done %s to mark owed again, and the copy holds %d", def.name, formula, extra, def.unit, raised)}
	}
	return fmt.Sprintf("%s: from %d %s owed to %d, %s", how, owed, def.unit, owed+raised, formula), nil
}

// raiseShortError is a raise of loop def the copy holds too little done work for.
type raiseShortError struct {
	def     backgroundLoopDef
	message string
}

func (e *raiseShortError) Error() string { return e.message }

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

// raiseCheckStates marks up to extra issues owed a settle, by issue key, through the server's own
// check_states_owe, which wakes the settler: each issue no mark names that a trigger of
// check_states_owed can mark (migration 20261206090012's functions), as the loop's count counts
// every issue a trigger marked, whether or not its settle publishes a state. Those are the issues
// holding check states; a check result's check's issue, which a retraction's trigger marks; an
// issue whose Verification document, by the check block trigger's own test, holds a check block;
// the issue of each pull_request_heads row; and an issue whose link names a pull request, which
// the link's trigger marks and which holds every link holder the head's trigger reaches. The tree,
// project and former head triggers mark only issues holding an open attributed head or a link
// naming a pull request, which those already hold. The marks are made in a materialized CTE, so
// each call is made once whatever the count reads of it.
func raiseCheckStates(ctx context.Context, tx pgx.Tx, extra int64) (int64, string, error) {
	var raised int64
	if err := tx.QueryRow(ctx, `
		with owed as materialized (
			select i.issue_key, check_states_owe(i.issue_key) from (
				select reach.issue_key from (
					select issue_key from check_states
					union select issue_key from check_state_sets
					union select check_issue_key from check_results
					union select a.issue_key from artifacts a
						where (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'))
						  and exists (select 1 from document_blocks b where b.artifact_id = a.id and b.type = 'check')
					union select issue_key from pull_request_heads
					union select issue_key from issue_external_links
						where url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'
				) reach
				where reach.issue_key is not null
				  and not exists (select 1 from check_states_owed o where o.issue_key = reach.issue_key)
				order by reach.issue_key
				limit $1
			) i
		)
		select count(*) from owed`, extra).Scan(&raised); err != nil {
		return 0, "", err
	}
	return raised, fmt.Sprintf("marked %d issues owed a settle again, each one no mark named that a trigger of check_states_owed can mark: "+
		"one holding check states or a check result's check, one whose Verification document holds a check block, one a pull request head is attributed to, "+
		"or one whose link names a pull request", raised), nil
}

// summaryIssues is how many issues a summary of the check states settler's owed marks names.
const summaryIssues = 10

// summarizeCheckStatesOwed says what the check states settler's count counted (check_states_owed):
// its issues and marks; the issues due now, which the settler's next pass takes, and those due
// later, each by the most failures their marks count, and when the later ones fall due; up to
// summaryIssues issues as samples, the most failures first; and for up to summaryIssues issues
// whose marks count failures, each head pull_request_heads attributes to it, with the keys the
// copy's CI-record bucket holds of its pull request at that commit (headKeysListed). A failed read
// of that bucket leaves only a count in the database (check_states_owed.failures), so the heads
// and their keys are what the copy shows of its cause.
func summarizeCheckStatesOwed(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext) []string {
	var marks int64
	var now, later [3]int64
	var from, to *time.Time
	if err := conn.QueryRow(ctx, `
		with issues as (
			select bool_or(due_at <= now()) as due_now, least(max(failures), 2) as failures, min(due_at) as next_due
			from check_states_owed group by issue_key
		)
		select (select count(*) from check_states_owed),
			count(*) filter (where due_now and failures = 0), count(*) filter (where due_now and failures = 1),
			count(*) filter (where due_now and failures = 2), count(*) filter (where not due_now and failures = 0),
			count(*) filter (where not due_now and failures = 1), count(*) filter (where not due_now and failures = 2),
			min(next_due) filter (where not due_now), max(next_due) filter (where not due_now)
		from issues`).Scan(&marks, &now[0], &now[1], &now[2], &later[0], &later[1], &later[2], &from, &to); err != nil {
		return []string{"its owed marks could not be read: " + err.Error()}
	}
	falling := ""
	if from != nil && to != nil {
		falling = fmt.Sprintf("; falling due from %s to %s", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	lines := []string{
		fmt.Sprintf("its count counted %d issues holding %d marks in check_states_owed", now[0]+now[1]+now[2]+later[0]+later[1]+later[2], marks),
		fmt.Sprintf("due now (due_at <= now(), which the settler's next pass takes): %d issues; by failures 0: %d, 1: %d, 2+: %d",
			now[0]+now[1]+now[2], now[0], now[1], now[2]),
		fmt.Sprintf("due later (marks only the settler leaves: a read again after a failed read of the CI record, failures 1 and up, or when a CI record leaves the bucket, failures 0): "+
			"%d issues; by failures 0: %d, 1: %d, 2+: %d%s", later[0]+later[1]+later[2], later[0], later[1], later[2], falling),
	}
	rows, err := conn.Query(ctx, `
		select issue_key, min(due_at), max(failures), bool_or(due_at <= now()), count(*)
		from check_states_owed group by issue_key
		order by max(failures) desc, min(due_at), issue_key limit $1`, summaryIssues)
	if err != nil {
		return append(lines, "its sample issues could not be read: "+err.Error())
	}
	for rows.Next() {
		var issue string
		var due time.Time
		var failures, n int64
		var dueNow bool
		if err := rows.Scan(&issue, &due, &failures, &dueNow, &n); err != nil {
			rows.Close()
			return append(lines, "its sample issues could not be read: "+err.Error())
		}
		when, unit := "later", "marks"
		if dueNow {
			when = "now"
		}
		if n == 1 {
			unit = "mark"
		}
		lines = append(lines, fmt.Sprintf("sample %s: due_at %s (%s), failures %d, %d %s", issue, due.UTC().Format(time.RFC3339), when, failures, n, unit))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return append(lines, "its sample issues could not be read: "+err.Error())
	}

	const bucket = "the copy's NATS CI-record bucket (cistore settler lookup)"
	lines = append(lines, "the settler reads CI from "+bucket+", and Dispatch's database keeps no error class of a failed read: only Dispatch's log names one")
	var kv nats.KeyValue
	if js == nil {
		lines = append(lines, "no -nats was given, so "+bucket+" was not read")
	} else if kv, err = js.KeyValue(bus.CIStateBucket); err != nil {
		lines = append(lines, bucket+" could not be opened: "+err.Error())
	} else {
		read, cancel := context.WithTimeout(ctx, backgroundNATSWait)
		limits, err := streamLimits(read, js, "KV_"+bus.CIStateBucket)
		cancel()
		if err != nil {
			limits = err.Error()
		}
		lines = append(lines, bucket+": "+limits)
	}

	rows, err = conn.Query(ctx, `
		select o.issue_key, h.repo, h.number, h.head_sha, h.state, h.ci_read_sha, h.ci_gave_up_sha, h.ci_record_expires_at,
			exists (select 1 from check_states s where s.issue_key = o.issue_key and lower(s.repo) = lower(h.repo)
				and s.head_sha = h.head_sha and s.ci_case = 'read_failed')
		from (
			select issue_key, max(failures) as failures, min(due_at) as due from check_states_owed
			group by issue_key having max(failures) > 0
			order by max(failures) desc, min(due_at), issue_key limit $1
		) o
		left join pull_request_heads h on h.issue_key = o.issue_key
		order by o.failures desc, o.due, o.issue_key, h.repo, h.number`, summaryIssues)
	if err != nil {
		return append(lines, "the heads of its issues with failures could not be read: "+err.Error())
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var repo, sha, state, readSHA, gaveUp *string
		var number *int
		var expires *time.Time
		var readFailed bool
		if err := rows.Scan(&issue, &repo, &number, &sha, &state, &readSHA, &gaveUp, &expires, &readFailed); err != nil {
			return append(lines, "the heads of its issues with failures could not be read: "+err.Error())
		}
		if repo == nil {
			lines = append(lines, "head of "+issue+": none, since pull_request_heads attributes no pull request to it")
			continue
		}
		none := func(s *string) string {
			if s == nil {
				return "none"
			}
			return *s
		}
		expiry, published := "none", "no"
		if expires != nil {
			expiry = expires.UTC().Format(time.RFC3339)
		}
		if readFailed {
			published = "yes"
		}
		line := fmt.Sprintf("head of %s: %s#%d at %s, %s, ci_read_sha %s, ci_gave_up_sha %s, ci_record_expires_at %s, a check state published read_failed there: %s",
			issue, *repo, *number, *sha, *state, none(readSHA), none(gaveUp), expiry, published)
		if kv != nil {
			line += "; " + headKeysListed(ctx, kv, *repo, *number, *sha)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return append(lines, "the heads of its issues with failures could not be read: "+err.Error())
	}
	return lines
}

// headKeysListed says how many keys the CI-record bucket kv holds of pull request number at sha,
// how many of them are repo's in any case, and how long the list took, listed as the settler's
// lookup lists them (cistore's headKeys): one watch of the keys alone, *.*.pr<number>.<sha>,
// within cistore.RecordWait, past which the settler's read fails and leaves a retry mark.
func headKeysListed(ctx context.Context, kv nats.KeyValue, repo string, number int, sha string) string {
	owner, name, _ := strings.Cut(repo, "/")
	n := strconv.Itoa(number)
	own := cistore.Key(owner, name, n, sha)
	list, cancel := context.WithTimeout(ctx, cistore.RecordWait)
	defer cancel()
	start := time.Now()
	w, err := kv.Watch("*.*.pr"+cievidence.Segment(n)+"."+cievidence.Segment(sha), nats.MetaOnly(), nats.IgnoreDeletes(), nats.Context(list))
	if err != nil {
		return fmt.Sprintf("the list of the bucket's keys of #%d at that commit failed: %v", number, err)
	}
	defer func() { _ = w.Stop() }()
	var all, theirs int
	for {
		select {
		case entry, ok := <-w.Updates():
			if !ok {
				return fmt.Sprintf("the list of the bucket's keys of #%d at that commit ended %.3f s in, before it listed every key, after %d", number, time.Since(start).Seconds(), all)
			}
			if entry == nil {
				unit := "keys"
				if all == 1 {
					unit = "key"
				}
				return fmt.Sprintf("the bucket holds %d %s of #%d at that commit, %d under %s in any case, listed in %.3f s (the settler's lookup waits at most %s)",
					all, unit, number, theirs, repo, time.Since(start).Seconds(), cistore.RecordWait)
			}
			all++
			if strings.EqualFold(entry.Key(), own) {
				theirs++
			}
		case <-list.Done():
			return fmt.Sprintf("the list of the bucket's keys of #%d at that commit did not end within %s, past which the settler's lookup fails; %d keys were listed", number, cistore.RecordWait, all)
		}
	}
}
