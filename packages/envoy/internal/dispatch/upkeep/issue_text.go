package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type IssueTextReadOptions struct {
	Lock bool

	includeItemMarks bool
	hooks            runnerHooks
}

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

var issueTextMarks = `select m.key, m.source, m.id, m.xid, m.written_at,
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex'), body.text,
	coalesce(octet_length(md.markdown), 0)` + markTexts + `
	where m.source = any($1) and m.source in ('issue_text', 'issue_item') and (m.source = 'issue_text' or $3)
	  and m.key = any($2) order by m.id`

const issueVectors = `select id, embedded_hash, case when embedding is not null then embedded_hash end
	from embeddings where kind = 'issue' and id = any($1)`

const issueQueueAndCurrent = `select k.key, q.content_hash, coalesce(q.dead, false),
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex')
	from unnest($1::text[]) k(key)
	left join embedding_queue q on q.kind = 'issue' and q.id = k.key
	left join issues i on i.key = k.key
	cross join lateral (
		select case when i.key is not null then ` + currentIssueText + ` end offset 0
	) body(text)`

func ReadIssueTextStates(ctx context.Context, tx pgx.Tx, keys []string, opts IssueTextReadOptions) (map[string]*IssueTextState, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	states := make(map[string]*IssueTextState, len(keys))
	for _, key := range keys {
		states[key] = &IssueTextState{}
	}
	rows, err := tx.Query(ctx, issueTextMarks, OwnSources, keys, opts.includeItemMarks)
	if err != nil {
		return nil, err
	}
	var key, source string
	var mark IssueTextMark
	var markedWorkerKeys []string
	_, err = pgx.ForEachRow(rows, []any{&key, &source, &mark.ID, &mark.XID, &mark.WrittenAt, &mark.Hash, new(*string), &mark.MarkdownBytes}, func() error {
		state := states[key]
		if opts.includeItemMarks {
			state.markIDs = append(state.markIDs, mark.ID)
		}
		if source == "issue_text" {
			if opts.includeItemMarks && len(state.Marks) == 0 {
				markedWorkerKeys = append(markedWorkerKeys, key)
			}
			state.Marks = append(state.Marks, mark)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if opts.includeItemMarks {
		keys = markedWorkerKeys
		if len(keys) == 0 {
			return states, nil
		}
		if err := opts.hooks.runAfterIssueMarks(ctx); err != nil {
			return nil, err
		}
	}
	vectorSQL := issueVectors
	if opts.Lock {
		vectorSQL += ` order by id for share`
	}
	rows, err = tx.Query(ctx, vectorSQL, keys)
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

	rows, err = tx.Query(ctx, issueQueueAndCurrent, keys)
	if err != nil {
		return nil, err
	}
	var queue QueueEnd
	_, err = pgx.ForEachRow(rows, []any{&key, &queue.Hash, &queue.Dead, &mark.Hash}, func() error {
		state := states[key]
		state.Start.Queue, state.CurrentHash = queue, mark.Hash
		return nil
	})
	if err != nil {
		return nil, err
	}
	return states, nil
}
