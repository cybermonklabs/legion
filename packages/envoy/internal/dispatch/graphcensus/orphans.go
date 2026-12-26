package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var SweepActor = model.Actor{Kind: "system", ID: "dispatch-block-index"}

func OrphanedDocumentNodes(ctx context.Context, q store.Queryer, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `
		select n.id from graph_nodes n
		where n.kind = '`+graphstore.KindArtifact+`' and `+orphanedDocumentNode("n")+`
		order by n.id
		limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
	}
	orphaned, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
	}
	return orphaned, nil
}

func orphanedDocumentNode(n string) string {
	return n + `.state <> '` + graphstore.StateGone + `'
		  and not exists (select 1 from artifacts a where a.ref_key = ` + n + `.id)
		  and exists (select 1 from issues i where i.key = split_part(` + n + `.id, '/', 1))`
}

var ErrNotOrphaned = errors.New("the node is not an orphaned document's")

func StateOrphanedGone(ctx context.Context, database *store.Store, ref string) error {
	issue, _, found := strings.Cut(ref, "/")
	if !found {
		return fmt.Errorf("%w: %s holds no issue key", ErrNotOrphaned, ref)
	}
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		// The sweep writes the node in a graph transaction of the block-index tick, which takes the
		// node's head at its open, before the node's row.
		if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(SweepActor)); err != nil {
			return err
		}
		var isIssue bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&isIssue); err != nil {
			return fmt.Errorf("read the issue of %s: %w", ref, err)
		}
		if !isIssue {
			return fmt.Errorf("%w: %s is no issue's document", ErrNotOrphaned, ref)
		}
		owners := events.OwnerRows{}
		owners.Add(issue, "")
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		var state string
		var locked error
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.RegisterGraphNode(graphstore.KindArtifact, ref)
			b.Queue(fmt.Sprintf("lock the node of %s", ref), `select state from graph_nodes where kind = $1 and id = $2 for update`,
				graphstore.KindArtifact, ref).QueryRow(func(row pgx.Row) error {
				locked = row.Scan(&state)
				return nil
			})
			return nil
		}); err != nil {
			return fmt.Errorf("lock the node of %s: %w", ref, err)
		}
		switch {
		case errors.Is(locked, pgx.ErrNoRows):
			return fmt.Errorf("%w: the store holds no node %s", ErrNotOrphaned, ref)
		case locked != nil:
			return fmt.Errorf("lock the node of %s: %w", ref, locked)
		case state == graphstore.StateGone:
			return fmt.Errorf("%w: the node of %s is gone", ErrNotOrphaned, ref)
		}
		if stands, err := ObjectRowStands(ctx, tx, graphstore.KindArtifact, ref); err != nil {
			return err
		} else if stands {
			return fmt.Errorf("%w: a row stands at %s", ErrNotOrphaned, ref)
		}
		node, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		removal := graphstore.NoEvent
		if err := tx.QueryRow(ctx, `
			select coalesce(max(id), $3) from events
			where issue_key = $1 and type = 'artifact.removed' and payload->'artifact'->>'ref_key' = $2
		`, issue, ref, graphstore.NoEvent).Scan(&removal); err != nil {
			return fmt.Errorf("read the removal event of %s: %w", ref, err)
		}
		removedAt, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		gone := graphstore.ArtifactNode(ref, node.Project, sessionParty(node.Parties), SweepActor, removedAt)
		gone.State = graphstore.StateGone
		uncaused := graphstore.PlanUncaused([]graphstore.Node{gone}, nil)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, uncaused)
			return nil
		}); err != nil {
			return fmt.Errorf("state the orphaned node of %s gone: %w", ref, err)
		}
		return graphstore.Caused(ctx, tx, uncaused, removal)
	})
}

var staleLenses = `
	select ` + graphstore.NodeColumnsOf(`stale`) + `, split_part(split_part(placed.to_id, '#', 1), '/', 1)
	from graph_nodes stale
	cross join lateral (
		` + refs.CurrentFarEndSQL(`'`+graphstore.KindLens+`'`, `stale.id`, graphstore.TuplePartOf) + `
	) placed
	where stale.kind = '` + graphstore.KindLens + `' and stale.state <> '` + graphstore.StateGone + `'
	  and stale.attributes->>'` + graphstore.AttributeArtifactID + `' is not null
	  and ` + refs.StaleSQL(`'`+graphstore.KindLens+`'`, `stale.id`) + `
	order by stale.id`

func readStaleLenses(ctx context.Context, tx pgx.Tx) (lenses []graphstore.Node, issues []string, err error) {
	rows, err := tx.Query(ctx, staleLenses)
	if err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		lens, err := graphstore.ScanNode[graphstore.LensAttributes](rows, &issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
		}
		lenses, issues = append(lenses, lens), append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	return lenses, issues, nil
}

func StateStaleLensesGone(ctx context.Context, database *store.Store) (int, error) {
	var stated int
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, issues, err := readStaleLenses(ctx, tx)
		if err != nil || len(issues) == 0 {
			return err
		}
		owners, locked := events.OwnerRows{}, map[string]bool{}
		for _, issue := range issues {
			owners.Add(issue, "")
			locked[issue] = true
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		lenses, issues, err := readStaleLenses(ctx, tx)
		if err != nil {
			return err
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			return fmt.Errorf("read the time of the stale lenses' gone: %w", err)
		}
		kept := lenses[:0]
		for index, lens := range lenses {
			if locked[issues[index]] {
				kept = append(kept, lens)
			}
		}
		if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(SweepActor)); err != nil {
			return err
		}
		gone, err := graphstore.WriteState(ctx, tx, kept, graphstore.StateGone, at.UTC(), SweepActor)
		if err != nil {
			return fmt.Errorf("state the nodes of %d stale lenses gone: %w", len(kept), err)
		}
		stated = len(gone)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return stated, nil
}

func sessionParty(parties []string) string {
	for _, party := range parties {
		if session, ok := strings.CutPrefix(party, "session:"); ok {
			return session
		}
	}
	return ""
}
