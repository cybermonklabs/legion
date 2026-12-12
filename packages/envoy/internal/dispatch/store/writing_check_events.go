package store

import (
	"context"
	"fmt"
	"time"
)

// WritingCheckRewriteRequested is the outcome of the row a person's Rewrite request writes, whose
// reader is the person who asked for it (WritingCheckEvent.Reader). Migrations 20261119050001 and
// 20261119050002 list every outcome writing_check_events admits.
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
)

// WritingCheckOutcomes are the outcomes this build writes. The migrations reserve the others,
// which no writer in this build records.
var WritingCheckOutcomes = []string{
	WritingCheckRewriteRequested, WritingCheckFindings, WritingCheckClean, WritingCheckExemptPerson,
	WritingCheckExemptDaemon, WritingCheckExemptSystem, WritingCheckExemptUnreadUpload,
	WritingCheckExemptGenerated, WritingCheckExemptPersonTyped, WritingCheckExemptNoReader,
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

// InsertWritingCheckEvent records one decision of the writing check. It runs in a transaction of
// its own, never inside the write's own transaction, so the caller logs a failure and lets the
// write go on.
//
// The row is the check's record of a write, and no part of the request's own write, so its
// transaction takes no commit step a keyed request's context carries (WithoutBeforeCommit): that
// step marks the request's Idempotency-Key committed, which only the request's own write does.
func (s *Store) InsertWritingCheckEvent(ctx context.Context, event WritingCheckEvent) error {
	rules, fields := event.Rules, event.Fields
	if rules == nil {
		rules = []string{}
	}
	if fields == nil {
		fields = []string{}
	}
	tx, err := s.Pool.Begin(WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	defer tx.Rollback(ctx)
	var at *time.Time
	if !event.At.IsZero() {
		at = &event.At
	}
	if _, err := tx.Exec(ctx, `
		insert into writing_check_events (
			route, method, actor_kind, actor_id, act_session, token_id, outcome,
			rules, fields, detail, reader, project, write_id, created_at
		) values ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), $7, $8, $9, nullif($10, ''), nullif($11, ''), nullif($12, ''), nullif($13, ''),
			coalesce($14::timestamptz, now()))
	`, event.Route, event.Method, event.ActorKind, event.ActorID, event.ActSession, event.TokenID, event.Outcome,
		rules, fields, event.Detail, event.Reader, event.Project, event.WriteID, at); err != nil {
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

// countedLoginWhitespace is the set strings.TrimSpace removes. As in graphcensus's
// canonicalLoginSQL, btrim needs this explicit set and translate must lower ASCII alone.
const countedLoginWhitespace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

// Each source is grouped independently, then summed by day/project/person.
// Answer metrics intentionally count user actors without an acting session, not typed sessions.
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
		translate(btrim(e.actor->>'id', '` + countedLoginWhitespace + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') collate "C", 0, 0, 0,
		count(distinct e.payload->>'id'),
		count(distinct e.payload->>'id') filter (where exists (
			select 1 from comments c
			where c.ask_id = ` + CastableUUID("e.payload->>'id'") + ` and c.created_at < e.created_at
				and c.author->>'kind' = 'user' and coalesce(c.author->'act'->>'session', '') = '')),
		0, 0
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
		and coalesce(e.actor->'act'->>'session', '') = ''
		and coalesce(e.payload->>'restored', 'false') <> 'true'
		and e.created_at >= $3 and e.created_at < $4
	group by 1, 2, 3
	union all
	select (created_at at time zone 'UTC')::date, coalesce(project, ''), coalesce(reader, ''),
		0, 0, 0, 0, 0, count(*), 0
	from writing_check_events
	where created_at >= $3 and created_at < $4 and outcome = 'rewrite_requested'
	group by 1, 2, 3
) counted
group by 1, 2, 3`

// CountWritingCheck returns a stable page of grouped rows and every requested UTC day.
func (s *Store) CountWritingCheck(ctx context.Context, first, last time.Time, limit, offset int) (WritingCheckCounts, error) {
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
	rows, err := s.Pool.Query(ctx, `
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
	rows, err = s.Pool.Query(ctx, `select *, count(*) over ()::int from (`+countWritingCheckRows+`) listed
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
		if err := s.Pool.QueryRow(ctx, `select count(*)::int from (`+countWritingCheckRows+`) listed`,
			from, through, from, until).Scan(&counts.Total); err != nil {
			return WritingCheckCounts{}, fmt.Errorf("count the records: %w", err)
		}
	}
	return counts, nil
}
