package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	batchEvents         = 500
	batchBytes          = 2 << 20
	batchEntries        = 50_000
	batchStatementBase  = 10 * time.Second
	batchStatementPerMB = time.Second
	rereadFirst         = time.Second
	rereadMax           = 8 * time.Second
	progressEvery       = 30 * time.Second
)

var rereadBackoff = retry.Backoff{Base: rereadFirst, Cap: rereadMax}

const fillHoldName = "search-text-versions-fill"

const (
	batchMessage  = "dispatch: the keyword fill wrote a batch"
	rereadMessage = "dispatch: the keyword fill read again what a fill of a lower rules version passed over"
	resetMessage  = "dispatch: the event log was reset under the keyword fill's cursor; the fill emptied its table and starts again from the first event"
)

// FillToHorizon writes the rows of every event up to the event log's safe horizon once, from the
// fill's cursor, in batches with their rest, and returns: with no hold, so two fills that run at
// once take turns on the cursor row, and with no pause. It reads the horizon again while the
// horizon stands below an id an observation of it saw, 1 s and then up to 8 s apart, so every
// event committed before the call has its rows when it returns. A server runs the fill under its
// hold instead; this is for tests and tools.
//
// An event whose payload the rules cannot read stops it, with the rows of the events before that
// one written and an error that names it.
//
// form selects the database schema for every document-version read (versionReadsOf).
// A database that predates the version-form migrations takes the form versions.ReadForm reads
// from its catalogue.
func FillToHorizon(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	return newFiller(db.Pool, horizon, clock.Real(), db.TextVersionsReachMargin, form).toHorizon(ctx)
}

// FillToHorizonUnpaced is FillToHorizon with no rest between batches: it runs the same batches,
// with the same bounds and rules, to the same horizon, and writes the same rows, but starts each
// batch once the one before it commits rather than after waiting as long as that one ran. The
// rest keeps a fill to at most half of one backend's time on a database a server serves; this is
// for a database no server serves, where the rest protects nothing and about doubles the fill's
// time. Its callers are the seed's keyword fill step (cmd/dispatch-seed's settleKeywordFill) and
// tests.
//
// form selects the database schema for every document-version read (versionReadsOf), as in
// FillToHorizon.
func FillToHorizonUnpaced(ctx context.Context, db *store.Store, horizon *events.Horizon, form versions.Form) error {
	fill := newFiller(db.Pool, horizon, clock.Real(), db.TextVersionsReachMargin, form)
	fill.rest = func(context.Context, time.Duration) error { return nil }
	return fill.toHorizon(ctx)
}

type txBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

type filler struct {
	pool          txBeginner
	horizon       *events.Horizon
	logger        *slog.Logger
	clock         clock.Clock
	holder        uuid.UUID
	pause         func(ctx context.Context) error
	rest          func(ctx context.Context, d time.Duration) error
	maxEvents     int
	bound         batchBound
	reachMargin   time.Duration
	rules         *ruleSet
	reads         *versionReads
	reread        rereadProgress
	progress      progress
	breaches      int
	kept          map[string]struct{}
	maxSweepRows  int
	maxSweepBytes int64
	maxStaleMarks int
	sweepWritten  func(ctx context.Context, tx pgx.Tx, result sweepResult)
}

type progress struct {
	since             time.Time
	events, rows, cut int
}

func newFiller(pool txBeginner, horizon *events.Horizon, c clock.Clock, reachMargin time.Duration, form versions.Form) *filler {
	return &filler{
		pool:          pool,
		horizon:       horizon,
		logger:        slog.Default(),
		clock:         c,
		rest:          c.Sleep,
		maxEvents:     batchEvents,
		bound:         batchBound{bytes: batchBytes, entries: batchEntries},
		reachMargin:   reachMargin,
		rules:         &currentRules,
		reads:         versionReadsOf(form),
		maxSweepRows:  sweepRows,
		maxSweepBytes: sweepBytes,
		maxStaleMarks: sweepStaleMarks,
	}
}

func (f *filler) toHorizon(ctx context.Context) error {
	wait := rereadBackoff.Next(0)
	for {
		safe, err := f.pass(ctx)
		if err != nil {
			return err
		}
		if !f.heldBelow(safe) {
			return nil
		}
		if err := f.clock.Sleep(ctx, wait); err != nil {
			return err
		}
		wait = rereadBackoff.Next(wait)
	}
}

func (f *filler) heldBelow(safe int64) bool {
	return f.horizon.Gap() != events.GapNone || f.horizon.Proven() > safe
}

func (f *filler) pass(ctx context.Context) (int64, error) {
	for {
		safe, err := f.horizon.Safe(ctx)
		if err != nil {
			return 0, fmt.Errorf("keyword fill: read the event log's safe horizon: %w", err)
		}
		if safe == 0 {
			if safe, err = f.horizon.Await(ctx); err != nil {
				return 0, fmt.Errorf("keyword fill: await the event log's safe horizon: %w", err)
			}
		}
		again, err := f.batchesTo(ctx, safe)
		if err != nil || !again {
			return safe, err
		}
		f.horizon.Reset()
	}
}

func (f *filler) batchesTo(ctx context.Context, safe int64) (bool, error) {
	for {
		if f.pause != nil {
			if err := f.pause(ctx); err != nil {
				return false, err
			}
		}
		result, err := f.batch(ctx, safe)
		if result.events > 0 || result.reread {
			f.record(result)
		}
		switch {
		case err != nil:
			return false, err
		case result.reset || result.oldHorizon:
			return true, nil
		case result.reread:
			if err := f.rest(ctx, result.took); err != nil {
				return false, err
			}
			continue
		case result.events == 0:
			return false, nil
		}
		if err := f.rest(ctx, result.took); err != nil {
			return false, err
		}
		if !result.full {
			return false, nil
		}
	}
}

type batchResult struct {
	events            int
	first             int64
	bytes             int64
	entries           int64
	rows, cut         int
	cursor            int64
	reach             *time.Time
	took              time.Duration
	full              bool
	breaches          int
	storedReach       *time.Time
	reset, oldHorizon bool
	reread, raised    bool
	redone            int
}

const (
	batchBoundsQuery = `select set_config('lock_timeout', '5s', true),
	       set_config('idle_in_transaction_session_timeout', '10s', true),
	       set_config('statement_timeout', $1, true)`
	batchStatementQuery = `select set_config('statement_timeout', $1, true)`
	lockCursorQuery     = `select event_id, event_at, reach, rules, token from public.search_text_versions_fill where id = 1 for update`
	createCursorQuery   = `insert into public.search_text_versions_fill (id, event_id, holder, rules) values (1, 0, $1, $2)
	    on conflict (id) do nothing`
	holdCheckQuery = `select exists (select from public.duty_holds h
	                    where h.name = $1 and h.holder = $2 and h.expires_at > now())
	       and (f.holder is null or f.holder = $2
	            or not exists (select from public.duty_holds o
	                            where o.name = $1 and o.holder = f.holder and o.expires_at > now()))
	  from public.search_text_versions_fill f
	 where f.id = 1`
	emptyMarksQuery    = `delete from public.search_text_versions_spec`
	emptyTableQuery    = `delete from public.search_text_versions`
	emptyCursorQuery   = `delete from public.search_text_versions_fill`
	advanceCursorQuery = `update public.search_text_versions_fill
	   set event_id = $1, event_at = $2, reach = greatest(reach, $3::timestamptz), holder = $4,
	       rules = least(rules, $5::smallint), updated_at = now()
	 where id = 1
	returning reach`
	raiseRulesQuery = `update public.search_text_versions_fill set rules = $1::smallint, updated_at = now() where id = 1`
)

const askBodySQL = `(e.payload->>'question') || ' ' || ask_search_suffix(e.payload->'options', e.payload->'answer')`

const itemVectorSQL = `search_vector('', search_text(r.body))`

const readEventsQuery = eventsCandidatesSQL + eventsSizedSQL

const rereadLogTypes = `'comment.deleted', 'comment.edited', 'message.deleted', 'message.edited'`

const rereadEventsQuery = eventsCandidatesSQL + ` and e.type in (` + rereadLogTypes + `)` + eventsSizedSQL

const eventsCandidatesSQL = `
with candidates as (
       select e.id, e.type, e.issue_key, e.artifact_id, e.project_key, e.seq, e.created_at, e.payload,
              case when e.type = any($6::text[]) then ` + askBodySQL + ` end as ask_body,
              case when e.type = any($5::text[]) then octet_length(e.payload::text) else 0 end as payload_size,
              case when e.type = any($5::text[])
                        and e.payload->>'body_truncated' = 'true'
                        and pg_input_is_valid(e.payload->>'id', 'uuid')
                   then coalesce(case when e.type like 'comment.%'
                                        then (select octet_length(c.body) from public.comments c
                                               where c.id = (e.payload->>'id')::uuid)
                                      when e.type like 'message.%'
                                        then (select octet_length(m.body) from public.messages m
                                               where m.id = (e.payload->>'id')::uuid)
                                 end, 0)
                   else 0 end as row_body_size
         from public.events e
        where e.id > $1 and e.id <= $2`

const eventsSizedSQL = `
        order by e.id
        limit $3),
     sized as (
       select c.*, sum(c.payload_size + c.row_body_size) over (order by c.id) as running,
              row_number() over (order by c.id) as n, count(*) over () as candidates
         from candidates c)
select s.id, s.type, s.issue_key, s.artifact_id::text,
       coalesce(s.project_key, i.project_key, ar.project_key, ''), s.seq,
       s.created_at, s.payload, s.ask_body, s.payload_size, s.row_body_size, s.candidates
  from sized s
  left join public.issues i on i.key = s.issue_key
  left join public.artifacts ar on ar.id = s.artifact_id
 where s.n = 1 or s.running <= $4
 order by s.id`

func (f *filler) batch(ctx context.Context, safe int64) (batchResult, error) {
	started := f.clock.Now()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: begin a batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, batchBoundsQuery, statementTimeout(0)); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: bound the batch: %w", err)
	}
	row, err := f.lockCursor(ctx, tx)
	if err != nil {
		return batchResult{}, err
	}
	newest, reset, err := f.checkHoldAndLog(ctx, tx, row, "keyword fill")
	if err != nil {
		return batchResult{}, err
	}
	if reset {
		if err := f.empty(ctx, tx); err != nil {
			return batchResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return batchResult{}, fmt.Errorf("keyword fill: commit the emptied table: %w", err)
		}
		clear(f.kept)
		f.logger.Warn(resetMessage, "cursor", row.event, "newest", newest)
		return batchResult{reset: true}, nil
	}
	if safe > newest {
		return batchResult{oldHorizon: true}, nil
	}
	if row.rules < f.rules.version {
		return f.rereadBatch(ctx, tx, started, row.event, row.rules)
	}
	read, candidates, err := f.readEvents(ctx, tx, row.event, safe)
	if err != nil {
		return batchResult{}, err
	}
	got, n, err := decideVersions(ctx, tx, f.logger, f.rules, f.reads, read, f.bound)
	if err != nil && !errors.Is(err, errUnreadablePayload) {
		return batchResult{}, fmt.Errorf("keyword fill: %w", err)
	}
	unreadable := err
	read = read[:n]
	if got.Bytes > 0 {
		if _, err := tx.Exec(ctx, batchStatementQuery, statementTimeout(got.Bytes)); err != nil {
			return batchResult{}, fmt.Errorf("keyword fill: bound the batch's statements: %w", err)
		}
	}
	result := batchResult{
		events:      len(read),
		bytes:       got.Bytes,
		entries:     got.Entries,
		rows:        len(got.Versions),
		cut:         got.Cut,
		cursor:      row.event,
		full:        unreadable == nil && (n < candidates || candidates == f.maxEvents),
		storedReach: row.reach,
	}
	eventAt := row.eventAt
	if len(read) > 0 {
		last := read[len(read)-1]
		result.first, result.cursor, eventAt = read[0].ID, last.ID, &last.CreatedAt
	}
	if err := insertVersions(ctx, tx, f.reads, got.Versions, false); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: %w", err)
	}
	reach, computed, err := store.ComputeTextVersionsReach(ctx, tx, result.cursor, f.reachMargin)
	if err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: %w", err)
	}
	var reachArg *time.Time
	if computed {
		reachArg = &reach
	}
	if err := tx.QueryRow(ctx, advanceCursorQuery, result.cursor, eventAt, reachArg, f.holderArg(), f.rules.version).
		Scan(&result.reach); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: move the cursor to event %d: %w", result.cursor, err)
	}
	if row.reach != nil {
		for _, e := range read {
			if !e.CreatedAt.After(*row.reach) {
				result.breaches++
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: commit the batch: %w", err)
	}
	f.keep(got.Versions)
	result.took = f.clock.Now().Sub(started)
	if unreadable != nil {
		return result, fmt.Errorf("keyword fill: %w", unreadable)
	}
	return result, nil
}

func insertVersionsQuery(form versions.Form) string {
	return `
	insert into public.search_text_versions
	       (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from,
	        spec_artifact_id, spec_version, search)
	select r.kind, r.id, r.issue_key, r.project_key, r.event_id, r.event_seq, r.started_at, r.body,
	       r.body_from, r.spec_artifact_id::uuid, r.spec_version,
	       case r.kind
	         when 'issue' then issue_search_vector(r.id, r.body,
	           (select ` + form.TextOf("a") + ` from public.artifact_versions a
	             where a.artifact_id = r.spec_artifact_id::uuid and a.number = r.spec_version))
	         else ` + itemVectorSQL + `
	       end
	  from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bigint[], $6::integer[],
	              $7::timestamptz[], $8::text[], $9::text[], $10::text[], $11::integer[])
	       as r (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from,
	             spec_artifact_id, spec_version)`
}

const insertAgainSQL = `
	    on conflict (kind, id, event_seq) do nothing`

type versionReads struct {
	issueRows, specVersions, specEntries, insert, insertAgain string
}

func newVersionReads(form versions.Form) versionReads {
	insert := insertVersionsQuery(form)
	return versionReads{
		issueRows:    issueRowsQuery(form),
		specVersions: specMeasureQuery(form, specStoredEntriesOf(form)),
		specEntries:  specMeasureQuery(form, specEntriesOf(form)),
		insert:       insert,
		insertAgain:  insert + insertAgainSQL,
	}
}

var (
	headVersionReads = newVersionReads(versions.HeadForm)
	baseVersionReads = newVersionReads(versions.BaseForm)
)

func versionReadsOf(form versions.Form) *versionReads {
	if form.HasTextForm() {
		return &headVersionReads
	}
	return &baseVersionReads
}

func insertVersions(ctx context.Context, tx pgx.Tx, reads *versionReads, versions []version, again bool) error {
	if len(versions) == 0 {
		return nil
	}
	n := len(versions)
	kinds, ids, projects, bodies, bodyFroms := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	issueKeys, specArtifacts := make([]*string, n), make([]*string, n)
	eventIDs, seqs, specVersions := make([]int64, n), make([]int32, n), make([]*int32, n)
	startedAts := make([]time.Time, n)
	for index, v := range versions {
		kinds[index], ids[index], issueKeys[index], projects[index] = v.Kind, v.ID, v.IssueKey, v.ProjectKey
		eventIDs[index], seqs[index], startedAts[index] = v.EventID, v.EventSeq, v.StartedAt
		bodies[index], bodyFroms[index] = v.Body, v.BodyFrom
		specArtifacts[index], specVersions[index] = v.SpecArtifactID, v.SpecVersion
	}
	query := reads.insert
	if again {
		query = reads.insertAgain
	}
	tag, err := tx.Exec(ctx, query, kinds, ids, issueKeys, projects, eventIDs, seqs, startedAts, bodies,
		bodyFroms, specArtifacts, specVersions)
	if err != nil {
		return fmt.Errorf("write %d keyword versions: %w", n, err)
	}
	if !again && tag.RowsAffected() != int64(n) {
		return fmt.Errorf("write %d keyword versions: the insert wrote %d", n, tag.RowsAffected())
	}
	return nil
}

type lockedCursor struct {
	event          int64
	eventAt, reach *time.Time
	rules          int
	token          uuid.UUID
}

func (f *filler) lockCursor(ctx context.Context, tx pgx.Tx) (lockedCursor, error) {
	for attempt := 0; ; attempt++ {
		var row lockedCursor
		err := tx.QueryRow(ctx, lockCursorQuery).Scan(&row.event, &row.eventAt, &row.reach, &row.rules, &row.token)
		switch {
		case err == nil:
			return row, nil
		case !errors.Is(err, pgx.ErrNoRows) || attempt > 0:
			return lockedCursor{}, fmt.Errorf("keyword fill: lock the cursor: %w", err)
		}
		if _, err := tx.Exec(ctx, createCursorQuery, f.holderArg(), f.rules.version); err != nil {
			return lockedCursor{}, fmt.Errorf("keyword fill: create the cursor: %w", err)
		}
	}
}

func (f *filler) checkHoldAndLog(ctx context.Context, tx pgx.Tx, row lockedCursor, what string) (newest int64, reset bool, err error) {
	if f.holder != uuid.Nil {
		var holds bool
		if err := tx.QueryRow(ctx, holdCheckQuery, fillHoldName, f.holder).Scan(&holds); err != nil {
			return 0, false, fmt.Errorf("%s: check the hold %q: %w", what, fillHoldName, err)
		}
		if !holds {
			return 0, false, fmt.Errorf("%s: write a batch under the hold %q: %w", what, fillHoldName, duty.ErrHoldLost)
		}
	}
	newest, atCursor, err := events.EventCursorCheck(ctx, tx, row.event)
	if err != nil {
		return 0, false, fmt.Errorf("%s: check the event log against the cursor: %w", what, err)
	}
	var at time.Time
	if row.eventAt != nil {
		at = *row.eventAt
	}
	return newest, events.EventLogWasReset(row.event, at, newest, atCursor), nil
}

func (f *filler) empty(ctx context.Context, tx pgx.Tx) error {
	for _, statement := range []string{emptyMarksQuery, emptyTableQuery, emptyCursorQuery} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("keyword fill: empty the table of a reset log: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, createCursorQuery, f.holderArg(), f.rules.version); err != nil {
		return fmt.Errorf("keyword fill: start the cursor of a reset log: %w", err)
	}
	return nil
}

func (f *filler) holderArg() any {
	if f.holder == uuid.Nil {
		return nil
	}
	return f.holder
}

func statementTimeout(bytes int64) string {
	const mb = 1 << 20
	timeout := batchStatementBase + time.Duration((bytes+mb-1)/mb)*batchStatementPerMB
	return fmt.Sprintf("%dms", timeout.Milliseconds())
}

var ruleTypes = currentRules.types

var askTypes = currentRules.askTypes

func (f *filler) readEvents(ctx context.Context, tx pgx.Tx, cursor, safe int64) ([]event, int, error) {
	return f.readLog(ctx, tx, readEventsQuery, cursor, safe, f.rules.types, f.rules.askTypes)
}

func (f *filler) readLog(ctx context.Context, tx pgx.Tx, query string, after, through int64, types, asks []string) ([]event, int, error) {
	rows, err := tx.Query(ctx, query, after, through, f.maxEvents, f.bound.bytes, types, asks)
	if err != nil {
		return nil, 0, fmt.Errorf("keyword fill: read the events after event %d: %w", after, err)
	}
	defer rows.Close()
	read := make([]event, 0, f.maxEvents)
	var candidates int
	for rows.Next() {
		var e event
		var payload []byte
		var taken int64
		if err := rows.Scan(&e.ID, &e.Type, &e.IssueKey, &e.ArtifactID, &e.Project, &e.Seq, &e.CreatedAt, &payload, &e.AskBody,
			&e.PayloadBytes, &e.RowBodyBytes, &taken); err != nil {
			return nil, 0, fmt.Errorf("keyword fill: read the events after event %d: %w", after, err)
		}
		e.Payload = payload
		read = append(read, e)
		candidates = int(taken)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("keyword fill: read the events after event %d: %w", after, err)
	}
	return read, candidates, nil
}

func (f *filler) record(r batchResult) {
	if r.reread {
		f.logger.Info(rereadMessage,
			"events", r.events, "first_event", r.first, "cursor", r.cursor, "rows", r.rows, "redone", r.redone,
			"cut_bodies", r.cut, "bytes", r.bytes, "entries", r.entries, "raised", r.raised, "batch_ms", r.took.Milliseconds())
		return
	}
	f.logger.Debug(batchMessage,
		"events", r.events, "first_event", r.first, "cursor", r.cursor, "rows", r.rows, "cut_bodies", r.cut,
		"bytes", r.bytes, "entries", r.entries, "reach", r.reach, "batch_ms", r.took.Milliseconds())
	now := time.Now()
	if f.progress.since.IsZero() {
		f.progress.since = now
	}
	f.progress.events += r.events
	f.progress.rows += r.rows
	f.progress.cut += r.cut
	if r.full && now.Sub(f.progress.since) >= progressEvery {
		f.logger.Info("dispatch: the keyword fill is catching up",
			"events", f.progress.events, "rows", f.progress.rows, "cut_bodies", f.progress.cut,
			"cursor", r.cursor, "reach", r.reach, "batch_ms", r.took.Milliseconds())
		f.progress = progress{since: now}
	}
	if r.breaches > 0 {
		f.breaches += r.breaches
		f.logger.Error("dispatch: the keyword fill wrote events whose created_at is at or before the reach it had stored; a search at a cut up to that reach missed their versions",
			"breaches", r.breaches, "breaches_total", f.breaches, "stored_reach", r.storedReach,
			"first_event", r.first, "cursor", r.cursor)
	}
}
