package textversions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (d *decider) wholeBody(ctx context.Context, e event, v *version) error {
	read := d.rules.posts[v.Kind]
	body, found, err := presentBody(ctx, d.tx, read, e, v.Kind, v.ID)
	if err != nil {
		return err
	}
	if found {
		v.Body, v.BodyFrom = body, bodyFromRow
		return nil
	}
	if d.rules.history {
		if body, found, err = historyBody(ctx, d.tx, read, e, v.Kind, v.ID, d.firstSeq(v.Kind, v.ID, e.Seq)); err != nil {
			return err
		}
		if found {
			v.Body, v.BodyFrom = body, bodyFromHistory
			return nil
		}
	}
	if e.Type == "comment.created" {
		body, ok, err := firstRevisionBody(ctx, d.tx, v.ID, e.CreatedAt)
		if err != nil {
			return err
		}
		if ok {
			v.Body, v.BodyFrom = body, bodyFromBlocks
			return nil
		}
	}
	v.BodyFrom = bodyFromCut
	return nil
}

const presentBodyQuery = `
	select p.body from public.%s p
	 where p.id = $1::text::uuid
	   and not exists (
	         select from public.events l
	          where (l.issue_key = $2 and l.seq > $4 or l.artifact_id = $3::uuid and l.seq > $4)
	            and case when l.type = any($5::text[]) then l.payload->>'id' = $1 end)`

const historyBodyQuery = `
	with post as (
	       select coalesce(min(t.event_seq), $7::integer) as created
	         from public.search_text_versions t
	        where t.kind = $6 and t.id = $1),
	     changes as (
	       select count(*) filter (where l.seq <= $4) as before,
	              count(*) filter (where l.seq > $4) as after,
	              count(*) as changes
	         from post p
	         join public.events l
	           on (l.issue_key = $2 and l.seq >= p.created or l.artifact_id = $3::uuid and l.seq >= p.created)
	        where case when l.type = any($5::text[]) then l.payload->>'id' = $1 end)
	select h.body
	  from changes c,
	       lateral (select k.body, row_number() over (order by k.id) as n, count(*) over () as kept
	                  from public.post_body_history k
	                 where k.%s = $1::text::uuid) h
	 where c.after > 0 and h.kept = c.changes and h.n = c.before + 1`

type postBodyRead struct {
	present, history string
	laterTypes       []string
}

var postBodyReads = map[string]postBodyRead{
	kindComment: postBodyReadOf("comments", "comment_id", "comment.edited", "comment.deleted"),
	kindMessage: postBodyReadOf("messages", "message_id", "message.edited", "message.deleted"),
}

func postBodyReadOf(table, column string, laterTypes ...string) postBodyRead {
	return postBodyRead{
		present:    fmt.Sprintf(presentBodyQuery, table),
		history:    fmt.Sprintf(historyBodyQuery, column),
		laterTypes: laterTypes,
	}
}

func (r postBodyRead) arguments(e event, id string) []any {
	return []any{id, e.IssueKey, e.ArtifactID, e.Seq, r.laterTypes}
}

func (r postBodyRead) historyArguments(e event, kind, id string, first int32) []any {
	return append(r.arguments(e, id), kind, first)
}

func presentBody(ctx context.Context, tx pgx.Tx, read postBodyRead, e event, kind, id string) (string, bool, error) {
	body, found, err := readBody(ctx, tx, read.present, read.arguments(e, id))
	if err != nil {
		return "", false, fmt.Errorf("read %s %s: %w", kind, id, err)
	}
	return body, found, nil
}

func historyBody(ctx context.Context, tx pgx.Tx, read postBodyRead, e event, kind, id string, first int32) (string, bool, error) {
	body, found, err := readBody(ctx, tx, read.history, read.historyArguments(e, kind, id, first))
	if err != nil {
		return "", false, fmt.Errorf("read the body history of %s %s: %w", kind, id, err)
	}
	return body, found, nil
}

func readBody(ctx context.Context, tx pgx.Tx, sql string, arguments []any) (string, bool, error) {
	var body string
	err := tx.QueryRow(ctx, sql, arguments...).Scan(&body)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	return body, true, nil
}

const firstRevisionQuery = `
	select t.text, b.created_at = $2
	  from public.comment_block_texts t
	  join public.comment_blocks b on b.comment_id = t.comment_id and b.block_id = t.block_id
	 where t.comment_id = $1::uuid and t.revision = 1
	 order by length(t.block_id), t.block_id`

func firstRevisionBody(ctx context.Context, tx pgx.Tx, id string, createdAt time.Time) (string, bool, error) {
	rows, err := tx.Query(ctx, firstRevisionQuery, id, createdAt)
	if err != nil {
		return "", false, fmt.Errorf("read the first revision of comment %s: %w", id, err)
	}
	var texts []string
	whole := true
	for rows.Next() {
		var text *string
		var own bool
		if err := rows.Scan(&text, &own); err != nil {
			rows.Close()
			return "", false, fmt.Errorf("read the first revision of comment %s: %w", id, err)
		}
		if text == nil || !own {
			whole = false
			continue
		}
		texts = append(texts, *text)
	}
	if err := rows.Err(); err != nil {
		return "", false, fmt.Errorf("read the first revision of comment %s: %w", id, err)
	}
	if !whole || len(texts) == 0 {
		return "", false, nil
	}
	return strings.Join(texts, "\n\n"), true, nil
}
