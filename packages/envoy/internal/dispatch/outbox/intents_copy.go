package outbox

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// errIntentCopyWaits is what a copy of an event whose comment has delivery intents answers while
// one of those mentions is still pending for the session that copy is bound for
// (decidePostIntentCopy). Its send makes no call at all: sendChains reads this error as the
// sendState waiting, which settleEvent settles blocked, counting no attempt, and the copy is
// decided again on the next try, when the mention has settled. It is an error of the relay's
// own, never a bus.* sentinel.
var errIntentCopyWaits = intentRetryError{text: "the comment's mention intent is still pending"}

type intentCopyAttempt struct {
	target       string
	delivery     string
	mode         string
	state        string
	keyForm      string
	unpinnedRole bool
	abandoned    bool
	facts        model.CommentSendFacts
}

func decidePostIntentCopy(
	ctx context.Context, deps Deps, commentID, sessionID string, targets []string,
) (skip bool, dedupeKey string, err error) {
	named := intentCopyTargets(sessionID, targets)
	if len(named) == 0 {
		return false, "", nil
	}
	var attempts []intentCopyAttempt
	if err := deps.lanes.statement(func() error {
		schema, qErr := readPostSchema(ctx, deps.Store, deps.Store.Pool)
		if qErr != nil {
			return qErr
		}
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select `+schema.sendFactsSQL("d")+`,
			       d.target,
			       d.delivery,
			       coalesce(m.delivery, d.delivery),
			       d.state,
			       `+schema.keyFormSQL("c")+`,
			       d.session_id is null and d.target like 'role:%',
			       `+model.MentionAbandonedSQL("d")+`
			from comment_deliveries d
			join comments c on c.id = d.comment_id
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			where d.comment_id = $1
			  and d.target = any($3)
			  and (`+model.MentionSessionSQL("d")+` = $2
			       or (d.session_id is null and d.target like 'role:%'))
			order by d.target, d.attempt desc
		`, commentID, sessionID, named)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (intentCopyAttempt, error) {
			var read intentCopyAttempt
			return read, row.Scan(append(read.facts.Fields(), &read.target, &read.delivery, &read.mode, &read.state,
				&read.keyForm, &read.unpinnedRole, &read.abandoned)...)
		})
		return qErr
	}); err != nil {
		return false, "", err
	}
	seenNewest := map[string]bool{}
	taken, pending := false, false
	var failed *intentCopyAttempt
	for index := range attempts {
		read := &attempts[index]
		if model.DeliveryTaken(read.state) && !taken {
			if taken, err = attemptGivesTheComment(*read); err != nil {
				return false, "", err
			}
		}
		if seenNewest[read.target] {
			continue
		}
		seenNewest[read.target] = true
		switch read.state {
		case model.DeliveryStatePending:
			if copyWaitsForIntentAttempt(ctx, deps, *read, sessionID) {
				pending = true
			}
		case model.DeliveryStateFailed:
			if failed == nil || read.target < failed.target {
				failed = read
			}
		}
	}
	switch {
	case taken:
		return true, "", nil
	case pending:
		return false, "", errIntentCopyWaits
	case failed != nil:
		mentionKey := model.PostSendKey(commentID, failed.target, failed.delivery, failed.mode, failed.keyForm)
		return false, contracts.AgentSendDedupeKey(sessionID, mentionKey), nil
	}
	return false, "", nil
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

func attemptGivesTheComment(read intentCopyAttempt) (bool, error) {
	if !read.unpinnedRole {
		return true, nil
	}
	members, err := read.facts.Members()
	return members.EventKey == "", err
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
	} else if id, ok := strings.CutPrefix(send.dest.subject, contracts.AgentTopicPrefix); ok {
		sessionID = id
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
		target, delivery, mode, state, keyForm string
		sessionID                              *string
	}
	var attempts []keptCopyAttempt
	if err := deps.lanes.statement(func() error {
		schema, qErr := readPostSchema(ctx, deps.Store, deps.Store.Pool)
		if qErr != nil {
			return qErr
		}
		rows, qErr := deps.Store.Pool.Query(ctx, `
			select d.target, d.delivery, coalesce(m.delivery, d.delivery), d.state, `+schema.keyFormSQL("c")+`, d.session_id
			from comment_deliveries d
			join comments c on c.id = d.comment_id
			left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			where d.comment_id = $1 and d.target = any($2)
			order by d.target, d.attempt desc
		`, commentID, targets)
		if qErr != nil {
			return qErr
		}
		attempts, qErr = pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptCopyAttempt, error) {
			var read keptCopyAttempt
			return read, row.Scan(&read.target, &read.delivery, &read.mode, &read.state, &read.keyForm, &read.sessionID)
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
			*read.sessionID, model.PostSendKey(commentID, read.target, read.delivery, read.mode, read.keyForm))
	}
	return false, settledKeys, nil
}
