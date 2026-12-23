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
	// read is one window of its rows (windowRead): the rows after the key $1, at most $2 of them,
	// in the order of the index that keys them, of which it answers those its marker does not mark
	// (unmarked), in that order, as (id, created_at, author, project, session, root author, root
	// target, own event, row identity, reached, examined), and one row whose first nine columns are
	// null where it answers none. session is a conversation's, for a document or an ask on one; the
	// root columns are a message's on no issue alone: the author and the target of its thread's
	// root, its parties (graphstore.ThreadParties). own event is a document's own create event
	// (ownCreateEvent), null for the other kinds and for a row that has none; the row's node is
	// stated under it. reached is the last key of the window, as text, where the next window
	// starts, null for an empty one, and examined is how many rows the window holds, each on every
	// row the read answers.
	read string
	// rows answers each address of ids $1 with its stable row identity. A document's UUID
	// distinguishes replacements even when their created_at values are equal.
	rows string
	// owners answers, for a kind some writer deletes rows of, the owner each row of the ids $1
	// stands under, as (issue, document id): the owner whose lock that writer takes before anything
	// else (the removal of an untouched document, which the releases before this one serve, takes
	// its document's issue's). It is empty for a kind no writer deletes a row of.
	owners string
}

// unmarked is the backfill's marker for these kinds, unset: the store holds no node of kind at the
// address id, at a state but gone, that names a project or parties. The node is the marker, since
// no row of these kinds names its node in a column of its own; one not gone, since a row whose node
// is gone is one a build before this one created at an address a release's removal stated gone,
// and is owed a live node as much as a row with none (classGone), while a state a later release
// adds, such as a requirement's proposed, is a node there as live is; and one naming a project or
// parties, since a node naming neither is the census's unscoped class, which this pass cures by
// stating them.
func unmarked(kind, id string) string {
	return `not exists (select 1 from graph_nodes n where n.kind = '` + kind + `' and n.id = ` + id +
		` and n.state <> '` + graphstore.StateGone + `' and ` + scopedNode + `)`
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
// issue's, read by one probe of events_artifact_created (migration 20261209040244), whose predicate
// and key the read writes word for word, and a project's document's is its own
// (events.artifact_id), read by the index that keys that owner's events (the events table's unique
// (artifact_id, seq)); the rows of both hold every event, published or not.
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

// windowRead is an objectKind's read from its parts. with is the statement's WITH list, whose first
// member, win, is the window: the rows of the kind's table after the key $1, at most $2 of them, in
// the order of the index that keys them, materialized, so the statement reads them once, and no
// more of them than that, whatever the marker marks. key is win's key column. owed is the select
// over the window of the rows its marker does not mark, naming its columns key (the key in its own
// type, which the rows are answered in the order of), id, created_at, author, project, session,
// root_author, root_target, own_event and identity. A walk over rows its marker marks reads them
// one window a statement, where a read limited to the rows it answers would read on to the end of
// the table in one statement when it found none.
func windowRead(with, key, owed string) string {
	return with + `,
		reach (reached, examined) as (
			select (select w.` + key + `::text from win w order by w.` + key + ` desc limit 1), (select count(*) from win)
		)
		select owed.id, owed.created_at, owed.author, owed.project, owed.session, owed.root_author, owed.root_target,
		       owed.own_event, owed.identity, reach.reached, reach.examined
		from reach left join (` + owed + `) owed on true
		order by owed.key`
}

// objectKinds are the kinds the backfill writes a node for from their rows.
var objectKinds = []objectKind{
	{kind: graphstore.KindIssue, read: windowRead(`
		with win as materialized (
			select i.key, i.created_at, i.created_by, i.project_key
			from issues i
			where i.key > $1
			order by i.key limit $2
		)`, "key", `
		select i.key as key, i.key as id, i.created_at, i.created_by as author, i.project_key as project, null::text as session,
		       null::jsonb as root_author, null::text as root_target, null::bigint as own_event, i.key as identity
		from win i
		where `+unmarked(graphstore.KindIssue, "i.key")),
		rows: `select key, key from issues where key = any($1::text[])`},
	{kind: graphstore.KindArtifact, read: windowRead(`
		with win as materialized (
			select a.ref_key, a.id, a.issue_key, a.is_primary, a.role, a.kind, a.created_at, a.created_by, a.project_key, a.session_id
			from artifacts a
			where a.ref_key > $1
			order by a.ref_key limit $2
		)`, "ref_key", `
		select a.ref_key as key, a.ref_key as id, a.created_at, a.created_by as author, a.project_key as project,
		       a.session_id as session, null::jsonb as root_author, null::text as root_target,
		       `+ownCreateEvent("a")+` as own_event, a.id::text as identity
		from win a
		where octet_length(a.ref_key) <= `+strconv.Itoa(graphstore.MaxAddressBytes)+`
		  and `+unmarkedDocument("a")),
		rows:   `select ref_key, id::text from artifacts where ref_key = any($1::text[])`,
		owners: `select coalesce(issue_key, ''), id::text from artifacts where ref_key = any($1::text[])`},
	{kind: graphstore.KindAsk, start: zeroUUID, read: windowRead(`
		with win as materialized (
			select k.id, k.created_at, k.author, k.issue_key, k.artifact_id
			from asks k
			where k.id > $1::uuid
			order by k.id limit $2
		)`, "id", `
		select k.id as key, k.id::text as id, k.created_at, k.author, coalesce(i.project_key, a.project_key) as project,
		       case when coalesce(i.project_key, a.project_key) is null then a.session_id end as session,
		       null::jsonb as root_author, null::text as root_target, null::bigint as own_event, k.id::text as identity
		from win k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
		where `+unmarked(graphstore.KindAsk, "k.id::text")),
		rows: `select id::text, id::text from asks where id = any($1::text[]::uuid[])`},
	{kind: graphstore.KindMessage, start: zeroUUID, read: windowRead(`
		with recursive win as materialized (
			select m.id, m.issue_key, m.in_reply_to, m.created_at, m.author
			from messages m
			where m.id > $1::uuid
			order by m.id limit $2
		),
		batch as (
			select m.id, m.issue_key, m.in_reply_to, m.created_at, m.author
			from win m
			where `+unmarked(graphstore.KindMessage, "m.id::text")+`
		),
		walk (message, at, in_reply_to) as (
			select batch.id, batch.id, batch.in_reply_to from batch where batch.issue_key is null
			union all
			select walk.message, parent.id, parent.in_reply_to from walk join messages parent on parent.id = walk.in_reply_to
		)`, "id", `
		select batch.id as key, batch.id::text as id, batch.created_at, batch.author, i.project_key as project, null::text as session,
		       root.author as root_author, root.target as root_target, null::bigint as own_event, batch.id::text as identity
		from batch
		left join issues i on i.key = batch.issue_key
		left join walk on walk.message = batch.id and walk.in_reply_to is null
		left join messages root on root.id = walk.at`),
		rows: `select id::text, id::text from messages where id = any($1::text[]::uuid[])`},
}

// ObjectRowStands answers whether a row of kind stands at id, for a kind the backfill writes a
// node for from its rows (objectKinds), and false for any other kind. The sweep of an orphaned
// document's node reads it under the node's lock (StateOrphanedGone). An ask's and a message's row
// is keyed by a uuid, so an id that is no uuid names no row of them; it answers false for it rather
// than let the cast in objectKind.rows abort its caller's transaction.
func ObjectRowStands(ctx context.Context, q store.Queryer, kind, id string) (bool, error) {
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
func readStanding(ctx context.Context, q store.Queryer, kind objectKind, ids []string) (map[string]string, error) {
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
func backfillObjectNodes(ctx context.Context, database *store.Store) ([]KindBackfill, error) {
	// kept for one release: decisions-step
	ctx = context.WithValue(ctx, askObjectPassKey{}, "backfillObjectNodes")
	var done []KindBackfill
	var moved []error
	for _, kind := range objectKinds {
		report, _, refused, err := writeObjectKind(ctx, database, kind, nil)
		if err != nil {
			return done, err
		}
		moved = append(moved, refused...)
		remaining, err := countUnmarkedRows(ctx, database, kind)
		if err != nil {
			return done, fmt.Errorf("count the %s rows their marker does not mark: %w", kind.kind, err)
		}
		report.Remaining = remaining
		report.Complete = report.Remaining == 0
		done = append(done, report)
	}
	return done, errors.Join(moved...)
}

// ObjectPass is what one run of WriteOwedObjectNodes did: how many rows it wrote a node for,
// whether it stopped at its batch budget with rows of its kinds still to read (More), and every
// row it left because the store holds its node in another project (Moved, nil where there is
// none).
type ObjectPass struct {
	Rows  int64
	More  bool
	Moved error
}

// WriteOwedObjectNodes is the backfill's object pass (backfillObjectNodes) without its count of
// the rows that remain, for docs' block-index tick, which runs it where a build before this one
// may have written rows with no node (docs' readEventsAfterCursor): on every tick while a process
// of another build serves and the first tick after one did, on a tick whose events leave the store
// a row with no node or a node with no row (EventsOweObjectPass), on each process's first tick,
// and once a process has finished no pass for docs' objectPassInterval. That build
// creates an issue, a document, an ask and a message with no node, and a conversation's file with
// no event either, so the pass reads rows, not events: it writes, through writeObjectBatch alone,
// the node of every row its marker does not mark, as the backfill does.
//
// It writes at most batches batches across the four kinds, zero being no bound, so one tick never
// holds the block-index lease for the whole backlog a first deploy leaves: it answers More where it
// stopped with rows left, and the next run reads on, from the start of each kind's key, past the
// rows the last one marked. A kind that fails holds back none of the others: the run goes on to
// them and answers every failure joined, and the next run reads the failed kind's rows again. A
// row the store refuses because it holds the row's node in another project is left, before any
// transaction opens, and answered in Moved, and every other row of its batch is written
// (writeObjectKind): no second run cures it, so it holds back no run, and the census names that
// row until a person reads it.
func WriteOwedObjectNodes(ctx context.Context, database *store.Store, batches int) (ObjectPass, error) {
	// kept for one release: decisions-step
	ctx = context.WithValue(ctx, askObjectPassKey{}, "WriteOwedObjectNodes")
	var pass ObjectPass
	var failed, moved []error
	budget := &batches
	if batches <= 0 {
		budget = nil
	}
	for _, kind := range objectKinds {
		report, more, refused, err := writeObjectKind(ctx, database, kind, budget)
		pass.Rows += report.Rows
		pass.More = pass.More || more
		moved = append(moved, refused...)
		if err != nil {
			failed = append(failed, err)
		}
	}
	pass.Moved = errors.Join(moved...)
	return pass, errors.Join(failed...)
}

// writeObjectKind walks kind's rows its marker does not mark, one batch at a time from the
// start of its key (readObjectNodes, which reads them a window of keys a statement), and writes
// each batch's nodes (writeObjectBatch), answering what it wrote. Each batch that writes a node
// spends one of budget's batches, nil being no bound; once budget is spent the walk reads whether
// a row a pass can write is left for the next run (more) and writes nothing more.
//
// A row no pass can write - between a party the store refuses, or whose node the store holds in
// another project, live or gone - stays unmarked, so every run reads it again from the start of
// the key. So the walk writes only the rows of each batch a pass can write (writableRows), and
// leaves the rest before any transaction opens: a refused party counted in Skipped, a node in
// another project answered in moved. A batch that writes nothing spends no budget, and the read
// past the budget skips such rows (writableRowLeft). Otherwise those rows would take the budget
// every run, hold back the rows after them, keep more, and with it the tick's debt, for ever, and
// each would cost a transaction, its owner's lock and a transaction id on every run. What such
// rows still cost each run is the read of the windows that hold them and of the projects the store
// holds their nodes in, with no lock and no transaction: one index read for each backfillBatch keys
// of their kind, and one for each backfillBatch of them. A batch the store still refuses because a
// node of it was made in another project after that read (graphstore.ErrProjectMoved) is written
// again one row at a time, so that row alone is left, answered in moved, and every other row of
// the batch is written.
func writeObjectKind(ctx context.Context, database *store.Store, kind objectKind, budget *int) (report KindBackfill, more bool, moved []error, err error) {
	report = KindBackfill{Kind: kind.kind}
	after := kind.start
	add := func(written KindBackfill) {
		report.Rows += written.Rows
		report.Nodes += written.Nodes
		report.Tuples += written.Tuples
		report.Skipped += written.Skipped
	}
	// logReads is whether the walk logs each read of a batch of asks (logAskBatchRead): only on a
	// decisions tick, so the block-index tick's pass, which names none, logs no read.
	// kept for one release: decisions-step
	logReads := kind.kind == graphstore.KindAsk && askDecisionsTick(ctx)
	for {
		if budget != nil && *budget == 0 {
			left, err := writableRowLeft(ctx, database, kind, after)
			return report, left, moved, err
		}
		// kept for one release: decisions-step
		readAt := time.Now()
		nodes, next, exhausted, err := readObjectNodes(ctx, database, kind, after, backfillBatch)
		// kept for one release: decisions-step
		if logReads {
			logAskBatchRead(ctx, "objects", readAt, after, nodes, func(node objectRow) string { return node.ID }, err)
		}
		if err != nil {
			return report, false, moved, err
		}
		if len(nodes) == 0 {
			return report, false, moved, nil
		}
		after = next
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
		if exhausted {
			return report, false, moved, nil
		}
	}
}

// writableRowLeft answers whether a row of kind after the id after is one a pass can write: a row
// its marker does not mark whose parties the store takes and whose node, if the store holds one,
// names no other project (writableRows). It reads the kind's rows one batch at a time
// (readObjectNodes) until it finds one or none is left.
func writableRowLeft(ctx context.Context, database *store.Store, kind objectKind, after string) (bool, error) {
	for {
		nodes, next, exhausted, err := readObjectNodes(ctx, database, kind, after, backfillBatch)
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
		if exhausted {
			return false, nil
		}
		after = next
	}
}

// countUnmarkedRows counts kind's rows their marker does not mark, one window at a time
// (readObjectWindow), so no statement of the count examines more than backfillBatch of the kind's
// rows, however many of them the marker marks.
func countUnmarkedRows(ctx context.Context, database *store.Store, kind objectKind) (int64, error) {
	var remaining int64
	for after := kind.start; ; {
		window, err := readObjectWindow(ctx, database, kind, after, backfillBatch)
		if err != nil {
			return 0, err
		}
		remaining += int64(len(window.rows))
		if window.exhausted {
			return remaining, nil
		}
		after = window.reached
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
func heldProjects(ctx context.Context, q store.Queryer, kind string, ids []string) (map[string]string, error) {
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

// readObjectNodes reads one batch of kind's rows their marker does not mark: the first limit of
// them after the key after, in key order, read one window of limit keys a statement
// (readObjectWindow), so no statement examines more than limit of the kind's rows however many of
// them the marker marks, and the batch holds the rows a read of the first limit unmarked rows
// answers. It answers too the key the next batch starts after - the last key its last window
// examined, or the batch's last row where that window held more unmarked rows than the batch had
// room for - and whether no row of the kind is left after the batch (exhausted), the one case in
// which it answers fewer than limit rows.
func readObjectNodes(ctx context.Context, database *store.Store, kind objectKind, after string, limit int) (batch []objectRow, next string, exhausted bool, err error) {
	next = after
	for {
		window, err := readObjectWindow(ctx, database, kind, next, limit)
		if err != nil {
			return nil, after, false, err
		}
		if room := limit - len(batch); len(window.rows) > room {
			batch = append(batch, window.rows[:room]...)
			return batch, batch[len(batch)-1].ID, false, nil
		}
		batch = append(batch, window.rows...)
		next = window.reached
		if window.exhausted || len(batch) == limit {
			return batch, next, window.exhausted, nil
		}
	}
}

// objectWindow is what one read of a kind's rows answered (objectKind.read): the rows of the window
// its marker does not mark, each with the node its kind's writer writes for it; reached, the last
// key the window examined, where the next window starts; and exhausted, whether the window held
// fewer rows than it could, so no row of the kind is after it.
type objectWindow struct {
	rows      []objectRow
	reached   string
	exhausted bool
}

// readObjectWindow reads the window of at most limit of kind's rows after the key after
// (objectKind.read), and answers the node its kind's writer writes for each row of it its marker
// does not mark (graphstore.IssueNode and its siblings), caused by the row's own create event where
// the read found one, and at the sentinel otherwise. An empty window reaches no key, and answers
// after as its reached.
func readObjectWindow(ctx context.Context, database *store.Store, kind objectKind, after string, limit int) (objectWindow, error) {
	rows, err := database.Pool.Query(ctx, kind.read, after, limit)
	if err != nil {
		return objectWindow{}, fmt.Errorf("read the %s rows their marker does not mark: %w", kind.kind, err)
	}
	defer rows.Close()
	window := objectWindow{reached: after}
	var examined int64
	for rows.Next() {
		var id, identity, project, session, rootTarget, reached *string
		var createdAt *time.Time
		var authorJSON, rootAuthorJSON []byte
		var ownEvent *int64
		if err := rows.Scan(&id, &createdAt, &authorJSON, &project, &session, &rootAuthorJSON, &rootTarget, &ownEvent, &identity,
			&reached, &examined); err != nil {
			return objectWindow{}, fmt.Errorf("read a %s row its marker does not mark: %w", kind.kind, err)
		}
		if reached != nil {
			window.reached = *reached
		}
		// The window's one row where it holds no row the marker leaves unmarked.
		if id == nil || createdAt == nil || identity == nil {
			continue
		}
		var author model.Actor
		if err := json.Unmarshal(authorJSON, &author); err != nil {
			return objectWindow{}, fmt.Errorf("read the author of %s %s: %w", kind.kind, *id, err)
		}
		_, parties := graphstore.SessionScope(derefText(project), derefText(session))
		var node graphstore.Node
		switch kind.kind {
		case graphstore.KindIssue:
			node = graphstore.IssueNode(*id, derefText(project), author, *createdAt)
		case graphstore.KindArtifact:
			node = graphstore.ArtifactNode(*id, derefText(project), derefText(session), author, *createdAt)
		case graphstore.KindAsk:
			node = graphstore.AskNode(*id, derefText(project), parties, author, *createdAt)
		case graphstore.KindMessage:
			if project == nil {
				if parties, err = threadParties(*id, rootAuthorJSON, rootTarget); err != nil {
					return objectWindow{}, err
				}
			}
			node = graphstore.MessageNode(*id, derefText(project), parties, author, *createdAt)
		default:
			return objectWindow{}, fmt.Errorf("the backfill writes no node of kind %q", kind.kind)
		}
		if ownEvent != nil {
			node.SourceEvent = *ownEvent
		}
		window.rows = append(window.rows, objectRow{Node: node, identity: *identity})
	}
	if err := rows.Err(); err != nil {
		return objectWindow{}, fmt.Errorf("read the %s rows their marker does not mark: %w", kind.kind, err)
	}
	window.exhausted = examined < int64(limit)
	return window, nil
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
// (lockObjectOwners), held before the transaction begins (beginHeldBatch): the removal of an
// untouched document, which the releases before this one serve, takes the document's issue owner
// lock before it deletes the row, and states the node gone under it in a release whose removal
// states one. Under those locks it reads the stable identity of each row that still stands
// (objectKind.rows), and writes only the node of the same row the batch read. A replacement
// document has another UUID even when its created_at is identical; it is left for the next run,
// which the report's remaining count names. A removal waiting for this batch removes a row whose
// node is live, and states that node gone where its release states one, or leaves it standing
// behind no row, which the orphan sweep states gone (OrphanedDocumentNodes, StateOrphanedGone).
// The owner locks come first and the nodes after them, the order every writer of these nodes
// takes (a document's create and its removal). A kind no writer deletes a row of takes no lock and
// is read again the same way.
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
// read under the locks does not change.
func writeObjectBatch(ctx context.Context, database *store.Store, kind objectKind, nodes []objectRow) (KindBackfill, error) {
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = node.ID
	}
	var written KindBackfill
	// askIDs, pid and xid name a batch of ask nodes in its committed-write line (logAskBatchWrite).
	// kept for one release: decisions-step
	var askIDs []string
	var xid string
	var pid uint32
	var read ownersRead
	var lock heldLock
	if kind.owners != "" {
		read = func(ctx context.Context, q store.Queryer) (events.OwnerRows, error) {
			return objectOwners(ctx, q, kind, ids)
		}
		lock = func(ctx context.Context, tx pgx.Tx, held events.OwnerRows) error {
			return lockObjectOwners(ctx, tx, held, kind, ids)
		}
	}
	if err := inHeldBatch(ctx, database, read, lock, func(tx pgx.Tx) error {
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
		// kept for one release: decisions-step
		if kind.kind == graphstore.KindAsk && len(write) > 0 {
			askIDs = make([]string, len(write))
			for index, node := range write {
				askIDs[index] = node.ID
			}
			// On a decisions tick the line also names the transaction, which costs a statement
			// (askBatchTransaction). The block-index tick's pass runs this batch for good and
			// names no tick, so there the line names the connection's backend alone, which costs
			// none.
			pid = tx.Conn().PgConn().PID()
			// kept for one release: decisions-step
			if askDecisionsTick(ctx) {
				if _, xid, err = askBatchTransaction(ctx, tx); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return KindBackfill{}, fmt.Errorf("write a batch of %s nodes: %w", kind.kind, err)
	}
	// kept for one release: decisions-step
	if len(askIDs) > 0 {
		logAskBatchWrite(ctx, "writeObjectBatch", askIDs, pid, xid)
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
// once and in owner key order (events.LockOwnerRows, store.LockOwners), where held, the owners the
// batch holds from before its transaction began, covers them (lockHeld).
func lockObjectOwners(ctx context.Context, tx pgx.Tx, held events.OwnerRows, kind objectKind, ids []string) error {
	owners, err := objectOwners(ctx, tx, kind, ids)
	if err != nil {
		return err
	}
	return lockHeld(ctx, tx, held, owners)
}

// objectOwners is the owner row each row of ids stands under (objectKind.owners), read on q.
func objectOwners(ctx context.Context, q store.Queryer, kind objectKind, ids []string) (events.OwnerRows, error) {
	rows, err := q.Query(ctx, kind.owners, ids)
	if err != nil {
		return nil, fmt.Errorf("read the owners of the batch's %s rows: %w", kind.kind, err)
	}
	owners := events.OwnerRows{}
	var issue, document string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &document}, func() error {
		owners.Add(issue, document)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owners of the batch's %s rows: %w", kind.kind, err)
	}
	return owners, nil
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
// document it fills first, as every other writer of a block's node does (lockBlockDocuments),
// the documents' owners held before the transaction begins (beginHeldBatch); a comment's node is
// written under no fence, and its fill takes the node rows alone.
func writeScopeBatch(ctx context.Context, database *store.Store, kind string, scopes []graphstore.Scope) (int64, error) {
	var read ownersRead
	var lock heldLock
	if kind == refs.BlockNodeKind {
		read = func(ctx context.Context, q store.Queryer) (events.OwnerRows, error) {
			documents, err := blockDocuments(ctx, q, scopes)
			if err != nil {
				return nil, err
			}
			return blockDocumentOwners(documents)(ctx, q)
		}
		lock = func(ctx context.Context, tx pgx.Tx, held events.OwnerRows) error {
			documents, err := blockDocuments(ctx, tx, scopes)
			if err != nil {
				return err
			}
			return lockBlockDocuments(ctx, tx, held, documents)
		}
	}
	var filled int64
	if err := inHeldBatch(ctx, database, read, lock, func(tx pgx.Tx) error {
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

// blockDocuments is the ids of the documents the block scopes belong to, read on q off each
// block's address, which is its document's ref_key, '#' and its own id.
func blockDocuments(ctx context.Context, q store.Queryer, scopes []graphstore.Scope) ([]string, error) {
	refKeys := make([]string, len(scopes))
	for index, scope := range scopes {
		refKeys[index], _, _ = strings.Cut(scope.ID, "#")
	}
	rows, err := q.Query(ctx, `select id::text from artifacts where ref_key = any($1)`, refKeys)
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
