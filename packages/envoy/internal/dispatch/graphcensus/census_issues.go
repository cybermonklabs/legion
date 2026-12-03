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

// issueProjections are the census's kinds of the relations between issues (projections), each
// held triple by triple (projection.tuples) against the tuples the issue's node states now
// (R9, R10 of the issue-tree spec): issues.parent_key against the issue's child_of, and each
// issue_links row against the needs of its pair. A row that names no node is a row a process of
// the release before wrote, which graph_edges' old arm answers until the backfill names its node
// (the object pass for an issue's own row, backfillIssueLinks for a link), and which the census
// counts as a class of its own. The project of each issue's node is the project census's
// (ProjectCensus).
var issueProjections = []projection{{
	name:     "issue_parent",
	nodeKind: graphstore.KindIssue,
	table:    "issues.parent_key",
	note: "an issue's parent: the row side is every marked issues row with a parent as the triple of its node," +
		" child_of and its parent issue, against every child_of a present issue node states now",
	rows: `
		select 'issue ' || i.key, issue_node.node_kind, issue_node.node_address, '` + graphstore.TupleChildOf + `', '` + graphstore.KindIssue + `', i.parent_key
		from issues i
		join issue_nodes issue_node on issue_node.issue_key = i.key
		where i.parent_key is not null`,
	tuples: heldTuples(`t.kind = '`+graphstore.TupleChildOf+`'`, graphstore.KindIssue),
	unmarked: `
		select count(*) from issues i where i.parent_key is not null and not exists (select 1 from issue_nodes issue_node where issue_node.issue_key = i.key)`,
	emptyAgrees: true,
}, {
	name:     "issue_link",
	nodeKind: graphstore.KindIssue,
	table:    "issue_links",
	note: "an issue's waits: the row side is every marked issue_links row as the triple of its issue's node," +
		" needs and the issue it waits on, against every needs to an issue a present issue node states now",
	rows: `
		select 'issue_link ' || l.issue_key || ' ' || l.target_key, link_node.node_kind, link_node.node_address,
		       '` + graphstore.TupleNeeds + `', '` + graphstore.KindIssue + `', l.target_key
		from issue_links l
		join issue_link_nodes link_node on link_node.issue_key = l.issue_key and link_node.kind = l.kind and link_node.target_key = l.target_key
		where l.kind = 'blocked_by'`,
	tuples: heldTuples(`t.kind = '`+graphstore.TupleNeeds+`' and t.to_kind = '`+graphstore.KindIssue+`'`, graphstore.KindIssue),
	unmarked: `
		select count(*) from issue_links l
		where l.kind = 'blocked_by'
		  and not exists (select 1 from issue_link_nodes link_node
		                  where link_node.issue_key = l.issue_key and link_node.kind = l.kind and link_node.target_key = l.target_key)`,
	emptyAgrees: true,
}}

// issueBackfills are the backfill's passes over the relations between issues (backfillPasses),
// after the project pass, whose object pass gave every issue row its node and stated its
// child_of with it (backfillObjectNodes): the waits a process of the release before wrote, and
// the ones it deleted (backfillIssueLinks).
var issueBackfills = []backfillPass{oneKind(backfillIssueLinks)}

// issueLinkRow is one wait the links pass levels: an issue_links row a process of the release
// before wrote, naming no node, or a needs no row projects, which that release left when it
// deleted the row. createdAt is the row's, zero for a needs whose row is gone.
type issueLinkRow struct {
	issue, target string
	createdAt     time.Time
}

// scanIssueLinkRow reads one issueLinkRow off a row of (issue_key, target_key, created_at).
func scanIssueLinkRow(row pgx.CollectableRow) (issueLinkRow, error) {
	var link issueLinkRow
	err := row.Scan(&link.issue, &link.target, &link.createdAt)
	return link, err
}

// scanIssueLinkPair reads one issueLinkRow off a row of (issue_key, target_key), with no time.
func scanIssueLinkPair(row pgx.CollectableRow) (issueLinkRow, error) {
	var link issueLinkRow
	err := row.Scan(&link.issue, &link.target)
	return link, err
}

// currentIssueNeeds is every needs to an issue the node of the issue_nodes row aliased issue_node
// states, the newest tuple of each far end with whether it asserts (graphstore.CurrentTupleRead),
// read through graph_tuples_current, whose predicate the kind and the to_kind it binds prove.
var currentIssueNeeds = graphstore.CurrentTupleRead(`t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = issue_node.node_kind and t.from_id = issue_node.node_address and t.kind = '`+graphstore.TupleNeeds+`'
		  and t.to_kind = '`+graphstore.KindIssue+`'`)

// orphanedIssueNeeds is the statement shape of the needs to an issue the node of a marked issue
// states now whose issue_links row is gone: a row a process of the release before deleted, which
// retracts nothing. graph_edges answers no such wait, since its tuple arm answers a needs only
// while the row of the pair carries its node, but a reader of the tuples alone does, and the census
// reads each as a tuple no row projects (issue_link). The test that the row is gone is a scalar
// subquery with a limit, run for each wait by issue_links_pkey, as orphanedReferences tests a refs
// row and for the same reason.
var orphanedIssueNeeds = `
		from issues i
		join issue_nodes issue_node on issue_node.issue_key = i.key
		cross join lateral (` + currentIssueNeeds + `) held
		where held.asserted and coalesce((
		  select false from issue_links l
		  where l.issue_key = i.key and l.kind = 'blocked_by' and l.target_key = held.to_id
		  limit 1), true)`

// backfillIssueLinks levels the waits between issues with their issue_links rows, in two walks,
// each batch by batch from the last batch's key (issueLinkWalks), one batch a transaction
// (writeIssueLinkBatch). Each row naming no node takes the needs tuple it is the projection of,
// dated at the row's own created_at and at the sentinel, as graph_edges' old arm dates the edge,
// and names the issue's node on the row in the transaction that states the tuple, so a second run
// reads no row the first one wrote (the graph-store spec's r-view-end contract). Each needs whose
// row a process of the release before deleted, retracting nothing, is retracted, dated at the
// run's time, as the reference pass retracts a mentions whose refs row is gone
// (backfillReferences); the tuple is the marker there, so a second run reads none the first one
// retracted.
func backfillIssueLinks(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: "issue_link"}
	for _, walk := range issueLinkWalks {
		var after issueLinkRow
		for {
			rows, err := database.Pool.Query(ctx, walk, after.issue, after.target, backfillBatch)
			if err != nil {
				return done, fmt.Errorf("read the issue links the store does not state: %w", err)
			}
			batch, err := pgx.CollectRows(rows, scanIssueLinkPair)
			if err != nil {
				return done, fmt.Errorf("read the issue links the store does not state: %w", err)
			}
			if len(batch) == 0 {
				break
			}
			after = batch[len(batch)-1]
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
	}
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issue_links l
		        where l.kind = 'blocked_by'
		          and not exists (select 1 from issue_link_nodes link_node
		                          where link_node.issue_key = l.issue_key and link_node.kind = l.kind and link_node.target_key = l.target_key))
		     + (select count(*)`+orphanedIssueNeeds+`)
	`).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the issue links the store does not state: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

// issueLinkRowsStatement and orphanedIssueNeedsStatement are backfillIssueLinks' two walks, each a
// selection of at most $3 waits past the pair ($1, $2), in the pair's order: the issue_links rows
// of kind blocked_by naming no node, which read issue_links_pkey from the pair on, and the needs
// of orphanedIssueNeeds, which read issues_pkey from the issue on and each issue's needs through
// graph_tuples_current. Each walk has a cursor of its own, so a run reads each row and each issue
// once however many batches it takes; TestEveryTopicPassWalksOneBatchThroughAnIndex holds the
// first to its index.
const issueLinkRowsStatement = `
	select l.issue_key, l.target_key from issue_links l
	where l.kind = 'blocked_by'
	  and not exists (select 1 from issue_link_nodes link_node
	                  where link_node.issue_key = l.issue_key and link_node.kind = l.kind and link_node.target_key = l.target_key)
	  and (l.issue_key, l.target_key) > ($1, $2)
	order by l.issue_key, l.target_key
	limit $3`

var (
	orphanedIssueNeedsStatement = `
	select i.key, held.to_id` + orphanedIssueNeeds + `
	  and i.key >= $1 and (i.key, held.to_id) > ($1, $2)
	order by i.key, held.to_id
	limit $3`
	issueLinkWalks = []string{issueLinkRowsStatement, orphanedIssueNeedsStatement}
)

// writeIssueLinkBatch levels one batch's waits in one transaction and in the store's lock order
// (api/inbox_read.go's markInboxReadThreads): the issue rows the batch's waits stand under first,
// each once, in ascending key (events.LockOwnerRows), then the batch's rows and its needs no row
// projects read again under them, then the tuples (graphstore.QueueWrite, which writes no node:
// each issue's node is the object pass's), then the rows that name the node. This release's
// writer of an issue's waits states the tuple of each row it inserts and retracts the tuple of
// each it deletes in the same transaction, under the issue's row. The batch was read outside this
// transaction, so a link the issue's own write deleted or named meanwhile, under the issue's row,
// is not read again and states nothing, nor is a needs whose row a write put back meanwhile; nor
// is a link of an issue whose own row names no node yet, which the object pass reaches first on
// its next run. It answers how many tuples it stated: one for each row it named, and one for each
// needs it retracted.
func writeIssueLinkBatch(ctx context.Context, database *store.Store, batch []issueLinkRow) (int64, error) {
	var written int64
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		owners := events.OwnerRows{}
		issues := make([]string, len(batch))
		targets := make([]string, len(batch))
		for index, link := range batch {
			owners.Add(link.issue, "")
			issues[index], targets[index] = link.issue, link.target
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			select l.issue_key, l.target_key, l.created_at
			from issue_links l
			join unnest($1::text[], $2::text[]) as batch (issue_key, target_key)
			  on batch.issue_key = l.issue_key and batch.target_key = l.target_key
			join issue_nodes issue_node on issue_node.issue_key = l.issue_key
			where l.kind = 'blocked_by'
			  and not exists (select 1 from issue_link_nodes link_node
			                  where link_node.issue_key = l.issue_key and link_node.kind = l.kind and link_node.target_key = l.target_key)
			order by l.issue_key, l.target_key
		`, issues, targets)
		if err != nil {
			return fmt.Errorf("read a batch of issue links again under their issues: %w", err)
		}
		held, err := pgx.CollectRows(rows, scanIssueLinkRow)
		if err != nil {
			return fmt.Errorf("read a batch of issue links again under their issues: %w", err)
		}
		rows, err = tx.Query(ctx, `
			select i.key, held.to_id`+orphanedIssueNeeds+`
			  and i.key = any($1::text[])
			  and (i.key, held.to_id) in (select * from unnest($1::text[], $2::text[]))
			order by i.key, held.to_id
		`, issues, targets)
		if err != nil {
			return fmt.Errorf("read a batch of needs no issue link projects again under their issues: %w", err)
		}
		orphaned, err := pgx.CollectRows(rows, scanIssueLinkPair)
		if err != nil {
			return fmt.Errorf("read a batch of needs no issue link projects again under their issues: %w", err)
		}
		if len(held) == 0 && len(orphaned) == 0 {
			return nil
		}
		tuples := make([]graphstore.Tuple, 0, len(held)+len(orphaned))
		heldIssues := make([]string, len(held))
		heldTargets := make([]string, len(held))
		for index, link := range held {
			tuples = append(tuples, graphstore.IssueNeeds(link.issue, link.target, true, backfillActor, link.createdAt))
			heldIssues[index], heldTargets[index] = link.issue, link.target
		}
		now := time.Now().UTC()
		for _, link := range orphaned {
			tuples = append(tuples, graphstore.IssueNeeds(link.issue, link.target, false, backfillActor, now))
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueWrite(b, nil, tuples)
			if len(held) > 0 {
				b.Queue("", `
					insert into issue_link_nodes (issue_key, kind, target_key, node_kind, node_address)
					select batch.issue_key, 'blocked_by', batch.target_key, $3, batch.issue_key
					from unnest($1::text[], $2::text[]) as batch (issue_key, target_key)
					on conflict (issue_key, kind, target_key) do nothing
				`, heldIssues, heldTargets, graphstore.KindIssue)
			}
			graphstore.QueueHeads(b, graphstore.HeadsOf(nil, tuples))
			return nil
		}); err != nil {
			return err
		}
		written = int64(len(tuples))
		return nil
	}); err != nil {
		return 0, fmt.Errorf("write a batch of issue links: %w", err)
	}
	return written, nil
}
