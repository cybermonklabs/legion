package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskNoticeMessage struct {
	session string
	body    string
}

func appendTaskDependentNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, before workflowstore.TaskNoticeBasis) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	notices := workflow.DependentNotices(before)
	if len(notices) == 0 {
		return nil, nil
	}
	messages := make([]taskNoticeMessage, 0, len(notices))
	for _, notice := range notices {
		messages = append(messages, taskNoticeMessage{session: notice.Session, body: taskDependentNoticeBody(notice)})
	}
	return appendTaskNotices(ctx, tx, broker, issue, messages)
}

func appendTaskNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, notices []taskNoticeMessage) ([]model.Event, error) {
	actor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	author, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&createdAt); err != nil {
		return nil, err
	}
	var emitted []model.Event
	for _, notice := range notices {
		target := "session:" + notice.session
		message := model.Message{
			ID: uuid.NewString(), IssueKey: &issue, Author: actor, Target: &target,
			Body: notice.body, CreatedAt: createdAt,
		}
		node, err := planMessageNode(ctx, tx, message.ID, message.IssueKey, nil, actor, message.Target, createdAt)
		if err != nil {
			return nil, err
		}
		index, err := refs.PlanNewItemIndex(refs.ItemMessage, message.Body, text.Origins{}, nil)
		if err != nil {
			return nil, err
		}
		const delivery = "aside"
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			graphstore.QueueNodes(batch, node)
			batch.Queue("insert task notice message", `
				insert into messages (id, issue_key, author, body, target, created_at)
				values ($1, $2, $3, $4, $5, $6)`, message.ID, issue, author, message.Body, target, createdAt)
			index.For(message.ID, createdAt).Queue(batch)
			payload := (messageReplyThread{}).payload(message, model.ReferenceChanges{})
			if err := broker.QueueAppend(batch, messageEvent(message, "message.created", actor, payload), func(event model.Event) {
				emitted = append(emitted, event)
			}); err != nil {
				return err
			}
			refs.QueueStamp(batch, "message", message.ID)
			graphstore.QueueCaused(batch, node, graphstore.LatestEvent)
			batch.Queue("claim task notice delivery", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, '', 'pending', now(), $3)`, message.ID, delivery, author)
			var intents []string
			queueLatestEventDeliveryIntent(batch, deliveryIntentInsert{
				postKind: model.IntentPostMessage, postID: message.ID, target: target, attempt: 1,
				eventOwner: messageEventOwnerKey(message, target), addressee: notice.session,
				reason: model.IntentReasonDirect, delivery: delivery, dedupeID: model.MessageIdempotencyKey(message.ID, delivery),
			}, &intents)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return emitted, nil
}

func taskDependentNoticeBody(notice workflowstore.TaskDependentNotice) string {
	input := fmt.Sprintf("Input task `%s` (attempt `%s`) %s", notice.InputTask, notice.InputAttempt, notice.Change)
	if notice.Revision != "" {
		input += fmt.Sprintf(" at revision `%s`", notice.Revision)
	}
	if notice.Check != "" {
		input += fmt.Sprintf(" on check `%s`", notice.Check)
	}
	return fmt.Sprintf("%s. Report `%s`. Your task `%s` (attempt `%s`) continues with its original inputs.",
		input, notice.Receipt, notice.DependentTask, notice.DependentAttempt)
}
