package upkeep

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// IssueTextReadOptions controls whether to return full text and lock vector rows.
// The zero value reads hashes without row locks.
type IssueTextReadOptions struct {
	Texts bool
	Lock  bool

	includeItemMarks bool
	afterMarks       func(context.Context) error
}

// IssueTextState holds the inputs to PlanIssueQueue and optionally the text to enqueue.
type IssueTextState struct {
	Start       IssueQueueStart
	Marks       []IssueTextMark
	CurrentHash *string
	CurrentText *string

	markIDs []int64
}

// issueTextMarks reads marks by row visibility alone, as firstMarks does.
var issueTextMarks = `select m.key, m.source, m.id, m.xid, m.written_at,
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex'), case when $3 then body.text end,
	coalesce(octet_length(vt.markdown_text), 0)
	from search_upkeep_marks m
	left join artifact_versions v on m.source = 'issue_text' and v.id = m.version_id
	cross join lateral (select ` + versions.TextOf("v") + ` offset 0) vt(markdown_text)
	cross join lateral (
		select case when m.source = 'issue_text' then issue_embedding_text(m.title, vt.markdown_text) end offset 0
	) body(text)
	where m.source = any($1) and m.source in ('issue_text', 'issue_item') and (m.source = 'issue_text' or $4)
	  and m.key = any($2) order by m.id`

const keptIssueTextMarks = `select m.key, m.id,
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex'), case when $3 then body.text end,
	coalesce(octet_length(t.markdown), 0)
	from search_upkeep_mark_texts t join search_upkeep_marks m on m.id = t.mark_id
	cross join lateral (select issue_embedding_text(m.title, t.markdown) offset 0) body(text)
	where m.source = any($1) and m.id = any($2)`

const issueVectors = `select id, embedded_hash, case when embedding is not null then embedded_hash end
	from embeddings where kind = 'issue' and id = any($1)`

const issueQueueAndCurrent = `select k.key, q.content_hash, coalesce(q.dead, false),
	encode(sha256(convert_to(body.text, 'UTF8')), 'hex'), case when $2 then body.text end
	from unnest($1::text[]) k(key)
	left join embedding_queue q on q.kind = 'issue' and q.id = k.key
	left join issues i on i.key = k.key
	cross join lateral (
		select case when i.key is not null then issue_embedding_text(i.title, issue_embedding_spec(i.key)) end offset 0
	) body(text)`

// ReadIssueTextStates reads the marks in id order and the current state for the requested
// issue keys. A caller without the worker's locks should use a single repeatable-read snapshot.
func ReadIssueTextStates(ctx context.Context, tx pgx.Tx, keys []string, opts IssueTextReadOptions) (map[string]*IssueTextState, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	states := make(map[string]*IssueTextState, len(keys))
	for _, key := range keys {
		states[key] = &IssueTextState{}
	}
	rows, err := tx.Query(ctx, issueTextMarks, OwnSources, keys, opts.Texts, opts.includeItemMarks)
	if err != nil {
		return nil, err
	}
	var key, source string
	var mark IssueTextMark
	var textIDs []int64
	var markedWorkerKeys []string
	_, err = pgx.ForEachRow(rows, []any{&key, &source, &mark.ID, &mark.XID, &mark.WrittenAt, &mark.Hash, &mark.Text, &mark.MarkdownBytes}, func() error {
		state := states[key]
		if opts.includeItemMarks {
			state.markIDs = append(state.markIDs, mark.ID)
		}
		if source == "issue_text" {
			if opts.includeItemMarks && len(state.Marks) == 0 {
				markedWorkerKeys = append(markedWorkerKeys, key)
			}
			state.Marks = append(state.Marks, mark)
			textIDs = append(textIDs, mark.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Read preserved markdown after the version rows and let it win, including a
	// preserved NULL. Replacing a version and preserving its old text commit together.
	// The mark's markdown bytes count both reads.
	if len(textIDs) != 0 {
		rows, err := tx.Query(ctx, keptIssueTextMarks, OwnSources, textIDs, opts.Texts)
		if err != nil {
			return nil, err
		}
		var keptBytes int64
		_, err = pgx.ForEachRow(rows, []any{&key, &mark.ID, &mark.Hash, &mark.Text, &keptBytes}, func() error {
			marks := states[key].Marks
			i, _ := slices.BinarySearchFunc(marks, mark.ID, func(m IssueTextMark, id int64) int {
				return cmp.Compare(m.ID, id)
			})
			marks[i].Hash, marks[i].Text = mark.Hash, mark.Text
			marks[i].MarkdownBytes += keptBytes
			return nil
		})
		if err != nil {
			return nil, err
		}
		if opts.afterMarks != nil {
			if err := opts.afterMarks(ctx); err != nil {
				return nil, err
			}
		}
	}

	if opts.includeItemMarks {
		// The worker deletes issue_item marks but only reads and locks the vector
		// for an issue whose text marks it will apply.
		keys = markedWorkerKeys
		if len(keys) == 0 {
			return states, nil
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

	// Issue writers cannot change the current text while the worker holds its slots.
	rows, err = tx.Query(ctx, issueQueueAndCurrent, keys, opts.Texts)
	if err != nil {
		return nil, err
	}
	var queue QueueEnd
	_, err = pgx.ForEachRow(rows, []any{&key, &queue.Hash, &queue.Dead, &mark.Hash, &mark.Text}, func() error {
		state := states[key]
		state.Start.Queue, state.CurrentHash, state.CurrentText = queue, mark.Hash, mark.Text
		return nil
	})
	if err != nil {
		return nil, err
	}
	return states, nil
}
