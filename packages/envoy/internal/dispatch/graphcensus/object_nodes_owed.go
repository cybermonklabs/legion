package graphcensus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// queuing answers kind, a kind object_nodes_owed holds, with the statements that settle its queue
// rows (objectKind.dequeue, clear and clearLeft): its node is kind.kind at the key of a row of
// table, aliased alias, held in its column key, and owed is the backfill's test of a row owed its
// node (unmarked, documentOwed), the one kind.read reads by.
//
// object_nodes_owed (migration 20261208100000) is the queue of the issues and the documents owed a
// node, keyed by the node's kind and id: the issue's key, the document's ref_key. An `after insert`
// trigger on each table queues the new row where unmarked holds of its address, and the one on
// artifacts also where document_nodes_owed holds it, since the node that stands there is then the
// removed row's (unmarkedDocument). Every writer of this build states the row's node before it
// inserts the row, in the same transaction (api's createIssueFrom, docs' QueueNewArtifact, the
// seed's writers), so its insert queues nothing; a row a build before this one or a fixture loader
// inserts with no node is queued, and 20261208100001 queued every issue and document within the
// store's address bound that stood before the triggers. Both leave out a document past that bound,
// which has no node. So the queue holds every row of the two kinds owed a node, and the pass reads
// the queue in place of the two tables.
//
// dequeue deletes the queue rows of the ids $1, the rows whose nodes a batch wrote, in the
// transaction that writes them (writeObjectBatch).
//
// clear takes one batch of the kind's queue rows after the key $1, at most $2 of them, in the
// order of the queue's key, and deletes each of them that owes nothing - no row stands at its key,
// or the row stands, is owed no node (not owed) and its node, if the store holds one, is in no
// project other than the row's - where the queue row still holds the enqueued_at the batch read.
// Every other queue row stays, so every later pass reads it as this one did: a row owed its node,
// which the pass writes; one between a party the store refuses, which it skips; and one whose node
// the store holds in another project, live or gone, which no writer makes and no pass writes. The
// pass reads such a row only where it is owed its node, and answers it in Moved (writableRows,
// graphstore.ErrProjectMoved). One whose own node stands in the other project, not gone, is marked
// (unmarked, unmarkedDocument): kind.read leaves it out before writableRows, so the pass answers
// nothing of it, kept keeps its queue row, and the census names the mismatch (classDiffers). A
// document past the store's address bound has no node; the trigger and the seed leave it out, and
// a queue row added by hand owes nothing and goes. It answers the batch's last key (null for none),
// how many queue rows it read and how many it deleted.
//
// An insert that queues a key again while clear runs holds the key's queue row until its
// transaction ends (the trigger's `do update`), so the delete waits for it, and once it commits the
// delete's recheck finds enqueued_at moved and leaves the row, which the next pass reads with the
// row the insert wrote: no insert's queue row is lost to a batch that read the key before it, as
// the orphan sweep loses no removal's (OrphanedDocumentNodes). It takes no owner lock and states
// nothing in the store.
//
// clearLeft answers whether a queue row after the key $1 is left that clear would delete.
func queuing(kind objectKind, table, alias, key, owed string) objectKind {
	column := alias + "." + key
	// kept is whether the key address stays queued: a row stands there that is owed its node, or
	// whose node the store holds in another project.
	kept := func(address string) string {
		return `exists (select 1 from ` + table + ` ` + alias + ` where ` + column + ` = ` + address + ` and (` + owed + `
			or exists (select 1 from graph_nodes node where node.kind = '` + kind.kind + `' and node.id = ` + column + `
			             and node.project_key <> ` + alias + `.project_key)))`
	}
	kind.dequeue = `delete from object_nodes_owed where kind = '` + kind.kind + `' and key = any($1::text[])`
	kind.clear = `
		with batch as (
			select q.key, q.enqueued_at from object_nodes_owed q
			where q.kind = '` + kind.kind + `' and q.key > $1
			order by q.key limit $2
		), cleared as (
			delete from object_nodes_owed o using batch
			where o.kind = '` + kind.kind + `' and o.key = batch.key and o.enqueued_at = batch.enqueued_at
			  and not ` + kept("batch.key") + `
			returning 1
		)
		select (select max(batch.key) from batch), (select count(*) from batch), (select count(*) from cleared)`
	kind.clearLeft = `
		select exists (select 1 from object_nodes_owed q
			where q.kind = '` + kind.kind + `' and q.key > $1 and not ` + kept("q.key") + `)`
	return kind
}

// clearObjectKind deletes, one batch at a time from the start of the queue's key, each of kind's
// queue rows that owes nothing (objectKind.clear, queuing), answering how many it deleted; a kind
// object_nodes_owed does not hold (an ask, a message) clears nothing. Each batch that deletes a row
// spends one of budget's batches, nil being no bound, and a batch that deletes none spends nothing,
// as a batch of writeObjectKind that writes no node spends nothing; once budget is spent it reads
// whether a queue row it would delete is left for the next run (more). It runs no transaction of
// its own beyond each batch's one statement.
func clearObjectKind(ctx context.Context, database *store.Store, kind objectKind, budget *int) (cleared int64, more bool, err error) {
	if kind.clear == "" {
		return 0, false, nil
	}
	after := kind.start
	for {
		if budget != nil && *budget == 0 {
			if err := database.Pool.QueryRow(ctx, kind.clearLeft, after).Scan(&more); err != nil {
				return cleared, false, fmt.Errorf("read whether a queued %s that owes nothing is left to clear: %w", kind.kind, err)
			}
			return cleared, more, nil
		}
		var last *string
		var read, batch int64
		if err := database.Pool.QueryRow(ctx, kind.clear, after, backfillBatch).Scan(&last, &read, &batch); err != nil {
			return cleared, false, fmt.Errorf("clear a batch of the queued %ss that owe nothing: %w", kind.kind, err)
		}
		cleared += batch
		if budget != nil && batch > 0 {
			*budget--
		}
		if last == nil || read < backfillBatch {
			return cleared, false, nil
		}
		after = *last
	}
}
