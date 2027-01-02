package graphcensus

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func backfillComments(ctx context.Context, database *store.Store) (KindBackfill, error) {
	done, _, err := writeCommentRows(ctx, database, nil)
	if err != nil {
		return done, err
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

func writeCommentRows(ctx context.Context, database *store.Store, budget *int) (done KindBackfill, more bool, err error) {
	done, runs := KindBackfill{Kind: graphstore.KindComment}, fillRuns(budget == nil)
	after := zeroUUID
	for {
		if budget != nil && *budget == 0 {
			left, err := writableCommentLeft(ctx, database, after)
			return done, left, err
		}
		ids, causes, refused, err := readCommentRows(ctx, database, after)
		if err != nil {
			return done, false, err
		}
		if len(ids) == 0 {
			return done, false, nil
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
			rows, nodes, tuples, err := writeCommentBatch(ctx, database, runs, writable, writableCauses)
			if err != nil {
				return done, false, err
			}
			done.Rows += rows
			done.Nodes += nodes
			done.Tuples += tuples
			if budget != nil && rows > 0 {
				*budget--
			}
		}
		if len(ids) < backfillBatch {
			return done, false, nil
		}
	}
}

func writableCommentLeft(ctx context.Context, database *store.Store, after string) (bool, error) {
	for {
		ids, _, refused, err := readCommentRows(ctx, database, after)
		if err != nil || len(ids) == 0 {
			return false, err
		}
		if slices.Contains(refused, false) {
			return true, nil
		}
		if len(ids) < backfillBatch {
			return false, nil
		}
		after = ids[len(ids)-1]
	}
}

func readCommentRows(ctx context.Context, database *store.Store, after string) (ids []string, causes []int64, refused []bool, err error) {
	rows, err := database.Pool.Query(ctx, CommentRowsStatement, after, backfillBatch, graphstore.NoEvent)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the comments naming no node: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var cause int64
		var scope refs.CommentScopeRow
		if err := rows.Scan(append([]any{&id, &cause}, scope.Targets()...)...); err != nil {
			return nil, nil, nil, fmt.Errorf("read a comment naming no node: %w", err)
		}
		_, parties, err := scope.Scope()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read the scope of comment %s: %w", id, err)
		}
		ids, causes, refused = append(ids, id), append(causes, cause), append(refused, partiesRefused(parties))
	}
	return ids, causes, refused, rows.Err()
}

var CommentRowsStatement = `
		select c.id::text,
		       coalesce((
			select e.id from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key)
			      = coalesce(c.issue_key, c.artifact_id::text)
			  and e.type = 'comment.created'
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ), case when c.moved then (
			select e.id from events e
			where e.type in ('message.created', 'message.answered')
			  and e.payload->>'id' = c.id::text
			order by e.id limit 1
		       ) end, $3),
		       ` + refs.CommentScopeColumns + `
		from comments c` + refs.CommentStoreJoins + refs.CommentScopeJoins + `
		where c.node_kind is null and c.node_address is null and c.id > $1::uuid and ` + refs.CommentInTheStore + `
		order by c.id
		limit $2
	`

func writeCommentBatch(ctx context.Context, database *store.Store, runs fillRuns, ids []string, causes []int64) (comments, nodes, tuples int64, err error) {
	batch := make([]commentCause, len(ids))
	for index, id := range ids {
		batch[index] = commentCause{id: id, event: causes[index]}
	}
	split := func(batch []commentCause) (ids []string, causes []int64) {
		for _, comment := range batch {
			ids, causes = append(ids, comment.id), append(causes, comment.event)
		}
		return ids, causes
	}
	err = writeUnderOwners(ctx, database, "comments", runs, batch,
		func(ctx context.Context, tx pgx.Tx, batch []commentCause) error {
			ids, _ := split(batch)
			return refs.LockCommentOwners(ctx, tx, ids)
		},
		func(ctx context.Context, tx pgx.Tx, batch []commentCause) error {
			ids, causes := split(batch)
			write, err := refs.CommentsNamingNoNode(ctx, tx, ids, causes)
			if err != nil || write.Comments() == 0 {
				return err
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				write.Queue(b)
				return nil
			}); err != nil {
				return fmt.Errorf("write the nodes of a comment batch: %w", err)
			}
			comments += int64(write.Comments())
			nodes += int64(len(write.Nodes))
			tuples += int64(len(write.Tuples)) + write.BaseAttributes()
			return nil
		})
	return comments, nodes, tuples, err
}

type commentCause struct {
	id    string
	event int64
}
