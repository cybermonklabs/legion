package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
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
	createdAt, err := writequeue.ReadNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(notices))
	for index := range ids {
		ids[index] = core.CommentRowID()
	}
	slices.Sort(ids)
	actor := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	writer := &server{Server: &core.Server{Deps: core.Deps{Events: broker}}}
	queue := writequeue.New(tx, writequeue.Hooks{})
	defer queue.Discard()
	planned := make([]struct {
		comment model.Comment
		reads   core.CommentReads
		stored  core.CommentStoreWrite
	}, len(notices))
	for index, notice := range notices {
		mode := "aside"
		if notice.sourceID != 0 {
			mode = "btw"
		}
		mention := core.MentionForTarget("session:"+notice.session, mode)
		comment := model.Comment{
			ID: ids[index], IssueKey: issue, Author: actor, Body: notice.body,
			Mentions: []model.Mention{mention}, Deliveries: []model.CommentDelivery{},
		}
		if issue == nil {
			comment.DirectSessionID = &notice.session
		}
		reads, err := core.ReadNewComment(ctx, tx, comment)
		if err != nil {
			return nil, err
		}
		reads.CreatedAt = createdAt
		if issue == nil {
			reads.Project, reads.Parties = graphstore.CommentScope("", "", notice.session, actor)
		}
		stored, err := core.QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", reads)
		if err != nil {
			return nil, err
		}
		stored.Cause = cause
		planned[index].comment, planned[index].reads, planned[index].stored = comment, reads, stored
	}
	emitted := make([]*model.Event, 0, len(notices))
	for index, notice := range notices {
		comment, reads, stored := planned[index].comment, planned[index].reads, planned[index].stored
		mention := comment.Mentions[0]
		if err := core.QueueExec(queue, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			return nil, err
		}
		attemptOf := core.AttemptDelivery{QueuesUnknownSession: true, RequestedBy: &actor, CreatedAt: &createdAt}
		var attempt model.CommentDelivery
		if err := core.QueueMentionAttempt(queue, comment.ID, mention, attemptOf, &attempt); err != nil {
			return nil, err
		}
		indexing, err := refs.PlanItemIndex(reads.Item.Index, refs.ItemComment, comment.ID, comment.Body, text.Origins{}, createdAt, nil, nil)
		if err != nil {
			return nil, err
		}
		if err := queue.Queue(func(batch *store.WriteBatch) error {
			indexing.Queue(batch)
			return nil
		}); err != nil {
			return nil, err
		}
		event, err := writer.QueueCommentCreated(ctx, tx, queue, core.CommentOwner(comment), &comment, "", core.CommentThreadTarget{}, "",
			model.ReferenceChanges{}, core.CommentResolution{Mentions: comment.Mentions}, stored, reads)
		if err != nil {
			return nil, err
		}
		emitted = append(emitted, event)
		if notice.sourceID == 0 {
			var intents []string
			if err := core.QueueMentionIntents(queue, comment, comment.Mentions, attemptOf, &intents); err != nil {
				return nil, err
			}
		}
	}
	if err := queue.Send(ctx); err != nil {
		return nil, err
	}
	for index, notice := range notices {
		if notice.sourceID == 0 {
			continue
		}
		comment := planned[index].comment
		if _, _, err := core.InsertDeliveryIntentTx(ctx, tx, taskNoticeIntent(comment, notice), &notice.sourceID, notice.sourceSeq, createdAt); err != nil {
			return nil, err
		}
	}
	return core.AppendedEvents(emitted...), nil
}

func taskNoticeIntent(comment model.Comment, notice taskNoticeMessage) core.DeliveryIntentInsert {
	mode := "aside"
	if notice.sourceID != 0 {
		mode = "btw"
	}
	target := "session:" + notice.session
	key := notice.dedupeID
	if key == "" {
		key = model.CommentMentionIdempotencyKey(comment.ID, target, mode, 1)
	}
	return core.DeliveryIntentInsert{
		PostKind: model.IntentPostComment, PostID: comment.ID, Target: target, Attempt: 1,
		EventOwner: core.CommentEventOwnerKey(comment), Addressee: notice.session,
		Reason: model.IntentReasonMention, Delivery: mode, DedupeID: key,
	}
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
