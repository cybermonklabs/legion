package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowWaitRequest struct {
	AskID          string                            `json:"ask_id,omitempty" format:"uuid"`
	AskRevision    int                               `json:"ask_revision,omitempty" minimum:"1"`
	Deadline       *time.Time                        `json:"deadline,omitempty"`
	TaskWait       *report.TaskWaitDeclaration       `json:"task_wait,omitempty"`
	IssueCheckWait *report.IssueCheckWaitDeclaration `json:"issue_check_wait,omitempty"`
}

func (s *server) writeTaskWorkflowWait(w http.ResponseWriter, r *http.Request, proof report.TaskWaitProof, declaration *report.TaskWaitDeclaration) {
	issue := r.PathValue("key")
	if !s.requireIssueV2(w, r, issue) {
		return
	}
	id, err := runReportUUID("wait id", r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockIssue(ctx, tx, issue); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := authorizeTaskWait(ctx, tx, workflow, writer, proof, declaration != nil); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	now := s.clock().Now().UTC().Truncate(time.Microsecond)
	var wait report.TaskWait
	var changed bool
	if declaration == nil {
		wait, changed, err = workflow.EndTaskWait(ctx, tx, id, proof, now)
	} else {
		declaration.WaitingOn = strings.TrimSpace(declaration.WaitingOn)
		declaration.WakeAt = declaration.WakeAt.UTC().Truncate(time.Microsecond)
		if declaration.WaitingOn == "" || declaration.WakeAt.IsZero() || declaration.WakeAt.Sub(now) > 24*time.Hour {
			writeError(w, r, apicode.InvalidAsk, "a task wait needs a reason and a deadline at most 24 hours ahead")
			return
		}
		if declaration.WakeOn != nil && !declaration.WakeOn.Valid() {
			writeError(w, r, apicode.InvalidAsk, "a task wait signal needs an exact Envoy topic and the identity of the expected workflow attempt or check head")
			return
		}
		wait, changed, err = workflow.DeclareTaskWait(ctx, tx, id, *declaration, now)
	}
	if err != nil {
		s.writeHandlerError(w, r, taskWriteError(err))
		return
	}
	if changed {
		event, err := s.deps.Events.Append(ctx, tx, issueOwner(issue).event(report.TaskChangedEvent, writer.actor, report.TaskChanged{Task: proof.Task}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.publish(ctx, event)
	} else if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait})
}

func authorizeTaskWait(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, writer issueWriter, proof report.TaskWaitProof, declaring bool) error {
	attempt := workflow.Attempt(proof.Attempt)
	if attempt == nil || attempt.TaskKey != proof.Task {
		return errReportMissing
	}
	var launch *workflowstore.AttemptLaunch
	for i := range attempt.Launches {
		if uint64(attempt.Launches[i].Number) == proof.Launch {
			launch = &attempt.Launches[i]
			break
		}
	}
	if launch == nil || declaring && (launch != attempt.LatestLaunch() || launch.Retired || !workflow.LaunchAllowed(attempt)) {
		return errReportStale
	}
	if proof.Session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return errReportSession
	}
	headers := http.Header{}
	headers.Set("X-Dispatch-Task-Session", proof.Session)
	headers.Set("X-Dispatch-Task-Team", proof.TeamRun)
	headers.Set("X-Dispatch-Task-Binding", proof.BindingID)
	return authorizeTaskLaunchSession(ctx, tx, runReportTarget{issue: workflow.Issue, run: proof.Attempt}, int64(proof.Launch), writer, attempt, launch, true, headers)
}
