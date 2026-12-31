package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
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
// names no session: the listener keeps it for the role's next holder, so it reached nobody yet.
//   - if any attempt of one of them ended sent or queued naming sessionID, returns skip = true
//     (the session already got the comment through the mention);
//   - if one of them is still pending for sessionID and the relay's to send before this copy
//     (copyWaitsForIntentAttempt) - an attempt naming it, or an unpinned attempt of a role target
//     this session may hold - returns errIntentCopyWaits, so the copy waits for the mention's
//     outcome rather than going under the event's own key;
//   - if, of the attempts it read that are of this event (ofEventSQL), the newest for one of those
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
	ctx context.Context, deps Deps, commentID string, eventID int64, sessionID string, targets []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	attempts, err := deps.sessionCopyAttempts(ctx, commentID, eventID, sessionID, named)
	if err != nil {
		return false, "", err
	}
	seenOfEvent := map[string]bool{}
	taken, pending := false, false
	var failed mentionAttempt
	for _, read := range attempts {
		if model.DeliveryTaken(read.state) {
			taken = true
		}
		if read.state == model.DeliveryStatePending && copyWaitsForIntentAttempt(ctx, deps, read, sessionID) {
			pending = true
		}
		if read.ofEvent && !seenOfEvent[read.target] {
			seenOfEvent[read.target] = true
			if read.state == model.DeliveryStateFailed && (failed.target == "" || read.target < failed.target) {
				failed = read.mentionAttempt
			}
		}
	}
	switch {
	case taken:
		return true, "", nil
	case pending:
		return false, "", errIntentCopyWaits
	case failed.target != "":
		return false, failed.heldKey(deps, commentID, sessionID), nil
	}
	return false, "", nil
}

// decideUndecidedCopy decides the copy that keepsForMention kept for sessionID undecided, by the attempts
// of the comment's mentions that earlierAttempts reads: skip where one reached the session,
// errIntentCopyWaits where one that is pending may still reach it (mayReachSession), and else the copy
// goes out under the event's own key. It waits for no attempt that a later one replaced, and for none
// that reads abandoned (model.MentionAbandonedSQL), since nothing would end that wait. Attempt 1 of an
// earlier event does hold it: that event goes first on the session's chain.
func decideUndecidedCopy(ctx context.Context, deps Deps, commentID string, eventID int64, sessionID string) (skip bool, err error) {
	attempts, err := deps.earlierAttempts(ctx, commentID, eventID, sessionID)
	if err != nil {
		return false, err
	}
	pending := false
	for _, read := range attempts {
		if model.DeliveryTaken(read.state) {
			return true, nil
		}
		pending = pending || read.state == model.DeliveryStatePending && read.stands && !read.abandoned &&
			mayReachSession(ctx, deps, read, sessionID)
	}
	if pending {
		return false, errIntentCopyWaits
	}
	return false, nil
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
	if deps.RoleSender != nil && strings.HasPrefix(a.target, "role:") {
		return contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: envoybus.PublishDedupePrefix + a.key(commentID)}, sessionID)
	}
	return contracts.AgentSendDedupeKey(sessionID, a.key(commentID))
}

// intentAttemptStateSQL is the state a copy decision reads of the comment_deliveries row named d. A
// pending attempt whose mention a later attempt delivered reads failed. The relay sends it no more,
// and settles attempt 1 only once its event is published, so a copy of that event would wait for it
// until its intent's bound. An earlier send of it may have landed, so the copy goes under its key.
var intentAttemptStateSQL = `case when d.state = 'pending' and ` + model.MentionAttemptDeliveredLaterSQL("d") + ` then 'failed' else d.state end`

// ofEventSQL is whether the attempt whose intent is joined as i (attemptIntentSQL) is of the event
// whose id is param, the one event whose copies may go under that attempt's key while it has not
// delivered. A Retry's attempt is of the comment's own event, where it has one, and an edit's of
// the edit's, so two events can carry one mention, and a host that read both copies under one key
// would drop the second, whose text is another. An attempt that records no event counts as the
// copy's: an older build recorded none, and keyed the copies of the comment's own event alone.
func ofEventSQL(param string) string { return `coalesce(i.event_id = ` + param + `, true)` }

const attemptIntentSQL = `delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id
			  and i.target = d.target and i.attempt = d.attempt`

var (
	copyAttemptColumnsSQL = `d.target, coalesce(m.delivery, d.delivery), d.attempt, i.dedupe_id, ` + intentAttemptStateSQL + `, ` + model.MentionSessionSQL("d") + `,
			       ` + model.MentionAbandonedSQL("d") + `, ` + model.MentionAttemptStandsSQL("d")
	copyAttemptRowsSQL = `
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			left join ` + attemptIntentSQL + `
			where not ` + model.MentionLeftToLaterReleaseSQL("d")
)

// readCopyAttempts reads the attempts of comment commentID's mentions of targets that decide a copy
// of event eventID, each target's newest first, less each one that waits for the later release
// (model.MentionLeftToLaterReleaseSQL). filter is a further condition on the row d, over args from
// $4 on.
func readCopyAttempts(
	ctx context.Context, deps Deps, commentID string, eventID int64, targets []string, filter string, args ...any,
) ([]intentCopyAttempt, error) {
	return queryCopyAttempts(ctx, deps, ofEventSQL("$3")+copyAttemptRowsSQL+`
			  and d.comment_id = $1 and d.target = any($2)`+filter, append([]any{commentID, targets, eventID}, args...)...)
}

func queryCopyAttempts(ctx context.Context, deps Deps, ofEventAndRows string, args ...any) (attempts []intentCopyAttempt, err error) {
	err = deps.lanes.statement(func() error {
		rows, err := deps.Store.Pool.Query(ctx, `
			select `+copyAttemptColumnsSQL+`, `+ofEventAndRows+`
			order by d.target, d.attempt desc
		`, args...)
		if err != nil {
			return err
		}
		attempts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (intentCopyAttempt, error) {
			var read intentCopyAttempt
			return read, row.Scan(append(read.columns(), &read.ofEvent)...)
		})
		return err
	})
	return attempts, err
}

func (d Deps) sessionCopyAttempts(
	ctx context.Context, commentID string, eventID int64, sessionID string, named []string,
) ([]intentCopyAttempt, error) {
	if d.mentionAttempts != nil {
		return d.mentionAttempts.of(commentID, eventID, func(read mentionCopyAttempt) bool {
			if !slices.Contains(named, read.target) {
				return false
			}
			if read.sessionID != nil {
				return *read.sessionID == sessionID
			}
			return !model.DeliveryTaken(read.state)
		}), nil
	}
	return readCopyAttempts(ctx, d, commentID, eventID, named, ` and (`+model.MentionSessionSQL("d")+` = $4
			       or (d.session_id is null and d.target like 'role:%'
			           and d.state not in `+model.DeliveryTakenStatesSQL+`))`, sessionID)
}

func (d Deps) roleCopyAttempts(ctx context.Context, commentID string, eventID int64, targets []string) ([]intentCopyAttempt, error) {
	if d.mentionAttempts != nil {
		return d.mentionAttempts.of(commentID, eventID, func(read mentionCopyAttempt) bool {
			return slices.Contains(targets, read.target)
		}), nil
	}
	return readCopyAttempts(ctx, d, commentID, eventID, targets, "")
}

// earlierAttempts reads the attempts of comment commentID's mentions, of event eventID or an earlier
// one, that name sessionID, and each pending attempt of a role that names no session yet: a Retry of a
// role's mention commits none, and the relay pins it to the role's holder only as it sends.
func (d Deps) earlierAttempts(ctx context.Context, commentID string, eventID int64, sessionID string) ([]intentCopyAttempt, error) {
	if d.mentionAttempts != nil {
		return d.mentionAttempts.of(commentID, eventID, func(read mentionCopyAttempt) bool {
			if read.intentEvent != nil && *read.intentEvent > eventID {
				return false
			}
			if read.sessionID != nil {
				return *read.sessionID == sessionID
			}
			return strings.HasPrefix(read.target, "role:") && read.state == model.DeliveryStatePending
		}), nil
	}
	return queryCopyAttempts(ctx, d, ofEventSQL("$2")+copyAttemptRowsSQL+`
			  and d.comment_id = $1 and coalesce(i.event_id <= $2, true)
			  and (`+model.MentionSessionSQL("d")+` = $3
			       or (d.session_id is null and d.target like 'role:%' and d.state = 'pending'))`,
		commentID, eventID, sessionID)
}

type mentionAttempts map[string][]mentionCopyAttempt

type mentionCopyAttempt struct {
	intentCopyAttempt
	intentEvent *int64
}

var mentionAttemptsSQL = `
			select ` + copyAttemptColumnsSQL + `, i.event_id, d.comment_id::text` + copyAttemptRowsSQL + `
			  and d.comment_id = any($1::text[]::uuid[])
			order by d.comment_id, d.target, d.attempt desc
`

func loadMentionAttempts(ctx context.Context, db store.Queryer, comments []string) (mentionAttempts, error) {
	found := mentionAttempts{}
	if len(comments) == 0 {
		return found, nil
	}
	rows, err := db.Query(ctx, mentionAttemptsSQL, comments)
	if err != nil {
		return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var comment string
		var read mentionCopyAttempt
		if err := rows.Scan(append(read.columns(), &read.intentEvent, &comment)...); err != nil {
			return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
		}
		found[comment] = append(found[comment], read)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
	}
	return found, nil
}

func (m mentionAttempts) of(commentID string, eventID int64, decides func(mentionCopyAttempt) bool) (attempts []intentCopyAttempt) {
	for _, read := range m[canonicalID(commentID)] {
		attempt := read.intentCopyAttempt
		attempt.ofEvent = read.intentEvent == nil || *read.intentEvent == eventID
		if decides(read) {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

// intentCopyAttempt is one comment_deliveries row the copy decision read: its mention's attempt
// and the key its sends go under (mentionAttempt), the attempt's state, the session it names, nil
// where it names none yet, whether it reads abandoned (model.MentionAbandonedSQL), which ends the
// wait for every attempt, whether it is of the copy's event (ofEventSQL), and whether no later
// attempt stands in its place (model.MentionAttemptStandsSQL).
type intentCopyAttempt struct {
	mentionAttempt
	state     string
	sessionID *string
	abandoned bool
	ofEvent   bool
	stands    bool
}

func (a *intentCopyAttempt) columns() []any {
	return []any{&a.target, &a.mode, &a.attempt, &a.dedupeID, &a.state, &a.sessionID, &a.abandoned, &a.stands}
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
// An attempt of a role target that names no session yet holds the copy of the role's holder alone
// (mayReachSession).
//
// No copy waits for an attempt that reads abandoned (model.MentionAbandonedSQL), whoever holds its
// role: no send is coming for it, so nothing would end the wait.
func copyWaitsForIntentAttempt(
	ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string,
) bool {
	return !read.abandoned && read.goesBeforeTheCopy() && mayReachSession(ctx, deps, read, sessionID)
}

// mayReachSession is whether read, an attempt that names sessionID or a role's that names no session
// yet, can still reach sessionID.
//
// An attempt of a role target that names no session yet is on its way to that role's holder
// alone, which the batch resolves here (resolveRole, the claim store the outbox reads, not the
// listener the relay resolves through): only the holder's copy waits for it. Were every session's
// copy to wait, each comment that mentions a role would cost one extra batch, and a relay whose
// role lookup keeps failing would hold every session's copy - and the owner's later events to
// those sessions - for as long as the intent retries (model.DeliveryIntent.RetryDeadline).
//
// A role whose holder cannot be read may be held by sessionID, so the copy waits.
func mayReachSession(ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string) bool {
	if read.sessionID != nil || !strings.HasPrefix(read.target, "role:") {
		return true
	}
	resolved, err := resolveRole(ctx, deps, strings.TrimPrefix(read.target, "role:"))
	if err != nil {
		return true
	}
	return resolved.Holder == sessionID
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
		skip, keys, err := decideRoleIntentCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, role, holder, send.dest.postIntentTargets)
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
		skip, err = decideUndecidedCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, sessionID)
	} else {
		skip, key, err = decidePostIntentCopy(ctx, deps, send.dest.postIntentComment, send.event.event.ID, sessionID, send.dest.postIntentTargets)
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
//     (ofEventSQL): a delivered mention beats a failed one, and of two of one kind the lowest target
//     wins (settledMention.beats). The session that claims the role next drops the copy when its
//     host already holds that mention.
func decideRoleIntentCopy(
	ctx context.Context, deps Deps, commentID string, eventID int64, role, holder string, targets []string,
) (skip bool, settledKeys map[string]string, err error) {
	attempts, err := deps.roleCopyAttempts(ctx, commentID, eventID, targets)
	if err != nil {
		return false, nil, err
	}
	settledKeys = map[string]string{}
	chosen := map[string]settledMention{}
	pending := false
	for _, read := range attempts {
		taken := model.DeliveryTaken(read.state)
		if taken && (read.target == "role:"+role || holder != "" && read.sessionID != nil && *read.sessionID == holder) {
			return true, nil, nil
		}
		if read.sessionID == nil && holder != "" && read.target == "role:"+role && read.state == model.DeliveryStateFailed {
			read.sessionID = &holder
		}
		pending = pending || read.state == model.DeliveryStatePending && read.goesBeforeTheCopy() && !read.abandoned
		if read.sessionID == nil || (!taken && (read.state != model.DeliveryStateFailed || !read.ofEvent)) {
			continue
		}
		settled := settledMention{target: read.target, delivered: taken}
		if current, ok := chosen[*read.sessionID]; ok && !settled.beats(current) {
			continue
		}
		chosen[*read.sessionID] = settled
		settledKeys[*read.sessionID] = read.heldKey(deps, commentID, *read.sessionID)
	}
	if pending {
		return false, nil, errIntentCopyWaits
	}
	return false, settledKeys, nil
}

type settledMention struct {
	target    string
	delivered bool
}

// beats reports whether this mention names the session's settled key in place of current. A
// mention that delivered wins over one that only failed: its key is the one that session's host
// claimed when the send landed, while the key of a mention that never landed is one no host has
// claimed. Of two mentions of one kind the lowest target wins, so one reading of a comment names
// one key per session.
func (m settledMention) beats(current settledMention) bool {
	if m.delivered != current.delivered {
		return m.delivered
	}
	return m.target < current.target
}
