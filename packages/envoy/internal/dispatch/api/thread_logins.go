package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func commentThread(comment model.Comment) string {
	switch {
	case comment.AskID != nil:
		return *comment.AskID
	case comment.ReplyTo != nil:
		return *comment.ReplyTo
	}
	return comment.ID
}

func commentThreadLogins(ctx context.Context, tx pgx.Tx, comment model.Comment) ([]string, error) {
	return events.ThreadLogins(ctx, tx, commentThread(comment))
}

func messageThreadRoot(ctx context.Context, tx pgx.Tx, messageID string, inReplyTo *string) (string, error) {
	if inReplyTo == nil {
		return messageID, nil
	}
	var root string
	if err := tx.QueryRow(ctx, messageThreadCTE+`
		select id::text from thread where in_reply_to is null
	`, *inReplyTo).Scan(&root); err != nil {
		return "", fmt.Errorf("find the thread root of message %s: %w", messageID, err)
	}
	return root, nil
}

func messageThreadLogins(ctx context.Context, tx pgx.Tx, message model.Message) ([]string, error) {
	if message.IssueKey == nil {
		return directThreadLogins(ctx, tx, message)
	}
	root, err := messageThreadRoot(ctx, tx, message.ID, message.InReplyTo)
	if err != nil {
		return nil, err
	}
	return events.ThreadLogins(ctx, tx, root)
}

func directThreadLogins(ctx context.Context, tx pgx.Tx, message model.Message) ([]string, error) {
	kind, id := message.Author.Kind, message.Author.ID
	if message.InReplyTo != nil {
		if err := tx.QueryRow(ctx, messageThreadCTE+`
			select coalesce(m.author ->> 'kind', ''), coalesce(m.author ->> 'id', '')
			from messages m join thread t on t.id = m.id
			where t.in_reply_to is null
		`, *message.InReplyTo).Scan(&kind, &id); err != nil {
			return nil, fmt.Errorf("find the thread root's author of message %s: %w", message.ID, err)
		}
	}
	return starterLogins(kind, id), nil
}

func starterLogins(kind, id string) []string {
	login := model.CanonicalLogin(id)
	if kind != "user" || login == "" {
		return []string{}
	}
	return []string{login}
}
