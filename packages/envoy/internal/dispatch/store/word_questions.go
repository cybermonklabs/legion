package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

// ReaderWords is what a person asked about before a time, for a model that writes a text of project. A word that
// the person asked about in another project stays out while that project is private, since others read what Rewrite
// writes and Define builds the same record. A word whose project is not known stays out while any project is private.
func (s *Store) ReaderWords(ctx context.Context, login string, before time.Time, project string) ([]ReaderWord, error) {
	var until *time.Time
	if !before.IsZero() {
		until = &before
	}
	rows, err := s.Pool.Query(ctx, `
		with asked as (
			select q.id, btrim(word) as word, q.written_at, place
			from word_questions q, unnest(q.words) with ordinality as named(word, place)
			where q.person = $1 and q.state = 'done' and q.about_words
				and ($2::timestamptz is null or q.written_at < $2) and btrim(word) <> ''
				and (q.project = $3 or not exists (select from projects p
					where p.visibility = 'private' and (q.project is null or p.key = q.project)))
		)
		select (array_agg(word order by written_at desc, id desc, place desc))[1], count(distinct id)::int,
			max(written_at)
		from asked group by lower(word)
		order by max(written_at) desc, 1 limit $4`, login, until, project, readerWordsLimit)
	if err != nil {
		return nil, fmt.Errorf("read the words a person asked about: %w", err)
	}
	defer rows.Close()
	words := []ReaderWord{}
	for rows.Next() {
		var word ReaderWord
		if err := rows.Scan(&word.Word, &word.Times, &word.Last); err != nil {
			return nil, fmt.Errorf("read the words a person asked about: %w", err)
		}
		words = append(words, word)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the words a person asked about: %w", err)
	}
	return words, nil
}
