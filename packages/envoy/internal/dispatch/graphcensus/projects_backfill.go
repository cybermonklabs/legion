package graphcensus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The backfill of the project of every node: the nodes of the issues, documents, asks and messages
// written before their kind's writer wrote one (backfillObjectNodes), and the project of the
// comment and block nodes written before a node named one (backfillScopes). projects.go holds what
// a node must carry and the census that reads it.

// objectKind is a kind the backfill writes a node for from its rows.
type objectKind struct {
	// kind is the node's kind, and start the id the walk over its rows starts after.
	kind, start string
	// read is one batch of its rows its marker does not mark (unmarked), after the id $1 and at
	// most $2 of them, in the order of the index that keys them, as (id, created_at, author,
	// project, session, root author, root target, own event, row identity). session is a conversation's, for a
	// document or an ask on one; the root columns are a message's on no issue alone: the author and
	// the target of its thread's root, its parties (graphstore.ThreadParties). own event is a
	// document's own create event (ownCreateEvent), null for the other kinds and for a row that has
	// none; the row's node is stated under it. For an issue and a document of objectKinds it reads
	// only the keys object_nodes_owed holds of the kind (queuing), each joined to its row, in the
	// order of the queue's key; objectKindsBeforeQueue's reads walk the tables themselves.
	read string
	// rows answers each address of ids $1 with its stable row identity. A document's UUID
	// distinguishes replacements even when their created_at values are equal.
	rows string
	// owners answers, for a kind some writer deletes rows of, the owner each row of the ids $1
	// stands under, as (issue, document id): the owner whose lock that writer takes before anything
	// else (api's removeArtifact takes its document's issue's). It is empty for a kind no writer
	// deletes a row of.
	owners string
	// dequeue, clear and clearLeft are, for a kind object_nodes_owed holds (queuing), the delete of
	// the queue rows of the nodes a batch wrote (writeObjectBatch), the pass's delete of one batch of
	// the queue rows that owe nothing, and its read of whether such a row is left (clearObjectKind);
	// all three are empty for an ask and a message, and for every kind of objectKindsBeforeQueue.
	dequeue, clear, clearLeft string
}

// unmarked is the backfill's marker for these kinds, unset: the store holds no node of kind at the
// address id, at a state but gone, that names a project or parties. The node is the marker, since
// no row of these kinds names its node in a column of its own; one not gone, since a row whose node
// is gone is one a build before this one created at an address this build's removal stated gone,
// and is owed a live node as much as a row with none (classGone), while a state a later release
// adds, such as a requirement's proposed, is a node there as live is; and one naming a project or
// parties, since a node naming neither is the census's unscoped class, which this pass cures by
// stating them. The triggers of object_nodes_owed (migration 20261208100000) queue an inserted
// issue or document by this test word for word.
func unmarked(kind, id string) string {
	return `not exists (select 1 from graph_nodes n where n.kind = '` + kind + `' and n.id = ` + id +
		` and n.state <> '` + graphstore.StateGone + `' and ` + scopedNode + `)`
}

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
// the store holds in another project, live or gone, which no writer makes and the pass leaves and
// answers in Moved where it reads it (writableRows, graphstore.ErrProjectMoved). A document past
// the store's address bound has no node; the trigger and the seed leave it out, and a queue row
// added by hand owes nothing and goes. It answers the batch's last key (null for none), how many
// queue rows it read and how many it deleted.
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

// scopedNode is, for the node n, whether it names a project or parties.
const scopedNode = `(n.project_key is not null or n.parties is not null)`

// unmarkedDocument is unmarked for a document, whose address a later row takes again where a
// removal can take the row away: the row is not retired (retiredDocument, whose node the
// retirement stated gone on purpose and which is owed no live one), and the store holds no node
// not gone naming a project or parties at the row a's address that is that row's own - any such
// node, for a row no removal takes, and for one a removal can take, one whose live statement was
// made for it (ownLiveStatement). A node whose live statement is not the row's is a document a
// build before this one removed and then made again at the address, and that row is owed its own
// live statement as much as a row with none (classGone).
func unmarkedDocument(a string) string {
	return `not ` + retiredDocument(a) + ` and not exists (select 1 from graph_nodes n where n.kind = '` + graphstore.KindArtifact + `' and n.id = ` + a + `.ref_key` +
		` and n.state <> '` + graphstore.StateGone + `' and ` + scopedNode + ` and (not ` + removableDocument(a) + ` or ` +
		ownLiveStatement("n", a+".id::text", a+".issue_key") + `))`
}

// ownCreateEvent is the id of the artifacts row a's own create event, the artifact.created whose
// payload names the row, or null for a row that has none: a document no create recorded an event
// of (an issue's spec, which issue.created records, a conversation's file, whose owner records no
// event) and one made before Dispatch recorded artifact.created. An issue's document's event is its
// issue's, read through events_artifact_created (migration 20261206200000) by the row's id, whose
// type predicate and payload expression must stay this read's word for word. A project's
// document's event is its own (events.artifact_id), read through the events table's unique
// (artifact_id, seq). Both indexes hold every matching event, published or not.
func ownCreateEvent(a string) string {
	return `(case when ` + a + `.issue_key is not null then (
			select e.id from events e
			where e.issue_key = ` + a + `.issue_key and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = ` + a + `.id::text
			order by e.id limit 1)
		else (
			select e.id from events e
			where e.artifact_id = ` + a + `.id and e.type = 'artifact.created'
			order by e.id limit 1)
		end)`
}

// documentOwed is the backfill's test of a document row a owed its node: one whose address is
// within the store's bound (graphstore.AddressFits), since every writer of the store leaves an
// address past it out and no node stands there, and whose marker is unset (unmarkedDocument).
func documentOwed(a string) string {
	return `octet_length(` + a + `.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + ` and ` + unmarkedDocument(a)
}

// objectKinds are the kinds the backfill writes a node for from their rows, on a store whose
// issues and documents owed a node object_nodes_owed holds (migration 20261208100000, queuing).
var objectKinds = objectKindsOf(true)

// objectKindsBeforeQueue are objectKinds as the releases before object_nodes_owed
// (20261208100000) read them: the issue and the document reads walk issues and artifacts by their
// own keys and test every row, and neither kind settles a queue row (an empty dequeue, clear and
// clearLeft, so clearObjectKind clears nothing). BackfillBeforeAskNodes runs the object pass over
// them, since it reproduces the backfill of those releases on a store of theirs: cmd/dispatch's
// tests run it on a store migrated through 20261121060636 (backfillVersion), which holds no
// object_nodes_owed, so the reads of objectKinds fail there on a table the store does not hold.
var objectKindsBeforeQueue = objectKindsOf(false)

// objectKindsOf is the one definition of objectKinds (queued true) and objectKindsBeforeQueue
// (queued false), so the two lists test their rows by the same text and differ only in the rows
// they walk: where queued holds, the issue's and the document's reads walk the keys
// object_nodes_owed holds of their kind, each joined to its row, and each of the two kinds holds
// the statements that settle its queue rows (queuing); where it does not, the two reads walk their
// tables and neither kind settles a queue row. An ask's and a message's reads walk their tables
// either way.
func objectKindsOf(queued bool) []objectKind {
	// walk is the from clause and the opening test of a read of one batch of the rows of table,
	// aliased alias, after the key $1 held in its column key, with the order the batch is read in:
	// where queued holds, the keys object_nodes_owed holds of the node kind kind, each joined to its
	// row, in the queue's key order; where it does not, the table's rows, in its key's order.
	walk := func(kind, table, alias, key string) (from, order string) {
		column := alias + "." + key
		if !queued {
			return `from ` + table + ` ` + alias + `
		where ` + column + ` > $1`, column
		}
		return `from object_nodes_owed q join ` + table + ` ` + alias + ` on ` + column + ` = q.key
		where q.kind = '` + kind + `' and q.key > $1`, `q.key`
	}
	issues, issueOrder := walk(graphstore.KindIssue, "issues", "i", "key")
	issue := objectKind{kind: graphstore.KindIssue, read: `
		select i.key, i.created_at, i.created_by, i.project_key, null::text, null::jsonb, null::text, null::bigint, i.key
		` + issues + ` and ` + unmarked(graphstore.KindIssue, "i.key") + `
		order by ` + issueOrder + ` limit $2`,
		rows: `select key, key from issues where key = any($1::text[])`}
	documents, documentOrder := walk(graphstore.KindArtifact, "artifacts", "a", "ref_key")
	document := objectKind{kind: graphstore.KindArtifact, read: `
		select a.ref_key, a.created_at, a.created_by, a.project_key, a.session_id, null::jsonb, null::text, ` + ownCreateEvent("a") + `, a.id::text
		` + documents + ` and ` + documentOwed("a") + `
		order by ` + documentOrder + ` limit $2`,
		rows:   `select ref_key, id::text from artifacts where ref_key = any($1::text[])`,
		owners: `select coalesce(issue_key, ''), id::text from artifacts where ref_key = any($1::text[])`}
	if queued {
		issue = queuing(issue, "issues", "i", "key", unmarked(graphstore.KindIssue, "i.key"))
		document = queuing(document, "artifacts", "a", "ref_key", documentOwed("a"))
	}
	ask := objectKind{kind: graphstore.KindAsk, start: zeroUUID, read: `
		select k.id::text, k.created_at, k.author, coalesce(i.project_key, a.project_key),
		       case when coalesce(i.project_key, a.project_key) is null then a.session_id end, null::jsonb, null::text, null::bigint, k.id::text
		from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
		where k.id > $1::uuid and ` + unmarked(graphstore.KindAsk, "k.id::text") + `
		order by k.id limit $2`,
		rows: `select id::text, id::text from asks where id = any($1::text[]::uuid[])`}
	message := objectKind{kind: graphstore.KindMessage, start: zeroUUID, read: `
		with recursive batch as (
			select m.id, m.issue_key, m.in_reply_to, m.created_at, m.author
			from messages m
			where m.id > $1::uuid and ` + unmarked(graphstore.KindMessage, "m.id::text") + `
			order by m.id limit $2
		),
		walk (message, at, in_reply_to) as (
			select batch.id, batch.id, batch.in_reply_to from batch where batch.issue_key is null
			union all
			select walk.message, parent.id, parent.in_reply_to from walk join messages parent on parent.id = walk.in_reply_to
		)
		select batch.id::text, batch.created_at, batch.author, i.project_key, null::text, root.author, root.target, null::bigint, batch.id::text
		from batch
		left join issues i on i.key = batch.issue_key
		left join walk on walk.message = batch.id and walk.in_reply_to is null
		left join messages root on root.id = walk.at
		order by batch.id`,
		rows: `select id::text, id::text from messages where id = any($1::text[]::uuid[])`}
	return []objectKind{issue, document, ask, message}
}

// ObjectRowStands answers whether a row of kind stands at id, for a kind the backfill writes a
// node for from its rows (objectKinds), and false for any other kind. The sweep of an orphaned
// document's node reads it under the node's lock (StateOrphanedGone). An ask's and a message's row
// is keyed by a uuid, so an id that is no uuid names no row of them; it answers false for it rather
// than let the cast in objectKind.rows abort its caller's transaction.
func ObjectRowStands(ctx context.Context, q graphstore.Queryer, kind, id string) (bool, error) {
	for _, known := range objectKinds {
		if known.kind != kind {
			continue
		}
		if known.start == zeroUUID {
			if _, err := uuid.Parse(id); err != nil {
				return false, nil
			}
		}
		standing, err := readStanding(ctx, q, known, []string{id})
		if err != nil {
			return false, fmt.Errorf("read the %s row of %s: %w", kind, id, err)
		}
		return len(standing) > 0, nil
	}
	return false, nil
}

// readStanding reads each address of ids with the stable identity of its current row.
func readStanding(ctx context.Context, q graphstore.Queryer, kind objectKind, ids []string) (map[string]string, error) {
	rows, err := q.Query(ctx, kind.rows, ids)
	if err != nil {
		return nil, err
	}
	standing := make(map[string]string, len(ids))
	var id, identity string
	if _, err := pgx.ForEachRow(rows, []any{&id, &identity}, func() error {
		standing[id] = identity
		return nil
	}); err != nil {
		return nil, err
	}
	return standing, nil
}

// zeroUUID is where a walk over a uuid key starts: every id sorts after it.
const zeroUUID = "00000000-0000-0000-0000-000000000000"

// backfillObjectNodes writes a live node for every issue, document, ask and message written before
// its kind's writer wrote one, and for every one a build before this one created at an address
// whose node is gone or holds another row's live statement, under the backfill's contract: it
// walks only the rows its marker does not mark - the marker is a node not gone naming a project or
// parties (unmarked), and for a document a removal can take such a node whose live statement is
// the row's own (unmarkedDocument)
// - and writes the marker in the transaction that writes the node, so a second run reads no row the
// first one wrote. Its input is the row's own content: a node it makes is made by the row's author
// at the row's created_at, and a node the store holds keeps the made_at and made_by it has. The
// row's author states the node live, and the backfill itself states gone a document's node that
// stood live for an earlier row; each is dated at the row's created_at or one microsecond past the
// newest statement about the node where that is later, so a read as of a time reads the order the
// store appended in. A document's statements are caused by its own create event where the read
// finds one, which is what names the row (ownLiveStatement); an issue's, an ask's and a message's,
// and a document's with no such event, are at the sentinel. It appends no event.
//
// A row the store refuses because it holds the row's node in another project
// (graphstore.ErrProjectMoved) is left, and every other row is written: the batch that holds it is
// written again one row at a time. No writer makes such a node - a document's address holds its
// issue's key and an issue's project never changes - so it is a store a person has to read. The
// run answers every such row joined, after writing all the others.
//
// Of the issues and the documents it walks only the keys object_nodes_owed holds (queuing), and it
// deletes the queue row of each one it writes the node of, in the transaction that writes it
// (writeObjectBatch). After each kind's nodes it deletes, with no bound, every queue row of the kind
// that owes nothing (clearObjectKind).
func backfillObjectNodes(ctx context.Context, database *store.Store) ([]KindBackfill, error) {
	return backfillObjectKinds(ctx, database, objectKinds)
}

// backfillObjectKinds is backfillObjectNodes over kinds, objectKinds or objectKindsBeforeQueue
// (backfillBeforeAskNodesAt): over objectKindsBeforeQueue, whose kinds settle no queue row, it
// walks issues and artifacts whole and reads and writes no queue, as the releases before
// 20261208100000 did.
func backfillObjectKinds(ctx context.Context, database *store.Store, kinds []objectKind) ([]KindBackfill, error) {
	var done []KindBackfill
	var moved []error
	for _, kind := range kinds {
		report, _, refused, err := writeObjectKind(ctx, database, kind, nil)
		if err != nil {
			return done, err
		}
		moved = append(moved, refused...)
		if _, _, err := clearObjectKind(ctx, database, kind, nil); err != nil {
			return done, err
		}
		var remaining int64
		if err := database.Pool.QueryRow(ctx, `select count(*) from (`+kind.read+`) as remaining`, kind.start, nil).Scan(&remaining); err != nil {
			return done, fmt.Errorf("count the %s rows their marker does not mark: %w", kind.kind, err)
		}
		report.Remaining = remaining
		report.Complete = report.Remaining == 0
		done = append(done, report)
	}
	return done, errors.Join(moved...)
}

// ObjectPass is what one run of WriteOwedObjectNodes did: how many rows it wrote a node for, how
// many queue rows of issues and documents that owe nothing it deleted (Cleared), whether it stopped
// at its batch budget with rows of its kinds still to read or queue rows to clear (More), and every
// row it left because the store holds its node in another project (Moved, nil where there is none).
type ObjectPass struct {
	Rows    int64
	Cleared int64
	More    bool
	Moved   error
}

// WriteOwedObjectNodes is the backfill's object pass (backfillObjectNodes) without its count of
// the rows that remain, for docs' block-index tick, which runs it where a build before this one
// may have written rows with no node (docs' readEventsAfterCursor): on every tick while a process
// of another build serves and the first tick after one did, on a tick whose events leave the store
// a row with no node or a node with no row (EventsOweObjectPass), on each process's first tick,
// and once a process has finished no pass for docs' objectPassInterval. That build
// creates an issue, a document, an ask and a message with no node, and a conversation's file with
// no event either, so the pass reads rows, not events: it writes, through writeObjectBatch alone,
// the node of every row its marker does not mark, as the backfill does. Of the issues and the
// documents it reads the queue alone (queuing): each key object_nodes_owed holds, joined to its row
// and tested whole, which is the row an insert queued with no node of its own. It deletes the queue
// row of each node it writes in the transaction that writes it, and after each kind's nodes the
// queue rows that owe nothing (clearObjectKind), so with nothing owed it reads one empty table and
// no issue or document.
//
// It writes at most batches batches across the four kinds, zero being no bound, so one tick never
// holds the block-index lease for the whole backlog a first deploy leaves: it answers More where it
// stopped with rows left, and the next run reads on, from the start of each kind's key, past the
// rows the last one wrote. It clears at most batches batches more across the two kinds the queue
// holds, a bound of their own, so the rows 20261208100001 queues at a first deploy, nearly all of
// which hold their nodes, take no batch of the nodes owed, and it answers More where it stopped
// with queue rows left to clear too. A kind that fails holds back none of the others: the run goes
// on to them and answers every failure joined, and the next run reads the failed kind's rows again.
// A row the store refuses because it holds the row's node in another project is left, before any
// transaction opens, and answered in Moved, and every other row of its batch is written
// (writeObjectKind): no second run cures it, so it holds back no run, and the census names that row
// until a person reads it. Such a row keeps its queue row.
func WriteOwedObjectNodes(ctx context.Context, database *store.Store, batches int) (ObjectPass, error) {
	var pass ObjectPass
	var failed, moved []error
	clears := batches
	budget, clearBudget := &batches, &clears
	if batches <= 0 {
		budget, clearBudget = nil, nil
	}
	for _, kind := range objectKinds {
		report, more, refused, err := writeObjectKind(ctx, database, kind, budget)
		pass.Rows += report.Rows
		pass.More = pass.More || more
		moved = append(moved, refused...)
		if err != nil {
			failed = append(failed, err)
		}
		cleared, clearLeft, err := clearObjectKind(ctx, database, kind, clearBudget)
		pass.Cleared += cleared
		pass.More = pass.More || clearLeft
		if err != nil {
			failed = append(failed, err)
		}
	}
	pass.Moved = errors.Join(moved...)
	return pass, errors.Join(failed...)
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

// writeObjectKind walks kind's rows its marker does not mark, one batch at a time from the
// start of its key, and writes each batch's nodes (writeObjectBatch), answering what it wrote.
// Each batch that writes a node spends one of budget's batches, nil being no bound; once budget is
// spent the walk reads whether a row a pass can write is left for the next run (more) and writes
// nothing more.
//
// A row no pass can write - between a party the store refuses, or whose node the store holds in
// another project, live or gone - stays unmarked, so every run reads it again from the start of
// the key. So the walk writes only the rows of each batch a pass can write (writableRows), and
// leaves the rest before any transaction opens: a refused party counted in Skipped, a node in
// another project answered in moved. A batch that writes nothing spends no budget, and the read
// past the budget skips such rows (writableRowLeft). Otherwise those rows would take the budget
// every run, hold back the rows after them, keep more, and with it the tick's debt, for ever, and
// each would cost a transaction, its owner's lock and a transaction id on every run. What such
// rows still cost each run is the read of their batches and of the projects the store holds their
// nodes in: two index reads, with no lock and no transaction, for each backfillBatch of them. A
// batch the store still refuses because a node of it was made in another project after that read
// (graphstore.ErrProjectMoved) is written again one row at a time, so that row alone is left,
// answered in moved, and every other row of the batch is written.
func writeObjectKind(ctx context.Context, database *store.Store, kind objectKind, budget *int) (report KindBackfill, more bool, moved []error, err error) {
	report = KindBackfill{Kind: kind.kind}
	after := kind.start
	add := func(written KindBackfill) {
		report.Rows += written.Rows
		report.Nodes += written.Nodes
		report.Tuples += written.Tuples
		report.Skipped += written.Skipped
	}
	for {
		if budget != nil && *budget == 0 {
			left, err := writableRowLeft(ctx, database, kind, after)
			return report, left, moved, err
		}
		nodes, err := readObjectNodes(ctx, database, kind.kind, kind.read, after, backfillBatch)
		if err != nil {
			return report, false, moved, err
		}
		if len(nodes) == 0 {
			return report, false, moved, nil
		}
		after = nodes[len(nodes)-1].ID
		before := report.Rows
		writable, skipped, unmoved, err := writableRows(ctx, database, kind, nodes)
		if err != nil {
			return report, false, moved, err
		}
		report.Skipped += skipped
		moved = append(moved, unmoved...)
		if len(writable) > 0 {
			written, err := writeObjectBatch(ctx, database, kind, writable)
			switch {
			case errors.Is(err, graphstore.ErrProjectMoved):
				for _, node := range writable {
					one, err := writeObjectBatch(ctx, database, kind, []objectRow{node})
					switch {
					case errors.Is(err, graphstore.ErrProjectMoved):
						moved = append(moved, err)
					case err != nil:
						return report, false, moved, err
					default:
						add(one)
					}
				}
			case err != nil:
				return report, false, moved, err
			default:
				add(written)
			}
		}
		if budget != nil && report.Rows > before {
			*budget--
		}
		if len(nodes) < backfillBatch {
			return report, false, moved, nil
		}
	}
}

// writableRowLeft answers whether a row of kind after the id after is one a pass can write: a row
// its marker does not mark whose parties the store takes and whose node, if the store holds one,
// names no other project (writableRows). It reads the kind's rows one batch at a time until it
// finds one or none is left.
func writableRowLeft(ctx context.Context, database *store.Store, kind objectKind, after string) (bool, error) {
	for {
		nodes, err := readObjectNodes(ctx, database, kind.kind, kind.read, after, backfillBatch)
		if err != nil || len(nodes) == 0 {
			return false, err
		}
		writable, _, _, err := writableRows(ctx, database, kind, nodes)
		if err != nil {
			return false, err
		}
		if len(writable) > 0 {
			return true, nil
		}
		if len(nodes) < backfillBatch {
			return false, nil
		}
		after = nodes[len(nodes)-1].ID
	}
}

// writableRows answers, of a batch of kind's rows, the ones a pass can write (writable), and
// leaves the others: each that names a party the store refuses (partiesRefused), counted in
// skipped, since one such row of an earlier build would otherwise fail every batch it falls in
// and every run of the backfill with it, and the census names it; and each that names a project
// other than the one the store holds its node in, live or gone, answered in moved as the store's
// refusal of that write (graphstore.ErrProjectMoved). It reads the projects the store holds the
// batch's nodes in, with no lock and outside any transaction, so a row it leaves costs that read
// alone; the rows it answers are written and read again under their locks (writeObjectBatch).
func writableRows(ctx context.Context, database *store.Store, kind objectKind, nodes []objectRow) (writable []objectRow, skipped int64, moved []error, err error) {
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = node.ID
	}
	held, err := heldProjects(ctx, database.Pool, kind.kind, ids)
	if err != nil {
		return nil, 0, nil, err
	}
	for _, node := range nodes {
		switch project, found := held[node.ID]; {
		case partiesRefused(node.Parties):
			skipped++
		case found && node.Project != "" && project != node.Project:
			moved = append(moved, fmt.Errorf("write graph node %s/%s in project %s, which the store holds in %s: %w",
				kind.kind, node.ID, node.Project, project, graphstore.ErrProjectMoved))
		default:
			writable = append(writable, node)
		}
	}
	return writable, skipped, moved, nil
}

// heldProjects answers, by id, the project the store holds each node of kind at ids in, for the
// nodes that hold one.
func heldProjects(ctx context.Context, q graphstore.Queryer, kind string, ids []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select id, project_key from graph_nodes where kind = $1 and id = any($2) and project_key is not null
	`, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the %s nodes the store holds: %w", kind, err)
	}
	held := map[string]string{}
	var id, project string
	if _, err := pgx.ForEachRow(rows, []any{&id, &project}, func() error {
		held[id] = project
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the projects of the %s nodes the store holds: %w", kind, err)
	}
	return held, nil
}

// statedOf is how many base attributes the node write states for nodes it makes: visibility and
// state for each, and its project or its parties.
func statedOf(nodes []graphstore.Node) int64 {
	var stated int64
	for _, node := range nodes {
		stated += 2
		if node.Project != "" || len(node.Parties) > 0 {
			stated++
		}
	}
	return stated
}

// objectRow keeps the row's identity separate from its reusable graph address.
type objectRow struct {
	graphstore.Node
	identity string
}

// readObjectNodes reads one batch of a kind's rows their marker does not mark, and answers the node its
// kind's writer writes for each (graphstore.IssueNode and its siblings), caused by the row's own
// create event where the read found one, and at the sentinel otherwise.
func readObjectNodes(ctx context.Context, database *store.Store, kind, read, after string, limit int) ([]objectRow, error) {
	rows, err := database.Pool.Query(ctx, read, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read the %s rows their marker does not mark: %w", kind, err)
	}
	defer rows.Close()
	var nodes []objectRow
	for rows.Next() {
		var id, identity string
		var createdAt time.Time
		var authorJSON, rootAuthorJSON []byte
		var project, session, rootTarget *string
		var ownEvent *int64
		if err := rows.Scan(&id, &createdAt, &authorJSON, &project, &session, &rootAuthorJSON, &rootTarget, &ownEvent, &identity); err != nil {
			return nil, fmt.Errorf("read a %s row its marker does not mark: %w", kind, err)
		}
		var author model.Actor
		if err := json.Unmarshal(authorJSON, &author); err != nil {
			return nil, fmt.Errorf("read the author of %s %s: %w", kind, id, err)
		}
		_, parties := graphstore.SessionScope(derefText(project), derefText(session))
		var node graphstore.Node
		switch kind {
		case graphstore.KindIssue:
			node = graphstore.IssueNode(id, derefText(project), author, createdAt)
		case graphstore.KindArtifact:
			node = graphstore.ArtifactNode(id, derefText(project), derefText(session), author, createdAt)
		case graphstore.KindAsk:
			node = graphstore.AskNode(id, derefText(project), parties, author, createdAt)
		case graphstore.KindMessage:
			if project == nil {
				if parties, err = threadParties(id, rootAuthorJSON, rootTarget); err != nil {
					return nil, err
				}
			}
			node = graphstore.MessageNode(id, derefText(project), parties, author, createdAt)
		default:
			return nil, fmt.Errorf("the backfill writes no node of kind %q", kind)
		}
		if ownEvent != nil {
			node.SourceEvent = *ownEvent
		}
		nodes = append(nodes, objectRow{Node: node, identity: identity})
	}
	return nodes, rows.Err()
}

// threadParties is the parties of message id on no issue: those of its thread's root, whose author
// and target the read answers (graphstore.ThreadParties). A root author the read did not find is
// the zero actor.
func threadParties(id string, rootAuthorJSON []byte, rootTarget *string) ([]string, error) {
	var root model.Actor
	if len(rootAuthorJSON) > 0 {
		if err := json.Unmarshal(rootAuthorJSON, &root); err != nil {
			return nil, fmt.Errorf("read the thread root's author of message %s: %w", id, err)
		}
	}
	return graphstore.ThreadParties(root, rootTarget), nil
}

func derefText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// writeObjectBatch writes one batch's nodes in one transaction, which takes their rows in ascending
// (kind, id) and states each one's base attributes, and answers what it wrote. A node that is its
// row's own and not gone is written restating it (graphstore.Node's Restates), as the backfill's
// other passes write theirs: the run owns the row's project or parties, not the state or the
// visibility another write gave the node, so a node at a state a later release adds keeps it. Any
// other node is written as the row makes it: one the store does not hold, one held gone, and one
// another row left standing are a node for a row that is new to it, which owes nothing to the row
// before but the address, as this build's create writes it (api's storeArtifact). A node a live
// writer wrote meanwhile is written again with nothing moved, and states nothing; a gone node is
// moved live, which states its state alone; one in another project fails the batch
// (graphstore.ErrProjectMoved), which is a difference for the census to report rather than for
// this run to paper over. Each node and what it states carry its row's own create event where the
// read found one (readObjectNodes), and the sentinel otherwise: the batch writes its nodes in
// ascending id, in runs of consecutive nodes of one cause, each run's nodes queued as one write
// (graphstore.PlanUncaused and graphstore.QueueNodes) and then stated through graphstore.Caused
// under that cause, and the report counts the tuples the store appended for those runs
// (graphstore.Counting).
//
// The batch was read before this transaction opened, and a removal may commit in between: a node
// written live then would stand behind no row. So for a kind a writer deletes rows of
// (objectKind.owners) the transaction first takes the owner lock each of its rows stands under
// (lockObjectOwners): api's removeArtifact takes the document's issue owner lock before it states
// the node gone and deletes the row, and a removal of a build before this one takes it too and
// states nothing. Under those locks it reads the stable identity of each row that still stands
// (objectKind.rows), and writes only the node of the same row the batch read. A replacement
// document has another UUID even when its created_at is identical; it is left for the next run,
// which the report's remaining count names. A removal waiting for this batch removes a row whose
// node is live, and this build's removal then states that node gone. The owner locks come first
// and the nodes after them, the order every writer of these nodes takes (a document's create and
// its removal). A kind no writer deletes a row of takes no lock and is read again the same way.
//
// Under those locks it reads the nodes the store holds of the batch (heldNodes). One that is not
// gone, its row's own (ownLiveStatement, for a document a removal can take; any such one for the
// rest, whose address no later row takes) and naming a project or parties was written meanwhile, by
// another run of the backfill that took the owner locks first, and is left as it is; one that is
// not gone and its row's own but names neither is written again, which states its project or
// parties alone. A document whose node is not gone but not its row's own is one a build before
// this one removed and made again at the address: its node is stated gone, by the backfill, and
// then live, under the row's own event, as this build's create states it (docs' QueueNewArtifact),
// both as the run's own state tuples (stateTuple). A node the store holds is dated one microsecond past
// the newest statement it holds about it where the row's created_at is no later - a row a build
// before this one dated at its transaction's start can predate a removal it waited behind - so a
// read of the node as of a time reads the statements in the order the store appended them.
//
// It is handed only the rows writableRows answers, so no row between a party
// graphstore.PartiesValue refuses reaches it: a row's parties are its own content, which the
// read under the locks does not change. For a kind object_nodes_owed holds (objectKind.dequeue) it
// deletes the queue row of each node it writes, last, in the same transaction; each row it leaves
// keeps its queue row, which a later run reads again or clears (clearObjectKind).
func writeObjectBatch(ctx context.Context, database *store.Store, kind objectKind, nodes []objectRow) (KindBackfill, error) {
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = node.ID
	}
	var written KindBackfill
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if kind.owners != "" {
			if err := lockObjectOwners(ctx, tx, kind, ids); err != nil {
				return err
			}
		}
		standing, err := readStanding(ctx, tx, kind, ids)
		if err != nil {
			return fmt.Errorf("read which rows of the batch stand: %w", err)
		}
		held, err := heldNodes(ctx, tx, kind.kind, ids)
		if err != nil {
			return err
		}
		var write []graphstore.Node
		// taken holds, by id, the gone statement of each node a writer left standing for an
		// earlier row, which goes in before that node's live one, under the same cause.
		taken := map[string]graphstore.Node{}
		for _, row := range nodes {
			node := row.Node
			if identity, stands := standing[node.ID]; !stands || identity != row.identity {
				continue
			}
			stored, found := held[node.ID]
			// A document retired since the batch was read is owed no live node: its retirement
			// stated it gone, in the transaction that retired it (retiredDocument).
			if found && (stored.retired || stored.present && stored.own && stored.scoped) {
				continue
			}
			node.Restates = found && stored.present && stored.own
			if found && !stored.newest.Before(node.MadeAt) {
				node.MadeAt = stored.newest.Add(time.Microsecond)
			}
			if found && stored.present && !stored.own {
				gone := node
				gone.State, gone.MadeBy = graphstore.StateGone, backfillActor
				taken[node.ID] = gone
			}
			write = append(write, node)
		}
		written.Rows, written.Nodes = int64(len(write)), int64(len(write))
		for start := 0; start < len(write); {
			end := start + 1
			for end < len(write) && write[end].SourceEvent == write[start].SourceEvent {
				end++
			}
			run := write[start:end]
			// A node a writer left standing for an earlier row is stated gone and then live by
			// the run's own tuples, both under its cause: one node write of the node in this
			// transaction leaves one mark on its row (graphstore's nodeMarks), so a second write of
			// it would lose the first's statement, and the node write then states no state of its
			// own beside them.
			var stated []graphstore.Tuple
			for _, node := range run {
				if statement, ok := taken[node.ID]; ok {
					stated = append(stated, stateTuple(statement), stateTuple(node))
				}
			}
			// PlanUncaused sets each node's SourceEvent to the sentinel where it stands, so the
			// run's one cause (the loop above grouped the nodes by it) is read before it.
			cause := run[0].SourceEvent
			made := graphstore.PlanUncaused(run, stated)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				graphstore.QueueNodes(b, made)
				return nil
			}); err != nil {
				return err
			}
			var appended int64
			if err := graphstore.Caused(ctx, tx, graphstore.Counting(made, &appended), cause); err != nil {
				return err
			}
			written.Tuples += appended
			start = end
		}
		// The queue rows of the nodes it wrote go with them, in this transaction, so a key the
		// pass settles is never read again; a row it left keeps its queue row for the next run.
		if kind.dequeue != "" && len(write) > 0 {
			settled := ids[:len(write)]
			for index, node := range write {
				settled[index] = node.ID
			}
			if _, err := tx.Exec(ctx, kind.dequeue, settled); err != nil {
				return fmt.Errorf("delete the queue rows of the batch's %s nodes: %w", kind.kind, err)
			}
		}
		return nil
	}); err != nil {
		return KindBackfill{}, fmt.Errorf("write a batch of %s nodes: %w", kind.kind, err)
	}
	return written, nil
}

// stateTuple is node's state as a tuple of its own, dated and written as the node is, for a write
// that states a node's state itself rather than through its node write (graphstore.PlanUncaused's
// stated tuples), which then states no state of that node beside it.
func stateTuple(node graphstore.Node) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: node.Kind, FromID: node.ID, Kind: graphstore.AttributeState,
		ToKind: graphstore.KindValue, ToID: node.State, At: node.MadeAt, Who: node.MadeBy, Asserted: true,
	}
}

// storedNode is what the store holds of one node of a batch: whether it is present, at any state
// but gone, whether its live statement is its row's own, whether it names a project or parties,
// whether it is the node of a retired document, and when its newest statement is dated.
type storedNode struct {
	present, own, scoped, retired bool
	newest                        time.Time
}

// heldNodes answers, of the batch's ids, each node the store holds (storedNode). A node is its
// row's own when, for a document a removal can take, its live statement was made for that row
// (ownLiveStatement); any node of the other kinds, and of a document no removal takes, is its
// row's own, since no later row takes its address. A document's node is a retired document's
// where the row at its address is retired (retiredDocument): the retirement writes that node, gone,
// in the transaction that retires the row, under the owner lock the batch holds by now, so a
// retired row always has one here.
func heldNodes(ctx context.Context, tx pgx.Tx, kind string, ids []string) (map[string]storedNode, error) {
	rows, err := tx.Query(ctx, `
		select n.id, n.state <> '`+graphstore.StateGone+`',
		       coalesce((select not `+removableDocument("a")+` or `+ownLiveStatement("n", "a.id::text", "a.issue_key")+`
		                 from artifacts a where n.kind = '`+graphstore.KindArtifact+`' and a.ref_key = n.id), true),
		       `+scopedNode+`,
		       coalesce((select `+retiredDocument("a")+`
		                 from artifacts a where n.kind = '`+graphstore.KindArtifact+`' and a.ref_key = n.id), false),
		       (select max(t.at) from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id)
		from graph_nodes n where n.kind = $1 and n.id = any($2::text[])
	`, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("read the nodes the store holds of the batch's %s rows: %w", kind, err)
	}
	held := make(map[string]storedNode, len(ids))
	var id string
	var stored storedNode
	var newest *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &stored.present, &stored.own, &stored.scoped, &stored.retired, &newest}, func() error {
		stored.newest = time.Time{}
		if newest != nil {
			stored.newest = *newest
		}
		held[id] = stored
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the nodes the store holds of the batch's %s rows: %w", kind, err)
	}
	return held, nil
}

// partiesRefused reports whether graphstore.PartiesValue refuses parties, a party that is empty
// or holds white space: a node between them cannot be written, so every pass of the backfill
// skips its row, counted in Skipped, rather than fail the batch it falls in and every run after it.
func partiesRefused(parties []string) bool {
	_, err := graphstore.PartiesValue(parties)
	return err != nil
}

// lockObjectOwners takes the owner lock each row of ids stands under (objectKind.owners), each
// once and in owner key order (events.LockOwnerRows, store.LockOwners).
func lockObjectOwners(ctx context.Context, tx pgx.Tx, kind objectKind, ids []string) error {
	rows, err := tx.Query(ctx, kind.owners, ids)
	if err != nil {
		return fmt.Errorf("read the owners of the batch's %s rows: %w", kind.kind, err)
	}
	owners := events.OwnerRows{}
	var issue, document string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &document}, func() error {
		owners.Add(issue, document)
		return nil
	}); err != nil {
		return fmt.Errorf("read the owners of the batch's %s rows: %w", kind.kind, err)
	}
	return events.LockOwnerRows(ctx, tx, owners)
}

// scopeKinds are the kinds whose writers stored nodes before a node named its project, each with
// the read of one batch of those nodes, after the id $1 and at most $2 of them, as (id, project,
// session): the comment nodes and the block nodes, whose project is their row's
// (scopedRows' rule).
var scopeKinds = []struct{ kind, read string }{
	{graphstore.KindComment, `
		select n.id, coalesce(i.project_key, owner.project_key),
		       case when coalesce(i.project_key, owner.project_key) is null then owner.session_id end
		from graph_nodes n
		join comments c on c.id = n.id::uuid
		left join issues i on i.key = c.issue_key
		left join artifacts owner on owner.id = c.artifact_id
		where n.kind = '` + graphstore.KindComment + `' and n.id > $1 and n.project_key is null and n.parties is null
		order by n.id limit $2`},
	{refs.BlockNodeKind, `
		select n.id, a.project_key, case when a.project_key is null then a.session_id end
		from graph_nodes n
		join artifacts a on a.ref_key = split_part(n.id, '#', 1)
		where n.kind = '` + refs.BlockNodeKind + `' and n.id > $1 and n.project_key is null and n.parties is null
		order by n.id limit $2`},
}

// backfillScopes gives every comment and block node the comment and block writers stored before a
// node named its project its project, or its conversation's party (graphstore.FillScopes), under
// the same contract: its marker is the node's own project_key and parties, null on exactly the
// nodes it has to fill, and the fill writes them in the transaction that states the fact. A block
// node whose document is gone has no row to read a project from, and is left as it is: no row of
// the census holds it, and no read answers it. A scope between a party graphstore.PartiesValue
// refuses is skipped and counted in Skipped, as the object pass skips one (writableRows).
func backfillScopes(ctx context.Context, database *store.Store) ([]KindBackfill, error) {
	var done []KindBackfill
	for _, kind := range scopeKinds {
		report := KindBackfill{Kind: kind.kind + "_project"}
		after := ""
		for {
			scopes, err := readScopes(ctx, database, kind.kind, kind.read, after, backfillBatch)
			if err != nil {
				return done, err
			}
			if len(scopes) == 0 {
				break
			}
			after = scopes[len(scopes)-1].ID
			fillable := make([]graphstore.Scope, 0, len(scopes))
			for _, scope := range scopes {
				if partiesRefused(scope.Parties) {
					report.Skipped++
					continue
				}
				fillable = append(fillable, scope)
			}
			if len(fillable) > 0 {
				filled, err := writeScopeBatch(ctx, database, kind.kind, fillable)
				if err != nil {
					return done, err
				}
				report.Rows += int64(len(fillable))
				report.Nodes += filled
				report.Tuples += filled
			}
			if len(scopes) < backfillBatch {
				break
			}
		}
		var remaining int64
		if err := database.Pool.QueryRow(ctx, `select count(*) from (`+kind.read+`) as remaining`, "", nil).Scan(&remaining); err != nil {
			return done, fmt.Errorf("count the %s nodes naming no project: %w", kind.kind, err)
		}
		report.Remaining = remaining
		report.Complete = report.Remaining == 0
		done = append(done, report)
	}
	return done, nil
}

// writeScopeBatch fills one batch's scopes in one transaction. A block node is written under the
// revision fence (refs.IndexBlocks), so the fill of a block's node takes the fence of each
// document it fills first, as every other writer of a block's node does (lockBlockDocuments); a
// comment's node is written under no fence, and its fill takes the node rows alone.
func writeScopeBatch(ctx context.Context, database *store.Store, kind string, scopes []graphstore.Scope) (int64, error) {
	var filled int64
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if kind == refs.BlockNodeKind {
			documents, err := blockDocuments(ctx, tx, scopes)
			if err != nil {
				return err
			}
			if err := lockBlockDocuments(ctx, tx, documents); err != nil {
				return err
			}
		}
		var err error
		filled, err = graphstore.FillScopes(ctx, tx, scopes)
		return err
	}); err != nil {
		return 0, fmt.Errorf("fill the project of a batch of %s nodes: %w", kind, err)
	}
	return filled, nil
}

func readScopes(ctx context.Context, database *store.Store, kind, read, after string, limit int) ([]graphstore.Scope, error) {
	rows, err := database.Pool.Query(ctx, read, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read the %s nodes naming no project: %w", kind, err)
	}
	defer rows.Close()
	var scopes []graphstore.Scope
	for rows.Next() {
		var scope graphstore.Scope
		var project, session *string
		if err := rows.Scan(&scope.ID, &project, &session); err != nil {
			return nil, fmt.Errorf("read a %s node naming no project: %w", kind, err)
		}
		scope.Kind = kind
		scope.Project, scope.Parties = graphstore.SessionScope(derefText(project), derefText(session))
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

// blockDocuments is the ids of the documents the block scopes belong to, read in tx off each
// block's address, which is its document's ref_key, '#' and its own id.
func blockDocuments(ctx context.Context, tx pgx.Tx, scopes []graphstore.Scope) ([]string, error) {
	refKeys := make([]string, len(scopes))
	for index, scope := range scopes {
		refKeys[index], _, _ = strings.Cut(scope.ID, "#")
	}
	rows, err := tx.Query(ctx, `select id::text from artifacts where ref_key = any($1)`, refKeys)
	if err != nil {
		return nil, fmt.Errorf("read the documents of a batch of block nodes: %w", err)
	}
	defer rows.Close()
	var documents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the documents of a batch of block nodes: %w", err)
		}
		documents = append(documents, id)
	}
	return documents, rows.Err()
}
