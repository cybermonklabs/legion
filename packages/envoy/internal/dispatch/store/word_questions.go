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

// word_questions.go stores classified event texts and transactional Define uses.
// Migration 20261119050003 defines their durable records and singleton intake cursor.
// A word question is a record whose verdict is one of the three about words (about_words): the
// person asked what a word means, said they could not understand the text, or complained about its
// words.

// Sources and states written by Define and the event classifier.
const (
	WordQuestionFromEvent  = "event"
	WordQuestionFromDefine = "define"
	WordQuestionPending    = "pending"
	WordQuestionDone       = "done"
	WordQuestionFailed     = "failed"
)

var WordQuestionSources = []string{WordQuestionFromEvent, WordQuestionFromDefine}
var WordQuestionStates = []string{WordQuestionPending, WordQuestionDone, WordQuestionFailed}

// WordRecordsEventTypes are the event types that can contain a person's text.
var WordRecordsEventTypes = []string{
	"comment.created", "comment.answered", "message.created", "message.answered", "ask.opened",
	"ask.answered", "ask.resolved", "artifact.approved", "artifact.changes_requested",
}

// WordRecordsEvent contains stored JSON, not a hydrated event-feed response.
type WordRecordsEvent struct {
	ID        int64
	Type      string
	Actor     json.RawMessage
	Payload   json.RawMessage
	Project   string
	CreatedAt time.Time
	// Carried identifies historical approvals under the stored-review compatibility rule.
	Carried bool
}

// WordRecordsText identifies one text. DecodeError preserves an unreadable event for retry.
// PersonTyped is whether Person came from the client's person-typed mark (a session's write a
// person typed) rather than from a person's own credential, so a count can report such texts apart.
type WordRecordsText struct {
	Key         string
	Person      string
	Kind        string
	DecodeError string
	PersonTyped bool
}

var wordRecordsPage = `
	select e.id, e.type, e.actor, case when e.type = any($4) then e.payload end, e.created_at,
		coalesce(e.project_key, i.project_key, ar.project_key, ai.project_key, ''),
		case when e.type = 'artifact.approved' and not (e.payload ? 'carries_version') then
			artifact_review_carried_version(` + CastableUUID("e.payload->>'artifact_id'") + `,
				case when pg_input_is_valid(e.payload->>'version', 'int4') then (e.payload->>'version')::int end,
				'approved', e.actor, e.payload->>'reason') is not null
			else false end
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	where e.id > $1 and e.id <= $2
	order by e.id limit $3`

// WordRecordsIntake locks the singleton cursor and commits its page and records together.
// safe must come from events.Horizon: event IDs do not follow commit order.
func (s *Store) WordRecordsIntake(ctx context.Context, from time.Time, safe int64, page int, texts func(WordRecordsEvent) []WordRecordsText) (full bool, err error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("records intake: %w", err)
	}
	defer tx.Rollback(context.Background())
	var cursor *int64
	if err := tx.QueryRow(ctx, `select event_id from word_records_cursor for update`).Scan(&cursor); err != nil {
		return false, fmt.Errorf("records intake: read the cursor: %w", err)
	}
	if cursor != nil && *cursor >= safe {
		return false, tx.Commit(ctx)
	}
	if cursor == nil {
		var first *int64
		if err := tx.QueryRow(ctx, `select min(id) from events where id <= $2 and created_at >= $1`, from, safe).Scan(&first); err != nil {
			return false, fmt.Errorf("records intake: find the first event: %w", err)
		}
		start := safe
		if first != nil {
			start = *first - 1
		}
		cursor = &start
	}
	rows, err := tx.Query(ctx, wordRecordsPage, *cursor, safe, page, WordRecordsEventTypes)
	if err != nil {
		return false, fmt.Errorf("records intake: read the event log: %w", err)
	}
	read := make([]WordRecordsEvent, 0, page)
	for rows.Next() {
		var event WordRecordsEvent
		if err := rows.Scan(&event.ID, &event.Type, &event.Actor, &event.Payload, &event.CreatedAt, &event.Project, &event.Carried); err != nil {
			rows.Close()
			return false, fmt.Errorf("records intake: read the event log: %w", err)
		}
		read = append(read, event)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("records intake: read the event log: %w", err)
	}
	batch := &pgx.Batch{}
	for _, event := range read {
		if event.Payload == nil || event.CreatedAt.Before(from) {
			continue
		}
		for _, text := range texts(event) {
			state := WordQuestionPending
			if text.DecodeError != "" {
				state = WordQuestionFailed
			}
			batch.Queue(`
				insert into word_questions (source, text_key, event_id, person, project, written_at, day, kind, state, last_error, person_typed)
				values ('event', $1, $2, nullif($3, ''), nullif($4, ''), $5, ($5 at time zone 'UTC')::date, nullif($6, ''), $7, nullif($8, ''), $9)
				on conflict (text_key) do nothing`,
				text.Key, event.ID, text.Person, event.Project, event.CreatedAt, text.Kind, state, text.DecodeError, text.PersonTyped)
		}
	}
	if batch.Len() > 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return false, fmt.Errorf("records intake: record the texts: %w", err)
		}
	}
	full = len(read) == page
	next := safe
	if full {
		next = read[len(read)-1].ID
	}
	if _, err := tx.Exec(ctx, `update word_records_cursor set event_id = greatest($1::bigint, coalesce(event_id, $1::bigint))`, max(next, *cursor)); err != nil {
		return false, fmt.Errorf("records intake: move the cursor: %w", err)
	}
	return full, tx.Commit(ctx)
}

type WordQuestion struct {
	ID        int64
	EventID   int64
	Person    string
	Kind      string
	WrittenAt time.Time
	Attempts  int
}

// DueWordQuestions reads pending and failed records, longest due first.
// A zero at uses the database clock.
func (s *Store) DueWordQuestions(ctx context.Context, limit int, at time.Time) ([]WordQuestion, error) {
	var now *time.Time
	if !at.IsZero() {
		now = &at
	}
	rows, err := s.Pool.Query(ctx, `
		select id, event_id, coalesce(person, ''), coalesce(kind, ''), written_at, attempts
		from word_questions where state <> 'done' and next_attempt_at <= coalesce($2::timestamptz, now())
		order by next_attempt_at, id limit $1`, limit, now)
	if err != nil {
		return nil, fmt.Errorf("read the records due: %w", err)
	}
	defer rows.Close()
	var due []WordQuestion
	for rows.Next() {
		var q WordQuestion
		if err := rows.Scan(&q.ID, &q.EventID, &q.Person, &q.Kind, &q.WrittenAt, &q.Attempts); err != nil {
			return nil, fmt.Errorf("read the records due: %w", err)
		}
		due = append(due, q)
	}
	return due, rows.Err()
}

// DiscardWordQuestion deletes an event's record that, read again, holds no person's text: a row
// intake wrote for an event it could not decode. The counts read every event row as a text, so
// such a row would count as one. A done row and a Define use stay.
func (s *Store) DiscardWordQuestion(ctx context.Context, id int64) error {
	if _, err := s.Pool.Exec(ctx, `delete from word_questions where id = $1 and source = 'event' and state <> 'done'`, id); err != nil {
		return fmt.Errorf("discard record %d with no person text: %w", id, err)
	}
	return nil
}

type WordVerdict struct {
	Verdict string
	Words   []string
	Model   string
	Answers string
}

// RecordWordVerdict completes a record without replacing a verdict already committed.
func (s *Store) RecordWordVerdict(ctx context.Context, id int64, verdict WordVerdict) error {
	words := verdict.Words
	if words == nil || (verdict.Verdict != "asks_word_meaning" && verdict.Verdict != "cannot_understand" && verdict.Verdict != "jargon_complaint") {
		words = []string{}
	}
	tag, err := s.Pool.Exec(ctx, `
		update word_questions set state = 'done', verdict = $2, words = $3, model = nullif($4, ''),
			answers = nullif($5, ''), attempts = attempts + 1, last_error = null
		where id = $1 and state <> 'done'`, id, verdict.Verdict, words, verdict.Model, verdict.Answers)
	if err != nil {
		return fmt.Errorf("record the verdict of record %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the verdict of record %d: no such record waits for one", id)
	}
	return nil
}

// RecordWordFailure persists the next retry. A zero at uses the database clock.
func (s *Store) RecordWordFailure(ctx context.Context, id int64, answers, failure string, retryAfter time.Duration, at time.Time) error {
	var now *time.Time
	if !at.IsZero() {
		now = &at
	}
	if _, err := s.Pool.Exec(ctx, `
		update word_questions set state = 'failed', attempts = attempts + 1, last_error = $2, answers = nullif($3, ''),
			next_attempt_at = coalesce($5::timestamptz, now()) + make_interval(secs => $4::float8)
		where id = $1 and state <> 'done'`, id, failure, answers, retryAfter.Seconds(), now); err != nil {
		return fmt.Errorf("record the failed classification of record %d: %w", id, err)
	}
	return nil
}

// DefineUse is one Define use: the definition's id, which makes it one record, the person who
// asked, the project of the text, the words they asked about, the agent text they asked about
// ("ask:<id>", "version:<document id>:<number>"), the model that defined them, and when.
type DefineUse struct {
	DefinitionID string
	Person       string
	Project      string
	Words        []string
	Answers      string
	Model        string
	At           time.Time
}

// DefineUseWriter is what RecordDefineUse writes on: a transaction (pgx.Tx), or the pool.
type DefineUseWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RecordDefineUse records a person's Define use as their question about those words, on q: a done
// record with the verdict asks_word_meaning, so the reader's words read it. A second call for one
// definition records nothing.
//
// The record belongs to the request that made the definition (POST /api/v1/definitions), which
// passes its own transaction as q: the definition and its use commit together or not at all, so a
// repeat under the request's Idempotency-Key, answered the definition its key's recovery point
// names (api's replayDefinition), never finds the definition without its use.
func (s *Store) RecordDefineUse(ctx context.Context, q DefineUseWriter, use DefineUse) error {
	if use.DefinitionID == "" || use.Person == "" {
		return errors.New("record a Define use: the definition and the person are required")
	}
	words := use.Words
	if words == nil {
		words = []string{}
	}
	at := cmp.Or(use.At, time.Now())
	if _, err := q.Exec(ctx, `
		insert into word_questions (source, text_key, person, project, written_at, day, answers, verdict, words, model, state, attempts)
		values ('define', 'define:' || $1, $2, nullif($3, ''), $4, ($4 at time zone 'UTC')::date, nullif($5, ''),
			'asks_word_meaning', $6, nullif($7, ''), 'done', 1)
		on conflict (text_key) do nothing`,
		use.DefinitionID, use.Person, use.Project, at, use.Answers, words, use.Model); err != nil {
		return fmt.Errorf("record a Define use: %w", err)
	}
	return nil
}

// ReaderWord is one word a reader asked about: the word as they last wrote it, how many of their
// records name it, and when they last asked.
type ReaderWord struct {
	Word  string    `json:"word"`
	Times int       `json:"times"`
	Last  time.Time `json:"last"`
}

// readerWordsLimit is the most words ReaderWords answers, the ones asked about last.
const readerWordsLimit = 200

// ReaderWordsVisibility keeps a reader's words to those recorded from texts of projects a caller
// reads: Clause is a SQL clause over q.project that binds the caller's visibility as $3
// (access.ProjectClause("q.project", "$3")), and Viewer that argument (access.VisibilityArgument).
// A record of no project (a Define use of a text outside any project) is kept. The zero value keeps
// every word: the reader's own Rewrite and Define read all of theirs.
type ReaderWordsVisibility struct {
	Clause string
	Viewer []byte
}

// readerWordsAskedHead opens the statement's CTE: each word of login's ($1) word questions,
// Define uses included, written before $2 where it is not null, and of a project the visibility
// clause keeps (readerWordsKept, which binds $3 and closes the CTE): the record that names it, when
// it was written, and where in the record's words it stands, so a record that names a word twice
// is still one record.
const readerWordsAskedHead = `
	with asked as (
		select q.id, btrim(word) as word, q.written_at, place
		from word_questions q, unnest(q.words) with ordinality as named(word, place)
		where q.person = $1 and q.state = 'done' and q.about_words
			and ($2::timestamptz is null or q.written_at < $2) and btrim(word) <> ''
			and (q.project is null or `

// everyReaderWord is the zero visibility's clause: it keeps every word, and binds $3, which its
// nil Viewer leaves null, so every statement takes its arguments at the same places.
const everyReaderWord = `$3::jsonb is null`

// kept is v's clause over q.project, which binds $3.
func (v ReaderWordsVisibility) kept() string {
	if v.Clause == "" {
		return everyReaderWord
	}
	return v.Clause
}

// ReaderWords answers the words the person login asked about in their word questions, Define uses
// included, written before before where it is not zero, of the projects visible keeps: each word
// once, however its case differs between records, the most recently asked first, readerWordsLimit
// of them at most.
func (s *Store) ReaderWords(ctx context.Context, login string, before time.Time, visible ReaderWordsVisibility) ([]ReaderWord, error) {
	words, _, err := s.ReaderWordsPage(ctx, login, before, readerWordsLimit, 0, visible)
	return words, err
}

// ReaderWordsPage is one page of ReaderWords's list, limit words from offset, and total, how many
// words the list holds.
func (s *Store) ReaderWordsPage(ctx context.Context, login string, before time.Time, limit, offset int, visible ReaderWordsVisibility) (words []ReaderWord, total int, err error) {
	var until *time.Time
	if !before.IsZero() {
		until = &before
	}
	// The count over every word rides on each word of the page, so the page and its total are one
	// reading. A page past the last word holds no word to carry it, and is counted on its own. A
	// word's times counts the records that name it, once each however often or in whatever case a
	// record names it, and its last writing is the latest record's last naming of it.
	rows, err := s.Pool.Query(ctx, readerWordsAskedHead+visible.kept()+`)
	)
		select (array_agg(word order by written_at desc, id desc, place desc))[1], count(distinct id)::int,
			max(written_at), count(*) over ()::int
		from asked group by lower(word)
		order by max(written_at) desc, 1 limit $4 offset $5`, login, until, visible.Viewer, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("read the words a person asked about: %w", err)
	}
	defer rows.Close()
	words = []ReaderWord{}
	for rows.Next() {
		var word ReaderWord
		if err := rows.Scan(&word.Word, &word.Times, &word.Last, &total); err != nil {
			return nil, 0, fmt.Errorf("read the words a person asked about: %w", err)
		}
		words = append(words, word)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the words a person asked about: %w", err)
	}
	if len(words) == 0 && offset > 0 {
		if err := s.Pool.QueryRow(ctx, readerWordsAskedHead+visible.kept()+`)
	)
			select count(distinct lower(word))::int from asked`, login, until, visible.Viewer).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the words a person asked about: %w", err)
		}
	}
	return words, total, nil
}
