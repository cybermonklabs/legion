package graphcensus

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueLinkRow struct {
	issue, target string
	createdAt     time.Time
}

// backfillIssueLinks states only rows whose writer left no graph marker. Every bounded batch
// re-reads those rows under the same issue-owner locks the live dependency writer takes.
func backfillIssueLinks(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: "issue_link"}
	var afterIssue, afterTarget string
	for {
		rows, err := database.Pool.Query(ctx, `
			select issue_key, target_key, created_at from issue_links
			where kind = 'blocked_by' and node_kind is null and (issue_key, target_key) > ($1, $2)
			order by issue_key, target_key limit $3
		`, afterIssue, afterTarget, backfillBatch)
		if err != nil {
			return done, err
		}
		batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueLinkRow, error) {
			var link issueLinkRow
			err := row.Scan(&link.issue, &link.target, &link.createdAt)
			return link, err
		})
		if err != nil {
			return done, err
		}
		if len(batch) == 0 {
			break
		}
		afterIssue, afterTarget = batch[len(batch)-1].issue, batch[len(batch)-1].target
		written, err := writeIssueLinkBatch(ctx, database, batch)
		if err != nil {
			return done, err
		}
		done.Rows += written
		done.Tuples += written
		if len(batch) < backfillBatch {
			break
		}
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_links where kind = 'blocked_by' and node_kind is null`).Scan(&done.Remaining); err != nil {
		return done, err
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

func writeIssueLinkBatch(ctx context.Context, database *store.Store, batch []issueLinkRow) (int64, error) {
	var written int64
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		owners := events.OwnerRows{}
		issues, targets := make([]string, len(batch)), make([]string, len(batch))
		for index, link := range batch {
			owners.Add(link.issue, "")
			issues[index], targets[index] = link.issue, link.target
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			select l.issue_key, l.target_key, l.created_at from issue_links l
			join unnest($1::text[], $2::text[]) as batch(issue_key, target_key)
			  on batch.issue_key = l.issue_key and batch.target_key = l.target_key
			join graph_nodes n on n.kind = 'issue' and n.id = l.issue_key and n.state <> 'gone'
			where l.kind = 'blocked_by' and l.node_kind is null order by l.issue_key, l.target_key
		`, issues, targets)
		if err != nil {
			return err
		}
		var tuples []graphstore.Tuple
		var heldIssues, heldTargets []string
		for rows.Next() {
			var link issueLinkRow
			if err := rows.Scan(&link.issue, &link.target, &link.createdAt); err != nil {
				rows.Close()
				return err
			}
			tuples = append(tuples, graphstore.IssueNeeds(link.issue, link.target, true, backfillActor, link.createdAt))
			heldIssues, heldTargets = append(heldIssues, link.issue), append(heldTargets, link.target)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(tuples) == 0 {
			return nil
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueWrite(b, nil, tuples)
			b.Queue("name the dependency facts", `
				update issue_links l set node_kind = 'issue', node_address = l.issue_key
				from unnest($1::text[], $2::text[]) as batch(issue_key, target_key)
				where l.issue_key = batch.issue_key and l.target_key = batch.target_key and l.kind = 'blocked_by'
			`, heldIssues, heldTargets)
			return nil
		}); err != nil {
			return err
		}
		written = int64(len(tuples))
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("state a batch of issue dependency facts: %w", err)
	}
	return written, nil
}

var issueLinkProjection = projection{
	name: "issue_link", nodeKind: graphstore.KindIssue, table: "issue_links", emptyAgrees: true,
	note: "each marked issue dependency row against its issue's current needs tuple, in both directions",
	rows: `select 'issue_link ' || l.issue_key || ' ' || l.target_key, l.node_kind, l.node_address,
		'needs', 'issue', l.target_key from issue_links l where l.node_kind is not null and l.kind = 'blocked_by'`,
	tuples:   heldTuples(`t.kind = 'needs' and t.to_kind = 'issue'`, graphstore.KindIssue),
	unmarked: `select count(*) from issue_links where node_kind is null and kind = 'blocked_by'`,
}
