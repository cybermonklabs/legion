package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
)

// errIntentCopyWaits is what a copy of an event whose comment has delivery intents answers while
// one of those mentions is still pending for the session that copy is bound for
// (decidePostIntentCopy). Its send makes no call at all: sendChains reads this error as the
// sendState waiting, which settleEvent settles blocked, counting no attempt, and the copy is
// decided again on the next try, when the mention has settled. It is an error of the relay's
// own, never a bus.* sentinel.
var errIntentCopyWaits = intentRetryError{text: "the comment's mention intent is still pending"}

// decidePostIntentCopy evaluates D4's mention rule for a copy of an event whose comment has
// delivery intents, right before that copy is sent on the chain behind its mention intent(s).
// targets are the targets of that event's own intents - the mentions this event carries, and no
// other of the comment, so an edit that adds one decides on that one alone - and sessionID the
// session the copy is bound for. It reads those mentions' attempts as they stand after the
// intent(s) on this chain have settled, a pending one that a later attempt delivered as failed
// (intentAttemptStateSQL). It leaves out each one that waits for the later release
// (model.MentionLeftToLaterReleaseSQL), which can still fail, and each taken attempt of a role that
// names no session: Envoy keeps it for the role's next holder, so it reached nobody yet. Where the
// role service keeps one for a role that sessionID holds now, and sessionID takes its mode, it returns
// skip = true: that mention comes to sessionID (keptMentionComesTo).
//   - if any attempt of one of them ended sent or queued naming sessionID, returns skip = true
//     (the session already got the comment through the mention);
//   - if one of them is still pending for sessionID and the relay's to send before this copy
//     (copyWaitsForIntentAttempt) - an attempt naming it, or one of a role that this session may
//     hold, where it names nobody or goes through the role service - returns errIntentCopyWaits, so
//     the copy waits for the mention's outcome rather than going under the event's own key;
//   - if an attempt of a role's mention of this event (intentCopyAttempt.ofEvent) had a try whose answer was lost
//     (mayHaveArrived), returns that mention's key, whichever session the attempt names now, and of
//     several the key of the one that sessionID most likely has (settledMention.beats);
//   - if, of the attempts it read that are of this event, the newest for one of those
//     mentions failed - one naming sessionID, one of a session:<sessionID> target, or one of a role
//     that names no session - returns the key under which sessionID got that mention
//     (mentionAttempt.heldKey) as dedupeKey, so a host that already holds the mention drops the copy;
//   - otherwise returns skip = false, dedupeKey = "" (the copy goes under the event's own key).
//
// A copy no mention of the event can name reads nothing at all (intentCopyTargets): the read
// takes the pool's one-statement-at-a-time lock, which holds up this batch's other sends and the
// statements of the batches running beside it, and on an issue with N followers all but one or
// two of those reads could match no row.
func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID string, eventID int64, sessionID string, targets, lostIntents []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	attempts, err := deps.copyAttempts(ctx, commentID, eventID, lostIntents, func(read intentCopyAttempt) bool {
		return slices.Contains(named, read.target)
	})
	if err != nil {
		return false, "", err
	}
	taken, pending := false, false
	var lost settledMention
	for _, read := range attempts {
		comes, err := keptMentionComesTo(ctx, deps, read, sessionID)
		taken, pending = taken || comes, pending || err != nil
		if read.mayHaveArrived && read.ofEvent {
			lost = lost.orBetter(read.settledFor(sessionID, mentionLost))
		}
		if read.state == model.DeliveryStatePending && copyWaitsForIntentAttempt(ctx, deps, read, sessionID) {
			pending = true
		}
		if model.DeliveryTaken(read.state) && read.canName(sessionID) {
			taken = true
		}
	}
	failed := failedMentionOf(sessionID, attempts)
	switch {
	case taken:
		return true, "", nil
	case pending:
		return false, "", errIntentCopyWaits
	case lost.target != "":
		return false, lost.heldKey(deps, commentID, sessionID), nil
	case failed.target != "":
		return false, failed.heldKey(deps, commentID, sessionID), nil
	}
	return false, "", nil
}

func failedMentionOf(sessionID string, attempts []intentCopyAttempt) settledMention {
	var failed settledMention
	seenOfEvent := map[string]bool{}
	for _, read := range attempts {
		if !read.ofEvent || seenOfEvent[read.target] || !read.canName(sessionID) {
			continue
		}
		seenOfEvent[read.target] = true
		if read.state == model.DeliveryStateFailed {
			failed = failed.orBetter(read.settledFor(sessionID, mentionFailed))
		}
	}
	return failed
}

// decideUndecidedCopy decides the copy that keepsForMention kept for sessionID undecided, by every attempt
// of the comment's mentions that is of event eventID or an earlier one: skip where one reached the session, or
// is kept for a role and comes to it (keptMentionComesTo), and errIntentCopyWaits where one that is pending may
// still reach it (mayReachSession). Else the copy goes out. It waits for no attempt that a later one replaced, and
// for none that reads abandoned (model.MentionAbandonedSQL), since nothing would end that wait. Attempt 1 of an
// earlier event does hold it: that event goes first on the session's chain.
//
// The session's host may hold a mention of this very event, whose text is the copy's. So the copy goes under the
// key of a role's mention of it whose answer was lost (mayHaveArrived), and else of one that failed
// (failedMentionOf). A pending attempt that names the session, and that the copy does not wait for, counts as
// failed: the relay names the session before it sends, so an earlier try may have landed. A pending attempt that
// names nobody was sent to no session, so it does not take the place of an older one that failed.
//
// Beside a failed attempt of an earlier event the copy goes under the event's own key: under that attempt's key
// the host would drop the edit, whose text is another. A failed attempt that records no event can be an earlier
// one's, so it gives no key either.
func decideUndecidedCopy(
	ctx context.Context, deps Deps, commentID string, eventID int64, sessionID string, lostIntents []string,
) (skip bool, dedupeKey string, err error) {
	attempts, err := deps.copyAttempts(ctx, commentID, eventID, lostIntents, func(read intentCopyAttempt) bool {
		return read.intentEvent == nil || *read.intentEvent <= eventID
	})
	if err != nil {
		return false, "", err
	}
	pending := false
	var lost settledMention
	var missed []intentCopyAttempt
	for _, read := range attempts {
		comes, err := keptMentionComesTo(ctx, deps, read, sessionID)
		if comes || model.DeliveryTaken(read.state) && read.canName(sessionID) {
			return true, "", nil
		}
		pending = pending || err != nil || read.state == model.DeliveryStatePending && read.stands && !read.abandoned &&
			mayReachSession(ctx, deps, read, sessionID)
		if read.mayHaveArrived && read.ofEvent {
			lost = lost.orBetter(read.settledFor(sessionID, mentionLost))
		}
		if read.state == model.DeliveryStatePending && read.sessionID != nil {
			read.state = model.DeliveryStateFailed
		}
		if read.intentEvent != nil && read.state != model.DeliveryStatePending {
			missed = append(missed, read)
		}
	}
	failed := failedMentionOf(sessionID, missed)
	switch {
	case pending:
		return false, "", errIntentCopyWaits
	case lost.target != "":
		return false, lost.heldKey(deps, commentID, sessionID), nil
	case failed.target != "":
		return false, failed.heldKey(deps, commentID, sessionID), nil
	}
	return false, "", nil
}

type mentionAttempt struct {
	target   string
	mode     string
	attempt  int
	dedupeID *string
}

// key is the key the attempt's sends go under: its intent's own, which an older build may have given
// a later attempt without its number. The later release gives the intent of a carried message's
// mention the message's key, under which another text may have reached the session, so that one is
// no key of the mention.
func (a mentionAttempt) key(commentID string) string {
	if a.dedupeID != nil && strings.HasPrefix(*a.dedupeID, commentID+":"+a.target+":") {
		return *a.dedupeID
	}
	return model.CommentMentionIdempotencyKey(commentID, a.target, a.mode, a.attempt)
}

// heldKey is the dedupe key under which sessionID's host holds the attempt's mention. A mention of a
// role goes through the role service without the holder's name, so a holder has it under the key of
// the role's message.
func (a mentionAttempt) heldKey(deps Deps, commentID, sessionID string) string {
	if deps.atService() && strings.HasPrefix(a.target, "role:") {
		return contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: envoybus.PublishDedupePrefix + a.key(commentID)}, sessionID)
	}
	return contracts.AgentSendDedupeKey(sessionID, a.key(commentID))
}

// intentAttemptStateSQL is the state a copy decision reads of the comment_deliveries row named d. A
// pending attempt whose mention a later attempt delivered reads failed. The relay sends it no more,
// and settles attempt 1 only once its event is published, so a copy of that event would wait for it
// until its intent's bound. An earlier send of it may have landed, so the copy goes under its key.
var intentAttemptStateSQL = `case when d.state = 'pending' and ` + model.MentionAttemptDeliveredLaterSQL("d") + ` then 'failed' else d.state end`

const attemptIntentSQL = `delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id
			  and i.target = d.target and i.attempt = d.attempt`

// mentionAttempts are the attempts of comments' mentions by the comment's id, each target's newest first.
type mentionAttempts map[string][]intentCopyAttempt

var mentionAttemptsSQL = `
			select d.comment_id::text, d.target, coalesce(m.delivery, d.delivery), d.delivery, d.attempt, i.dedupe_id, i.event_id,
			       ` + intentAttemptStateSQL + `, ` + model.MentionSessionSQL("d") + `, ` + model.MentionAbandonedSQL("d") + `, ` + model.MentionAttemptStandsSQL("d") + `,
			       $2 and d.target like 'role:%' and coalesce(i.last_error = any($3) or i.id = any($4::uuid[]) and i.state = 'pending' and i.first_tried_at is not null and i.last_error is null, false)
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			left join ` + attemptIntentSQL + `
			where d.comment_id = any($1::text[]::uuid[])
			  and not ` + model.MentionLeftToLaterReleaseSQL("d") + `
			order by d.comment_id, d.target, d.attempt desc
`

// loadMentionAttempts reads the attempts of comments' mentions, less each one that waits for the later release
// (model.MentionLeftToLaterReleaseSQL). lostIntents are those that the batch read as left by a stopped
// process. Once such an intent has an outcome, last_error says whether an earlier try may have arrived. Only
// the role service, which atService says sends to roles, leaves such a try.
func loadMentionAttempts(ctx context.Context, db store.Queryer, atService bool, comments, lostIntents []string) (mentionAttempts, error) {
	found := mentionAttempts{}
	if len(comments) == 0 {
		return found, nil
	}
	rows, err := db.Query(ctx, mentionAttemptsSQL, comments, atService, rolesend.PossiblyDeliveredCauses, lostIntents)
	if err != nil {
		return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
	}
	var comment string
	var read intentCopyAttempt
	if _, err := pgx.ForEachRow(rows, []any{&comment, &read.target, &read.mode, &read.sentAs, &read.attempt, &read.dedupeID, &read.intentEvent,
		&read.state, &read.sessionID, &read.abandoned, &read.stands, &read.mayHaveArrived}, func() error {
		found[comment] = append(found[comment], read)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
	}
	return found, nil
}

// copyAttempts are the attempts of comment commentID's mentions that decides picks for a copy of event eventID,
// each target's newest first. A count of what is still owed has read those of its whole page
// (Deps.mentionAttempts); every other decision reads its comment's own, as they stand now.
func (d Deps) copyAttempts(
	ctx context.Context, commentID string, eventID int64, lostIntents []string, decides func(intentCopyAttempt) bool,
) (attempts []intentCopyAttempt, err error) {
	loaded := d.mentionAttempts
	if loaded == nil {
		if err := d.lanes.statement(func() (err error) {
			loaded, err = loadMentionAttempts(ctx, d.Store.Pool, d.atService(), []string{commentID}, lostIntents)
			return err
		}); err != nil {
			return nil, err
		}
	}
	for _, read := range loaded[canonicalID(commentID)] {
		read.ofEvent = read.intentEvent == nil || *read.intentEvent == eventID
		if decides(read) {
			attempts = append(attempts, read)
		}
	}
	return attempts, nil
}

// intentCopyAttempt is one comment_deliveries row the copy decision read: its mention's attempt
// and the key its sends go under (mentionAttempt), the attempt's state, the session it names, nil
// where it names none yet, whether it reads abandoned (model.MentionAbandonedSQL), which ends the
// wait for every attempt, whether it is of the copy's event (ofEvent), whether no later
// attempt stands in its place (model.MentionAttemptStandsSQL), and whether it is of a role's mention
// whose answer from the role service was lost: a session can then have the mention that the attempt
// does not name.
type intentCopyAttempt struct {
	mentionAttempt
	// sentAs is the mode that this attempt goes out in, which a Retry chooses anew. mode is the mention's,
	// for its key.
	sentAs    string
	state     string
	sessionID *string
	abandoned bool
	// intentEvent is the event that the attempt is of, nil where it records none. ofEvent is whether that is
	// the copy's event, the one event whose copies may go under this attempt's key while it has not
	// delivered. A Retry's attempt is of the comment's own event, where it has one, and an edit's of
	// the edit's, so two events can carry one mention, and a host that read both copies under one key
	// would drop the second, whose text is another. An attempt that records no event counts as the
	// copy's: an older build recorded none, and keyed the copies of the comment's own event alone.
	intentEvent    *int64
	ofEvent        bool
	stands         bool
	mayHaveArrived bool
}

// canName is whether the attempt names sessionID, or is of a role's mention that nobody took yet.
func (a intentCopyAttempt) canName(sessionID string) bool {
	if a.sessionID != nil {
		return *a.sessionID == sessionID
	}
	return strings.HasPrefix(a.target, "role:") && !model.DeliveryTaken(a.state)
}

// keptMentionComesTo is whether the role service keeps read's mention for its role, and sessionID holds
// that role now. The mention then comes to sessionID, which its attempt does not name, and a copy would
// show it the comment twice. A copy of sessionID's own is skipped and does not go under the mention's key: it
// only tells, and a host that had it first would drop the mention, which says how to take it and what to
// answer. Envoy ends a mention that is kept for a session that lacks its mode, so such a session gets its copy.
func keptMentionComesTo(ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string) (bool, error) {
	role, ofRole := strings.CutPrefix(read.target, "role:")
	if !ofRole || !deps.atService() || sessionID == "" || read.sessionID != nil || !model.DeliveryTaken(read.state) {
		return false, nil
	}
	resolved, err := copyHolder(ctx, deps, role)
	if err != nil {
		if resolved.Holder != "" && resolved.Holder != sessionID {
			return false, nil
		}
		return false, err
	}
	lacksMode := resolved.Entry.UpdatedAt != 0 && !slices.Contains(resolved.Entry.Capabilities, read.sentAs)
	return resolved.Holder == sessionID && !lacksMode, nil
}

// copyHolder is the holder of role for a copy decision (Deps.copyHolders). A comment has a decision for each
// session that gets a copy, and all of them ask for the same few roles.
func copyHolder(ctx context.Context, deps Deps, role string) (roles.Resolution, error) {
	read, before := deps.copyHolders[role]
	if !before {
		read.resolution, read.err = resolveRole(ctx, deps, role)
		if deps.copyHolders != nil {
			deps.copyHolders[role] = read
		}
	}
	return read.resolution, read.err
}

func (a intentCopyAttempt) goesBeforeTheCopy() bool {
	return a.stands && (a.attempt != 1 || a.ofEvent)
}

// intentCopyTargets are the targets among targets whose attempts can name sessionID: the
// session's own target, and every role target, whose attempt the relay pins to the holder it
// resolves when it sends. An attempt of session:<Y> only ever names Y - the listener answers the
// session that route names (resolveDeliveryTarget in internal/dispatch/api) - so no other
// session target can decide this copy, and a copy none of them names reads nothing.
func intentCopyTargets(sessionID string, targets []string) []string {
	var named []string
	for _, target := range targets {
		if target == "session:"+sessionID || strings.HasPrefix(target, "role:") {
			named = append(named, target)
		}
	}
	return named
}

// copyWaitsForIntentAttempt is whether a copy bound for sessionID waits for the pending attempt
// read (D4). An attempt that names sessionID, or whose target is session:<sessionID>, is the
// mention on its way to it, and the copy waits for its outcome.
//
// It waits for no attempt that the relay sends only once this copy is out of the way
// (goesBeforeTheCopy). The relay leaves an attempt alone while a later one is pending, for as long
// as that one's session cannot be reached. And it sends attempt 1 with its own event, which can be a
// later one on this session's chain: an edit's, where the edit added the mention and a Retry put it
// on the comment's event too.
//
// An attempt of a role target that does not name sessionID holds the copy of the role's holder alone
// (mayReachSession).
//
// No copy waits for an attempt that reads abandoned (model.MentionAbandonedSQL), whoever holds its
// role: no send is coming for it, so nothing would end the wait.
func copyWaitsForIntentAttempt(
	ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string,
) bool {
	return !read.abandoned && read.goesBeforeTheCopy() && mayReachSession(ctx, deps, read, sessionID)
}

// mayReachSession is whether the pending attempt read can still reach sessionID: it names it, or is of a role
// that sessionID may hold.
//
// An attempt of a role target that names no session yet is on its way to that role's holder
// alone, which the batch resolves once (copyHolder, from the claim store the outbox reads, not the
// listener the relay resolves through): only the holder's copy waits for it. Were every session's
// copy to wait, each comment that mentions a role would cost one extra batch, and a relay whose
// role lookup keeps failing would hold every session's copy - and the owner's later events to
// those sessions - for as long as the intent retries (model.DeliveryIntent.RetryDeadline).
//
// A role whose holder cannot be read may be held by sessionID, so the copy waits. For the role service it is
// enough that the claim names another holder, though that one's session cannot be read.
//
// Through the listener an attempt that names another session goes to that one, and the holder's copy does not
// wait for it. The role service takes every pending attempt to whoever holds the role by then. So the present
// holder's copy waits for one that names another session too: else the copy comes first and the mention after
// it, or under the mention's key and in its place.
func mayReachSession(ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string) bool {
	if read.sessionID != nil && *read.sessionID == sessionID {
		return true
	}
	role, ofRole := strings.CutPrefix(read.target, "role:")
	if !ofRole || read.sessionID != nil && !deps.atService() {
		return false
	}
	resolved, err := copyHolder(ctx, deps, role)
	return resolved.Holder == sessionID || err != nil && (resolved.Holder == "" || !deps.atService())
}

// decideIntentCopy evaluates D4's rule for one send of a copy of an event whose comment has
// delivery intents (sendChains), and marks the send decided. It answers skipped or waiting where
// the decision settles the copy itself and no call is made, and unsent where the copy goes out,
// by then carrying the dedupe key the decision gave it (chainSend.intentKey). A role route's copy
// that the batch keeps for the role's next holder, or that goes through the role service, is decided
// by decideRoleIntentCopy, and keeps the event's own key. Any other
// copy bound for no session at all - a topic - is sent under the event's own key.
func decideIntentCopy(ctx context.Context, deps Deps, send *chainSend) (sendState, error) {
	if forward := send.dest.forward; forward != nil && (forward.keptFor != "" || forward.service != nil) {
		role, holder := forward.keptFor, ""
		if forward.service != nil {
			role, holder = forward.service.role, forward.holder
		}
		skip, keys, err := decideRoleIntentCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, role, holder,
			send.dest.postIntentTargets, send.dest.postIntentLost)
		switch {
		case errors.Is(err, errIntentCopyWaits):
			return waiting, nil
		case err != nil:
			return unsent, err
		case skip:
			return skipped, nil
		}
		forward.settledKeys = keys
		send.intentDecided = true
		return unsent, nil
	}
	sessionID := ""
	if send.dest.forward != nil {
		sessionID = send.dest.forward.holder
	} else {
		sessionID, _ = subjectnames.AgentSession(send.dest.subject)
	}
	if sessionID == "" {
		send.intentDecided = true
		return unsent, nil
	}
	var skip bool
	var key string
	var err error
	if send.dest.undecided {
		skip, key, err = decideUndecidedCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, sessionID, send.dest.postIntentLost)
	} else {
		skip, key, err = decidePostIntentCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, sessionID,
			send.dest.postIntentTargets, send.dest.postIntentLost)
	}
	switch {
	case errors.Is(err, errIntentCopyWaits):
		return waiting, nil
	case err != nil:
		return unsent, err
	case skip:
		return skipped, nil
	}
	send.intentKey = key
	send.intentDecided = true
	return unsent, nil
}

// decideRoleIntentCopy decides the copy of a comment that goes to role's next holder: one that a role
// route keeps, or any that goes through the role service. holder is the session that holds role now,
// and empty for a role that no session holds. It reads the attempts of targets, the targets of the
// event's own intents, a pending one that a later attempt delivered as failed (intentAttemptStateSQL),
// and leaves out each one that waits for the later release (model.MentionLeftToLaterReleaseSQL):
//   - an attempt of a mention of role itself that is taken (sent, or kept for that role), or a taken
//     one that names holder, delivered the comment already, so the copy is skipped;
//   - a pending one that a send is still coming for holds the copy back (errIntentCopyWaits), since
//     its key is known once it has settled: without that key its session would see the comment twice
//     if it claims the role later. One that the relay sends only once this copy is out of the way
//     holds nothing back (goesBeforeTheCopy);
//   - otherwise the copy goes out carrying, for each session a mention of the comment named, the
//     key of that session's settled mention (mentionAttempt.heldKey,
//     contracts.Envelope.MentionDedupeKeys), a failed one only where it is of the copy's own event
//     (intentCopyAttempt.ofEvent). holder gets the key of a role's mention of the event whose answer was lost too,
//     whoever that mention named in the end (mayHaveArrived), but for one that is kept and comes to
//     holder (keptMentionComesTo). A delivered mention beats one whose
//     answer was lost, that one a failed one, of two whose answer was lost the one that names the
//     session, and else the lowest target wins (settledMention.beats). The session that claims the
//     role next drops the copy when its host already holds that mention.
//
// A mention that is kept for another role does not hold the copy back. holder may never be back, so the copy
// goes for role's next holder. And kept mail has an order within one role alone, so the copy does not go under
// the key of a mention that comes to holder, not even after a lost answer: it could come first, and holder's
// host would drop the mention. A session that holds both roles is shown both.
func decideRoleIntentCopy(
	ctx context.Context, deps Deps, commentID string, eventID int64, role, holder string, targets, lostIntents []string,
) (skip bool, settledKeys map[string]string, err error) {
	attempts, err := deps.copyAttempts(ctx, commentID, eventID, lostIntents, func(read intentCopyAttempt) bool {
		return slices.Contains(targets, read.target)
	})
	if err != nil {
		return false, nil, err
	}
	chosen := map[string]settledMention{}
	choose := func(session string, read intentCopyAttempt, outcome mentionOutcome) {
		chosen[session] = chosen[session].orBetter(read.settledFor(session, outcome))
	}
	pending := false
	for _, read := range attempts {
		taken := model.DeliveryTaken(read.state)
		if taken && (read.target == "role:"+role || holder != "" && read.sessionID != nil && *read.sessionID == holder) {
			return true, nil, nil
		}
		pending = pending || read.state == model.DeliveryStatePending && read.goesBeforeTheCopy() && !read.abandoned
		if holder != "" && read.mayHaveArrived && read.ofEvent {
			comes, err := keptMentionComesTo(ctx, deps, read, holder)
			pending = pending || err != nil
			if !comes {
				choose(holder, read, mentionLost)
			}
		}
		if read.sessionID == nil && holder != "" && read.target == "role:"+role && read.state == model.DeliveryStateFailed {
			read.sessionID = &holder
		}
		switch {
		case read.sessionID == nil:
		case taken:
			choose(*read.sessionID, read, mentionDelivered)
		case read.state == model.DeliveryStateFailed && read.ofEvent:
			choose(*read.sessionID, read, mentionFailed)
		}
	}
	if pending {
		return false, nil, errIntentCopyWaits
	}
	settledKeys = map[string]string{}
	for session, settled := range chosen {
		settledKeys[session] = settled.heldKey(deps, commentID, session)
	}
	return false, settledKeys, nil
}

// mentionOutcome orders the mentions of a comment by how sure it is that a session has one, the surest
// first.
type mentionOutcome int

const (
	mentionDelivered mentionOutcome = iota
	mentionLost
	mentionFailed
)

// settledMention is an attempt whose mention one session has, or may have. distance is for a mention whose answer
// was lost, and says how far its attempt is from naming that session: 0 where it does, 1 where it names nobody,
// since Dispatch stopped before it could, and 2 where it names another one.
type settledMention struct {
	mentionAttempt
	outcome  mentionOutcome
	distance int
}

func (a intentCopyAttempt) settledFor(session string, outcome mentionOutcome) settledMention {
	settled := settledMention{mentionAttempt: a.mentionAttempt, outcome: outcome}
	switch {
	case outcome != mentionLost:
	case a.sessionID == nil:
		settled.distance = 1
	case *a.sessionID != session:
		settled.distance = 2
	}
	return settled
}

// orBetter is m, or next where m is none yet or next beats it.
func (m settledMention) orBetter(next settledMention) settledMention {
	if m.target == "" || next.beats(m) {
		return next
	}
	return m
}

// beats reports whether this mention names the session's settled key in place of current. A
// mention that delivered wins: its key is the one that session's host claimed when the send landed.
// One whose answer was lost may have landed, while the key of a mention that never landed is one no
// host has claimed. After two lost answers the session has the mention, if at all, under the key of the attempt
// that names it, or that a stop kept from naming anybody. Of two mentions that are alike in this the lowest
// target wins, so one reading of a comment names one key per session.
func (m settledMention) beats(current settledMention) bool {
	return cmp.Or(
		cmp.Compare(m.outcome, current.outcome), cmp.Compare(m.distance, current.distance), strings.Compare(m.target, current.target),
	) < 0
}
