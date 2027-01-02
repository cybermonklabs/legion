package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// zeroUUID is where a walk over a uuid key starts: every id sorts after it.
const zeroUUID = "00000000-0000-0000-0000-000000000000"

func writeCommentPass(ctx context.Context, database *store.Store) (int64, error) {
	return fillDirectPostParties(ctx, database)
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
	`, session, at, id, backfillBatch)
	if err != nil {
		return 0, fmt.Errorf("read a batch of the direct posts: %w", err)
	}
	var scopes []graphstore.Scope
	read := 0
	for rows.Next() {
		var unscoped bool
		var scope refs.CommentScopeRow
		if err := rows.Scan(append([]any{&session, &at, &id, &unscoped}, scope.Targets()...)...); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read a direct post: %w", err)
		}
		read++
		project, parties, err := scope.Scope()
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the scope of comment %s: %w", id, err)
		}
		if unscoped && !partiesRefused(parties) {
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
	if read < backfillBatch {
		cursor = `update comment_parties_cursor set direct_session_id = default, created_at = default, id = default where singleton`
		args, moves = nil, !atStart
	}
	if len(scopes) == 0 {
		if !moves {
			return 0, nil
		}
		if _, err := database.Pool.Exec(ctx, cursor, args...); err != nil {
			return 0, fmt.Errorf("move the walk of the direct posts on: %w", err)
		}
		return 0, nil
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
	return filled, nil
}
