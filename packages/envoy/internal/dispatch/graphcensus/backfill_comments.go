package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func backfillComments(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: graphstore.KindComment}
	after := "00000000-0000-0000-0000-000000000000"
	for {
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return done, err
		}
		if len(ids) == 0 {
			break
		}
		after = ids[len(ids)-1]
		writable := make([]string, 0, len(ids))
		writableCauses := make([]int64, 0, len(ids))
		for index, id := range ids {
			if refused[index] {
				done.Skipped++
				continue
			}
			writable, writableCauses = append(writable, id), append(writableCauses, causes[index])
		}
		if len(writable) > 0 {
			rows, nodes, tuples, err := writeCommentBatch(ctx, database, writable, writableCauses)
			if err != nil {
				return done, err
			}
			done.Rows += rows
			done.Nodes += nodes
			done.Tuples += tuples
		}
		if len(ids) < backfillBatch {
			break
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from comments c`+refs.CommentStoreJoins+`
		where c.node_kind is null and `+refs.CommentInTheStore+`
	`).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the comments still naming no node: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

func readCommentRows(ctx context.Context, database *store.Store, after string) (ids []string, causes []int64, refused []bool, err error) {
	rows, err := database.Pool.Query(ctx, CommentRowsStatement, after, backfillBatch, graphstore.NoEvent)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the comments naming no node: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, session string
		var cause int64
		if err := rows.Scan(&id, &cause, &project, &session); err != nil {
			return nil, nil, nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		_, parties := graphstore.SessionScope(project, session)
		ids, causes, refused = append(ids, id), append(causes, cause), append(refused, partiesRefused(parties))
	}
	return ids, causes, refused, rows.Err()
}

var CommentRowsStatement = `
		select c.id::text,
		       coalesce((
			select e.id from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
			      = coalesce(c.issue_key, c.artifact_id::text)
			  and e.type = 'comment.created'
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ), $3),
		       coalesce(issue.project_key, owner.project_key, ''), coalesce(owner.session_id, '')
		from comments c` + refs.CommentStoreJoins + `
		left join issues issue on issue.key = c.issue_key
		where c.node_kind is null and c.id > $1::uuid and ` + refs.CommentInTheStore + `
		order by c.id
		limit $2
	`

func writeCommentBatch(ctx context.Context, database *store.Store, ids []string, causes []int64) (comments, nodes, tuples int64, err error) {
	batch := make([]commentCause, len(ids))
	for index, id := range ids {
		batch[index] = commentCause{id: id, event: causes[index]}
	}
	split := func(batch []commentCause) (ids []string, causes []int64) {
		for _, comment := range batch {
			ids, causes = append(ids, comment.id), append(causes, comment.event)
		}
		return ids, causes
	}
	err = writeUnderOwners(ctx, database, "comments", batch,
		func(ctx context.Context, tx pgx.Tx, batch []commentCause) error {
			ids, _ := split(batch)
			return refs.LockCommentOwners(ctx, tx, ids)
		},
		func(ctx context.Context, tx pgx.Tx, batch []commentCause) error {
			ids, causes := split(batch)
			write, err := refs.CommentsNamingNoNode(ctx, tx, ids, causes)
			if err != nil || write.Comments() == 0 {
				return err
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				write.Queue(b)
				return nil
			}); err != nil {
				return fmt.Errorf("write the nodes of a comment batch: %w", err)
			}
			comments += int64(write.Comments())
			nodes += int64(len(write.Nodes))
			tuples += int64(len(write.Tuples)) + write.BaseAttributes()
			return nil
		})
	return comments, nodes, tuples, err
}

type commentCause struct {
	id    string
	event int64
}
