package goingrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func writeGoingRunInteraction(ctx context.Context, tx pgx.Tx, id, login, project, conversation string, at time.Time) error {
	nodes, tuples := graphstore.AgentInteractionFacts(graphstore.AgentInteraction{
		ID: id, Author: graphstore.AgentRunAuthor(login), Project: project, Conversation: conversation, At: at,
	})
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return fmt.Errorf("write the interaction of agent run %s: %w", id, err)
	}
	return nil
}

// A caller holding a run row can write a missing node, but must not lock an existing node.
func ensureGoingRunInteraction(ctx context.Context, tx pgx.Tx, id string) error {
	var login, project, conversation string
	var at time.Time
	err := tx.QueryRow(ctx, `
		select r.author_login, coalesce(r.context->>'project', ''), coalesce(r.conversation_id, r.id)::text, r.created_at
		from going_runs r
		where r.id = $1::uuid and r.state is not null
		  and not exists (select 1 from graph_nodes n where n.kind = $2 and n.id = r.id::text)
	`, id, graphstore.KindInteraction).Scan(&login, &project, &conversation, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the interaction owed by agent run %s: %w", id, err)
	}
	return writeGoingRunInteraction(ctx, tx, id, login, project, conversation, at)
}

// Sweep removes conversations whose last saved turn is outside the retention window and none of whose
// runs is queued or working. Their graph nodes become gone in the same transaction; graph history is
// not deleted.
func Sweep(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `
		select coalesce(c.conversation_id, c.id)::text, min(c.author_login)
		from going_runs c
		group by coalesce(c.conversation_id, c.id)
		having `+lastSavedTurn+` < now() - make_interval(secs => $1) and `+noRunAtWork+`
		order by coalesce(c.conversation_id, c.id)
	`, kept.Seconds())
	if err != nil {
		return err
	}
	type expiredConversation struct{ id, login string }
	conversations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredConversation, error) {
		var c expiredConversation
		err := row.Scan(&c.id, &c.login)
		return c, err
	})
	if err != nil {
		return err
	}
	var failed []error
	for _, c := range conversations {
		if err := sweepGoingConversation(ctx, pool, c.id, c.login); err != nil {
			failed = append(failed, fmt.Errorf("sweep conversation %s: %w", c.id, err))
		}
	}
	return errors.Join(failed...)
}

const noRunAtWork = `count(*) filter (where c.state in ('queued', 'working')) = 0`

const interactionNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

// Take the person lock, then existing graph nodes, then run rows. Skip the whole conversation
// rather than wait for a writer that needs one of the locks the sweep already holds.
func sweepGoingConversation(ctx context.Context, pool *store.Pool, conversation, login string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	locked, err := advisorystore.TryGoingRuns(login).Try(ctx, tx)
	if err != nil || !locked {
		return err
	}
	const conversationRows = `select id::text from going_runs where coalesce(conversation_id, id) = $1::uuid order by id`
	rows, err := tx.Query(ctx, conversationRows, conversation)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, id := range ids {
		taken, err := tx.Exec(ctx, interactionNodeTaken, graphstore.KindInteraction, id)
		if err != nil {
			return err
		}
		if taken.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = $1 and id = $2)`,
				graphstore.KindInteraction, id).Scan(&exists); err != nil || exists {
				return err
			}
		}
	}
	rows, err = tx.Query(ctx, conversationRows+` for update skip locked`, conversation)
	if err != nil {
		return err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, held) {
		return err
	}
	var expired bool
	if err := tx.QueryRow(ctx, `
		select `+lastSavedTurn+` < now() - make_interval(secs => $2) and `+noRunAtWork+`
		from going_runs c where coalesce(c.conversation_id, c.id) = $1::uuid
	`, conversation, kept.Seconds()).Scan(&expired); err != nil || !expired {
		return err
	}
	nodes := make([]graphstore.Node, 0, len(ids))
	for _, id := range ids {
		if err := ensureGoingRunInteraction(ctx, tx, id); err != nil {
			return err
		}
		node, exists, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
		if err != nil {
			return err
		}
		if exists && node.State != graphstore.StateGone {
			nodes = append(nodes, node)
		}
	}
	if _, err := graphstore.WriteState(ctx, tx, nodes, graphstore.StateGone, time.Now().UTC(), graphstore.AgentRunSweepWriter()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from going_runs where id = any($1::uuid[])`, ids); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
