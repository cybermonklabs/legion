package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskNoticeMessage struct {
	session   string
	body      string
	sourceID  int64
	sourceSeq int64
	dedupeID  string
}

type taskFixNoticeSource struct {
	receipt report.Receipt
	event   model.Event
}

const taskFixFindingIntentPrefix = "task-ci-finding:"

func taskFixFindingIntentKey(run, receipt string, fix *workflowstore.TaskAttempt) string {
	return fmt.Sprintf("%s%d", taskFixFindingIntentSubject(run, receipt, fix.ID), fix.LatestLaunch().Number)
}

func taskFixFindingIntentSubject(run, receipt, fix string) string {
	return taskFixFindingIntentPrefix + run + ":" + receipt + ":" + fix + ":"
}

func appendTaskDependentNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, before workflowstore.TaskNoticeBasis, findings ...taskFixNoticeSource) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	notices := workflow.DependentNotices(before)
	messages := make([]taskNoticeMessage, 0, len(notices))
	for _, notice := range notices {
		messages = append(messages, taskNoticeMessage{session: notice.Session, body: taskDependentNoticeBody(notice)})
	}
	for _, finding := range findings {
		receipt := finding.receipt
		active, err := taskFixFindingMessages(ctx, tx, issue, finding, workflow.ActiveCIFixTargets(receipt.Run, receipt.ID))
		if err != nil {
			return nil, err
		}
		messages = append(messages, active...)
		failures := workflow.UnresolvedCIFixFailures(receipt.Run, receipt.ID)
		if len(failures) == 0 {
			continue
		}
		architect, err := currentTaskArchitect(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if architect == "" {
			continue
		}
		for _, failure := range failures {
			body := fmt.Sprintf("The CI fix reported no change. Check `%s` still fails at revision `%s`. Fix report `%s`.",
				failure.Check, failure.Head, receipt.ID)
			if failure.JobName != nil {
				body += " Job: " + *failure.JobName + "."
			}
			if failure.LogURL != nil {
				body += " " + *failure.LogURL
			}
			messages = append(messages, taskNoticeMessage{
				session: architect, body: body, sourceID: finding.event.ID, sourceSeq: int64(finding.event.Seq),
			})
		}
	}
	return appendTaskNotices(ctx, tx, broker, issue, messages)
}

func appendConfirmedFixFindings(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue, attempt string) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var notices []taskNoticeMessage
	for _, member := range workflow.Attempts {
		if member.Report == nil || member.Decision != report.TaskFail {
			continue
		}
		targets := workflow.ActiveCIFixTargets(member.ID, member.Report.ID)
		targets = slices.DeleteFunc(targets, func(fix *workflowstore.TaskAttempt) bool { return fix.ID != attempt })
		messages, err := taskFixFindingMessages(ctx, tx, issue, taskFixNoticeSource{receipt: *member.Report}, targets)
		if err != nil {
			return nil, err
		}
		notices = append(notices, messages...)
	}
	return appendTaskNotices(ctx, tx, broker, issue, notices)
}

func taskFixFindingMessages(ctx context.Context, tx pgx.Tx, issue string, finding taskFixNoticeSource, targets []*workflowstore.TaskAttempt) ([]taskNoticeMessage, error) {
	receipt := finding.receipt
	if len(targets) == 0 {
		return nil, nil
	}
	event := finding.event
	if event.ID == 0 {
		err := tx.QueryRow(ctx, `select id, seq from events
			where issue_key = $1 and type = $2 and payload->>'receipt' = $3`, issue, report.Event, receipt.ID).
			Scan(&event.ID, &event.Seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var notices []taskNoticeMessage
	for _, fix := range targets {
		dedupe := taskFixFindingIntentKey(receipt.Run, receipt.ID, fix)
		var exists bool
		session := fix.LatestLaunch().Session
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from delivery_intents where event_id = $1 and
				(dedupe_id = $2 or addressee = $3 and state in ('sent', 'queued') and starts_with(dedupe_id, $4)))`,
			event.ID, dedupe, session, taskFixFindingIntentSubject(receipt.Run, receipt.ID, fix.ID)).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			continue
		}
		body := fmt.Sprintf("A new finding for your CI fix of `%s` (attempt `%s`). Report `%s` at revision `%s`. %s",
			fix.Task, fix.ID, receipt.ID, receipt.Commit, receipt.Summary)
		if receipt.Body != "" {
			body += "\n\n" + receipt.Body
		}
		notices = append(notices, taskNoticeMessage{
			session: session, body: body, sourceID: event.ID,
			sourceSeq: int64(event.Seq), dedupeID: dedupe,
		})
	}
	return notices, nil
}

func appendTaskNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, notices []taskNoticeMessage) ([]model.Event, error) {
	return appendTaskNoticeMessages(ctx, tx, broker, &issue, graphstore.LatestEvent, notices)
}

func appendTaskNoticeMessages(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue *string, cause int64, notices []taskNoticeMessage) ([]model.Event, error) {
	if len(notices) == 0 {
		return nil, nil
	}
	if issue != nil {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(*issue)); err != nil {
			return nil, err
		}
	}
	actor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	author, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&createdAt); err != nil {
		return nil, err
	}
	messages := make([]model.Message, len(notices))
	nodes := make([]graphstore.Uncaused, len(notices))
	for i, notice := range notices {
		target := "session:" + notice.session
		message := model.Message{
			ID: uuid.NewString(), IssueKey: issue, Author: actor, Target: &target,
			Body: notice.body, CreatedAt: createdAt,
		}
		node, err := planMessageNode(ctx, tx, message.ID, message.IssueKey, nil, actor, message.Target, createdAt)
		if err != nil {
			return nil, err
		}
		messages[i], nodes[i] = message, node
	}
	nodeOrder := slices.Clone(nodes)
	slices.SortFunc(nodeOrder, func(a, b graphstore.Uncaused) int {
		return strings.Compare(a.Nodes[0].ID, b.Nodes[0].ID)
	})
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, node := range nodeOrder {
			graphstore.QueueNodes(batch, node)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	emitted := make([]model.Event, 0, len(notices))
	for i, notice := range notices {
		message := messages[i]
		target := *message.Target
		index, err := refs.PlanNewItemIndex(refs.ItemMessage, message.Body, text.Origins{}, nil)
		if err != nil {
			return nil, err
		}
		delivery, session := "aside", ""
		if notice.sourceID != 0 {
			delivery, session = "btw", notice.session
		}
		intent := deliveryIntentInsert{
			postKind: model.IntentPostMessage, postID: message.ID, target: target, attempt: 1,
			eventOwner: messageEventOwnerKey(message, target), addressee: notice.session,
			reason: model.IntentReasonDirect, delivery: delivery, dedupeID: model.MessageIdempotencyKey(message.ID, delivery),
		}
		if notice.dedupeID != "" {
			intent.dedupeID = notice.dedupeID
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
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
			if issue != nil {
				refs.QueueStamp(batch, "message", message.ID)
			}
			graphstore.QueueCaused(batch, nodes[i], cause)
			batch.Queue("claim task notice delivery", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, $3, 'pending', now(), $4)`, message.ID, delivery, session, author)
			if notice.sourceID == 0 {
				var intents []string
				queueLatestEventDeliveryIntent(batch, intent, &intents)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if notice.sourceID != 0 {
			if _, _, err := insertDeliveryIntentTx(ctx, tx, intent, &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
				return nil, err
			}
		}
	}
	return emitted, nil
}

// Read the slot's launch before the plan sync removes its current attempt.
func readPlanCancellationNotices(ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, reasons map[string]string) (workers, architect []taskNoticeMessage, err error) {
	keys := make([]string, 0, len(reasons))
	for _, task := range previous.Tasks {
		if _, cancelled := reasons[task.ID]; cancelled {
			keys = append(keys, task.TaskKey())
		}
	}
	rows, err := tx.Query(ctx, `
		select s.task_id, last.session
		from workflow_task_slots s
		join lateral (
			select l.session, l.retired, l.ended_at
			from workflow_run_launches l
			where l.issue_key = s.issue_key and l.run_id = s.attempt
			order by l.launch desc limit 1
		) last on not last.retired and last.ended_at is null and last.session <> ''
		where s.issue_key = $1 and s.task_key = any($2::text[]) and not s.cancelled and s.closed_at is null
		order by s.task_key
	`, issue, keys)
	if err != nil {
		return nil, nil, err
	}
	workers, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskNoticeMessage, error) {
		var notice taskNoticeMessage
		var task string
		if err := row.Scan(&task, &notice.session); err != nil {
			return taskNoticeMessage{}, err
		}
		notice.body = fmt.Sprintf("Task `%s` was cancelled. Reason: %s", task, reasons[task])
		return notice, nil
	})
	if err != nil {
		return nil, nil, err
	}
	architect, err = cancelledTaskPullNotices(ctx, tx, issue, keys, reasons)
	return workers, architect, err
}

// Read obsolete open pulls before plan sync retires the original slot. The
// owner closes them; cancellation only sends a notice to the current architect.
func cancelledTaskPullNotices(ctx context.Context, tx pgx.Tx, issue string, keys []string, reasons map[string]string) ([]taskNoticeMessage, error) {
	type originalPull struct {
		task string
		ref  report.ResultPullRequest
	}
	rows, err := tx.Query(ctx, `
		select slot.task_id, pull.repo, pull.number
		from workflow_task_slots slot
		join workflow_task_pull_requests binding using (issue_key, task_key)
		join pull_request_heads pull on pull.repo = binding.repo and pull.number = binding.number and pull.issue_key = slot.issue_key
		where slot.issue_key = $1 and slot.task_key = any($2::text[]) and not slot.cancelled and pull.state = 'open'
		order by pull.repo, pull.number
	`, issue, keys)
	if err != nil {
		return nil, err
	}
	bound, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (originalPull, error) {
		var pull originalPull
		err := row.Scan(&pull.task, &pull.ref.Repository, &pull.ref.Number)
		return pull, err
	})
	if err != nil {
		return nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	seen := make(map[report.ResultPullRequest]bool, len(bound))
	var notices []taskNoticeMessage
	add := func(task string, pull report.ResultPullRequest) {
		pull.Repository = strings.ToLower(pull.Repository)
		if seen[pull] {
			return
		}
		seen[pull] = true
		notices = append(notices, taskNoticeMessage{body: fmt.Sprintf(
			"Task `%s` was cancelled. Its obsolete pull request https://github.com/%s/pull/%d is still open for its owner to close. Reason: %s",
			task, pull.Repository, pull.Number, reasons[task])})
	}
	for _, pull := range bound {
		add(pull.task, pull.ref)
	}
	for index := range workflow.Attempts {
		a := &workflow.Attempts[index]
		if !workflowstore.PlanTask(a.Definition).ProducesWork() || !slices.Contains(keys, a.TaskKey) {
			continue
		}
		slot := workflow.Slot(a.TaskKey)
		if slot == nil || slot.Cancelled {
			continue
		}
		if pull := workflow.ReportedPull(a); pull != nil && pull.State == "open" && pull.HeadRepository != "" {
			add(slot.ID, report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number})
		}
	}
	if len(notices) == 0 {
		return nil, nil
	}
	architect, err := currentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	for index := range notices {
		notices[index].session = architect
	}
	return notices, nil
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
