package graphcensus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentBatch = 200

const zeroUUID = "00000000-0000-0000-0000-000000000000"

func writeCommentRows(ctx context.Context, database *store.Store, batches int) (written int64, more bool, err error) {
	var failed error
	after := zeroUUID
	for tried := 0; batches <= 0 || tried < batches; {
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return written, false, errors.Join(failed, err)
		}
		if len(ids) == 0 {
			return written, false, failed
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
			rows, unwritable, err := writeCommentBatch(ctx, database, writable, writableCauses)
			written, failed = written+rows, cmp.Or(failed, unwritable)
			if err != nil {
				return written, false, errors.Join(failed, err)
			}
			if rows > 0 || unwritable != nil {
				tried++
			}
		}
		if len(ids) < commentBatch {
			return written, false, failed
		}
	}
	if written == 0 {
		return 0, false, failed
	}
	more, err = writableCommentLeft(ctx, database, after)
	return written, more, errors.Join(failed, err)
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

// writeCommentBatch waits for a busy issue with no connection, and a part of the batch that has its
// locks is written without the rest. A part that one comment can have failed (isCommentFault) is halved
// until that comment stands alone, so that it holds back no other. unwritable is the first such
// comment's error, and err any other failure, which ends the pass.
func writeCommentBatch(ctx context.Context, database *store.Store, ids []string, causes []int64) (written int64, unwritable, err error) {
	for size := len(ids); len(ids) > 0; {
		var part int
		var comments int64
		var oneCanHaveFailed bool
		err := database.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "comment-nodes", Subject: "comments", Hold: -1, OutsidePlaces: true,
			Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
				part = min(size, len(ids))
				if most > 0 {
					part = min(most, part)
				}
				return refs.LockCommentOwners(ctx, tx, ids[:part])
			},
			Work: func(ctx context.Context, tx pgx.Tx) error {
				write, err := refs.CommentsNamingNoNode(ctx, tx, ids[:part], causes[:part])
				if err == nil && write.Comments() > 0 {
					comments = int64(write.Comments())
					err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
						write.Queue(b)
						return nil
					})
				}
				oneCanHaveFailed = err != nil && ctx.Err() == nil && isCommentFault(tx, err)
				return err
			},
		})
		switch {
		case err == nil:
			written += comments
			ids, causes = ids[part:], causes[part:]
			size = min(2*size, len(ids))
		case !oneCanHaveFailed:
			return written, unwritable, fmt.Errorf("write the nodes of a comment batch: %w", err)
		case part > 1:
			size = part / 2
		default:
			slog.Error("dispatch: the comment pass could not give a comment its node", "id", ids[0], "error", err)
			unwritable = cmp.Or(unwritable, fmt.Errorf("give comment %s its node: %w", ids[0], err))
			ids, causes = ids[1:], causes[1:]
		}
	}
	return written, unwritable, nil
}

// isCommentFault reports whether one comment of a batch can have caused err: a fact that the program
// could not read, or a value that the store refused. A store that is lost, read-only or slow fails every
// batch alike.
func isCommentFault(tx pgx.Tx, err error) bool {
	state := store.ReadSQLState(err)
	if state.PgError() == nil {
		return !store.ConnClosed(tx)
	}
	return state.DataException() || state.IntegrityConstraintViolation() || state.ProgramLimitExceeded() || state.PLpgSQLError()
}

func partiesRefused(parties []string) bool {
	_, err := graphstore.PartiesValue(parties)
	return err != nil
}
