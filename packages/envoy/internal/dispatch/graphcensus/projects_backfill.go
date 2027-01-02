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

// The backfill of the project of every node: the nodes of the issues, documents and asks written
// before their kind's writer wrote one (backfillObjectNodes), and the project of the comment and
// block nodes written before a node named one (backfillScopes). projects.go holds what a node must
// carry and the census that reads it.

type objectKind struct {
	kind, start string
	walkRows    int
	// keys is the ids of its rows after $1, marked or not, in the order of read.
	keys string
	// read is one batch of its rows its marker does not mark (unmarked), after the id $1, up to the
	// id $3 and at most $2 of them, in the order of the index that keys them, as (id, created_at, author,
	// project, session, own event, row identity). session is a conversation's, for a document or an
	// ask on one. own event is a document's own create event (ownCreateEvent), null for the other
	// kinds and for a row that has none; the row's node is stated under it.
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

func unmarked(kind, id string) string {
	return `not exists (select 1 from graph_nodes n where n.kind = '` + kind + `' and n.id = ` + id +
		` and n.state <> '` + graphstore.StateGone + `' and ` + scopedNode + `)`
}

const scopedNode = `(n.project_key is not null or n.parties is not null)`

func unmarkedDocument(a, step string) string {
	return `not ` + retiredDocument(a) + ` and not exists (select 1 from graph_nodes n where n.kind = '` + graphstore.KindArtifact + `' and n.id = ` + a + `.ref_key` + step +
		` and n.state <> '` + graphstore.StateGone + `' and ` + scopedNode + ` and (not ` + removableDocument(a) + ` or ` +
		ownLiveStatement("n", a+".id::text", a+".issue_key") + `))`
}

const documentStepNodes = ` and n.id > $1 and n.id <= $3`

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

var objectKinds = []objectKind{
	{kind: graphstore.KindIssue, walkRows: objectWalkRows, keys: `select key from issues where key > $1 order by key`, read: `
		select i.key, i.created_at, i.created_by, i.project_key, null::text, null::bigint, i.key
		from issues i
		where i.key > $1 and i.key <= $3 and ` + unmarked(graphstore.KindIssue, "i.key") + `
		order by i.key limit $2`,
		rows: `select key, key from issues where key = any($1::text[])`},
	{kind: graphstore.KindArtifact, walkRows: documentWalkRows, keys: `select ref_key as key from artifacts where ref_key > $1 order by ref_key`, read: `
		select a.ref_key, a.created_at, a.created_by, a.project_key, a.session_id, ` + ownCreateEvent("a") + `, a.id::text
		from artifacts a
		where a.ref_key > $1 and a.ref_key <= $3 and octet_length(a.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `
		  and ` + unmarkedDocument("a", documentStepNodes) + `
		order by a.ref_key limit $2`,
		rows:   `select ref_key, id::text from artifacts where ref_key = any($1::text[])`,
		owners: `select coalesce(issue_key, ''), id::text from artifacts where ref_key = any($1::text[])`},
	{kind: graphstore.KindAsk, walkRows: objectWalkRows, start: zeroUUID, keys: `select id as key from asks where id > $1::uuid order by id`, read: `
		select k.id::text, k.created_at, k.author, coalesce(i.project_key, a.project_key),
		       case when coalesce(i.project_key, a.project_key) is null then a.session_id end, null::bigint, k.id::text
		from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
		where k.id > $1::uuid and k.id <= $3::uuid and ` + unmarked(graphstore.KindAsk, "k.id::text") + `
		order by k.id limit $2`,
		rows: `select id::text, id::text from asks where id = any($1::text[]::uuid[])`},
}

// ObjectRowStands answers whether a row of kind stands at id, for a kind the backfill writes a
// node for from its rows (objectKinds), and false for any other kind. The sweep of an orphaned
// document's node reads it under the node's lock (StateOrphanedGone). An ask's row is keyed by a
// uuid, so an id that is no uuid names no row of it; it answers false for it rather than let the
// cast in objectKind.rows abort its caller's transaction.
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

const zeroUUID = "00000000-0000-0000-0000-000000000000"

// backfillObjectNodes writes a live node for every issue, document and ask written before its
// kind's writer wrote one, and for every one a build before this one created at an address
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
// finds one, which is what names the row (ownLiveStatement); an issue's and an ask's, and a
// document's with no such event, are at the sentinel. It appends no event.
//
// A row the store refuses because it holds the row's node in another project
// (graphstore.ErrProjectMoved) is left, and every other row is written: the batch that holds it is
// written again one row at a time. No writer makes such a node - a document's address holds its
// issue's key and an issue's project never changes - so it is a store a person has to read. The
// run answers every such row joined, after writing all the others.
func backfillObjectNodes(ctx context.Context, database *store.Store) ([]KindBackfill, error) {
	var done []KindBackfill
	var moved []error
	for _, kind := range objectKinds {
		report, _, refused, err := writeObjectKind(ctx, database, kind, nil)
		if err != nil {
			return done, err
		}
		moved = append(moved, refused...)
		remaining, err := countUnmarked(ctx, database, kind)
		if err != nil {
			return done, fmt.Errorf("count the %s rows their marker does not mark: %w", kind.kind, err)
		}
		report.Remaining = remaining
		report.Complete = report.Remaining == 0
		done = append(done, report)
	}
	return done, errors.Join(moved...)
}

func countUnmarked(ctx context.Context, database *store.Store, kind objectKind) (int64, error) {
	var remaining int64
	count := func(rows pgx.Rows) error {
		step, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		remaining += step
		return err
	}
	for after := kind.start; ; {
		through, more, err := store.KeysetStep(ctx, database.Pool, kind.walkRows, kind.keys, after)
		if err != nil || through == "" {
			return remaining, err
		}
		err = database.Pool.SendBatch(ctx, objectRead(`select count(*) from (`+kind.read+`) as remaining`, []any{after, nil, through}, count)).Close()
		if err != nil || !more {
			return remaining, err
		}
		after = through
	}
}

const objectReadStatementTimeout = 340 * time.Second

const (
	objectWalkRows   = 2000
	documentWalkRows = 10000
)

func objectRead(sql string, args []any, read func(pgx.Rows) error) *pgx.Batch {
	batch := &pgx.Batch{}
	store.QueueBoundedRead(batch, objectReadStatementTimeout)
	batch.Queue(sql, args...).Query(read)
	return batch
}

// ObjectPass is what one run of WriteOwedObjectNodes did: how many rows it wrote a node for, or a
// comment's parties, whether it stopped at a batch budget with rows still to read (More), and every
// row it left because the store holds its node in another project (Moved, nil where there is
// none).
type ObjectPass struct {
	Rows  int64
	More  bool
	Moved error
}

// WriteOwedObjectNodes is the backfill's object pass (backfillObjectNodes) without its count of
// the rows that remain, and its comment pass (writeCommentPass), for docs' object pass
// (ReconcileObjectNodes), which runs it where a build before this one may have written rows with no
// node: on every tick while a process of another build serves and the first tick after one did, on a
// tick whose events leave the store a row with no node or a node with no row (EventsOweObjectPass),
// and once no process of this build has finished a pass for docs' objectPassInterval. That build
// creates an issue, a document and an ask with no node, and a conversation's file with no event
// either, and the bridge makes the comment of each of its messages with no node, so the pass reads
// rows, not events: it writes, through writeObjectBatch alone, the node of every row its marker does
// not mark, as the backfill does, and the node of every comment naming none, as the comment backfill
// does.
//
// It writes at most batches batches across the three kinds, and the comment pass at most
// commentPassBatches beside them, zero being no bound for either, so one tick never holds the
// object pass's lease for the whole backlog a first deploy leaves: it answers More where either
// stopped with rows left, and the next run reads on, from the start of each kind's key, past the
// rows the last one marked. A kind or an arm of the comment pass that fails holds back none of the
// others: the run goes on to them and answers every failure joined, and the next run reads the
// failed one's rows again. A row the store refuses because it holds the row's node in another
// project is left, before any transaction opens, and answered in Moved, and every other row of its
// batch is written (writeObjectKind): no second run cures it, so it holds back no run, and the
// census names that row until a person reads it.
func WriteOwedObjectNodes(ctx context.Context, database *store.Store, batches int) (ObjectPass, error) {
	var pass ObjectPass
	var failed, moved []error
	budget, commentBudget := &batches, new(int)
	*commentBudget = commentPassBatches
	if batches <= 0 {
		budget, commentBudget = nil, nil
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
	comments, more, err := writeCommentPass(ctx, database, commentBudget)
	pass.Rows += comments
	pass.More = pass.More || more
	if err != nil {
		failed = append(failed, err)
	}
	pass.Moved = errors.Join(moved...)
	return pass, errors.Join(failed...)
}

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
		nodes, err := readObjectNodes(ctx, database, kind, after, backfillBatch)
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

func writableRowLeft(ctx context.Context, database *store.Store, kind objectKind, after string) (bool, error) {
	for {
		nodes, err := readObjectNodes(ctx, database, kind, after, backfillBatch)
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

type objectRow struct {
	graphstore.Node
	identity string
}

// readObjectNodes reads one batch of a kind's rows their marker does not mark, and answers the node its
// kind's writer writes for each (graphstore.IssueNode and its siblings), caused by the row's own
// create event where the read found one, and at the sentinel otherwise. The read is one of its
// own (objectRead). It walks the rows kind.walkRows at a time until it holds limit of them or the
// kind's rows end, so a store that owes no node is read in many short statements and not in one.
func readObjectNodes(ctx context.Context, database *store.Store, kind objectKind, after string, limit int) ([]objectRow, error) {
	var nodes []objectRow
	for {
		through, more, err := store.KeysetStep(ctx, database.Pool, kind.walkRows, kind.keys, after)
		if err != nil {
			return nil, fmt.Errorf("read the next %s rows of the walk: %w", kind.kind, err)
		}
		if through == "" {
			return nodes, nil
		}
		step, err := readObjectStep(ctx, database, kind.kind, kind.read, after, through, limit-len(nodes))
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, step...)
		if len(nodes) == limit || !more {
			return nodes, nil
		}
		after = through
	}
}

func readObjectStep(ctx context.Context, database *store.Store, kind, read, after, through string, limit int) ([]objectRow, error) {
	var nodes []objectRow
	scan := func(rows pgx.Rows) error {
		for rows.Next() {
			var id, identity string
			var createdAt time.Time
			var authorJSON []byte
			var project, session *string
			var ownEvent *int64
			if err := rows.Scan(&id, &createdAt, &authorJSON, &project, &session, &ownEvent, &identity); err != nil {
				return fmt.Errorf("read a %s row its marker does not mark: %w", kind, err)
			}
			var author model.Actor
			if err := json.Unmarshal(authorJSON, &author); err != nil {
				return fmt.Errorf("read the author of %s %s: %w", kind, id, err)
			}
			var node graphstore.Node
			switch kind {
			case graphstore.KindIssue:
				node = graphstore.IssueNode(id, derefText(project), author, createdAt)
			case graphstore.KindArtifact:
				node = graphstore.ArtifactNode(id, derefText(project), derefText(session), author, createdAt)
			case graphstore.KindAsk:
				_, parties := graphstore.SessionScope(derefText(project), derefText(session))
				node = graphstore.AskNode(id, derefText(project), parties, author, createdAt)
			default:
				return fmt.Errorf("the backfill writes no node of kind %q", kind)
			}
			if ownEvent != nil {
				node.SourceEvent = *ownEvent
			}
			nodes = append(nodes, objectRow{Node: node, identity: identity})
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the %s rows their marker does not mark: %w", kind, err)
		}
		return nil
	}
	if err := database.Pool.SendBatch(ctx, objectRead(read, []any{after, limit, through}, scan)).Close(); err != nil {
		return nil, err
	}
	return nodes, nil
}

func derefText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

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
		taken := map[string]graphstore.Node{}
		for _, row := range nodes {
			node := row.Node
			if identity, stands := standing[node.ID]; !stands || identity != row.identity {
				continue
			}
			stored, found := held[node.ID]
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
			var stated []graphstore.Tuple
			for _, node := range run {
				if statement, ok := taken[node.ID]; ok {
					stated = append(stated, stateTuple(statement), stateTuple(node))
				}
			}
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
		return nil
	}); err != nil {
		return KindBackfill{}, fmt.Errorf("write a batch of %s nodes: %w", kind.kind, err)
	}
	return written, nil
}

func stateTuple(node graphstore.Node) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: node.Type.Kind(), FromID: node.ID, Attribute: graphstore.AttributeState,
		ToKind: graphstore.KindValue, ToID: node.State, At: node.MadeAt, Who: node.MadeBy, Asserted: true,
	}
}

type storedNode struct {
	present, own, scoped, retired bool
	newest                        time.Time
}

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

func partiesRefused(parties []string) bool {
	_, err := graphstore.PartiesValue(parties)
	return err != nil
}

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
// the read of one batch of those nodes, after the id $1 and at most $2 of them: the comment nodes,
// as (id, refs.CommentScopeColumns), and the block nodes, as (id, project, session), whose
// project is their row's (scopedRows' rule).
var scopeKinds = []struct{ kind, read string }{
	{graphstore.KindComment, `
		select n.id, ` + refs.CommentScopeColumns + `
		from graph_nodes n
		join comments c on c.id = n.id::uuid` + refs.CommentStoreJoins + refs.CommentScopeJoins + `
		where n.kind = '` + graphstore.KindComment + `' and n.id > $1 and n.project_key is null and n.parties is null
		order by n.id limit $2`},
	{refs.BlockNodeKind, `
		select n.id, a.project_key, case when a.project_key is null then a.session_id end
		from graph_nodes n
		join artifacts a on a.ref_key = split_part(n.id, '#', 1)
		where n.kind = '` + refs.BlockNodeKind + `' and n.id > $1 and n.project_key is null and n.parties is null
		order by n.id limit $2`},
}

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
// revision fence (refs.PlanBlocks), so the fill of a block's node takes the fence of each
// document it fills first (lockBlockDocuments), as the other writers of a block's node take it; a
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
		scope := graphstore.Scope{Kind: kind}
		if kind == graphstore.KindComment {
			var comment refs.CommentScopeRow
			if err := rows.Scan(append([]any{&scope.ID}, comment.Targets()...)...); err != nil {
				return nil, fmt.Errorf("read a %s node naming no project: %w", kind, err)
			}
			if scope.Project, scope.Parties, err = comment.Scope(); err != nil {
				return nil, fmt.Errorf("read the scope of comment %s: %w", scope.ID, err)
			}
		} else {
			var project, session *string
			if err := rows.Scan(&scope.ID, &project, &session); err != nil {
				return nil, fmt.Errorf("read a %s node naming no project: %w", kind, err)
			}
			scope.Project, scope.Parties = graphstore.SessionScope(derefText(project), derefText(session))
		}
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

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
