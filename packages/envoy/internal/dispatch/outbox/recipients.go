package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// lookupPathRecipients is the rows of event_recipients that the record of an event an older build
// wrote with no rows (an unmarked event) adds, one for each destination of its list with a reason
// that the event reached: one an earlier batch reached (pendingEvent.destinations, its
// published_destinations) or this batch did (outcome.reached, which settleEvent set). A row
// records a copy that reached its addressee, so a session's full read lists the event from the
// row's write: a send that failed, was held back or waits on a mention writes no row of its
// addressee until a later batch reaches it, and a destination NATS refused for good never does.
func lookupPathRecipients(event *batchEvent) []eventRecipient {
	if event.marked {
		return nil
	}
	var rows []eventRecipient
	for index, dest := range event.destinationsOf {
		if dest.intent != nil || dest.reason == "" {
			continue
		}
		if !slices.Contains(event.destinations, dest.subject) && !slices.Contains(event.outcome.reached, dest.subject) {
			continue
		}
		row := eventRecipient{Kind: model.RecipientKindRole, Addressee: dest.role, Reason: dest.reason, Place: index + 1}
		if dest.role == "" {
			session, ok := strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix)
			if !ok {
				continue
			}
			row.Kind, row.Addressee = model.RecipientKindSession, session
		}
		// Envoy's bound on a session id keeps every session row inside event_recipients_session's
		// entry limit, so no row fails the batch's one record statement (recipients.Statement says
		// why); a role that model.MaxRoleSubjectBytes holds back is no destination at all (addRole).
		if row.Kind == model.RecipientKindSession && len(row.Addressee) > native.NativeSessionIDMaxBytes {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// Role rows name roles, not holders; resolveRoleHolders chooses the holder at delivery.
func (d *destinations) addRecipients(event model.Event, rows []eventRecipient) {
	for _, row := range rows {
		label, id := recipientLabels[row.Reason], row.Addressee
		if (row.Kind == model.RecipientKindRole && row.Reason != model.RecipientReasonController) || row.Reason == model.RecipientReasonRoute {
			id = row.Kind + ":" + row.Addressee
		}
		if row.Reason == model.RecipientReasonRoute && !d.hasIntents && suppressesCurrentRoute(event.Payload, &id, d) {
			continue
		}
		switch {
		case row.Kind == model.RecipientKindRole:
			d.addRole(row.Addressee, label, id, row.Reason)
		case row.Reason == model.RecipientReasonRoute || row.Reason == model.RecipientReasonClaimant:
			d.addWorkingSession(row.Addressee, label, id, row.Reason)
		default:
			d.addSession(row.Addressee, label, id, row.Reason)
		}
	}
}

// Rows record no arm, so credits cannot distinguish primary-document and author-route labels.
var recipientLabels = map[string]string{
	model.RecipientReasonRoute:            "publish route",
	model.RecipientReasonClaimant:         "publish claimant route to",
	model.RecipientReasonCredit:           "publish author route to",
	model.RecipientReasonAuthor:           "publish author route to",
	model.RecipientReasonFollower:         "publish follower route to",
	model.RecipientReasonAnswerParty:      "publish answer party route to",
	model.RecipientReasonPreviousClaimant: "publish claim change to",
	model.RecipientReasonController:       "controller feed",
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
