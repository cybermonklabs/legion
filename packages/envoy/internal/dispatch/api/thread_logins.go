package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// movedLogins adds to logins the canonical login of each person a write moved an Inbox row
// between, sorted and without a duplicate; naming the same person twice names them once. Each
// person is resolved before it reaches here, so none is nobody: every question reaches a person
// (askedOfPersonExpression). The result is never nil, so an event that moved nobody's rows says
// so as [] rather than leaving the field out.
func movedLogins(logins []string, moved ...string) []string {
	if logins == nil {
		logins = []string{}
	}
	for _, person := range moved {
		login := model.CanonicalLogin(person)
		if login == "" || slices.Contains(logins, login) {
			continue
		}
		logins = append(logins, login)
	}
	slices.Sort(logins)
	return logins
}

// commentThread is the thread the user_threads trigger files comment under (0095's
// user_threads_comment): its ask, else the root it replies to, else the comment itself.
func commentThread(comment model.Comment) string {
	switch {
	case comment.AskID != nil:
		return *comment.AskID
	case comment.ReplyTo != nil:
		return *comment.ReplyTo
	}
	return comment.ID
}

// commentThreadLogins is a written comment's thread_logins: the logins with a Replies row on its
// thread (commentThread), and for a post of no issue and no document, which keeps no such row,
// directThreadLogins of its conversation's root. tx must hold the comment's insert.
func commentThreadLogins(ctx context.Context, tx pgx.Tx, comment model.Comment) ([]string, error) {
	if comment.IssueKey != nil || comment.ArtifactID != nil {
		return events.ThreadLogins(ctx, tx, commentThread(comment))
	}
	if comment.ReplyTo == nil {
		return directThreadLogins(comment.Author), nil
	}
	var root model.Actor
	if err := tx.QueryRow(ctx, `select author from comments where id = $1`, *comment.ReplyTo).Scan(&root); err != nil {
		return nil, fmt.Errorf("read the author of conversation root %s: %w", *comment.ReplyTo, err)
	}
	return directThreadLogins(root), nil
}

// directThreadLogins is the thread_logins of a post of a conversation with no issue and no
// document, whose root root wrote: its Inbox row is the Agent row of the person who opened it, so
// it names that person's canonical login, and nobody where a session opened it.
func directThreadLogins(root model.Actor) []string {
	if root.Kind != "user" {
		return []string{}
	}
	return movedLogins(nil, root.ID)
}
