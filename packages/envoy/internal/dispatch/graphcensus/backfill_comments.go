package graphcensus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func backfillComments(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done := KindBackfill{Kind: graphstore.KindComment}
	after := "00000000-0000-0000-0000-000000000000"
	for {
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return done, err
		}
		if len(ids) == 0 {
			break
		}
		after = ids[len(ids)-1]
		writable := make([]string, 0, len(ids))
		writableCauses := make([]int64, 0, len(ids))
		for index, id := range ids {
			if refused[index] {
				done.Skipped++
				continue
			}
			writable, writableCauses = append(writable, id), append(writableCauses, causes[index])
		}
		if len(writable) > 0 {
			rows, nodes, tuples, err := writeCommentBatch(ctx, database, writable, writableCauses)
			if err != nil {
				return done, err
			}
			done.Rows += rows
			done.Nodes += nodes
			done.Tuples += tuples
		}
		if len(ids) < backfillBatch {
			break
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from comments c`+refs.CommentStoreJoins+`
		where c.node_kind is null and `+refs.CommentInTheStore+`
	`).Scan(&done.Remaining); err != nil {
		return done, fmt.Errorf("count the comments still naming no node: %w", err)
	}
	done.Complete = done.Remaining == 0
	return done, nil
}

func readCommentRows(ctx context.Context, database *store.Store, after string) (ids []string, causes []int64, refused []bool, err error) {
	rows, err := database.Pool.Query(ctx, CommentRowsStatement, after, backfillBatch, graphstore.NoEvent)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the comments naming no node: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, session string
		var cause int64
		if err := rows.Scan(&id, &cause, &project, &session); err != nil {
			return nil, nil, nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		_, parties := graphstore.SessionScope(project, session)
		ids, causes, refused = append(ids, id), append(causes, cause), append(refused, partiesRefused(parties))
	}
	return ids, causes, refused, rows.Err()
}

// CommentRowsStatement is readCommentRows' selection: at most $2 of the comments naming no node
// whose relations fit the store's bound, past the comment $1, in id order, each with the first
// comment.created event that names it, or $3, the store's sentinel, where none does, and the
// project and the session its node would be scoped to.
//
// The event is read once per comment, and each such read probes events_comment_created_id
// (migration 20261119020800) by the comment, whose expression it compares as that index writes it,
// and whose predicate its own type clause proves: with no index to serve it, each one read the
// whole of events, so a run took time growing with the square of the data
// (TestTheBackfillsEventReadsProbeTheirIndexes).
var CommentRowsStatement = `
		select c.id::text,
		       coalesce((
			select e.id from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
			      = coalesce(c.issue_key, c.artifact_id::text)
			  and e.type = 'comment.created'
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ), $3),
		       coalesce(issue.project_key, owner.project_key, ''), coalesce(owner.session_id, '')
		from comments c` + refs.CommentStoreJoins + `
		left join issues issue on issue.key = c.issue_key
		where c.node_kind is null and c.id > $1::uuid and ` + refs.CommentInTheStore + `
		order by c.id
		limit $2
	`

func writeCommentBatch(ctx context.Context, database *store.Store, ids []string, causes []int64) (int64, int64, int64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("begin the comment batch: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
		return 0, 0, 0, err
	}
	write, err := refs.CommentsNamingNoNode(ctx, tx, ids, causes)
	if err != nil {
		return 0, 0, 0, err
	}
	if write.Comments() == 0 {
		return 0, 0, 0, nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		write.Queue(b)
		return nil
	}); err != nil {
		return 0, 0, 0, fmt.Errorf("write the nodes of a comment batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, 0, fmt.Errorf("commit a comment batch: %w", err)
	}
	return int64(write.Comments()), int64(len(write.Nodes)), int64(len(write.Tuples)) + write.BaseAttributes(), nil
}
