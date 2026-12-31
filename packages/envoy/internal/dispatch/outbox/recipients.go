package outbox

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type threadRecipient struct {
	sessionID  string
	fromThread bool
}

func loadCommentRecipients(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, error) {
	if len(commentIDs) == 0 {
		return map[string][]threadRecipient{}, nil
	}
	return loadThreadRecipients(ctx, db, "load comment recipients", threadreach.RecipientsQuery, commentIDs, threadreach.MaxDepth)
}

func loadPrimaryDocumentAuthors(ctx context.Context, db store.Queryer, issueKeys []string) (map[string][]string, error) {
	if len(issueKeys) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load primary document authors", threadreach.PrimaryDocumentAuthorsQuery, issueKeys)
}

func loadKeyedSessions(ctx context.Context, db store.Queryer, what, query string, args ...any) (map[string][]string, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	sessions := map[string][]string{}
	var key, sessionID string
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID}, func() error {
		sessions[key] = append(sessions[key], sessionID)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return sessions, nil
}

func loadThreadRecipients(ctx context.Context, db store.Queryer, what, query string, args ...any) (map[string][]threadRecipient, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	recipients := map[string][]threadRecipient{}
	var key, sessionID string
	var how pgtype.DriverBytes
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID, &how}, func() error {
		recipients[key] = append(recipients[key], threadRecipient{sessionID: sessionID, fromThread: string(how) != threadreach.HowDocument})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return recipients, nil
}

func takesPrimaryAuthors(event model.Event, routing routing) bool {
	kind := event.Type
	if kind == model.NodeChangedEventType {
		return event.Notify && event.IssueKey != nil
	}
	if !event.Notify || (kind != "comment.created" && kind != "comment.edited" && kind != "comment.deleted" && kind != model.NodeChangedEventType && !asksAgents(event)) {
		return false
	}
	return event.IssueKey != nil && threadreach.ReachesSpecCredits(routing.route, routing.claimant)
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	if event.IssueKey == nil || event.Actor.Kind != "user" || claimant == "" {
		return false
	}
	if event.Type == model.NodeChangedEventType {
		return event.Notify
	}
	switch event.Type {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted",
		model.NodeChangedEventType:
		return true
	}
	return asksAgents(event)
}

func asksAgents(event model.Event) bool {
	if event.Type != model.AskOpened.Type() || event.Actor.Kind != "user" {
		return false
	}
	opened, err := model.AskOpened.Payload(event)
	return err == nil && opened.Under != "" && textOf(opened.AskedOf) == ""
}

type recipientFilter struct {
	actor model.Actor
	seen  map[string]bool
}

func newRecipientFilter(event model.Event) *recipientFilter {
	return &recipientFilter{actor: event.Actor, seen: map[string]bool{}}
}

func (f *recipientFilter) keep(sessionID string) bool {
	if f.seen[sessionID] || f.actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return false
	}
	f.seen[sessionID] = true
	return true
}
