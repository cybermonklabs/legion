package outbox

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		sessionID, _ = sessionOfSubject(send.dest.subject)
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

func decideKeptIntentCopy(
	ctx context.Context, deps Deps, commentID, role string, targets []string,
) (skip bool, settledKeys map[string]string, err error) {
	type keptCopyAttempt struct {
		target, mode, state string
		sessionID           *string
	}
	var attempts []keptCopyAttempt
	if err := deps.lanes.statement(func() error {
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select d.target, coalesce(m.delivery, d.delivery), d.state, d.session_id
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
			return read, row.Scan(&read.target, &read.mode, &read.state, &read.sessionID)
		})
		return qErr
	}); err != nil {
		return false, nil, err
	}
	settledKeys = map[string]string{}
	chosen := map[string]settledMention{}
	for _, read := range attempts {
		taken := model.DeliveryTaken(read.state)
		if taken && read.target == "role:"+role {
			return true, nil, nil
		}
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
	return false, settledKeys, nil
}
