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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func taskFixFindingIntentKey(run, receipt string, fix *workflowstore.TaskAttempt) string {
	return fmt.Sprintf("%s%s:%s:%s:%d", core.TaskFixFindingIntentPrefix, run, receipt, fix.ID, fix.LatestLaunch().Number)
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
		for _, fix := range workflow.ActiveCIFixTargets(receipt.Run, receipt.ID) {
			body := fmt.Sprintf("A new finding for your CI fix of `%s` (attempt `%s`). Report `%s` at revision `%s`. %s",
				fix.Task, fix.ID, receipt.ID, receipt.Commit, receipt.Summary)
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
		architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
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
		node, err := core.PlanMessageNode(ctx, tx, message.ID, message.IssueKey, nil, actor, message.Target, createdAt)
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
		intent := core.DeliveryIntentInsert{
			PostKind: model.IntentPostMessage, PostID: message.ID, Target: target, Attempt: 1,
			EventOwner: core.MessageEventOwnerKey(message, target), Addressee: notice.session,
			Reason: model.IntentReasonDirect, Delivery: delivery, DedupeID: model.MessageIdempotencyKey(message.ID, delivery),
		}
		if notice.dedupeID != "" {
			intent.DedupeID = notice.dedupeID
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			batch.Queue("insert task notice message", `
				insert into messages (id, issue_key, author, body, target, created_at)
				values ($1, $2, $3, $4, $5, $6)`, message.ID, issue, author, message.Body, target, createdAt)
			index.For(message.ID, createdAt).Queue(batch)
			payload := (core.MessageReplyThread{}).Payload(message, model.ReferenceChanges{})
			if err := broker.QueueAppend(batch, core.MessageEvent(message, model.MessageCreated, actor, payload), func(event model.Event) {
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
				core.QueueLatestEventDeliveryIntent(batch, intent, &intents)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if notice.sourceID != 0 {
			if _, _, err := core.InsertDeliveryIntentTx(ctx, tx, intent, &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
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
		task    string
		binding taskArchivePull
	}
	rows, err := tx.Query(ctx, `
		select slot.task_id, binding.repo, binding.number, coalesce(binding.original_repository_id, 0),
			coalesce(binding.original_pull_request_id, 0)
		from workflow_task_slots slot
		join workflow_task_pull_requests binding using (issue_key, task_key)
		where slot.issue_key = $1 and slot.task_key = any($2::text[]) and not slot.cancelled
		order by binding.repo, binding.number
	`, issue, keys)
	if err != nil {
		return nil, err
	}
	bound, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (originalPull, error) {
		var pull originalPull
		err := row.Scan(&pull.task, &pull.binding.repository, &pull.binding.number, &pull.binding.repositoryID, &pull.binding.id)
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
	type boundSubject struct {
		repo   string
		number int
	}
	boundSubjects := make(map[boundSubject]bool, len(bound))
	for _, pull := range bound {
		b := pull.binding
		boundSubjects[boundSubject{strings.ToLower(b.repository), b.number}] = true
		head, err := b.readHead(ctx, tx)
		if err != nil {
			return nil, err
		}
		if b.repositoryID == 0 || b.id == 0 {
			head, err = workflowstore.ReadTaskPullHead(ctx, tx, b.repository, b.number)
			if err != nil {
				return nil, err
			}
		}
		if !head.Ambiguous && head.Issue == issue && head.State == "open" {
			add(pull.task, report.ResultPullRequest{Repository: head.Repository, Number: b.number})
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
		ref := workflow.RecordedResultPull(a)
		if ref == nil {
			continue
		}
		if ref.RepositoryID > 0 && ref.PullID > 0 {
			head, err := workflowstore.ReadTaskPullHeadByID(ctx, tx, ref.Number, ref.RepositoryID, ref.PullID)
			if err != nil {
				return nil, err
			}
			if head.State == "open" && !head.Ambiguous && head.AttributionComplete && (head.Issue == issue || head.Issue == "") &&
				head.InRepository != nil && *head.InRepository {
				add(slot.ID, report.ResultPullRequest{Repository: head.Repository, Number: ref.Number})
			}
			continue
		}
		if boundSubjects[boundSubject{strings.ToLower(ref.Repository), ref.Number}] {
			continue
		}
		if pull := workflow.ReportedPull(a); pull != nil && pull.State == "open" && pull.HeadRepository != "" &&
			ref.MatchesIdentity(pull.RepositoryID, pull.PullID) {
			add(slot.ID, report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number})
		}
	}
	if len(notices) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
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
