package graphcensus

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentBatch = 200

const zeroUUID = "00000000-0000-0000-0000-000000000000"

func writeCommentRows(ctx context.Context, database *store.Store, batches int) (written int64, more bool, err error) {
	after := zeroUUID
	for wrote := 0; batches <= 0 || wrote < batches; {
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return written, false, err
		}
		if len(ids) == 0 {
			return written, false, nil
		}
		after = ids[len(ids)-1]
		writable := make([]string, 0, len(ids))
		writableCauses := make([]int64, 0, len(ids))
		for index, id := range ids {
			if !refused[index] {
				writable, writableCauses = append(writable, id), append(writableCauses, causes[index])
			}
		}
		if len(writable) > 0 {
			rows, err := writeCommentBatch(ctx, database, writable, writableCauses)
			written += rows
			if err != nil {
				return written, false, err
			}
			if rows > 0 {
				wrote++
			}
		}
		if len(ids) < commentBatch {
			return written, false, nil
		}
	}
	more, err = writableCommentLeft(ctx, database, after)
	return written, more, err
}

func writableCommentLeft(ctx context.Context, database *store.Store, after string) (bool, error) {
	for {
		ids, _, refused, err := readCommentRows(ctx, database, after)
		if err != nil || len(ids) == 0 {
			return false, err
		}
		if slices.Contains(refused, false) {
			return true, nil
		}
		if len(ids) < commentBatch {
			return false, nil
		}
		after = ids[len(ids)-1]
	}
}

func readCommentRows(ctx context.Context, database *store.Store, after string) (ids []string, causes []int64, refused []bool, err error) {
	rows, err := database.Pool.Query(ctx, CommentRowsStatement, after, commentBatch, graphstore.NoEvent)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the comments naming no node: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var cause int64
		var scope refs.CommentScopeRow
		if err := rows.Scan(append([]any{&id, &cause}, scope.Targets()...)...); err != nil {
			return nil, nil, nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		_, parties, err := scope.Scope()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read the scope of comment %s: %w", id, err)
		}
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
		       ), case when c.moved then (
			select e.id from events e
			where e.type in ('message.created', 'message.answered')
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ) end, $3),
		       ` + refs.CommentScopeColumns + `
		from comments c` + refs.CommentStoreJoins + refs.CommentScopeJoins + `
		where c.node_kind is null and c.node_address is null and c.id > $1::uuid and ` + refs.CommentInTheStore + `
		order by c.id
		limit $2
	`

// writeCommentBatch waits for a busy issue with no connection, and a part of the batch that has its
// locks is written without the rest.
func writeCommentBatch(ctx context.Context, database *store.Store, ids []string, causes []int64) (written int64, err error) {
	for len(ids) > 0 {
		var part int
		var comments int64
		if err := database.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "comment-nodes", Subject: "comments", Hold: -1, OutsidePlaces: true,
			Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
				part = len(ids)
				if most > 0 {
					part = min(most, part)
				}
				return refs.LockCommentOwners(ctx, tx, ids[:part])
			},
			Work: func(ctx context.Context, tx pgx.Tx) error {
				write, err := refs.CommentsNamingNoNode(ctx, tx, ids[:part], causes[:part])
				if err != nil || write.Comments() == 0 {
					return err
				}
				comments = int64(write.Comments())
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					write.Queue(b)
					return nil
				})
			},
		}); err != nil {
			return written, fmt.Errorf("write the nodes of a comment batch: %w", err)
		}
		written += comments
		ids, causes = ids[part:], causes[part:]
	}
	return written, nil
}

func partiesRefused(parties []string) bool {
	_, err := graphstore.PartiesValue(parties)
	return err != nil
}
