package textversions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// wholeBody gives v, a version of a post whose event e cut its body, the whole body from the
// first source that holds it under the decider's rules (decideVersions): the post's present row
// where no later event of the post changes its text (presentBody); then the post's body history,
// the body the first such later event kept (historyBody), which version 1 of the rules did not
// read; then, for a comment.created, revision 1 of its blocks (firstRevisionBody). Else it keeps
// the event's text (bodyFromCut), which complete warns of where it keeps v.
//
// The history comes before the blocks because it is exact: it is the body the later edit or
// delete replaced, byte for byte, which is the body e wrote since no change of the post's text
// comes between them, where revision 1 of the blocks drops the white space that ends each block.
// The blocks stay for a comment whose later change kept no history, as a build before the body
// history wrote its edits.
func (d *decider) wholeBody(ctx context.Context, e event, v *version) error {
	read := d.rules.post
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

// presentBodyQuery reads the body of post $1 from its comment's present row, where no event after
// the one read, of the event's owner (issue $2, or document $3 for a comment on a document of no
// issue) at a seq above that event's ($4), is of a type that changes the post's text ($5, the
// read's later types, postBody) and names the post: the row and the later events are read in the
// statement's one snapshot, so a row that answers holds the text the event wrote, and no row
// answers where a later event changes it or the post has no row. A message is a comment with the
// same id, so a message's event is read from its comment's row, and a later message.edited or
// message.deleted of it, which the base writes, changes that row too. The later events are read
// through the owner's unique (issue_key, seq) or (artifact_id, seq) index, from the event's seq
// up, not through the log: an owner's events take their ids and their seqs in the same order,
// since each append takes the owner's lock before either and holds it until its transaction ends
// (events.Broker), so they are the owner's events whose id is above the event's.
//
// The payload of a later event is read only where its type is one of $5, which the CASE holds
// whatever plan Postgres runs: the fill's connection caches the statement, and the plan Postgres
// may then keep for any arguments (a generic plan) can test a condition on the payload before one
// on the type, and so unpack the stored payload of each later event of the owner.
const presentBodyQuery = `
	select p.body from public.comments p
	 where p.id = $1::text::uuid
	   and not exists (
	         select from public.events l
	          where (l.issue_key = $2 and l.seq > $4 or l.artifact_id = $3::uuid and l.seq > $4)
	            and case when l.type = any($5::text[]) then l.payload->>'id' = $1 end)`

// historyBodyQuery reads, from the body history of post $1 (post_body_history, its comment_id
// rows, which the base's message_id rows of a message are each carried to), the body the first
// event of the post after the one read that changes its text kept: the body that held from the
// event read until that change, since no other change comes between them. The arguments are
// presentBodyQuery's: the event's owner ($2 or $3), its seq ($4) and the types that change the
// post's text ($5), whose payload alone is read, under the same CASE; and the seq of the post's
// first event where the keyword table holds no row of it ($6).
//
// No column ties a history row to the event that kept it: the edit or the delete writes both in
// one transaction (api's postBodyHistoryStep and the event it appends), the row's edited_at is
// its insert's clock_timestamp() and the event's created_at the transaction's start, and two
// writes of one post can begin in either order and wait on the owner's lock, so neither time
// bounds the other. Their order does: each such write takes the post's owner's lock before it
// draws the event's seq and the row's id and holds it until it commits, so the post's events of
// these types, by seq, and its history rows, by id (an identity, drawn in the order the inserts
// ran), are in the order of their transactions. The n-th of the events kept the n-th row, where
// every one of them kept one. A comment.edited a build before the body history wrote kept none,
// so the statement answers only where the post's events of these types and its history rows are
// as many, counted in its one snapshot, in which a write's event and its row are both visible or
// neither is; with fewer rows it answers none, rather than a row another event kept, and the
// body is read from the sources after this one.
//
// The count reads the owner's events of the types through the same index from the post's first
// event up, since no event changes a post before the one that creates it: its seq is that of the
// post's first row in the keyword table, of either kind a comment's rows are
// (store.TextVersionKinds), read through the table's primary key (kind, id, event_seq), as the
// create of a post always starts a version; and where the table holds no row of the post yet,
// its create is in the batch being decided, which gives that seq ($6, decider.firstSeq).
const historyBodyQuery = `
	with post as (
	       select coalesce(min(t.event_seq), $6::integer) as created
	         from public.search_text_versions t
	        where t.kind in ('comment', 'message') and t.id = $1),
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
	                 where k.comment_id = $1::text::uuid) h
	 where c.after > 0 and h.kept = c.changes and h.n = c.before + 1`

// postBodyRead is how a rules version reads a post's whole body: its present row and its body
// history (presentBodyQuery, historyBodyQuery), past laterTypes, the types that change its text
// after the event that wrote it.
type postBodyRead struct {
	present, history string
	laterTypes       []string
}

// postBody is this build's read: past each edit and delete of the post, its comment's or its
// message's.
var postBody = postBodyReadOf("comment.deleted", "comment.edited", "message.deleted", "message.edited")

func postBodyReadOf(laterTypes ...string) postBodyRead {
	return postBodyRead{present: presentBodyQuery, history: historyBodyQuery, laterTypes: laterTypes}
}

func (r postBodyRead) arguments(e event, id string) []any {
	return []any{id, e.IssueKey, e.ArtifactID, e.Seq, r.laterTypes}
}

func (r postBodyRead) historyArguments(e event, id string, first int32) []any {
	return append(r.arguments(e, id), first)
}

func presentBody(ctx context.Context, tx pgx.Tx, read postBodyRead, e event, kind, id string) (string, bool, error) {
	body, found, err := readBody(ctx, tx, read.present, read.arguments(e, id))
	if err != nil {
		return "", false, fmt.Errorf("read %s %s: %w", kind, id, err)
	}
	return body, found, nil
}

func historyBody(ctx context.Context, tx pgx.Tx, read postBodyRead, e event, kind, id string, first int32) (string, bool, error) {
	body, found, err := readBody(ctx, tx, read.history, read.historyArguments(e, id, first))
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

// firstRevisionQuery reads the blocks of revision 1 of comment $1, the comment's first indexing,
// in the order of their ids' numbers (b2 before b10), which the first indexing mints in body
// order: each block's text and whether its block was inserted by the transaction whose start is
// $2.
const firstRevisionQuery = `
	select t.text, b.created_at = $2
	  from public.comment_block_texts t
	  join public.comment_blocks b on b.comment_id = t.comment_id and b.block_id = t.block_id
	 where t.comment_id = $1::uuid and t.revision = 1
	 order by length(t.block_id), t.block_id`

// firstRevisionBody is comment id's first body as revision 1 of its blocks holds it: their
// texts, in their order, joined by one blank line. ok is false unless every block of revision 1
// was inserted by the transaction that started at createdAt, the comment's own (a comment is
// indexed in the transaction that writes it, so revision 1 is then its first body), and holds a
// text. A block's text keeps the body's words and drops only the white space that ends it
// (itemblocks.Split), so the body differs from the one the comment was written with only in the
// white space between blocks, which changes no lexeme of its vector.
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
