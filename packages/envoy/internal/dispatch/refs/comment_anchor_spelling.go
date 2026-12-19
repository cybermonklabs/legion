package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CommentAnchorSpelling is the write of one comment's anchor artifact_id in the canonical
// spelling of the document that anchor already names, which the one-time rewrite of the legacy
// spellings makes a row at a time (docs.Service.FillAnchorArtifactSpellings), read by
// RespellCommentAnchor.
//
// The document does not move: the stored spelling and the canonical one cast to the same uuid,
// so the comment stays anchored to the artifact it was anchored to, and the anchored_to tuple
// the store holds says so already. It is stated again here all the same, because the projection
// census reads a write of the anchor's artifact_id as a write of that tuple (the code-rule
// analyzer projectionwrites' anchorWrite): a row of a projected table takes a column a tuple
// projects only beside the store write that states it. The tuple restated is the one the
// comment's create stated, with its cause, its time and its writer, so the append drops it (on
// conflict do nothing) and the store's log is left as it was.
//
// A comment the store holds no node of states no tuple and writes only the row: one whose row
// names no node yet, which the node backfill still selects (CommentsNamingNoNode), and one whose
// anchor's or owner's address is past the store's bound (CommentInTheStore), which no writer
// gives a node. Each keeps answering its edges from the row this write rewrites, through the old
// comments arm of graph_edges.
//
// It is a file of its own because the registers of the store's writers, the index passes and the
// item writers name a method by its file and its own name alone: beside the comment node write
// (CommentWrite.Queue), its Queue would take that write's entries.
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
func RespellCommentAnchor(ctx context.Context, q store.Queryer, id string) (CommentAnchorSpelling, bool, error) {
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

// Queue queues the write on b: its one store write of the comment's anchored_to tuple, nothing
// at all for a comment the store holds no node of, and then the canonical spelling on the
// comment's row. The update carries the same guard the read did, so a writer that rewrote or
// re-anchored the row between the two writes nothing here.
func (w CommentAnchorSpelling) Queue(b *store.WriteBatch) {
	graphstore.QueueWrite(b, nil, w.tuples)
	b.Queue("write a comment anchor's canonical document spelling", `
		update comments
		set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
		where id = $1::uuid and `+store.LegacyAnchorSpelling("anchor"), w.id, w.spelling)
}
