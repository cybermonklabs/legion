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

func writeGoingRunInteraction(ctx context.Context, tx pgx.Tx, run graphstore.AgentInteraction) error {
	nodes, tuples := graphstore.AgentInteractionFacts(run)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return fmt.Errorf("write the interaction of agent run %s: %w", run.ID, err)
	}
	return nil
}

func ensureGoingRunInteraction(ctx context.Context, tx pgx.Tx, id string) error {
	run, err := readOwedGoingRunInteraction(ctx, tx, id)
	if err != nil || run.ID == "" {
		return err
	}
	return writeGoingRunInteraction(ctx, tx, run)
}

func readOwedGoingRunInteraction(ctx context.Context, q store.Queryer, id string) (graphstore.AgentInteraction, error) {
	run := graphstore.AgentInteraction{ID: id}
	var login string
	err := q.QueryRow(ctx, `
		select r.author_login, coalesce(r.context->>'project', ''), coalesce(r.conversation_id, r.id)::text, r.created_at
		from going_runs r
		where r.id = $1::uuid and r.state is not null
		  and not exists (select 1 from graph_nodes n where n.kind = $2 and n.id = r.id::text)
	`, id, graphstore.KindInteraction).Scan(&login, &run.Project, &run.Conversation, &run.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return graphstore.AgentInteraction{}, nil
	}
	if err != nil {
		return graphstore.AgentInteraction{}, fmt.Errorf("read the interaction owed by agent run %s: %w", id, err)
	}
	run.Author = graphstore.AgentRunAuthor(login)
	return run, nil
}

// Sweep removes conversations whose newest run is outside the retention window. Their graph
// nodes become gone in the same transaction; graph history is not deleted.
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
		if err := sweepGoingConversation(ctx, pool, c.id, c.login); err != nil {
			failed = append(failed, fmt.Errorf("sweep conversation %s: %w", c.id, err))
		}
	}
	return errors.Join(failed...)
}

const interactionNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

func sweptGoingRunFacts(ctx context.Context, q store.Queryer, ids []string) ([]graphstore.Node, []graphstore.Tuple, error) {
	var roots, materialized []graphstore.Node
	var tuples []graphstore.Tuple
	for _, id := range ids {
		node, exists, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, q, graphstore.KindInteraction, id)
		if err != nil {
			return nil, nil, err
		}
		if exists {
			if node.State != graphstore.StateGone {
				roots = append(roots, node)
			}
			continue
		}
		run, err := readOwedGoingRunInteraction(ctx, q, id)
		if err != nil {
			return nil, nil, err
		}
		if run.ID != "" {
			factNodes, factTuples := graphstore.AgentInteractionFacts(run)
			materialized = append(materialized, factNodes...)
			tuples = append(tuples, factTuples...)
			roots = append(roots, graphstore.Node{Kind: graphstore.KindInteraction, ID: id})
		}
	}
	nodes, err := graphstore.StateNodes(ctx, q, roots, graphstore.StateGone)
	if err != nil || len(nodes) == 0 {
		return nil, nil, err
	}
	nodes = append(nodes, materialized...)
	for _, id := range ids {
		nodes = append(nodes, graphstore.Node{Kind: graphstore.KindInteraction, ID: id})
	}
	return nodes, tuples, nil
}

func lockSweptGoingRunInteractions(ctx context.Context, tx pgx.Tx, ids []string, nodes []graphstore.Node, tuples []graphstore.Tuple) (bool, error) {
	var skipped []string
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.RegisterFacts(b, nodes, tuples)
		for _, id := range ids {
			b.Queue("", interactionNodeTaken, graphstore.KindInteraction, id).Query(func(rows pgx.Rows) error {
				if !rows.Next() {
					skipped = append(skipped, id)
				}
				return rows.Err()
			})
		}
		return nil
	})
	if err != nil || len(skipped) == 0 {
		return err == nil, err
	}
	var exists bool
	err = tx.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = $1 and id = any($2::text[]))`,
		graphstore.KindInteraction, skipped).Scan(&exists)
	return !exists, err
}

// The person lock stabilizes creation and lease repair before the sweep declares its graph heads.
func sweepGoingConversation(ctx context.Context, pool *store.Pool, conversation, login string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, tryPersonLock, login).Scan(&locked); err != nil || !locked {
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
	plannedNodes, plannedTuples, err := sweptGoingRunFacts(ctx, tx, ids)
	if err != nil {
		return err
	}
	writer := graphstore.AgentRunSweepWriter()
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(writer)); err != nil {
		return err
	}
	if locked, err := lockSweptGoingRunInteractions(ctx, tx, ids, plannedNodes, plannedTuples); err != nil || !locked {
		return err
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
		select max(created_at) < now() - make_interval(secs => $2)
		from going_runs where coalesce(conversation_id, id) = $1::uuid
	`, conversation, kept.Seconds()).Scan(&expired); err != nil || !expired {
		return err
	}
	if len(plannedNodes) != 0 {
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
		if len(nodes) == 0 {
			return nil
		}
		if _, err := graphstore.WriteState(ctx, tx, nodes, graphstore.StateGone, time.Now().UTC(), writer); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `delete from going_runs where id = any($1::uuid[])`, ids); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
