package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type DefineUse struct {
	DefinitionID string
	Person       string
	Project      string
	Words        []string
	Answers      string
	Model        string
	At           time.Time
}

type DefineUseWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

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

func (s *Store) UpdateDefineUseModel(ctx context.Context, q DefineUseWriter, id, served string) error {
	_, err := q.Exec(ctx, `update word_questions set model = $2 where text_key = 'define:' || $1`, id, served)
	return err
}

type ReaderWord struct {
	Word  string    `json:"word"`
	Times int       `json:"times"`
	Last  time.Time `json:"last"`
}

const readerWordsLimit = 200

// WordsSeen narrows a person's words to those whose definition their reader sees. Clause is the condition on a
// row of definitions, by its alias and the parameter that binds Viewer. The zero value keeps every word.
type WordsSeen struct {
	Clause func(definition, viewer string) string
	Viewer []byte
}

type wordsKept struct {
	condition func(parameter string) string
	bound     any
}

func (seen WordsSeen) kept() wordsKept {
	if seen.Clause == nil {
		return wordsKept{}
	}
	return wordsKept{bound: seen.Viewer, condition: func(viewer string) string {
		return `exists (select from definitions d where d.person = q.person and 'define:' || d.id::text = q.text_key
				and ` + seen.Clause("d", viewer) + `)`
	}}
}

func ofNoOtherPrivateProject(project string) wordsKept {
	return wordsKept{bound: project, condition: func(own string) string {
		return `(q.project = ` + own + ` or not exists (select from projects p
				where p.visibility = 'private' and (q.project is null or p.key = q.project)))`
	}}
}

func readerWordsAsked(login string, until *time.Time, kept wordsKept) (string, []any) {
	arguments, condition := []any{login, until}, ""
	if kept.condition != nil {
		arguments, condition = append(arguments, kept.bound), `
			and `+kept.condition("$3")
	}
	return `
	with asked as (
		select q.id, btrim(word) as word, q.written_at, place
		from word_questions q, unnest(q.words) with ordinality as named(word, place)
		where q.person = $1 and q.state = 'done' and q.about_words
			and ($2::timestamptz is null or q.written_at < $2) and btrim(word) <> ''` + condition + `
	)`, arguments
}

// ReaderWords is what a person asked about before a time, for a model that writes a text of project. A word that
// the person asked about in another project stays out while that project is private, since others read what Rewrite
// writes and Define builds the same record. A word whose project is not known stays out while any project is private.
func (s *Store) ReaderWords(ctx context.Context, login string, before time.Time, project string) ([]ReaderWord, error) {
	words, _, err := s.readerWords(ctx, login, before, ofNoOtherPrivateProject(project), readerWordsLimit, 0)
	return words, err
}

func (s *Store) ReaderWordsPage(ctx context.Context, login string, before time.Time, seen WordsSeen, limit, offset int) ([]ReaderWord, int, error) {
	return s.readerWords(ctx, login, before, seen.kept(), limit, offset)
}

func (s *Store) readerWords(ctx context.Context, login string, before time.Time, kept wordsKept, limit, offset int) (words []ReaderWord, total int, err error) {
	var until *time.Time
	if !before.IsZero() {
		until = &before
	}
	asked, arguments := readerWordsAsked(login, until, kept)
	bound := len(arguments)
	rows, err := s.Pool.Query(ctx, asked+`
		select (array_agg(word order by written_at desc, id desc, place desc))[1], count(distinct id)::int,
			max(written_at), count(*) over ()::int
		from asked group by lower(word)
		order by max(written_at) desc, 1 limit $`+strconv.Itoa(bound+1)+` offset $`+strconv.Itoa(bound+2), append(arguments, limit, offset)...)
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
		if err := s.Pool.QueryRow(ctx, asked+`
			select count(distinct lower(word))::int from asked`, arguments...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the words a person asked about: %w", err)
		}
	}
	return words, total, nil
}
