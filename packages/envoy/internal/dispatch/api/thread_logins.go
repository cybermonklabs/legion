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

func directThreadLogins(root model.Actor) []string {
	if root.Kind != "user" {
		return []string{}
	}
	return movedLogins(nil, root.ID)
}
