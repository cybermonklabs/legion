package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type IssueTextState struct {
	Start       IssueQueueStart
	Marks       []IssueTextMark
	CurrentHash *string

	markIDs []int64
}

const currentIssueText = `issue_embedding_text(i.title, issue_embedding_spec(i.key))`

var markTexts = ` from search_upkeep_marks m
	left join search_upkeep_mark_texts t on t.mark_id = m.id
	left join artifact_versions v on m.source = 'issue_text' and v.id = m.version_id
	cross join lateral (
		select case when t.mark_id is not null then t.markdown else ` + versions.TextOf("v") + ` end offset 0
	) md(markdown)
	cross join lateral (
		select case when m.source = 'issue_text' then issue_embedding_text(m.title, md.markdown) end offset 0
	) body(text)`

var issueTextMarks = `select m.key, m.source, m.id, m.written_at,
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex')` + markTexts + `
	where m.source = any($1) and m.source in ('issue_text', 'issue_item')
	  and m.key = any($2) order by m.id`

const issueVectors = `select id, embedded_hash, case when embedding is not null then embedded_hash end
	from embeddings where kind = 'issue' and id = any($1) order by id for share`

const issueQueueAndCurrent = `select k.key, q.content_hash,
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex')
	from unnest($1::text[]) k(key)
	left join embedding_queue q on q.kind = 'issue' and q.id = k.key
	left join issues i on i.key = k.key
	cross join lateral (
		select case when i.key is not null then ` + currentIssueText + ` end offset 0
	) body(text)`

func (r *runner) readIssueTexts(ctx context.Context, tx pgx.Tx, keys []string) (map[string]*IssueTextState, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	states := make(map[string]*IssueTextState, len(keys))
	for _, key := range keys {
		states[key] = &IssueTextState{}
	}
	rows, err := tx.Query(ctx, issueTextMarks, OwnSources, keys)
	if err != nil {
		return nil, err
	}
	var key, source string
	var mark IssueTextMark
	var marked []string
	_, err = pgx.ForEachRow(rows, []any{&key, &source, &mark.ID, &mark.WrittenAt, &mark.Hash}, func() error {
		state := states[key]
		state.markIDs = append(state.markIDs, mark.ID)
		if source == "issue_text" {
			if len(state.Marks) == 0 {
				marked = append(marked, key)
			}
			state.Marks = append(state.Marks, mark)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(marked) == 0 {
		return states, nil
	}
	if err := r.runAfterIssueMarks(ctx); err != nil {
		return nil, err
	}

	rows, err = tx.Query(ctx, issueVectors, marked)
	if err != nil {
		return nil, err
	}
	var storedHash, vectorHash *string
	_, err = pgx.ForEachRow(rows, []any{&key, &storedHash, &vectorHash}, func() error {
		state := states[key]
		state.Start.StoredHash, state.Start.VectorHash = storedHash, vectorHash
		return nil
	})
	if err != nil {
		return nil, err
	}

	rows, err = tx.Query(ctx, issueQueueAndCurrent, marked)
	if err != nil {
		return nil, err
	}
	var queuedHash, currentHash *string
	_, err = pgx.ForEachRow(rows, []any{&key, &queuedHash, &currentHash}, func() error {
		state := states[key]
		state.Start.QueuedHash, state.CurrentHash = queuedHash, currentHash
		return nil
	})
	if err != nil {
		return nil, err
	}
	return states, nil
}
