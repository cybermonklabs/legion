package graphstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NodeRevisionSQL is the SQL expression of the revision of the node whose kind and id the two
// expressions give: the seq of the last tuple the store holds from it, as text, null where it
// holds none. Who follows a comment's thread is no change of the comment, so a comment's
// followed_by is left out.
func NodeRevisionSQL(kind, id string) string {
	return `(select max(revision.seq)::text from graph_tuples revision where revision.from_kind = ` + kind +
		` and revision.from_id = ` + id + ` and (revision.from_kind, revision.kind) <> ('` + KindComment + `', '` + TupleFollowedBy + `'))`
}

// NodeRevision is the revision of the node kind/id: the seq of the last tuple the store holds
// from it, as NodeRevisionSQL reads it. Every write to a node - its text, rank, serves, a move, a
// state - appends a tuple from it, so the revision changes on each one. A node the store holds no
// tuple from answers "".
func NodeRevision(ctx context.Context, q store.Queryer, kind, id string) (string, error) {
	var revision *string
	if err := q.QueryRow(ctx, `select `+NodeRevisionSQL("$1::text", "$2::text"), kind, id).Scan(&revision); err != nil {
		return "", fmt.Errorf("read the revision of node %s/%s: %w", kind, id, err)
	}
	if revision == nil {
		return "", nil
	}
	return *revision, nil
}

// CommentChangedSeq is the seq of the last tuple from the comment id that records a change of the comment, and 0 where the
// store holds none. It leaves out who follows the comment's thread and which session or role the comment reached.
func CommentChangedSeq(ctx context.Context, q store.Queryer, id string) (int64, error) {
	var seq int64
	if err := q.QueryRow(ctx, `
		select coalesce(max(seq), 0) from graph_tuples
		where from_kind = '`+KindComment+`' and from_id = $1 and kind not in ('`+TupleDeliveredTo+`', '`+TupleFollowedBy+`')`,
		id).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read the last change of the comment %s: %w", id, err)
	}
	return seq, nil
}
