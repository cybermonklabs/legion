package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CommentStoreJoins are the two artifacts a comment's relations name, joined so that
// CommentInTheStore can read their addresses: the document its anchor names and the artifact
// that owns it. It follows `from comments c`.
const CommentStoreJoins = `
		left join artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
		left join artifacts owner on owner.id = c.artifact_id`

// CommentInTheStore is true of a comments row the store holds a node for: one whose anchor's
// and owner's addresses both fit the store's bound (graphstore.MaxAddressBytes;
// CommentStoreJoins names the two). A comment with a longer one is left whole out of the store -
// no node, no tuple and no stamp, so that the old comments arm answers both of its edges (api's
// commentStored) - and the backfill leaves it alone for the same reason. So no such row names an
// author the store is held to a node for, and every side that reads the people and the sessions
// comments name binds this.
var CommentInTheStore = `(anchor.ref_key is null or octet_length(anchor.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `)
		  and (owner.ref_key is null or octet_length(owner.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `)`

// commentRow is one comments row the comment write reads (CommentsNamingNoNode): its id, its
// author as the row stored it, when it was written, the addresses of the artifact it is anchored
// to and the artifact that owns it, the event that stored it, and the project its issue or its
// document belongs to or the parties of the conversation that holds it (graphstore.SessionScope),
// which its node carries.
type commentRow struct {
	id        string
	author    model.Actor
	createdAt time.Time
	anchor    string
	owner     string
	event     int64
	project   string
	parties   []string
}

// CommentsNamingNoNode is the backfill's write (CommentWrite) of each comment of ids whose row
// names no node, read through q, for the block-index tick's write of the comments the events after
// its cursor name (docs' readEventsAfterCursor). Beside each id, causes holds the event that
// stored the comment, the comment.created or comment.answered the tick read, which is the cause of
// what the write states, as graphcensus's readCommentRows reads it for the backfill's own pass: the
// tick has it in hand, so it reads no event of the log to find it. A row that names its node
// already is left alone, as the backfill leaves it, and so is a comment one of whose relations is
// past the store's address bound (CommentInTheStore), which no writer gives a node. The caller
// reads it under the owner locks of those comments (LockCommentOwners), which it takes before, so
// what it reads is what it writes.
func CommentsNamingNoNode(ctx context.Context, q graphstore.Queryer, ids []string, causes []int64) (CommentWrite, error) {
	rows, err := q.Query(ctx, `
		select c.id::text, c.author, c.created_at,
		       coalesce(anchor.ref_key, ''), coalesce(owner.ref_key, ''), named.cause,
		       coalesce(issue.project_key, owner.project_key, ''), coalesce(owner.session_id, '')
		from unnest($1::uuid[], $2::bigint[]) as named (id, cause)
		join comments c on c.id = named.id`+CommentStoreJoins+`
		left join issues issue on issue.key = c.issue_key
		where c.node_kind is null and `+CommentInTheStore+`
		order by c.id
	`, ids, causes)
	if err != nil {
		return CommentWrite{}, fmt.Errorf("read the comments the events name that name no node: %w", err)
	}
	batch, err := scanCommentRows(rows)
	if err != nil {
		return CommentWrite{}, err
	}
	return commentWriteOf(batch), nil
}

// LockCommentOwners takes the owner lock of every comment of ids (store.LockOwners): its issue's,
// or the document's that owns a comment on a document no issue owns, the lock every writer of a
// comments row takes before it reads what it writes. A comment's owner never moves, so the owners
// are read plainly first and the rows a writer goes on to write are read again under the locks.
// A comment no row holds names no owner.
func LockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select distinct issue_key, artifact_id::text from comments where id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	var owners []store.Owner
	for rows.Next() {
		var issueKey, artifactID *string
		if err := rows.Scan(&issueKey, &artifactID); err != nil {
			rows.Close()
			return fmt.Errorf("read the owner of a comment: %w", err)
		}
		if owner := store.OwnerOf(issueKey, artifactID); owner != nil {
			owners = append(owners, *owner)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	return store.LockOwners(ctx, tx, owners...)
}

// scanCommentRows reads every row of rows, a read of commentRow's columns in its order, and
// closes it.
func scanCommentRows(rows pgx.Rows) ([]commentRow, error) {
	defer rows.Close()
	var batch []commentRow
	for rows.Next() {
		var row commentRow
		var author []byte
		var session string
		if err := rows.Scan(&row.id, &author, &row.createdAt, &row.anchor, &row.owner, &row.event, &row.project, &session); err != nil {
			return nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		if err := json.Unmarshal(author, &row.author); err != nil {
			return nil, fmt.Errorf("read the author of comment %s: %w", row.id, err)
		}
		row.project, row.parties = graphstore.SessionScope(row.project, session)
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

// CommentWrite is the backfill's write of a batch of comments rows that name no node, built once
// (commentWriteOf) for both of its writers: the backfill's own pass (graphcensus's
// writeCommentBatch) and the block-index tick's write of the comments the events after its cursor
// name (docs' readEventsAfterCursor). Nodes and Tuples are what the writer states in its one store
// write (graphstore.QueueWrite): each comment's node and the facts its row projects
// (graphstore.CommentFacts), and who wrote it (graphstore.AuthorFacts). Queue then names each
// comment's node on its row.
type CommentWrite struct {
	Nodes  []graphstore.Node
	Tuples []graphstore.Tuple
	// ids are the comments the write names the nodes of. A comment's node address is its own id.
	ids []string
	// baseAttributes is how many base attributes the store write states of the comment nodes it
	// makes: each one's visibility and state, and its project or its parties where it belongs to
	// one.
	baseAttributes int64
}

// Comments is how many comments rows the write names the nodes of.
func (w CommentWrite) Comments() int { return len(w.ids) }

// BaseAttributes is how many base attributes the store write states of the comment nodes it makes,
// which the writer does not state itself: every comment it reads names no node yet, so its insert
// makes each one, stating its visibility and its state, and its project or its parties where it
// belongs to one.
func (w CommentWrite) BaseAttributes() int64 { return w.baseAttributes }

// Queue queues the write on b: its one store write of every node and every tuple
// (graphstore.QueueWrite), and then the node named on each comment's row, which has to follow the
// store write of the nodes: the row's foreign key names the node.
func (w CommentWrite) Queue(b *store.WriteBatch) {
	graphstore.QueueWrite(b, w.Nodes, w.Tuples)
	b.Queue("name the nodes of a comment batch on their rows", `
		update comments c
		set node_kind = $3, node_address = p.address
		from unnest($1::text[], $2::text[]) as p (id, address)
		where c.id = p.id::uuid
	`, w.ids, w.ids, graphstore.KindComment)
}

// commentWriteOf builds the write of one batch of comments rows (CommentWrite). One write writes
// a node once, so an author several comments of the batch name is made by the first of them.
func commentWriteOf(batch []commentRow) CommentWrite {
	write := CommentWrite{Nodes: make([]graphstore.Node, 0, 2*len(batch)), ids: make([]string, 0, len(batch))}
	written := map[[2]string]struct{}{}
	for _, row := range batch {
		// A comment any of whose relation ends is past the store's address bound is left whole
		// out of the store, so neither reader reads it and no batch writes one: a far end past
		// the bound does not reach here (api's commentStored, outbox's rule).
		var node graphstore.Node
		node, write.Tuples = graphstore.CommentFacts(write.Tuples, row.id, row.author, row.createdAt, row.event, row.anchor, row.owner, row.project, row.parties)
		write.Nodes = append(write.Nodes, node)
		// The owner a proved session names is made once too; each comment still states its own
		// authored_by and aliases.
		if authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, row.id, row.author, row.createdAt, row.event); named {
			for _, author := range authors {
				if _, made := written[[2]string{author.Kind, author.ID}]; !made {
					written[[2]string{author.Kind, author.ID}] = struct{}{}
					// The author's node is the person's or the session's, whose state and
					// visibility no comment of theirs owns.
					author.Restates = true
					write.Nodes = append(write.Nodes, author)
				}
			}
			write.Tuples = append(write.Tuples, facts...)
		}
		write.ids = append(write.ids, row.id)
		write.baseAttributes += 2
		if row.project != "" || len(row.parties) > 0 {
			write.baseAttributes++
		}
	}
	return write
}

// CommentAnchorSpelling is the write of one comment's anchor artifact_id in the canonical
// spelling of the document that anchor already names, which the one-time rewrite of the legacy
// spellings makes a row at a time (docs.Service.FillAnchorArtifactSpellings), read by
// RespellCommentAnchor.
//
// The document does not move: the stored spelling and the canonical one cast to the same uuid,
// so the comment stays anchored to the artifact it was anchored to, and the anchored_to tuple
// the store holds says so already. It is stated again here all the same, because the projection
// census reads a write of the anchor's artifact_id as a write of that tuple (api's anchorWrite):
// a row of a projected table takes a column a tuple projects only beside the store write that
// states it (api's TestNoProjectionRowIsWrittenWithoutTheStore). The tuple restated is the one
// the comment's create stated, with its cause, its time and its writer, so the append drops it
// (on conflict do nothing) and the store's log is left as it was.
//
// A comment the store holds no node of states no tuple and writes only the row: one whose row
// names no node yet, which the node backfill still selects (CommentsNamingNoNode), and one whose
// anchor's or owner's address is past the store's bound (CommentInTheStore), which no writer
// gives a node. Each keeps answering its edges from the row this write rewrites, through the old
// comments arm of graph_edges.
type CommentAnchorSpelling struct {
	// id is the comments row the write rewrites, and spelling the canonical spelling of the
	// document its anchor names.
	id, spelling string
	// tuples is the comment's anchored_to tuple, and nothing for a comment the store holds no
	// node of.
	tuples []graphstore.Tuple
}

// RespellCommentAnchor reads the comments row of id through q and answers the write that gives
// its anchor the canonical spelling of the document it names, and whether the row still asks for
// one. The caller reads it under that comment's owner lock (LockCommentOwners, refs.LockItemOwner),
// which it takes before, so what it reads is what it writes: a row another writer rewrote,
// re-anchored or deleted while the caller waited for the lock answers false and is left alone.
//
// The artifact the anchored_to tuple names is read through the cast that graph_edges' own join
// reads it through (CommentStoreJoins), so the spelling in the row decides nothing: the tuple
// names the artifact's address either way. The cause is the comment.created event that stored
// the comment, read as the node backfill reads it (graphcensus's CommentRowsStatement), and the
// store's sentinel where the log holds none.
func RespellCommentAnchor(ctx context.Context, q graphstore.Queryer, id string) (CommentAnchorSpelling, bool, error) {
	write := CommentAnchorSpelling{id: id}
	var named bool
	var author []byte
	var createdAt time.Time
	var address string
	var cause int64
	switch err := q.QueryRow(ctx, `
		select (c.anchor->>'artifact_id')::uuid::text, c.node_kind is not null,
		       c.author, c.created_at, coalesce(anchor.ref_key, ''),
		       coalesce((
			select e.id from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
			      = coalesce(c.issue_key, c.artifact_id::text)
			  and e.type = 'comment.created'
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ), $2)
		from comments c`+CommentStoreJoins+`
		where c.id = $1::uuid and `+store.LegacyAnchorSpelling("c.anchor")+`
	`, id, graphstore.NoEvent).Scan(&write.spelling, &named, &author, &createdAt, &address, &cause); {
	case errors.Is(err, pgx.ErrNoRows):
		return CommentAnchorSpelling{}, false, nil
	case err != nil:
		return CommentAnchorSpelling{}, false, fmt.Errorf("read the anchor spelling of comment %s: %w", id, err)
	}
	if named && address != "" {
		var actor model.Actor
		if err := json.Unmarshal(author, &actor); err != nil {
			return CommentAnchorSpelling{}, false, fmt.Errorf("read the author of comment %s: %w", id, err)
		}
		// The owner is left empty, so the facts hold the anchored_to tuple alone: the owner's is
		// no tuple this write states, since nothing of the comment's owner moves.
		_, write.tuples = graphstore.CommentFacts(nil, id, actor, createdAt, cause, address, "", "", nil)
	}
	return write, true, nil
}

// Queue queues the write on b: its one store write of the comment's anchored_to tuple
// (queueCommentAnchorTuple), and then the canonical spelling on the comment's row. The update
// carries the same guard the read did, so a writer that rewrote or re-anchored the row between
// the two writes nothing here.
func (w CommentAnchorSpelling) Queue(b *store.WriteBatch) {
	queueCommentAnchorTuple(b, w.tuples)
	b.Queue("write a comment anchor's canonical document spelling", `
		update comments
		set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
		where id = $1::uuid and `+store.LegacyAnchorSpelling("anchor"), w.id, w.spelling)
}

// queueCommentAnchorTuple is this writer's one call of the store (graphstore.QueueWrite): the
// comment's anchored_to tuple, and nothing at all for a comment the store holds no node of. It
// is a function of its own name so that the register of the store's writers names this writer
// apart from the comment node write beside it, whose own Queue states nodes and tuples of a
// batch of comments, and so that each of the two is held to the lock order by a driver that
// really runs it (store/storetest/lockstep's storeWriteCallSites; this one's driver is docs'
// TestEveryDocsStoreWriterTakesTheStoreLockOrder, which runs the spelling fill).
func queueCommentAnchorTuple(b *store.WriteBatch, tuples []graphstore.Tuple) {
	graphstore.QueueWrite(b, nil, tuples)
}
