package outbox

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	commentRecipientsQuery      = recipients.Recipients("$1::uuid[]")
	primaryDocumentAuthorsQuery = recipients.PrimaryDocumentAuthors("$1::text[]")
)

type threadRecipient struct {
	sessionID  string
	fromThread bool
}

func loadCommentRecipients(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, error) {
	if len(commentIDs) == 0 {
		return map[string][]threadRecipient{}, nil
	}
	return loadThreadRecipients(ctx, db, "load comment recipients", commentRecipientsQuery, commentIDs)
}

func loadPrimaryDocumentAuthors(ctx context.Context, db store.Queryer, issueKeys []string) (map[string][]string, error) {
	if len(issueKeys) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load primary document authors", primaryDocumentAuthorsQuery, issueKeys)
}

func loadKeyedSessions(ctx context.Context, db store.Queryer, what, query string, keys []string) (map[string][]string, error) {
	rows, err := db.Query(ctx, query, keys)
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

func loadThreadRecipients(ctx context.Context, db store.Queryer, what, query string, keys []string) (map[string][]threadRecipient, error) {
	rows, err := db.Query(ctx, query, keys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	threads := map[string][]threadRecipient{}
	var key, sessionID string
	var how pgtype.DriverBytes
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID, &how}, func() error {
		threads[key] = append(threads[key], threadRecipient{sessionID: sessionID, fromThread: string(how) != recipients.HowDocument})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return threads, nil
}

func takesPrimaryAuthors(event model.Event, routing routing) bool {
	return recipients.TellsSpecCredits(event.Type, event.Notify, event.IssueKey != nil) &&
		recipients.ReachesSpecCredits(routing.route, routing.claimant)
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	return claimant != "" && recipients.TellsClaimant(event.Type, event.Actor.Kind, event.IssueKey != nil)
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
