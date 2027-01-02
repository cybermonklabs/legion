package textversions

import (
	"context"
	"errors"
	"fmt"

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
		body, ok, err := firstRevisionBody(ctx, d.tx, v.ID)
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

// historyBodyQuery takes the kept bodies of the post, a table with the columns id and body, oldest first by id.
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
	                  from %s k) h
	 where c.after > 0 and h.kept = c.changes and h.n = c.before + 1 and h.body is not null`

const (
	keptCommentBodies = `(select e.correction_id as id, public.text_edition_words(e) as body
	                          from public.text_editions e
	                         where e.comment_id = $1::text::uuid and e.correction_id is not null)`
	keptMessageBodies = `(select id, body from public.post_body_history where message_id = $1::text::uuid)`
)

type postBodyRead struct {
	present, history string
	laterTypes       []string
}

var postBodyReads = map[string]postBodyRead{
	kindComment: postBodyReadOf("comments", keptCommentBodies, "comment.edited", "comment.deleted"),
	kindMessage: postBodyReadOf("messages", keptMessageBodies, "message.edited", "message.deleted"),
}

func postBodyReadOf(table, kept string, laterTypes ...string) postBodyRead {
	return postBodyRead{
		present:    fmt.Sprintf(presentBodyQuery, table),
		history:    fmt.Sprintf(historyBodyQuery, kept),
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

// firstRevisionQuery is the words of a comment's first edition, where they are the words that its comment.created wrote.
// The insert of a comment gives its own created_at to its first index, and each later index takes the time of the last
// edit. A wording that stands before the first edition with other words was written before any index read the comment.
const firstRevisionQuery = `
	select public.text_edition_words(e)
	  from public.text_editions e
	  join public.comments c on c.id = e.comment_id
	 where e.comment_id = $1::uuid and e.number = 1 and e.at = c.created_at and c.deleted_at is null
	   and not exists (select from public.text_editions b
	                    where b.comment_id = e.comment_id and b.place < e.place and b.words_in <> 'next')`

func firstRevisionBody(ctx context.Context, tx pgx.Tx, id string) (string, bool, error) {
	var body *string
	err := tx.QueryRow(ctx, firstRevisionQuery, id).Scan(&body)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read the first revision of comment %s: %w", id, err)
	case body == nil:
		return "", false, nil
	}
	return *body, true, nil
}
