package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentThreadRow struct {
	commentRead
	LastActivityAt string `json:"last_activity_at"`
}

type commentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var commentThreadsWith = `
 with threads as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at
  from comments
  where issue_key = $1 and ask_id is null
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + threadpage.AuthorMatches("author") + `))
   and ($6 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $6))
   and ($7 = '' or bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null))
 )`

// Historical replies can point to other replies. Walk only the descendants
// of this artifact page's selected roots, without changing unscoped pages.
const scopedCommentThreadRows = `
 with recursive thread_ids as (
  select id from comments where id = any($1::uuid[]) and issue_key = $2 and ask_id is null
  union all
  select c.id from comments c join thread_ids parent on c.reply_to = parent.id
  where c.issue_key = $2 and c.ask_id is null
 )
 select ` + inboxsql.CommentColumns + `
 from comments where id in (select id from thread_ids) order by created_at, id`

var commentThreadPageQuery = commentThreadsWith + threadpage.Select

func (s *server) readCommentThreadPage(ctx context.Context, who model.Actor, key, artifact string, page threadpage.Page, trees bool) (commentThreadPage, error) {
	pool := s.deps.Store.Pool
	selected, err := threadpage.Read(ctx, pool, commentThreadPageQuery, page.CommentArgs(key, artifact)...)
	if err != nil {
		return commentThreadPage{}, err
	}
	result := commentThreadPage{Threads: make([]commentThreadRow, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	statement := `select ` + inboxsql.CommentColumns + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	if artifact != "" {
		statement = scopedCommentThreadRows
	}
	rows, err := pool.Query(ctx, statement, selected.IDs(), key)
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err = s.hydrateCommentReads(ctx, pool, everyReader, who, comments)
	if err != nil {
		return commentThreadPage{}, err
	}
	indexes := make(map[string]int, len(selected.Positions))
	for i, pos := range selected.Positions {
		indexes[pos.ID] = i
		result.Threads[i] = commentThreadRow{commentRead: commentRead{Replies: []displaymodel.ShapedComment{}}, LastActivityAt: pos.Activity()}
	}
	parents := make(map[string]string)
	if artifact != "" {
		for _, comment := range comments {
			if comment.ReplyTo != nil {
				parents[comment.ID] = *comment.ReplyTo
			}
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			result.Threads[indexes[read.ID]].Comment = read
		} else {
			index, ok := indexes[*read.ReplyTo]
			if !ok {
				ancestor := *read.ReplyTo
				for ancestor != "" && !ok {
					ancestor = parents[ancestor]
					index, ok = indexes[ancestor]
				}
				if !ok {
					continue
				}
			}
			indexes[read.ID] = index
			thread := &result.Threads[index]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return result, nil
}

type messageThreadRow struct {
	messageRead
	LastActivityAt string `json:"last_activity_at"`
}

type messageThreadPage struct {
	Threads   []messageThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var messageThreadPageQuery = `
 with recursive roots as (
  select id, author, created_at, target
  from messages
  where issue_key = $1 and in_reply_to is null
   and ($6 = '' or not (author->>'kind' = 'session' and author->>'id' = $7))
 ), entries as (
  select id as root_id, id, author, created_at from roots
  union all
  select e.root_id, m.id, m.author, m.created_at
  from entries e join messages m on m.in_reply_to = e.id
 ), activity as (
  select root_id as id, max(created_at) as last_activity_at, bool_or(author->>'kind' = 'user') as has_person
  from entries group by root_id
  having $2 = '' or bool_or(` + threadpage.AuthorMatches("author") + `)
 ), threads as (
  select a.id, a.last_activity_at from activity a join roots r on r.id = a.id
  where $6 = ''
   or ($6 = 'in' and (a.has_person or r.target is null))
   or ($6 = 'none' and not a.has_person and r.target is not null)
 )` + threadpage.Select

func (s *server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page threadpage.Page, trees bool) (messageThreadPage, error) {
	pool := s.deps.Store.Pool
	selected, err := threadpage.Read(ctx, pool, messageThreadPageQuery, append(page.Args(key), page.Person, legionDaemonSessionOf(key))...)
	if err != nil {
		return messageThreadPage{}, err
	}
	result := messageThreadPage{Threads: make([]messageThreadRow, 0, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	rows, err := pool.Query(ctx, `select `+messageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.IDs())
	if err != nil {
		return messageThreadPage{}, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return scanMessage(row) })
	if err != nil {
		return messageThreadPage{}, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, roots, trees)
	if err != nil {
		return messageThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, messageThreadRow{messageRead: read, LastActivityAt: selected.Positions[i].Activity()})
	}
	return result, nil
}
