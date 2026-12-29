package outbox

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

var errIntentCopyWaits = intentRetryError{text: "the comment's mention intent is still pending"}

func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string, targets []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	var attempts []intentCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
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
	}); err != nil {
		return false, "", err
	}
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

type intentCopyAttempt struct {
	target       string
	mode         string
	state        string
	unpinnedRole bool
	abandoned    bool
}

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
	type keptCopyAttempt struct {
		target, mode, state string
		sessionID           *string
		abandoned           bool
	}
	var attempts []keptCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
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
	}); err != nil {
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
