package graphcensus

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// turnKind names the census and backfill of background turns, one interaction per going_runs row.
const turnKind = graphstore.KindInteraction + "_turn"

// turnOwed includes every going_runs row without a node, including historical rows with no state
// or conversation. An existing node, including a gone one, is never rewritten by this pass.
const turnOwed = `
		from going_runs r
		where not exists (select 1 from graph_nodes n where n.kind = '` + graphstore.KindInteraction + `' and n.id = r.id::text)`

const owedTurnsRead = `
		select r.id::text` + turnOwed + ` and r.id > $1::uuid
		order by r.id
		limit $2`

// backfillTurns uses the same bounded keyset walk as backfillRuns. Each turn is written in its
// own transaction from its row, without reading an execution grant, prompt words or frames.
func backfillTurns(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: turnKind}
	err := owedBatches(ctx, database, owedTurnsRead, "the turns the store holds no node of", uuid.Nil.String(), func(owed []string) error {
		for _, id := range owed {
			written, err := writeOwedTurn(ctx, database, id)
			if err != nil {
				return err
			}
			if written.Nodes > 0 {
				done.Rows++
				done.Nodes += written.Nodes
				done.Tuples += written.Tuples
			}
		}
		return nil
	})
	if err != nil {
		return done, err
	}
	if err := database.Pool.QueryRow(ctx, `select count(*)`+turnOwed).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the turns the store holds no node of: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

// owedTurnRow takes the same row lock as a claim or History's missing-node writer. It reads no
// graph facts until the run row is held, so a sweep that deleted the row leaves nothing to write.
const owedTurnRow = `
		select r.id::text, r.author_login, coalesce(r.context->>'project', ''), coalesce(r.conversation_id, r.id)::text, r.created_at
		from going_runs r
		where r.id = $1::uuid
		for no key update`

// writeOwedTurn serializes missing-node creation on the going_runs row, as graphstore.WriteRun
// does on going_requests. Once it holds that row it reads again whether the node exists. An
// existing node is never locked or written: the sweep takes existing nodes before run rows, so
// waiting for one while holding a run row would reverse its lock order. A new node is invisible
// to other writers until commit. The sweep skips locked run rows rather than waiting on this
// transaction. No node or tuple is deleted, and a swept run cannot be recreated without its row.
func writeOwedTurn(ctx context.Context, database *store.Store, id string) (graphstore.RunWritten, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("begin the node of turn %s: %w", id, err)
	}
	defer tx.Rollback(ctx)
	var turn graphstore.AgentInteraction
	var login string
	err = tx.QueryRow(ctx, owedTurnRow, id).Scan(&turn.ID, &login, &turn.Project, &turn.Conversation, &turn.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return graphstore.RunWritten{}, nil
	}
	if err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("read turn %s: %w", id, err)
	}
	_, stored, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, turn.ID)
	if err != nil {
		return graphstore.RunWritten{}, err
	}
	if stored {
		return graphstore.RunWritten{Held: true}, nil
	}
	turn.Author = graphstore.AgentRunAuthor(login)
	nodes, tuples := graphstore.AgentInteractionFacts(turn)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("write the interaction node of turn %s: %w", turn.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return graphstore.RunWritten{}, fmt.Errorf("commit the node of turn %s: %w", turn.ID, err)
	}
	written := graphstore.RunWritten{Held: true, Nodes: int64(len(nodes)), Tuples: int64(len(tuples))}
	for _, node := range nodes {
		// The same upper-bound accounting as WriteRun: visibility, state and optional project.
		written.Tuples += 2
		if node.Project != "" {
			written.Tuples++
		}
	}
	return written, nil
}
