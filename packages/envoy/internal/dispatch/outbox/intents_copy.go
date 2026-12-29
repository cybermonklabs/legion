package outbox

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// errIntentCopyWaits is what a copy of an event whose comment has delivery intents answers while
// one of those mentions is still pending for the session that copy is bound for
// (decidePostIntentCopy). Its send makes no call at all: sendChains reads this error as the
// sendState waiting, which settleEvent settles blocked, counting no attempt, and the copy is
// decided again on the next try, when the mention has settled. It is an error of the relay's
// own, never a bus.* sentinel.
var errIntentCopyWaits = intentRetryError{text: "the comment's mention intent is still pending"}
var errMentionCopyOrderChanged = errors.New("the comment's mention copy belongs in another delivery lane")

type postIntentCopyDecision struct {
	skip              bool
	dedupeKey         string
	pendingDeliberate bool
}

func deliberateMentionActor(kind string) bool {
	return model.ClassifyIntentDelivery(model.DeliveryIntent{
		PostKind: model.IntentPostComment, Reason: model.IntentReasonMention,
	}, model.Actor{Kind: kind}) == contracts.ControllerDeliveryDeliberate
}

func (d postIntentCopyDecision) deliberate(event model.Event) bool {
	return deliberateMentionActor(event.Actor.Kind) && (d.dedupeKey != "" || d.pendingDeliberate)
}

// decidePostIntentCopy evaluates D4's mention rule for a copy of an event whose comment has
// delivery intents, right before that copy is sent on the chain behind its mention intent(s).
// targets are the targets of that event's own intents - the mentions this event carries, and no
// other of the comment, so an edit that adds one decides on that one alone - and sessionID the
// session the copy is bound for. It reads those mentions' attempts as they stand after the
// intent(s) on this chain have settled:
//   - if any attempt of one of them ended sent or queued naming sessionID, returns skip = true
//     (the session already got the comment through the mention);
//   - if one of them is still pending for sessionID - an attempt naming it, or an unpinned
//     attempt of a role target this session may hold (copyWaitsForIntentAttempt) - returns
//     errIntentCopyWaits, so the copy waits for the mention's outcome rather than going under
//     the event's own key;
//   - if the newest attempt of one of them naming sessionID (or a session:<sessionID> target)
//     ended failed, returns that mention's key (mentionKey) as dedupeKey, so a host that already
//     holds the mention drops the copy;
//   - otherwise returns skip = false, dedupeKey = "" (the copy goes under the event's own key).
//
// A copy no mention of the event can name reads nothing at all (intentCopyTargets): the read
// takes the pool's one-statement-at-a-time lock, which holds up this batch's other sends and the
// statements of the batches running beside it, and on an issue with N followers all but one or
// two of those reads could match no row.
func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string, targets []string,
) (postIntentCopyDecision, error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return postIntentCopyDecision{}, nil
	}
	var attempts []intentCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select d.target,
			       coalesce(m.delivery, d.delivery),
			       d.state,
			       d.session_id is null and d.target like 'role:%',
			       `+model.MentionAbandonedSQL("d")+`,
			       coalesce(i.dedupe_id, ''),
			       coalesce(coalesce(nullif(d.requested_by, 'null'::jsonb), c.author) ->> 'kind', '')
			from comment_deliveries d join comments c on c.id = d.comment_id
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			`+intentOfAttempt+`
			where d.comment_id = $1
			  and d.target = any($3)
			  and (`+model.MentionSessionSQL("d")+` = $2
			       or (d.session_id is null and d.target like 'role:%'
			           and d.state not in `+model.DeliveryTakenStatesSQL+`))
			order by d.target, d.attempt desc
		`, commentID, sessionID, named)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (intentCopyAttempt, error) {
			var read intentCopyAttempt
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.unpinnedRole, &read.abandoned, &read.dedupeID, &read.actorKind)
		})
		return qErr
	}); err != nil {
		return postIntentCopyDecision{}, err
	}
	// The role reads below are made with no statement lane and no cursor held, and only for a
	// role whose newest attempt is pending: a settled one decides the copy on its own.
	seenNewest := map[string]bool{}
	taken, pending, pendingDeliberate := false, false, false
	var failed intentCopyAttempt
	for _, read := range attempts {
		if model.DeliveryTaken(read.state) {
			taken = true
		}
		if seenNewest[read.target] {
			continue
		}
		seenNewest[read.target] = true
		switch read.state {
		case model.DeliveryStatePending:
			if copyWaitsForIntentAttempt(ctx, deps, read, sessionID) {
				pending = true
				pendingDeliberate = pendingDeliberate || (!read.unpinnedRole && deliberateMentionActor(read.actorKind))
			}
		case model.DeliveryStateFailed:
			if failed.target == "" || read.target < failed.target {
				failed = read
			}
		}
	}
	switch {
	case taken:
		return postIntentCopyDecision{skip: true}, nil
	case pending:
		return postIntentCopyDecision{pendingDeliberate: pendingDeliberate}, errIntentCopyWaits
	case failed.target != "":
		return postIntentCopyDecision{dedupeKey: mentionKey(deps, commentID, failed.target, failed.mode, failed.dedupeID, sessionID)}, nil
	}
	return postIntentCopyDecision{}, nil
}

// intentCopyAttempt is one comment_deliveries row the copy decision read: its mention's target
// and mode, the attempt's state, whether it is an attempt of a role target that names no session
// yet, and whether it reads abandoned (model.MentionAbandonedSQL), which bounds the wait on one
// whose role the batch cannot resolve.
type intentCopyAttempt struct {
	target       string
	mode         string
	state        string
	unpinnedRole bool
	abandoned    bool
	dedupeID     string
	actorKind    string
}

const intentOfAttempt = `left join delivery_intents i
			  on i.post_kind = '` + model.IntentPostComment + `' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt`

// mentionKey is the dedupe key under which sessionID got the mention of target. dedupeID is that of
// the mention's intent, and empty for an attempt that a build before the intents left. A mention of a
// role goes through the role service without the holder's name, so a holder has it under the key of
// the role's message.
func mentionKey(deps Deps, commentID, target, mode, dedupeID, sessionID string) string {
	dedupeID = cmp.Or(dedupeID, model.CommentMentionIdempotencyKey(commentID, target, mode))
	if deps.RoleSender != nil && strings.HasPrefix(target, "role:") {
		return contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: envoybus.PublishDedupePrefix + dedupeID}, sessionID)
	}
	return contracts.AgentSendDedupeKey(sessionID, dedupeID)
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
// An attempt of a role target that names no session yet is on its way to that role's holder
// alone, which the batch resolves here (resolveRole, the claim store the outbox reads, not the
// listener the relay resolves through): only the holder's copy waits for it. Were every session's
// copy to wait, each comment that mentions a role would cost one extra batch, and a relay whose
// role lookup keeps failing would hold every session's copy - and the owner's later events to
// those sessions - for as long as the intent retries (model.IntentMaxRetryAge, a day).
//
// A role whose holder cannot be read may be held by sessionID, so the copy waits, until the
// attempt reads abandoned (model.MentionAbandonedSQL): no send is coming for the attempt while it
// reads so, and the copy goes out rather than waiting on a holder nothing can name.
func copyWaitsForIntentAttempt(
	ctx context.Context, deps Deps, read intentCopyAttempt, sessionID string,
) bool {
	if !read.unpinnedRole {
		return true
	}
	resolved, err := resolveRole(ctx, deps, strings.TrimPrefix(read.target, "role:"))
	if err != nil {
		return !read.abandoned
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
		skip, keys, err := decideRoleIntentCopy(ctx, deps, send.dest.postIntentComment, role, holder, send.dest.postIntentTargets)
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
	if send.dest.messageReplyID != "" {
		decision, err := decideMessageReplyCopy(ctx, deps, send.event.event.ID, send.dest.messageReplyID, sessionID)
		send.intentDecided = err == nil && decision == unsent
		return decision, err
	}
	copy, err := decidePostIntentCopy(ctx, deps, send.dest.postIntentComment, sessionID, send.dest.postIntentTargets)
	if err != nil && !errors.Is(err, errIntentCopyWaits) {
		return unsent, err
	}
	if copy.skip {
		return skipped, nil
	}
	if planned := send.dest.mentionCopyDeliberate; planned != nil && *planned != copy.deliberate(send.event.event) {
		*planned = copy.deliberate(send.event.event)
		return waiting, errMentionCopyOrderChanged
	}
	if err != nil {
		return waiting, nil
	}
	send.intentKey = copy.dedupeKey
	send.intentDecided = true
	return unsent, nil
}

func decideMessageReplyCopy(ctx context.Context, deps Deps, eventID int64, messageID, sessionID string) (sendState, error) {
	var received, pending bool
	err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, `
			select exists (
				select from message_deliveries
				where message_id = $2::uuid and session_id = $3
				  and state in `+model.DeliveryTakenStatesSQL+` and envelope_id is not null
			), exists (
				select from delivery_intents
				where event_id = $1 and post_kind = 'message' and state = 'pending'
			) or exists (
				select from message_deliveries d
				where d.message_id = $2::uuid and d.state = 'pending'
				  and (not `+model.DeliveryClaimFreeRowSQL("d")+` or d.created_at > now() - make_interval(secs => $4))
				  and d.attempt = (select max(latest.attempt) from message_deliveries latest where latest.message_id = d.message_id)
				  and not exists (
					select from delivery_intents i where i.post_id = d.message_id and i.attempt = d.attempt
					  and i.post_kind in ('message', 'broadcast')
				  )
			)
		`, eventID, messageID, sessionID, contracts.DeliveryDuplicateWindow.Seconds()).Scan(&received, &pending)
	})
	switch {
	case err != nil:
		return unsent, err
	case received:
		return skipped, nil
	case pending:
		return waiting, nil
	default:
		return unsent, nil
	}
}

// decideRoleIntentCopy decides the copy of a comment that goes to role's next holder: one that a role
// route keeps, or any that goes through the role service. holder is the session that holds role now,
// and empty for a role that no session holds. It reads the attempts of targets, the targets of the
// event's own intents:
//   - an attempt of a mention of role itself that is taken (sent, or kept for that role), or a taken
//     one that names holder, delivered the comment already, so the copy is skipped;
//   - a pending one that a send is still coming for holds the copy back (errIntentCopyWaits), since
//     its key is known once it has settled: without that key its session would see the comment twice
//     if it claims the role later;
//   - otherwise the copy goes out carrying, for each session a mention of the comment named, the
//     key of that session's settled mention (mentionKey, contracts.Envelope.MentionDedupeKeys): a
//     delivered mention beats a failed one, and of two of one kind the lowest target wins
//     (settledMention.beats). The session that claims the role next drops the copy when its host
//     already holds that mention.
func decideRoleIntentCopy(
	ctx context.Context, deps Deps, commentID, role, holder string, targets []string,
) (skip bool, settledKeys map[string]string, err error) {
	type keptCopyAttempt struct {
		target, mode, state, dedupeID string
		sessionID                     *string
		abandoned                     bool
	}
	var attempts []keptCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select d.target, coalesce(m.delivery, d.delivery), d.state, d.session_id, coalesce(i.dedupe_id, ''),
			       `+model.MentionAbandonedSQL("d")+`
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			`+intentOfAttempt+`
			where d.comment_id = $1 and d.target = any($2)
			order by d.target, d.attempt desc
		`, commentID, targets)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptCopyAttempt, error) {
			var read keptCopyAttempt
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.sessionID, &read.dedupeID, &read.abandoned)
		})
		return qErr
	}); err != nil {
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
		pending = pending || read.state == model.DeliveryStatePending && !read.abandoned
		if read.sessionID == nil || (!taken && read.state != model.DeliveryStateFailed) {
			continue
		}
		settled := settledMention{target: read.target, delivered: taken}
		if current, ok := chosen[*read.sessionID]; ok && !settled.beats(current) {
			continue
		}
		chosen[*read.sessionID] = settled
		settledKeys[*read.sessionID] = mentionKey(deps, commentID, read.target, read.mode, read.dedupeID, *read.sessionID)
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
