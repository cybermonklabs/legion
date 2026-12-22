package api

import (
	"context"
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
// thread (commentThread). tx must hold the comment's insert.
func commentThreadLogins(ctx context.Context, tx pgx.Tx, comment model.Comment) ([]string, error) {
	return events.ThreadLogins(ctx, tx, commentThread(comment))
}
