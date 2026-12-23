package graphcensus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commentPassBatches bounds the batches one run of the object pass's comment pass writes across
// its arms (writeCommentPass), beside the batches the three kinds share: at the backfill's batch
// size of 200, the nodes of up to 800 comments a run. The copy carries every message to a comment
// with no node, and a first deploy's whole backlog would otherwise hold the block-index lease in
// one tick, so a pass that stops with comments left answers More, and the next tick reads on.
const commentPassBatches = 4

// writeCommentPass is the object pass's comment pass (WriteOwedObjectNodes): the copy and the
// mirror write a comment of every message with no node and no facts, whichever build wrote the
// message, and a trigger writes no node, so the pass reads rows, not events, and states them
// through the comment backfill's own statements. It runs three arms, each of which holds back
// none of the others: a failure is answered joined with the rest, and the next run reads again
// what the failed one left.
//
//   - The owner moves (restateMovedOwners): each comment whose owner the mirror's trigger set for a
//     base write, which records it in comment_owner_moves rather than write the node's parties.
//   - The comments naming no node (writeCommentRows): each one's node, facts and author, caused by
//     the event that stored it.
//   - The direct posts whose node holds no parties (fillDirectPostParties): a build before this one
//     states the node of a comment naming none with no parties, and names it on the row, so no
//     other arm reads it again.
//
// The first two spend budget, each batch that writes one of its batches, nil being no bound, and
// answer more where one stopped with rows left; the third reads one batch a run from a cursor of
// its own. It answers how many comments it wrote the node or the parties of.
func writeCommentPass(ctx context.Context, database *store.Store, budget *int) (rows int64, more bool, err error) {
	restated, movesLeft, movesErr := restateMovedOwners(ctx, database, budget)
	written, commentsLeft, commentsErr := writeCommentRows(ctx, database, budget)
	filled, fillErr := fillDirectPostParties(ctx, database)
	return restated + written.Rows + filled, movesLeft || commentsLeft, errors.Join(movesErr, commentsErr, fillErr)
}

// restateMovedOwners restates the parties of the node of every comment comment_owner_moves names,
// walking its rows one batch at a time in comment order (restateOwnerMoveBatch), and answers how
// many nodes it restated. Each batch spends one of budget's batches, nil being no bound; once budget
// is spent it answers whether a row is left (more).
func restateMovedOwners(ctx context.Context, database *store.Store, budget *int) (restated int64, more bool, err error) {
	after := zeroUUID
	for {
		var ids []string
		rows, err := database.Pool.Query(ctx, `
			select comment_id::text from comment_owner_moves where comment_id > $1::uuid order by comment_id limit $2
		`, after, backfillBatch)
		if err != nil {
			return restated, false, fmt.Errorf("read the comments whose owner moved: %w", err)
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return restated, false, fmt.Errorf("read the comments whose owner moved: %w", err)
		}
		if len(ids) == 0 {
			return restated, false, nil
		}
		if budget != nil && *budget == 0 {
			return restated, true, nil
		}
		written, err := restateOwnerMoveBatch(ctx, database, ids)
		if err != nil {
			return restated, false, err
		}
		restated += written
		if budget != nil {
			*budget--
		}
		if len(ids) < backfillBatch {
			return restated, false, nil
		}
		after = ids[len(ids)-1]
	}
}

// restateOwnerMoveBatch restates, in one transaction, the node of each comment of ids that
// comment_owner_moves names and that names its node, between the parties of its conversation now
// (refs.CommentScopeRow), and deletes each move it read. graphstore's node write moves a node's
// parties where they differ (Node.Restates keeps its state and its visibility), and states them as
// the move made them: at the time the trigger recorded, signed by the node's own maker, at the
// sentinel, since the base write that moved the owner appended no event the comment names, and
// keeping the node's cause (Node.KeepsCause). A comment no pass has stated the node of yet is left
// to writeCommentRows, which states its node with the parties its owner gives it now, and so is
// one whose parties the store refuses (partiesRefused), which the census names. Either way its move
// is deleted.
//
// It takes the lock every comment of the batch stands under first (refs.LockCommentOwners), as
// every writer of a comments row does: a post on no issue and no document, which is every post
// whose owner moves, stands under its own row. A move the trigger records again after the read, at
// a later time, is left for the next run: the delete names the time it read.
func restateOwnerMoveBatch(ctx context.Context, database *store.Store, ids []string) (int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a batch of owner moves: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `
		select m.comment_id::text, m.moved_at, n.made_by, `+refs.CommentScopeColumns+`
		from comment_owner_moves m
		join comments c on c.id = m.comment_id`+refs.CommentStoreJoins+refs.CommentScopeJoins+`
		left join graph_nodes n on n.kind = c.node_kind and n.id = c.node_address
		where m.comment_id = any($1::uuid[])
		order by m.comment_id
	`, ids)
	if err != nil {
		return 0, fmt.Errorf("read a batch of owner moves: %w", err)
	}
	var read []string
	var readAt []time.Time
	var nodes []graphstore.Node
	for rows.Next() {
		var id string
		var movedAt time.Time
		var madeBy []byte
		var scope refs.CommentScopeRow
		if err := rows.Scan(append([]any{&id, &movedAt, &madeBy}, scope.Targets()...)...); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read an owner move: %w", err)
		}
		read, readAt = append(read, id), append(readAt, movedAt)
		project, parties, err := scope.Scope()
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the scope of comment %s: %w", id, err)
		}
		if madeBy == nil || partiesRefused(parties) {
			continue
		}
		var maker model.Actor
		if err := json.Unmarshal(madeBy, &maker); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the maker of the node of comment %s: %w", id, err)
		}
		nodes = append(nodes, graphstore.Node{
			Kind: graphstore.KindComment, ID: id, Supertag: graphstore.KindComment,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: project, Parties: parties,
			MadeAt: movedAt, MadeBy: maker, SourceEvent: graphstore.NoEvent, Restates: true, KeepsCause: true,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read a batch of owner moves: %w", err)
	}
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		return 0, fmt.Errorf("restate the parties of the comments whose owner moved: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		delete from comment_owner_moves m
		using unnest($1::uuid[], $2::timestamptz[]) as read (comment_id, moved_at)
		where m.comment_id = read.comment_id and m.moved_at = read.moved_at
	`, read, readAt); err != nil {
		return 0, fmt.Errorf("delete the owner moves read: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a batch of owner moves: %w", err)
	}
	return int64(len(nodes)), nil
}

// fillDirectPostParties reads one batch of the direct posts, in the order of
// comments_direct_session_created (migration 20261223091006), from where the last run stopped
// (comment_parties_cursor, migration 20261223091301), and gives the node of each that names its
// node and whose node holds no project and no parties the parties of its conversation
// (graphstore.FillScopes over refs.CommentScopeRow's scope), stated as the node's own write would
// have stated them. A build before this one states the node of a comment naming none with no
// parties (refs.CommentsNamingNoNode at that build) and names it on the row, so no walk of the
// comments naming no node reads it again, and no index finds such a node by what it lacks: the
// walk reads every direct post in turn, and starts again from the first once it has read the last.
// It answers how many nodes it filled.
//
// The reads take no lock and open no transaction: FillScopes reads each node's scope again under
// its row lock, and fills only one that holds none. A batch that fills opens the one transaction
// that fills and moves the cursor; one that fills nothing moves the cursor in a statement of its
// own, and neither writes the cursor where it would not move, so a walk that reads every post in
// one batch from the start writes nothing once each node holds its parties. Two runs at once may
// each move the cursor, and the later write wins: a batch read twice fills nothing the second time,
// and one passed over is read on the next round.
func fillDirectPostParties(ctx context.Context, database *store.Store) (int64, error) {
	var session, id string
	// The cursor's first value is -infinity, which sorts before every post and no time.Time holds.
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
