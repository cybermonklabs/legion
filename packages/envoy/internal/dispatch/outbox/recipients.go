package outbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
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
	tells, unrouted := recipients.TellsSpecCredits(ruledEvent(event))
	return tells && (!unrouted || recipients.ReachesSpecCredits(routing.route, routing.claimant))
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	return claimant != "" && recipients.TellsClaimant(ruledEvent(event))
}

func ruledEvent(event model.Event) recipients.Event {
	var payload recipients.Payload
	if opened, err := model.AskOpened.Payload(event); err == nil {
		payload.Under, payload.AskedOf = opened.Under, textOf(opened.AskedOf)
		payload.WithdrawsAnswer = opened.WithdrawnAnswer != nil
	}
	return recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: payload,
	}
}

func (d Deps) recipientsOf(event *batchEvent) []eventRecipient {
	rows := d.lookupPathRecipients(event)
	for _, tried := range d.roleTries(event) {
		index := slices.IndexFunc(rows, func(row eventRecipient) bool {
			return row.Kind == tried.Kind && row.Addressee == tried.Addressee
		})
		if index < 0 {
			rows = append(rows, tried)
			continue
		}
		rows[index].try, rows[index].holder = tried.try, tried.holder
	}
	return rows
}

// lookupPathRecipients is the rows of event_recipients that the record of an event with no mark
// adds for its list's destinations with a reason: one for each role, whether the event reached it or
// not, and one for each session that the event reached: one an earlier
// batch reached (pendingEvent.destinations, its published_destinations) or this batch did
// (outcome.reached, which settleEvent set). A session's row
// records a copy that reached it, so its full read lists the event from the
// row's write. Evidence from a fast batch alone needs the batch's live take; a persisted or
// single-acknowledged subject of the same addressee does not.
// A send that failed, was held back or waits on a mention writes no row of its session until
// a later batch reaches it, and a destination NATS refused for good never does.
//
// A session past native.NativeSessionIDMaxBytes, Envoy's bound on a session id, gets no row, so
// every session row stays inside event_recipients_session's entry limit and none fails the batch's
// one record statement (recipients.Statement says why). The batch that reached it names it in the
// log.
func (d Deps) lookupPathRecipients(event *batchEvent) []eventRecipient {
	if event.marked {
		return nil
	}
	reachedByBatchAlone := event.reachedByBatchAlone()
	var rows []eventRecipient
	for index, dest := range event.destinationsOf {
		if dest.intent != nil || dest.reason == "" {
			continue
		}
		recorded := reachedAddressee(event.destinations, dest)
		if dest.role == "" && !recorded && !reachedAddressee(event.outcome.reached, dest) {
			continue
		}
		row := eventRecipient{Kind: model.RecipientKindRole, Addressee: dest.role, Reason: dest.reason, Follows: dest.followsThread,
			Place: index + 1, Batched: reachedByBatchAlone(dest)}
		if dest.role == "" {
			session, ok := subjectnames.AgentSession(dest.subject)
			if !ok {
				continue
			}
			row.Kind, row.Addressee = model.RecipientKindSession, session
		}
		if row.Kind == model.RecipientKindSession && len(row.Addressee) > native.NativeSessionIDMaxBytes {
			if !recorded {
				d.log().Warn("dispatch outbox: a session id is past Envoy's bound, so the event has no row for the session it reached",
					"event_id", event.event.ID, "reason", row.Reason, "bytes", len(row.Addressee))
			}
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// reachedByBatchAlone returns the function that reports whether only the fast batch reached a
// destination of e. Call it for the event, not once for each recipient: it goes through the event's
// subjects, and the whole batch waits for the event's rows.
func (e *batchEvent) reachedByBatchAlone() func(dest destination) bool {
	batched := make(map[string]bool, len(e.outcome.batched))
	for _, subject := range e.outcome.batched {
		batched[subject] = true
	}
	outside := slices.DeleteFunc(slices.Clone(e.outcome.reached), func(subject string) bool { return batched[subject] })
	return func(dest destination) bool {
		return reachedAddressee(e.outcome.batched, dest) && !reachedAddressee(e.destinations, dest) && !reachedAddressee(outside, dest)
	}
}

// reachedAddressee reports whether subjects hold a form of dest's own subject (subjectnames.OldForm)
// or, where dest is a session, another subject of that session (subjectnames.SessionOfSubject): the
// build that recorded a copy can have sent it on another form than this one selects.
func reachedAddressee(subjects []string, dest destination) bool {
	if slices.Contains(subjects, dest.subject) {
		return true
	}
	own := subjectnames.OldForm(dest.subject)
	if slices.ContainsFunc(subjects, func(subject string) bool { return subjectnames.OldForm(subject) == own }) {
		return true
	}
	session, ok := subjectnames.AgentSession(dest.subject)
	return ok && slices.ContainsFunc(subjects, func(subject string) bool {
		named, ok := subjectnames.SessionOfSubject(subject)
		return ok && named == session
	})
}

func insertRecipientRows(rowsOfEvents string) string {
	return `insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread)
		select e.id, r.kind, r.addressee, r.reason, r.place, ` + model.PersonWordsSQL("e") + `, false, e.created_at, r.follows_thread
		from ` + rowsOfEvents + `
		order by e.id, r.kind, r.addressee
		on conflict (event_id, addressee_kind, md5(addressee)) do nothing`
}

type unrecordedCopy struct {
	kind, subject, reason, copied string
}

func unrecordedCopies(event *batchEvent) []unrecordedCopy {
	if !model.PersonWordsEvent(event.event.Actor.Kind, event.event.Type) {
		return nil
	}
	var copies []unrecordedCopy
	for _, dest := range event.destinationsOf {
		if len(dest.subject) <= model.MaxRecordedSubjectBytes || !slices.Contains(event.outcome.reached, dest.subject) {
			continue
		}
		left := unrecordedCopy{kind: model.RecipientKindSession, subject: dest.subject, reason: dest.reason, copied: "sent"}
		if dest.role != "" {
			left.kind = model.RecipientKindRole
		}
		if dest.forward != nil && dest.forward.skip != "" {
			left.copied = "not sent: " + dest.forward.skip
		} else if dest.forward != nil && (dest.forward.keptFor != "" || dest.forward.storedByRoleService()) {
			left.copied = "kept for the role's next holder"
		}
		copies = append(copies, left)
	}
	return copies
}

// Role rows name roles, not holders; resolveRoleHolders chooses the holder at delivery.
func (d *destinations) addRecipients(event model.Event, rows []eventRecipient) {
	comment, _ := commentOf(event)
	for _, row := range rows {
		label, id := recipientLabels[row.Reason], row.Addressee
		if (row.Kind == model.RecipientKindRole && row.Reason != model.RecipientReasonController) || row.Reason == model.RecipientReasonRoute {
			id = row.Kind + ":" + row.Addressee
		}
		added := len(d.list)
		if row.Kind == model.RecipientKindRole {
			d.addRole(row.Addressee, label, id, row.Reason)
		} else {
			d.addDirectSession(row.Addressee, label, id, row.Reason)
		}
		if len(d.list) > added {
			d.list[added].followsThread = row.Follows
			if row.Undecided && comment.ID != "" {
				d.list[added].undecided, d.list[added].postIntentComment = true, comment.ID
			}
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
	model.RecipientReasonCheckInChange:    "publish check-in change to",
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
