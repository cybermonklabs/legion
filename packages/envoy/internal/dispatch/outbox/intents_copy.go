package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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
// intent(s) on this chain have settled:
//   - if any attempt of one of them ended sent or queued naming sessionID, returns skip = true
//     (the session already got the comment through the mention);
//   - if one of them is still pending for sessionID - an attempt naming it, or an unpinned
//     attempt of a role target this session may hold (copyWaitsForIntentAttempt) - returns
//     errIntentCopyWaits, so the copy waits for the mention's outcome rather than going under
//     the event's own key;
//   - if the newest attempt of one of them naming sessionID (or a session:<sessionID> target)
//     ended failed, returns dedupeKey = contracts.AgentSendDedupeKey(sessionID, mentionKey) so a
//     host that already holds the mention drops the copy;
//   - otherwise returns skip = false, dedupeKey = "" (the copy goes under the event's own key).
//
// A copy no mention of the event can name reads nothing at all (intentCopyTargets): the read
// takes the pool's one-statement-at-a-time lock, which holds up this batch's other sends and the
// statements of the batches running beside it, and on an issue with N followers all but one or
// two of those reads could match no row.
func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string, targets []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	attempts, err := deps.intentCopyAttempts(ctx, commentID, sessionID, named)
	if err != nil {
		return false, "", err
	}
	// The role reads below are made with no statement lane and no cursor held, and only for a
	// role whose newest attempt is pending: a settled one decides the copy on its own.
	seenNewest := map[string]bool{}
	taken, pending := false, false
	var failedTarget, failedMode string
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
			}
		case model.DeliveryStateFailed:
			if failedTarget == "" || read.target < failedTarget {
				failedTarget, failedMode = read.target, read.mode
			}
		}
	}
	switch {
	case taken:
		return true, "", nil
	case pending:
		return false, "", errIntentCopyWaits
	case failedTarget != "":
		mentionKey := model.CommentMentionIdempotencyKey(commentID, failedTarget, failedMode)
		return false, contracts.AgentSendDedupeKey(sessionID, mentionKey), nil
	}
	return false, "", nil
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
// that the batch keeps for the role's next holder is decided by decideKeptIntentCopy. Any other
// copy bound for no session at all - a topic - is sent under the event's own key.
func decideIntentCopy(ctx context.Context, deps Deps, send *chainSend) (sendState, error) {
	if forward := send.dest.forward; forward != nil && forward.keptFor != "" {
		skip, keys, err := decideKeptIntentCopy(ctx, deps, send.dest.postIntentComment, forward.keptFor, send.dest.postIntentTargets)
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
	skip, key, err := decidePostIntentCopy(ctx, deps, send.dest.postIntentComment, sessionID, send.dest.postIntentTargets)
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

// decideKeptIntentCopy decides the copy of a comment that a role route keeps for role, which no
// session holds now, on behalf of an event whose comment has delivery intents. It reads the
// attempts of targets, the event's own intents' targets, once the intents ahead of the copy on its
// chain have settled:
//   - an attempt of a mention of role itself that is taken (sent, or queued as the listener's own
//     keep for that role) delivered the comment to the role's next holder already, so the copy is
//     skipped;
//   - a pending one that a send is still coming for holds the copy back (errIntentCopyWaits), since
//     its key is known once it has settled: without that key its session would see the comment twice
//     if it claims the role later;
//   - otherwise the keep goes out carrying, for each session a mention of the comment named, the
//     key of that session's settled mention (contracts.Envelope.MentionDedupeKeys,
//     roleForward.keep): a delivered mention beats a failed one, and of two of one kind the lowest
//     target wins (settledMention.beats). The session that claims the role next drops the copy when
//     its host already holds that mention.
func decideKeptIntentCopy(
	ctx context.Context, deps Deps, commentID, role string, targets []string,
) (skip bool, settledKeys map[string]string, err error) {
	attempts, err := deps.keptCopyAttempts(ctx, commentID, targets)
	if err != nil {
		return false, nil, err
	}
	settledKeys = map[string]string{}
	chosen := map[string]settledMention{}
	pending := false
	for _, read := range attempts {
		taken := model.DeliveryTaken(read.state)
		if taken && read.target == "role:"+role {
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
		settledKeys[*read.sessionID] = contracts.AgentSendDedupeKey(
			*read.sessionID, model.CommentMentionIdempotencyKey(commentID, read.target, read.mode))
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

type keptCopyAttempt struct {
	target, mode, state string
	sessionID           *string
	abandoned           bool
}

func (d Deps) intentCopyAttempts(ctx context.Context, commentID, sessionID string, named []string) (attempts []intentCopyAttempt, err error) {
	if d.mentionAttempts != nil {
		return d.mentionAttempts.forSession(commentID, sessionID, named), nil
	}
	err = d.lanes.statement(func() error {
		rows, qErr := d.Store.Pool.Query(ctx, `
			select d.target,
			       coalesce(m.delivery, d.delivery),
			       d.state,
			       d.session_id is null and d.target like 'role:%',
			       `+model.MentionAbandonedSQL("d")+`
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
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
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.unpinnedRole, &read.abandoned)
		})
		return qErr
	})
	return attempts, err
}

func (d Deps) keptCopyAttempts(ctx context.Context, commentID string, targets []string) (attempts []keptCopyAttempt, err error) {
	if d.mentionAttempts != nil {
		return d.mentionAttempts.forRole(commentID, targets), nil
	}
	err = d.lanes.statement(func() error {
		rows, qErr := d.Store.Pool.Query(ctx, `
			select d.target, coalesce(m.delivery, d.delivery), d.state, d.session_id,
			       `+model.MentionAbandonedSQL("d")+`
			from comment_deliveries d
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			where d.comment_id = $1 and d.target = any($2)
			order by d.target, d.attempt desc
		`, commentID, targets)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptCopyAttempt, error) {
			var read keptCopyAttempt
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.sessionID, &read.abandoned)
		})
		return qErr
	})
	return attempts, err
}

type mentionAttempts map[string][]mentionCopyAttempt

type mentionCopyAttempt struct {
	intentCopyAttempt
	sessionID, names *string
}

var mentionAttemptsSQL = `
	select d.comment_id::text, d.target, coalesce(m.delivery, d.delivery), d.state,
	       d.session_id is null and d.target like 'role:%', ` + model.MentionAbandonedSQL("d") + `,
	       d.session_id, ` + model.MentionSessionSQL("d") + `
	from comment_deliveries d
	left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
	where d.comment_id = any($1::text[]::uuid[])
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
		if err := rows.Scan(&comment, &read.target, &read.mode, &read.state, &read.unpinnedRole, &read.abandoned, &read.sessionID, &read.names); err != nil {
			return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
		}
		found[comment] = append(found[comment], read)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load the attempts of the comments' mentions: %w", err)
	}
	return found, nil
}

func (m mentionAttempts) forSession(commentID, sessionID string, named []string) (attempts []intentCopyAttempt) {
	for _, read := range m[canonicalID(commentID)] {
		if slices.Contains(named, read.target) &&
			(read.names != nil && *read.names == sessionID || read.unpinnedRole && !model.DeliveryTaken(read.state)) {
			attempts = append(attempts, read.intentCopyAttempt)
		}
	}
	return attempts
}

func (m mentionAttempts) forRole(commentID string, targets []string) (attempts []keptCopyAttempt) {
	for _, read := range m[canonicalID(commentID)] {
		if slices.Contains(targets, read.target) {
			attempts = append(attempts, keptCopyAttempt{
				target: read.target, mode: read.mode, state: read.state, sessionID: read.sessionID, abandoned: read.abandoned,
			})
		}
	}
	return attempts
}
