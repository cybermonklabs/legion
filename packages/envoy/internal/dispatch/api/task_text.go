package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const taskTextRequestBytes = 16 << 20

var (
	taskTextBodyLimit = bodyLimitOf(taskTextRequestBytes, errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", taskTextRequestBytes))

	errTaskTextMissing = errorf(apicode.TaskTextMissing, "the launch has no saved task text: its daemon sends the worker the text itself")
	errTaskTextStale   = errorf(apicode.RunReportConflict, "the task text was written from a plan or from review inputs that this launch does not have now")
)

func bindTaskText(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt string, number int64,
	given *report.TaskText, confirmed report.Confirmation) (*report.SavedTaskText, error) {
	saved, err := workflowstore.ReadTaskText(ctx, tx, workflow.Issue, attempt, number)
	if err != nil {
		return nil, err
	}
	if saved.BoundAt != nil || given == nil {
		return &saved, nil
	}
	if strings.TrimSpace(given.Text) == "" {
		return nil, errorf(apicode.RunReportInput, "task_text holds no text")
	}
	plan, version := workflow.SelectedPlanVersion()
	if given.PlanID != plan || given.PlanVersion != version || given.ReviewBase != confirmed.ReviewBase ||
		!report.SameReviewComparison(given.ReviewComparison, confirmed.ReviewComparison) {
		return nil, errTaskTextStale
	}
	saved, err = workflowstore.SaveTaskText(ctx, tx, workflow.Issue, attempt, number, *given)
	return &saved, err
}

func (s *server) readTaskText(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, func(write *runReportWrite) (any, error) {
		number, err := runReportLaunchNumber(r)
		if err != nil {
			return nil, err
		}
		ctx := taskDependencyContext(r.Context(), write.writer.callerProject)
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.issue)
		if err != nil {
			return nil, err
		}
		attempt := workflow.Attempt(write.run)
		if attempt == nil {
			return nil, errReportMissing
		}
		ready, err := authorizeCurrentTaskLaunch(ctx, write.tx, workflow, write.runReportTarget, number, attempt.TaskKey, write.writer, http.Header{})
		if err != nil {
			return nil, err
		}
		if !ready {
			return nil, errReportStale
		}
		read, err := workflowstore.RecordTaskTextRead(ctx, write.tx, write.issue, write.run, number)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errTaskTextMissing
		}
		return read, err
	})
}
