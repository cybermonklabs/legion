package graphcensus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteOwedCommentNodes gives the comments that name no node their nodes, in at most batches
// batches (zero and below is no bound), and one batch of the direct posts their parties. rows is
// how many rows it wrote, and more is true where the next pass can write a comment that this one
// left: past its batches, or behind a lock held past store.MovedPostsLockBound. A comment that it
// cannot write holds back no other: it logs each, and err has the first. A store that fails every
// write ends the pass at once.
func WriteOwedCommentNodes(ctx context.Context, database *store.Store, batches int) (rows int64, more bool, err error) {
	written, more, commentsErr := writeCommentRows(ctx, database, batches, store.MovedPostsLockBound)
	filled, fillErr := fillDirectPostParties(ctx, database)
	return written + filled, more, errors.Join(commentsErr, fillErr)
}

func fillDirectPostParties(ctx context.Context, database *store.Store) (int64, error) {
	var session, id string
	var at pgtype.Timestamptz
	if err := database.Pool.QueryRow(ctx, `
		select direct_session_id, created_at, id::text from comment_parties_cursor where singleton
	`).Scan(&session, &at, &id); err != nil {
		return 0, fmt.Errorf("read where the walk of the direct posts stopped: %w", err)
	}
	atStart := session == "" && at.InfinityModifier == pgtype.NegativeInfinity && id == zeroUUID
	rows, err := database.Pool.Query(ctx, `
		select c.direct_session_id, c.created_at, c.id::text,
		       n.id is not null and n.project_key is null and n.parties is null, `+refs.CommentScopeColumns+`
		from comments c`+refs.CommentStoreJoins+refs.CommentScopeJoins+`
		left join graph_nodes n on n.kind = c.node_kind and n.id = c.node_address
		where c.direct_session_id is not null and (c.direct_session_id, c.created_at, c.id) > ($1, $2, $3::uuid)
		order by c.direct_session_id, c.created_at, c.id
		limit $4
	`, session, at, id, commentBatch)
	if err != nil {
		return 0, fmt.Errorf("read a batch of the direct posts: %w", err)
	}
	var scopes []graphstore.Scope
	var failed error
	read := 0
	for rows.Next() {
		var unscoped bool
		var scope refs.CommentScopeRow
		if err := rows.Scan(append([]any{&session, &at, &id, &unscoped}, scope.Targets()...)...); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read a direct post: %w", err)
		}
		read++
		if !unscoped {
			continue
		}
		project, parties, err := scope.Scope()
		if err != nil {
			slog.Error("dispatch: the comment pass could not give a direct post its parties", "id", id, "error", err)
			failed = cmp.Or(failed, fmt.Errorf("give direct post %s its parties: %w", id, err))
			continue
		}
		if !partiesRefused(parties) {
			scopes = append(scopes, graphstore.Scope{Kind: graphstore.KindComment, ID: id, Project: project, Parties: parties})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read a batch of the direct posts: %w", err)
	}
	cursor := `update comment_parties_cursor set direct_session_id = $1, created_at = $2, id = $3::uuid where singleton`
	args := []any{session, at, id}
	moves := true
	if read < commentBatch {
		cursor = `update comment_parties_cursor set direct_session_id = default, created_at = default, id = default where singleton`
		args, moves = nil, !atStart
	}
	if len(scopes) == 0 {
		if !moves {
			return 0, failed
		}
		if _, err := database.Pool.Exec(ctx, cursor, args...); err != nil {
			return 0, fmt.Errorf("move the walk of the direct posts on: %w", err)
		}
		return 0, failed
	}
	var filled int64
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		if filled, err = graphstore.FillScopes(ctx, tx, scopes); err != nil {
			return fmt.Errorf("fill the parties of a batch of direct posts: %w", err)
		}
		if !moves {
			return nil
		}
		if _, err := tx.Exec(ctx, cursor, args...); err != nil {
			return fmt.Errorf("move the walk of the direct posts on: %w", err)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return filled, failed
}
