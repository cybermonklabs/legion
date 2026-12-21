package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// postSystemMessage posts message as a comment on its issue under its own id, written by actor, a
// system actor of Dispatch's own (Background.PostSystemMessage), and answers the comment's id. It
// is the write by which an issue write leaves a comment (queueIssueCommentAs), under the issue's
// owner lock, so the comment, its blocks, its references and its comment.created event are written
// as every comment an issue write leaves is. A system actor's event notifies nobody
// (events.Broker.Notify), so the comment wakes no route, the issue's role among them: it is read on
// the issue, in its history, and by the sessions that follow the issue's topic. An actor of any
// other kind is refused, since this write checks no credential: a person or a session posts
// through a route.
//
// The caller names the id, so a post made again - by a process that died between the post and its
// own record of it, or by two processes at once - writes no second comment: a comment already
// stored under that id by this actor on this issue is answered as posted, whether this call found
// it first or lost the insert to it. One stored under that id by anyone else, or on another issue,
// is refused.
func (s *server) postSystemMessage(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
	if actor.Kind != "system" || actor.ID == "" {
		return "", fmt.Errorf("a system message's author must be a system actor, not %q %q", actor.Kind, actor.ID)
	}
	if message.ID == "" {
		return "", errors.New("a system message needs the id it is stored under")
	}
	if posted, err := s.systemCommentPosted(ctx, actor, message); err != nil || posted {
		return message.ID, err
	}
	err := s.writeSystemComment(poolguard.WithTransactionTracking(ctx), actor, message)
	if isUniqueViolation(err) {
		if posted, readErr := s.systemCommentPosted(ctx, actor, message); readErr != nil || posted {
			return message.ID, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("post a comment on %s: %w", message.IssueKey, err)
	}
	return message.ID, nil
}

// writeSystemComment writes message as actor's comment on its issue under the message's id, in a
// transaction of its own that holds the issue's owner lock, and publishes its event.
func (s *server) writeSystemComment(ctx context.Context, actor model.Actor, message model.SystemMessage) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := s.lockIssue(ctx, tx, message.IssueKey); err != nil {
		return err
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	created, stored, err := s.queueIssueCommentAs(ctx, tx, ledger, message.ID, message.IssueKey, actor, message.Body)
	if err != nil {
		return err
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, appendedEvents(created)...)
	s.storeBodyDisplayTrees(ctx, message.ID, stored)
	return nil
}

// systemCommentPosted reports whether actor already posted message, by its id, on its issue, and
// refuses a comment under that id that is not that post.
func (s *server) systemCommentPosted(ctx context.Context, actor model.Actor, message model.SystemMessage) (bool, error) {
	var issue *string
	var kind, id string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select issue_key, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', '') from comments where id = $1::uuid
	`, message.ID).Scan(&issue, &kind, &id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read comment %s: %w", message.ID, err)
	case issue == nil || *issue != message.IssueKey || kind != actor.Kind || id != actor.ID:
		return false, fmt.Errorf("comment %s is not %s's post on %s", message.ID, actor.ID, message.IssueKey)
	}
	return true, nil
}
