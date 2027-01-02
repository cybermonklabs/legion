package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CommentStoreJoins = `
		left join artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
		left join artifacts owner on owner.id = c.artifact_id`

const CommentScopeJoins = `
		left join issues issue on issue.key = c.issue_key
		left join comments head on head.id = c.reply_to`

const CommentScopeColumns = `coalesce(issue.project_key, owner.project_key, ''), coalesce(owner.session_id, ''),
		       coalesce(c.direct_session_id, ''), coalesce(head.author, c.author)`

type CommentScopeRow struct {
	project, fileSession, directSession string
	head                                []byte
}

func (r *CommentScopeRow) Targets() []any {
	return []any{&r.project, &r.fileSession, &r.directSession, &r.head}
}

func (r CommentScopeRow) Scope() (string, []string, error) {
	var head model.Actor
	if err := json.Unmarshal(r.head, &head); err != nil {
		return "", nil, fmt.Errorf("read the author of a comment's thread head: %w", err)
	}
	project, parties := graphstore.CommentScope(r.project, r.fileSession, r.directSession, head)
	return project, parties, nil
}

// LockCommentOwnersWithin is LockCommentOwners with bound for every lock together. The server ends the
// statement that waits past it, and the error is a store.ErrLockBound.
func LockCommentOwnersWithin(ctx context.Context, tx pgx.Tx, ids []string, bound time.Duration) error {
	deadline := time.Now().Add(bound)
	left := func() error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(deadline))); err != nil {
			return fmt.Errorf("bound the locks of %d comments: %w", len(ids), err)
		}
		return nil
	}
	if err := lockCommentOwners(ctx, tx, ids, left); err != nil {
		return store.PastLockBound(ctx, err)
	}
	if _, err := tx.Exec(ctx, `set local statement_timeout to default`); err != nil {
		return fmt.Errorf("lift the bound of the locks of %d comments: %w", len(ids), err)
	}
	return nil
}

func LockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string) error {
	return lockCommentOwners(ctx, tx, ids, func() error { return nil })
}

func lockCommentOwners(ctx context.Context, tx pgx.Tx, ids []string, beforeLock func() error) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select distinct issue_key, artifact_id::text, direct_session_id from comments where id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	var owners []store.Owner
	var sessions []string
	for rows.Next() {
		var issueKey, artifactID, session *string
		if err := rows.Scan(&issueKey, &artifactID, &session); err != nil {
			rows.Close()
			return fmt.Errorf("read the owner of a comment: %w", err)
		}
		if owner := store.OwnerOf(issueKey, artifactID); owner != nil {
			owners = append(owners, *owner)
		}
		if session != nil {
			sessions = append(sessions, *session)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the owners of %d comments: %w", len(ids), err)
	}
	if err := beforeLock(); err != nil {
		return err
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock comments %v: %w", ids, err)
	}
	if err := beforeLock(); err != nil {
		return err
	}
	if _, err := store.LockRows(ctx, tx, `
		select 1 from comments
		where id = any($1::uuid[]) and issue_key is null and artifact_id is null
		order by reply_to is null, id for no key update
	`, ids); err != nil {
		return fmt.Errorf("lock comments %v owned by sessions %v: %w", ids, sessions, err)
	}
	return nil
}
