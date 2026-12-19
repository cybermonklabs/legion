package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// WritingCheckRewriteRequested is the outcome of the row a person's Rewrite request writes, whose
// reader is the person who asked for it (WritingCheckEvent.Reader). Migration 20261212193654 lists
// every outcome writing_check_events admits.
const WritingCheckRewriteRequested = "rewrite_requested"

// The outcomes the writing check records for a write that took place (api/writing_check.go).
const (
	// WritingCheckFindings is a write in which the check found at least one sentence that breaks
	// a rule; the write went on, and the row names the rules and the fields.
	WritingCheckFindings = "findings"
	// WritingCheckClean is a write the check read and found no break in.
	WritingCheckClean = "clean"
	// WritingCheckExemptPerson is a person writing for themselves.
	WritingCheckExemptPerson = "exempt_person"
	// WritingCheckExemptDaemon is a project's Legion daemon, or a person's act its session made.
	WritingCheckExemptDaemon = "exempt_daemon"
	// WritingCheckExemptSystem is Dispatch's own writer, or an actor that is neither a session
	// nor a person.
	WritingCheckExemptSystem = "exempt_system"
	// WritingCheckExemptUnreadUpload is an uploaded file the check does not read.
	WritingCheckExemptUnreadUpload = "exempt_unread_upload"
	// WritingCheckExemptGenerated is a plugin's generated reply on a delivery reply route.
	WritingCheckExemptGenerated = "exempt_generated"
	// WritingCheckExemptPersonTyped is a write a person typed themselves in a session.
	WritingCheckExemptPersonTyped = "exempt_person_typed"
	// WritingCheckExemptNoReader is an agent's write whose text no person reads.
	WritingCheckExemptNoReader = "exempt_no_reader"
	// WritingCheckFault is a write whose checker failed while it read the write's text: the write
	// went on, and the row's detail holds the checker's panic.
	WritingCheckFault = "check_fault"
)

// WritingCheckOutcomes are the outcomes this build writes. The migrations reserve the others,
// which no writer in this build records.
var WritingCheckOutcomes = []string{
	WritingCheckRewriteRequested, WritingCheckFindings, WritingCheckClean, WritingCheckExemptPerson,
	WritingCheckExemptDaemon, WritingCheckExemptSystem, WritingCheckExemptUnreadUpload,
	WritingCheckExemptGenerated, WritingCheckExemptPersonTyped, WritingCheckExemptNoReader, WritingCheckFault,
}

// WritingCheckEvent is one row of writing_check_events: what the writing check decided for one
// write, or a Rewrite a person asked for. Every string the write did not carry is "", stored as
// null.
type WritingCheckEvent struct {
	Route      string
	Method     string
	ActorKind  string
	ActorID    string
	ActSession string
	TokenID    string
	Outcome    string
	Rules      []string
	Fields     []string
	Detail     string
	// Reader is the login of the person who reads the write's text, as the server decided it from
	// the record; "" where no person reads it. A Rewrite request (rewrite_requested) names the
	// person who asked for it, who reads the text.
	Reader string
	// Project is the project of the text's issue or document, "" where the writer did not record
	// it.
	Project string
	// WriteID is the id of the write the row decides, where more than one row records one write;
	// "" for a row that is its write's only one.
	WriteID string
	// At is when the row was decided: the server's clock, which a test fixes; zero is the
	// database's now().
	At time.Time
}

// writingCheckEventRecord is one row of WritingCheckEventsJSON, named as WritingCheckEventsInsert
// reads it (jsonb_to_recordset).
type writingCheckEventRecord struct {
	Route      string     `json:"route"`
	Method     string     `json:"method"`
	ActorKind  string     `json:"actor_kind"`
	ActorID    string     `json:"actor_id"`
	ActSession string     `json:"act_session"`
	TokenID    string     `json:"token_id"`
	Outcome    string     `json:"outcome"`
	Rules      []string   `json:"rules"`
	Fields     []string   `json:"fields"`
	Detail     string     `json:"detail"`
	Reader     string     `json:"reader"`
	Project    string     `json:"project"`
	WriteID    string     `json:"write_id"`
	At         *time.Time `json:"created_at"`
}

// WritingCheckEventsJSON is events as the one jsonb array WritingCheckEventsInsert writes, "[]" for
// none.
func WritingCheckEventsJSON(events []WritingCheckEvent) ([]byte, error) {
	records := make([]writingCheckEventRecord, len(events))
	for i, event := range events {
		records[i] = writingCheckEventRecord{
			Route: event.Route, Method: event.Method, ActorKind: event.ActorKind, ActorID: event.ActorID,
			ActSession: event.ActSession, TokenID: event.TokenID, Outcome: event.Outcome,
			Rules: event.Rules, Fields: event.Fields,
			Detail: event.Detail, Reader: event.Reader, Project: event.Project, WriteID: event.WriteID,
		}
		// An empty list is the column's '{}', which a JSON null would not give.
		if records[i].Rules == nil {
			records[i].Rules = []string{}
		}
		if records[i].Fields == nil {
			records[i].Fields = []string{}
		}
		if !event.At.IsZero() {
			records[i].At = &event.At
		}
	}
	return json.Marshal(records)
}

// WritingCheckEventsInsert is the one statement that writes the rows of the jsonb array the
// placeholder rows names (WritingCheckEventsJSON) where condition, a SQL boolean, holds. A keyed
// write's commit step runs it as a data-modifying CTE of the statement it already sends
// (api's markRequestKeyCommitted), so the rows commit with the write they record.
func WritingCheckEventsInsert(rows, condition string) string {
	return `insert into writing_check_events (
			route, method, actor_kind, actor_id, act_session, token_id, outcome,
			rules, fields, detail, reader, project, write_id, created_at
		)
		select r.route, r.method, r.actor_kind, r.actor_id, nullif(r.act_session, ''), nullif(r.token_id, ''), r.outcome,
			r.rules, r.fields, nullif(r.detail, ''), nullif(r.reader, ''), nullif(r.project, ''), nullif(r.write_id, ''),
			coalesce(r.created_at, now())
		from jsonb_to_recordset(` + rows + `::jsonb) as r(
			route text, method text, actor_kind text, actor_id text, act_session text, token_id text, outcome text,
			rules text[], fields text[], detail text, reader text, project text, write_id text, created_at timestamptz
		)
		where ` + condition
}

// InsertWritingCheckEvent records one decision of the writing check that no write's transaction
// carried (a keyed write's rows commit with it, WritingCheckEventsInsert), or a Rewrite a person
// asked for. It runs in a transaction of its own, never inside the write's own transaction, so
// the caller logs a failure and lets the write go on.
//
// The row is the check's record of a write, and no part of the request's own write, so its
// transaction takes no commit step a keyed request's context carries (WithoutBeforeCommit): that
// step marks the request's Idempotency-Key committed, which only the request's own write does.
func (s *Store) InsertWritingCheckEvent(ctx context.Context, event WritingCheckEvent) error {
	rows, err := WritingCheckEventsJSON([]WritingCheckEvent{event})
	if err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	tx, err := s.Pool.Begin(WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, WritingCheckEventsInsert("$1", "true"), rows); err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	return nil
}

const (
	WritingCheckRetention        = 90 * 24 * time.Hour
	WritingCheckCountedRetention = 366 * 24 * time.Hour
)

// WritingCheckCountsStatementTimeout ends a count over the 366-day window while its caller still
// waits, as the search coverage report's bound does (embedqueue.CoverageStatementTimeout).
const WritingCheckCountsStatementTimeout = 10 * time.Second

// ErrWritingCheckCountsTimedOut is a count Postgres ended at its statement bound: its counts are
// unknown, which is no count of zero.
var ErrWritingCheckCountsTimedOut = errors.New("the writing-check counts ran past their statement bound")

// This is the deployed partial index's compatibility predicate, not the emitted metric set.
const countedRow = `(outcome in ('rewrite_requested', 'held', 'rewrite_posted', 'passed', 'posted_unreviewed')
	or (outcome in ('findings', 'posted_as_written')
		or (outcome = 'reviewed_after' and cardinality(rules) > 0)))`

var (
	sweepPastCountedRetention = `delete from writing_check_events where created_at < now() - $1::interval`
	sweepUncountedRows        = `delete from writing_check_events where created_at < now() - $1::interval and not ` + countedRow
)

// SweepWritingCheckEvents applies the two deployed retentions without a lease.
func (s *Store) SweepWritingCheckEvents(ctx context.Context) (int64, error) {
	var deleted int64
	for _, sweep := range []struct {
		sql       string
		retention time.Duration
	}{{sweepPastCountedRetention, WritingCheckCountedRetention}, {sweepUncountedRows, WritingCheckRetention}} {
		tag, err := s.Pool.Exec(ctx, sweep.sql, fmt.Sprintf("%d seconds", int64(sweep.retention/time.Second)))
		if err != nil {
			return deleted, fmt.Errorf("sweep writing check events: %w", err)
		}
		deleted += tag.RowsAffected()
	}
	return deleted, nil
}

type WritingCheckCounts struct {
	First  string            `json:"first"`
	Last   string            `json:"last"`
	Days   []WritingCheckDay `json:"days"`
	Items  []WritingCheckRow `json:"items"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

// WritingCheckDay counts raw decisions, including compatibility outcomes still present.
type WritingCheckDay struct {
	Day      string         `json:"day"`
	Total    int            `json:"total"`
	Outcomes map[string]int `json:"outcomes"`
	Routes   map[string]int `json:"routes"`
}

// WritingCheckRow is one UTC day, project and person. Unknown ownership is the empty string.
type WritingCheckRow struct {
	Day                     string `json:"day"`
	Project                 string `json:"project"`
	Person                  string `json:"person"`
	WordQuestions           int    `json:"word_questions"`
	Texts                   int    `json:"texts"`
	TextsUnread             int    `json:"texts_unread"`
	AsksAnswered            int    `json:"asks_answered"`
	AsksRepliedBeforeAnswer int    `json:"asks_replied_before_answer"`
	RewriteUses             int    `json:"rewrite_uses"`
	DefineUses              int    `json:"define_uses"`
}

// Each source is grouped independently, then summed by day/project/person.
// Answer metrics intentionally count user actors without an acting session, not typed sessions.
// An approval-kind ask.answered holds no answer of the person: the review route writes one beside
// its reviews, and an approval carry writes one in the reviewer's name. A person answers an
// approval request by a review that names the ask and carries no earlier approval.
var countWritingCheckRows = `
select day::text, project, person,
	sum(word_questions)::int, sum(texts)::int, sum(texts_unread)::int, sum(asks_answered)::int,
	sum(asks_replied)::int, sum(rewrite_uses)::int, sum(define_uses)::int
from (
	select day, coalesce(project, '') as project, coalesce(person, '') as person,
		count(*) filter (where source = 'event' and about_words) as word_questions,
		count(*) filter (where source = 'event') as texts,
		count(*) filter (where source = 'event' and state <> 'done') as texts_unread,
		0 as asks_answered, 0 as asks_replied, 0 as rewrite_uses,
		count(*) filter (where source = 'define') as define_uses
	from word_questions
	where day >= $1::date and day <= $2::date
	group by 1, 2, 3
	union all
	select (e.created_at at time zone 'UTC')::date,
		coalesce(e.project_key, i.project_key, ar.project_key, ai.project_key, ''),
		` + CanonicalLoginSQL("e.actor->>'id'") + ` collate "C", 0, 0, 0,
		count(distinct e.answered_ask_id),
		count(distinct e.answered_ask_id) filter (where exists (
			select 1 from comments c
			where c.ask_id = ` + CastableUUID("e.answered_ask_id") + ` and c.created_at < e.created_at
				and c.author->>'kind' = 'user' and coalesce(c.author->'act'->>'session', '') = '')),
		0, 0
	from (
		select events.*, case when type = 'ask.answered' then payload->>'id' else payload->>'ask_id' end as answered_ask_id
		from events
		where (type = 'ask.answered' and coalesce(payload->>'kind', '') <> 'approval'
			or type in ('artifact.approved', 'artifact.changes_requested')
				and payload->>'ask_id' is not null and payload->>'carries_version' is null)
	) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	where e.actor->>'kind' = 'user' and coalesce(e.actor->'act'->>'session', '') = ''
		and coalesce(e.payload->>'restored', 'false') <> 'true'
		and e.created_at >= $3 and e.created_at < $4
	group by 1, 2, 3
	union all
	select (created_at at time zone 'UTC')::date, coalesce(project, ''), ` + CanonicalLoginSQL("coalesce(reader, '')") + ` collate "C",
		0, 0, 0, 0, 0, count(*), 0
	from writing_check_events
	where created_at >= $3 and created_at < $4 and outcome = 'rewrite_requested'
	group by 1, 2, 3
) counted
group by 1, 2, 3`

// CountWritingCheck returns a stable page of grouped rows and every requested UTC day. Each of its
// statements runs under bound, WritingCheckCountsStatementTimeout where it is zero.
func (s *Store) CountWritingCheck(ctx context.Context, first, last time.Time, limit, offset int, bound time.Duration) (WritingCheckCounts, error) {
	counts, err := s.countWritingCheck(ctx, first, last, limit, offset, cmp.Or(bound, WritingCheckCountsStatementTimeout))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" { // query_canceled: the statement bound ended it
		return WritingCheckCounts{}, fmt.Errorf("%w: %w", ErrWritingCheckCountsTimedOut, err)
	}
	return counts, err
}

func (s *Store) countWritingCheck(ctx context.Context, first, last time.Time, limit, offset int, bound time.Duration) (WritingCheckCounts, error) {
	first, last = first.UTC(), last.UTC()
	from := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.UTC)
	through := time.Date(last.Year(), last.Month(), last.Day(), 0, 0, 0, 0, time.UTC)
	until := through.AddDate(0, 0, 1)
	counts := WritingCheckCounts{
		First: from.Format(time.DateOnly), Last: through.Format(time.DateOnly),
		Days: []WritingCheckDay{}, Items: []WritingCheckRow{}, Limit: limit, Offset: offset,
	}
	byDay := map[string]*WritingCheckDay{}
	for day := from; day.Before(until); day = day.AddDate(0, 0, 1) {
		counts.Days = append(counts.Days, WritingCheckDay{Day: day.Format(time.DateOnly), Outcomes: map[string]int{}, Routes: map[string]int{}})
	}
	for i := range counts.Days {
		byDay[counts.Days[i].Day] = &counts.Days[i]
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return WritingCheckCounts{}, fmt.Errorf("count writing check events: %w", err)
	}
	defer endRead(ctx, tx)
	if _, err := tx.Exec(ctx, StatementTimeoutSetting(bound)); err != nil {
		return WritingCheckCounts{}, fmt.Errorf("bound writing check counts: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select (created_at at time zone 'UTC')::date::text, outcome, method || ' ' || route, count(*)::int
		from writing_check_events where created_at >= $1 and created_at < $2 group by 1, 2, 3`, from, until)
	if err != nil {
		return WritingCheckCounts{}, fmt.Errorf("count writing check events: %w", err)
	}
	for rows.Next() {
		var day, outcome, route string
		var n int
		if err := rows.Scan(&day, &outcome, &route, &n); err != nil {
			rows.Close()
			return WritingCheckCounts{}, fmt.Errorf("count writing check events: %w", err)
		}
		if counted := byDay[day]; counted != nil {
			counted.Total += n
			counted.Outcomes[outcome] += n
			counted.Routes[route] += n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return WritingCheckCounts{}, fmt.Errorf("count writing check events: %w", err)
	}
	rows, err = tx.Query(ctx, `select *, count(*) over ()::int from (`+countWritingCheckRows+`) listed
		order by 1, 2, 3 limit $5 offset $6`, from, through, from, until, limit, offset)
	if err != nil {
		return WritingCheckCounts{}, fmt.Errorf("count the records: %w", err)
	}
	for rows.Next() {
		var row WritingCheckRow
		if err := rows.Scan(&row.Day, &row.Project, &row.Person, &row.WordQuestions, &row.Texts, &row.TextsUnread,
			&row.AsksAnswered, &row.AsksRepliedBeforeAnswer, &row.RewriteUses, &row.DefineUses, &counts.Total); err != nil {
			rows.Close()
			return WritingCheckCounts{}, fmt.Errorf("count the records: %w", err)
		}
		counts.Items = append(counts.Items, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return WritingCheckCounts{}, fmt.Errorf("count the records: %w", err)
	}
	if len(counts.Items) == 0 && offset > 0 {
		if err := tx.QueryRow(ctx, `select count(*)::int from (`+countWritingCheckRows+`) listed`,
			from, through, from, until).Scan(&counts.Total); err != nil {
			return WritingCheckCounts{}, fmt.Errorf("count the records: %w", err)
		}
	}
	return counts, nil
}
