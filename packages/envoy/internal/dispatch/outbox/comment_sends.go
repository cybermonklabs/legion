package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type commentCopy struct {
	event   model.Event
	targets []string
	role    string
}

func (c commentCopy) namesSends() bool {
	switch c.event.Type {
	case "comment.created", "comment.answered":
		return true
	case "comment.edited":
		return len(c.targets) > 0
	}
	return false
}

func withCommentSends(ctx context.Context, deps Deps, item contracts.Envelope, copied commentCopy) (contracts.Envelope, error) {
	if !copied.namesSends() {
		return item, nil
	}
	var sends []contracts.DispatchCommentSend
	var marked bool
	if err := deps.lanes.statement(func() error {
		return pgx.BeginTxFunc(ctx, deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var err error
			if sends, marked, err = readCommentSends(ctx, deps.Store, tx, copied); err != nil || !marked || copied.role == "" {
				return err
			}
			sends, err = store.LoadOrStoreRoleCommentSends(ctx, tx, copied.event.ID, copied.role, sends)
			return err
		})
	}); err != nil {
		return item, fmt.Errorf("read the sends that the copy of event %d names: %w", copied.event.ID, err)
	}
	if !marked {
		return item, nil
	}
	return addCommentSends(item, sends)
}

func addCommentSends(item contracts.Envelope, sends []contracts.DispatchCommentSend) (contracts.Envelope, error) {
	if sends == nil {
		sends = []contracts.DispatchCommentSend{}
	}
	listed, err := json.Marshal(sends)
	if err != nil {
		return item, fmt.Errorf("encode the sends that a copy names: %w", err)
	}
	fields, closed := strings.CutSuffix(item.Payload, "}")
	if !closed || fields == "{" {
		return item, fmt.Errorf("the payload of event %s is no object with members", item.EventID)
	}
	item.Payload = fields + `,"comment_sends":` + string(listed) + "}"
	return item, nil
}

func readCommentSends(
	ctx context.Context, database *store.Store, q store.Queryer, copied commentCopy,
) (sends []contracts.DispatchCommentSend, marked bool, err error) {
	schema, err := readPostSchema(ctx, database, q)
	if err != nil || !schema.keyForms {
		return nil, false, err
	}
	commentID := payloadString(copied.event.Payload, "id")
	var form string
	var onIssue bool
	if err := q.QueryRow(ctx, `
		select `+schema.keyFormSQL("c")+`, c.issue_key is not null from comments c where c.id = $1
	`, commentID).Scan(&form, &onIssue); err != nil {
		return nil, false, err
	}
	switch form {
	case model.SendKeyFormComment:
	case model.SendKeyFormMessage:
		if !onIssue || len(copied.targets) == 0 {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	named := copied.targets
	if copied.event.Type != "comment.edited" {
		named = nil
	}
	rows, err := q.Query(ctx, `
		select `+schema.sendFactsSQL("d")+`,
		       d.state = 'pending' or d.state in `+model.DeliveryTakenStatesSQL+`
		         or coalesce(d.unknown_result, false) or d.error_session_id is not null
		         or `+model.WithheldAttemptSQL("d")+`
		from comment_deliveries d
		where d.comment_id = $1 and ($2::text[] is null or d.target = any($2))
		order by d.created_at, d.attempt, d.target
	`, commentID, named)
	if err != nil {
		return nil, false, err
	}
	type targetMode struct{ target, mode string }
	seen := map[targetMode]struct{}{}
	var facts model.CommentSendFacts
	var reachable bool
	_, err = pgx.ForEachRow(rows, append(facts.Fields(), &reachable), func() error {
		members, err := facts.Members()
		if err != nil {
			return err
		}
		key := targetMode{members.Target, members.Mode}
		if _, listed := seen[key]; listed || !reachable || members.EventKey == "" || members.RetryNumber != nil {
			return nil
		}
		seen[key] = struct{}{}
		sends = append(sends, contracts.DispatchCommentSend{
			Attempt: members.Attempt, Mode: members.Mode, CommentID: members.CommentID, Target: members.Target,
			EventKey: members.EventKey, Retry: members.Retry, RetryKey: members.RetryKey, RetryNumber: members.RetryNumber,
		})
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return sends, true, nil
}
