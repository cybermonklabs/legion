package graphcensus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentBatch = 200

const zeroUUID = "00000000-0000-0000-0000-000000000000"

func writeCommentRows(ctx context.Context, database *store.Store, batches int, bound time.Duration) (written int64, more bool, err error) {
	var failed error
	after := zeroUUID
	for tried := 0; batches <= 0 || tried < batches; {
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return written, more, errors.Join(failed, err)
		}
		if len(ids) == 0 {
			return written, more, failed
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
			rows, held, err := writeComments(ctx, database, writable, writableCauses, bound)
			written, more, failed = written+rows, more || held, cmp.Or(failed, err)
			if ctx.Err() != nil {
				return written, more, failed
			}
			if rows > 0 || held || err != nil {
				tried++
			}
		}
		if len(ids) < commentBatch {
			return written, more, failed
		}
	}
	if more || written == 0 {
		return written, more, failed
	}
	more, err = writableCommentLeft(ctx, database, after)
	return written, more, errors.Join(failed, err)
}

// writeComments halves a batch that fails until the comment that fails it stands alone, so that one
// comment holds back no other. held is true where a lock stayed held past bound: the comments that
// wait for it are left to the next pass.
func writeComments(ctx context.Context, database *store.Store, ids []string, causes []int64, bound time.Duration) (written int64, held bool, err error) {
	written, err = writeCommentBatch(ctx, database, ids, causes, bound)
	switch {
	case err == nil || ctx.Err() != nil:
		return written, false, err
	case errors.Is(err, store.ErrLockBound):
		return 0, true, nil
	case len(ids) == 1:
		slog.Error("dispatch: the comment pass could not give a comment its node", "id", ids[0], "error", err)
		return 0, false, fmt.Errorf("give comment %s its node: %w", ids[0], err)
	}
	half := len(ids) / 2
	written, held, err = writeComments(ctx, database, ids[:half], causes[:half], bound)
	if held || ctx.Err() != nil {
		return written, held, err
	}
	rest, held, restErr := writeComments(ctx, database, ids[half:], causes[half:], bound)
	return written + rest, held, cmp.Or(err, restErr)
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
		// A scope that cannot be read is left to the write, which fails for that comment alone.
		_, parties, scopeErr := scope.Scope()
		ids, causes, refused = append(ids, id), append(causes, cause), append(refused, scopeErr == nil && partiesRefused(parties))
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

func writeCommentBatch(ctx context.Context, database *store.Store, ids []string, causes []int64, bound time.Duration) (int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the comment batch: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := refs.LockCommentOwnersWithin(ctx, tx, ids, bound); err != nil {
		return 0, err
	}
	write, err := refs.CommentsNamingNoNode(ctx, tx, ids, causes)
	if err != nil {
		return 0, err
	}
	if write.Comments() == 0 {
		return 0, nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		write.Queue(b)
		return nil
	}); err != nil {
		return 0, fmt.Errorf("write the nodes of a comment batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a comment batch: %w", err)
	}
	return int64(write.Comments()), nil
}

func partiesRefused(parties []string) bool {
	_, err := graphstore.PartiesValue(parties)
	return err != nil
}
