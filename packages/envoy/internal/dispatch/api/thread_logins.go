package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
	seed := message.ID
	if message.InReplyTo != nil {
		seed = *message.InReplyTo
	}
	rows, err := tx.Query(ctx, messageThreadCTE+`
		select distinct party
		from messages m cross join lateral unnest(
			coalesce(m.parties, '{}'::text[]) ||
			array[case when m.writer_person <> '' then 'person:' || m.writer_person end,
			      case when m.author->>'kind' = 'user' then 'person:' || (m.author->>'id') end]
		) party
		where (m.id = $2::uuid or m.id in (select id from thread where in_reply_to is null))
		  and party like 'person:%'
		order by party
	`, seed, message.ID)
	if err != nil {
		return nil, fmt.Errorf("read the direct conversation's person parties: %w", err)
	}
	parties, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	logins := make([]string, 0, len(parties))
	for _, party := range parties {
		if login, person := strings.CutPrefix(party, "person:"); person {
			logins = append(logins, model.CanonicalLogin(login))
		}
	}
	return logins, nil
}
