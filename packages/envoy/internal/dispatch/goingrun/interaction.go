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

// sweptRunsAtOnce is the most runs of a conversation that one transaction of Sweep deletes. A pass
// that its cutoff ends keeps what its earlier transactions deleted, so a long conversation goes over
// several passes.
const sweptRunsAtOnce = 100

// Sweep removes conversations whose newest run is outside the retention window. The graph nodes of
// the runs a transaction deletes become gone in it; graph history is not deleted.
func Sweep(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `
		select coalesce(conversation_id, id)::text, min(author_login)
		from going_runs
		group by coalesce(conversation_id, id)
		having max(created_at) < now() - make_interval(secs => $1)
		order by coalesce(conversation_id, id)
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
		for more := true; more; {
			var err error
			if more, err = sweepGoingConversation(ctx, pool, c.id, c.login); err != nil {
				failed = append(failed, fmt.Errorf("sweep conversation %s: %w", c.id, err))
			}
		}
	}
	return errors.Join(failed...)
}

const interactionNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

// Take the person lock, then existing graph nodes, then run rows. Skip the whole conversation
// rather than wait for a writer that needs one of the locks the sweep already holds.
//
// Each call deletes the newest runs, since deleting a run deletes the runs that continue it. more
// says that older runs can be left.
func sweepGoingConversation(ctx context.Context, pool *store.Pool, conversation, login string) (more bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, tryPersonLock, login).Scan(&locked); err != nil || !locked {
		return false, err
	}
	rows, err := tx.Query(ctx, `
		with recursive newest as (
			select r.id, r.continues, 1 as place
			from going_runs r
			where coalesce(r.conversation_id, r.id) = $1::uuid
			  and not exists (select 1 from going_runs n where n.continues = r.id)
			union all
			select r.id, r.continues, newest.place + 1
			from newest join going_runs r on r.id = newest.continues
			where newest.place < $2
		)
		select id::text from newest order by id
	`, conversation, sweptRunsAtOnce)
	if err != nil {
		return false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return false, err
	}
	for _, id := range ids {
		taken, err := tx.Exec(ctx, interactionNodeTaken, graphstore.KindInteraction, id)
		if err != nil {
			return false, err
		}
		if taken.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = $1 and id = $2)`,
				graphstore.KindInteraction, id).Scan(&exists); err != nil || exists {
				return false, err
			}
		}
	}
	rows, err = tx.Query(ctx, `select id::text from going_runs where id = any($1::uuid[]) order by id for update skip locked`, ids)
	if err != nil {
		return false, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, held) {
		return false, err
	}
	var expired bool
	if err := tx.QueryRow(ctx, `
		select max(created_at) < now() - make_interval(secs => $2)
		from going_runs where coalesce(conversation_id, id) = $1::uuid
	`, conversation, kept.Seconds()).Scan(&expired); err != nil || !expired {
		return false, err
	}
	nodes := make([]graphstore.Node, 0, len(ids))
	for _, id := range ids {
		if err := ensureGoingRunInteraction(ctx, tx, id); err != nil {
			return false, err
		}
		node, exists, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
		if err != nil {
			return false, err
		}
		if exists && node.State != graphstore.StateGone {
			nodes = append(nodes, node)
		}
	}
	if _, err := graphstore.WriteState(ctx, tx, nodes, graphstore.StateGone, time.Now().UTC(), graphstore.AgentRunSweepWriter()); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `delete from going_runs where id = any($1::uuid[])`, ids); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return len(ids) >= sweptRunsAtOnce, nil
}
