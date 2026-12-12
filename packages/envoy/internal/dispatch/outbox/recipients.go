package outbox

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// threadRecipient is one session a person's reply reaches by the reply's thread
// (threadreach.RecipientsQuery): fromThread is whether the thread itself names it, a writer there or
// an explicit follower, rather than a credit of its document alone (threadreach.HowDocument).
type threadRecipient struct {
	sessionID  string
	fromThread bool
}

// loadCommentRecipients reads, in one query for a whole batch (or for half of a refused one's ids,
// when loadRecipients runs it again in halves), the sessions a person's reply under each comment
// of commentIDs reaches on their own topics, keyed by that comment's id
// (threadreach.RecipientsQuery). commentIDs are canonical uuids (validIDs): a reply_to that is no
// uuid names no comment and is never read. They are every session that wrote a comment in the
// comment's thread (its root first, then each reply in the order it was written), then every
// session the thread's document credits (threadreach.DocumentCreditsSQL; none when the thread is
// on no document), then every session that follows the thread and is neither, each once and marked
// fromThread unless the thread's document alone credits it.
// A session that left the thread is read all the same and left out by the caller (threadLeave). A
// session the thread's document credits alone is left out by the caller where the comment is a
// person's on an issue a session claims (addAuthorRoutes), by the rule takesClaimantRoute states.
// People are left out, since a person has no Envoy topic. A comment that has no row has no entry.
// The actor and the sessions the reply's mentions reach are skipped by the caller too.
//
// A comment whose walk the depth bound cut (walkCommentThreads) is logged, one line naming it and
// the bound: the reply then reaches only the sessions the walk found inside the bound, and the
// log is the one place that says so.
func loadCommentRecipients(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, error) {
	if len(commentIDs) == 0 {
		return map[string][]threadRecipient{}, nil
	}
	recipients, cut, err := walkCommentThreads(ctx, db, commentIDs)
	if err != nil {
		return nil, err
	}
	for _, comment := range cut {
		slog.Warn("dispatch outbox: the comment thread walk stopped at its depth bound, so a reply under the comment reaches only the sessions the walk found inside it",
			"comment", comment, "depth", threadreach.MaxDepth)
	}
	return recipients, nil
}

// walkCommentThreads runs threadreach.RecipientsQuery over commentIDs, one statement for a whole
// batch, and answers each comment's recipients in the order of their rows, and the comments whose
// walk the depth bound cut, in the order of their ids. A cut comment's recipients are those the
// walk reached inside the bound.
func walkCommentThreads(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, []string, error) {
	rows, err := db.Query(ctx, threadreach.RecipientsQuery, commentIDs, threadreach.MaxDepth)
	if err != nil {
		return nil, nil, fmt.Errorf("load comment recipients: %w", err)
	}
	recipients := map[string][]threadRecipient{}
	var cut []string
	var key string
	var sessionID pgtype.Text
	// how is read as the driver's bytes, which no row copies into a string of its own: the
	// comparison below is all this read needs of it.
	var how pgtype.DriverBytes
	var stopped bool
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID, &how, &stopped}, func() error {
		if stopped {
			cut = append(cut, key)
			return nil
		}
		recipients[key] = append(recipients[key], threadRecipient{sessionID: sessionID.String, fromThread: string(how) != threadreach.HowDocument})
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("load comment recipients: %w", err)
	}
	return recipients, cut, nil
}

// loadPrimaryDocumentAuthors reads, in one query for a whole batch, the sessions the primary
// document of each issue of issueKeys credits (threadreach.PrimaryDocumentAuthorsQuery, which the
// API's list of a thread's followers reads too), keyed by the issue's key: its creator first,
// then each version's authors, each once. People, and session credits with no id, are left out
// (threadreach.SessionCreditSQL). An issue with no primary document, or with no row, has no entry.
func loadPrimaryDocumentAuthors(ctx context.Context, db store.Queryer, issueKeys []string) (map[string][]string, error) {
	if len(issueKeys) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load primary document authors", threadreach.PrimaryDocumentAuthorsQuery, issueKeys)
}

// loadKeyedSessions runs query, one statement for a whole batch whose every row is a key and a
// session id, and returns each key's sessions in the order of its rows. what names the load in its
// error. It reads the two recipient reads whose rows carry no mark beside the session; the
// comment recipients' rows also say where the walk found each session, and whether the walk was
// cut (walkCommentThreads).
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

// takesPrimaryAuthors reports whether a person's comment event reaches the sessions of its issue's
// primary document (addPrimaryDocumentAuthors): it is a comment.created, a comment.edited or a
// comment.deleted, it notifies (only a person's comment does, events.Broker.Notify), it names an
// issue, and that issue has no route and no session claimant (routing), either of which hears it
// in their place (threadreach.ReachesSpecCredits, which the API's list of a thread's followers
// asks too). The comment's thread does not matter.
func takesPrimaryAuthors(event model.Event, routing routing) bool {
	kind := event.Type
	if !event.Notify || (kind != "comment.created" && kind != "comment.edited" && kind != "comment.deleted") {
		return false
	}
	return event.IssueKey != nil && threadreach.ReachesSpecCredits(routing.route, routing.claimant)
}

// takesClaimantRoute reports whether an event reaches the session that holds its issue's claim on
// that session's own topic (addClaimantRoute): it names an issue, its actor is a person, the
// batch read a session claimant, and its type is one of the answers, comments and messages a
// claimant is told about. addAuthorRoutes reads the same predicate for its claimed test, so the
// credits of a document are left out exactly where the claimant was added: the credits of a
// document are
// not a second reason to deliver what that claimant already hears on its own topic. This is
// where that rule is decided, and its one statement among this package's reads; the places that
// apply it point here.
func takesClaimantRoute(event model.Event, claimant string) bool {
	// A project document's event names no issue, so there is no claim to read.
	if event.IssueKey == nil || event.Actor.Kind != "user" || claimant == "" {
		return false
	}
	switch event.Type {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted":
		return true
	}
	return false
}

// recipientFilter keeps, of the sessions one route of an event reaches on their own topics, each
// one once, and none that is the event's actor (R3's own-event rule). Whether a session is left to
// its own mention of a new comment is the destination build's own rule, asked of the comment's
// attempt rows where every copy bound for a session's own topic asks it
// (destinations.addSession, destinations.leftToMention). addAuthorRoutes,
// addPrimaryDocumentAuthors and the sessions a comment's mentions name (eventDestinations) all
// filter through this.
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
