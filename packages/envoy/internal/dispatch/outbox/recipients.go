package outbox

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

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
