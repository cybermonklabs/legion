package api

import (
	"context"
	"encoding/json"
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
	return fmt.Sprintf("%s%s:%s:%s:%d", taskFixFindingIntentPrefix, run, receipt, fix.ID, fix.LatestLaunch().Number)
}

var pullsEveryReaderMayKnow = func(ctx context.Context, tx pgx.Tx, issue, repository string, numbers []int) (bool, error) {
	return true, nil
}

// everyReaderMayKnow reports whether every reader of the issue may know each of the pull requests. Without numbers it
// reports whether nothing at all can be hidden from a reader of the issue. The check settler asks a server that has no
// deps, so an answer can come only from tx.
func (s *server) everyReaderMayKnow(ctx context.Context, tx pgx.Tx, issue, repository string, numbers []int) (bool, error) {
	return pullsEveryReaderMayKnow(ctx, tx, issue, repository, numbers)
}

func (s *server) askOncePerPull(ctx context.Context, tx pgx.Tx, issue string) func([]report.ResultPullRequest) (bool, error) {
	answers := make(map[report.ResultPullRequest]bool)
	ask := func(pull report.ResultPullRequest, numbers []int) (bool, error) {
		if known, asked := answers[pull]; asked {
			return known, nil
		}
		known, err := s.everyReaderMayKnow(ctx, tx, issue, pull.Repository, numbers)
		if err == nil {
			answers[pull] = known
		}
		return known, err
	}
	return func(pulls []report.ResultPullRequest) (bool, error) {
		if len(pulls) == 0 {
			return ask(report.ResultPullRequest{}, nil)
		}
		for _, pull := range pulls {
			if known, err := ask(pull, []int{pull.Number}); err != nil || !known {
				return false, err
			}
		}
		return true, nil
	}
}

func noticeRevision(revision string, known bool) string {
	if !known {
		return ""
	}
	return fmt.Sprintf(" at revision `%s`", revision)
}

func (s *server) appendTaskDependentNotices(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, before workflowstore.TaskNoticeBasis, findings ...taskFixNoticeSource) ([]model.Event, error) {
	workflow, err := workflowstore.ReadTaskWorkflowAs(ctx, tx, store.OwnerReadsTaskWorkflow, issue)
	if err != nil {
		return nil, err
	}
	readersKnow := s.askOncePerPull(ctx, tx, issue)
	notices := workflow.DependentNotices(before)
	messages := make([]taskNoticeMessage, 0, len(notices))
	for _, notice := range notices {
		if notice.Revision != "" {
			known, err := readersKnow(notice.Pulls)
			if err != nil {
				return nil, err
			}
			if !known {
				notice.Revision = ""
			}
		}
		messages = append(messages, taskNoticeMessage{session: notice.Session, body: taskDependentNoticeBody(notice)})
	}
	for _, finding := range findings {
		receipt := finding.receipt
		for _, fix := range workflow.ActiveCIFixTargets(receipt.Run, receipt.ID) {
			known, err := readersKnow(workflow.RevisionPulls(workflow.Attempt(receipt.Run), receipt.Commit))
			if err != nil {
				return nil, err
			}
			body := fmt.Sprintf("A new finding for your CI fix of `%s` (attempt `%s`). Report `%s`%s. %s",
				fix.Task, fix.ID, receipt.ID, noticeRevision(receipt.Commit, known), receipt.Summary)
			if receipt.Body != "" {
				body += "\n\n" + receipt.Body
			}
			messages = append(messages, taskNoticeMessage{
				session: fix.LatestLaunch().Session, body: body, sourceID: finding.event.ID, sourceSeq: int64(finding.event.Seq),
				dedupeID: taskFixFindingIntentKey(receipt.Run, receipt.ID, fix),
			})
		}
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
			known, err := readersKnow(workflow.RevisionPulls(workflow.Attempt(failure.Source), failure.Head))
			if err != nil {
				return nil, err
			}
			body := fmt.Sprintf("The CI fix reported no change. Check `%s` still fails%s. Fix report `%s`.",
				failure.Check, noticeRevision(failure.Head, known), receipt.ID)
			if known && failure.JobName != nil {
				body += " Job: " + *failure.JobName + "."
			}
			if known && failure.LogURL != nil {
				body += " " + *failure.LogURL
			}
			messages = append(messages, taskNoticeMessage{
				session: architect, body: body, sourceID: finding.event.ID, sourceSeq: int64(finding.event.Seq),
			})
		}
	}
	return appendTaskNotices(ctx, tx, broker, issue, messages)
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
func (s *server) readPlanCancellationNotices(ctx context.Context, tx pgx.Tx, issue string, previous *workflowstore.Plan, reasons map[string]string) (workers, architect []taskNoticeMessage, err error) {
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
	architect, err = s.cancelledTaskPullNotices(ctx, tx, issue, keys, reasons)
	return workers, architect, err
}

// Read obsolete open pulls before plan sync retires the original slot. The
// owner closes them; cancellation only sends a notice to the current architect.
func (s *server) cancelledTaskPullNotices(ctx context.Context, tx pgx.Tx, issue string, keys []string, reasons map[string]string) ([]taskNoticeMessage, error) {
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
	workflow, err := workflowstore.ReadTaskWorkflowAs(ctx, tx, store.OwnerReadsTaskWorkflow, issue)
	if err != nil {
		return nil, err
	}
	seen := make(map[report.ResultPullRequest]bool, len(bound))
	var notices []taskNoticeMessage
	add := func(task string, pull report.ResultPullRequest) error {
		pull.Repository = strings.ToLower(pull.Repository)
		if seen[pull] {
			return nil
		}
		seen[pull] = true
		known, err := s.everyReaderMayKnow(ctx, tx, issue, pull.Repository, []int{pull.Number})
		if err != nil {
			return err
		}
		var address string
		if known {
			address = fmt.Sprintf(" https://github.com/%s/pull/%d", pull.Repository, pull.Number)
		}
		notices = append(notices, taskNoticeMessage{body: fmt.Sprintf(
			"Task `%s` was cancelled. Its obsolete pull request%s is still open for its owner to close. Reason: %s",
			task, address, reasons[task])})
		return nil
	}
	for _, pull := range bound {
		if err := add(pull.task, pull.ref); err != nil {
			return nil, err
		}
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
			if err := add(slot.ID, report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}); err != nil {
				return nil, err
			}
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
