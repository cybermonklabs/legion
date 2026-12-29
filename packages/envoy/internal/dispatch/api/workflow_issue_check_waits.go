package api

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) writeIssueCheckWait(w http.ResponseWriter, r *http.Request, input *report.IssueCheckWaitDeclaration, wake *report.IssueCheckWaitWake) {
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
	if !writer.provesProjectDaemon(legionProjectOf(issue)) {
		s.writeHandlerError(w, r, errReportDaemon)
		return
	}
	ctx := r.Context()
	var read *verifiedCloseCheckRead
	if input != nil {
		input.WaitingOn = strings.TrimSpace(input.WaitingOn)
		input.Check = strings.TrimSpace(input.Check)
		input.Merge = strings.TrimSpace(input.Merge)
		input.WakeAt = input.WakeAt.UTC().Truncate(time.Microsecond)
		if input.WaitingOn == "" || input.WakeAt.IsZero() || input.WakeAt.Sub(s.clock().Now()) > 24*time.Hour ||
			(input.Check == "") != (input.Merge == "") {
			writeError(w, r, apicode.InvalidAsk, "an issue check wait needs a reason and a deadline at most 24 hours ahead, and may specify a check and protected merge together")
			return
		}
		read, err = s.readVerifiedCloseChecks(ctx, issue)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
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
	var event *model.Event
	var held report.IssueCheckWait
	if input != nil {
		held, event, err = s.declareIssueCheckWait(ctx, tx, writer.actor, workflow, id, *input, read)
	} else {
		held, event, err = s.receiveIssueCheckWait(ctx, tx, writer.actor, workflow, id, *wake)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(ctx, *event)
	}
	WriteJSON(w, http.StatusOK, issueCheckWaitView(held))
}

func issueCheckWaitView(held report.IssueCheckWait) workflowstore.WorkflowWait {
	return workflowstore.WorkflowWait{ID: held.ID, Current: held.Current && held.EndedAt == nil, Deadline: &held.WakeAt, IssueCheckWait: &held}
}

func checkWaitArchitect(ctx context.Context, tx pgx.Tx, issue string, proof report.IssueCheckWaitHolder) (bool, error) {
	holders, _, err := readIssueRoleHolderSet(ctx, tx, issue)
	var current issueRoleHolderSetRecord
	for _, holder := range holders.Holders {
		if holder.Role == specWriterArchitectRole && holder.daemonProven && holder.Claim != "" &&
			(current.Session == "" || foldWins(holder, current)) {
			current = holder
		}
	}
	return proof.Generation > 0 && current.Session == proof.Session && proof.Session != "" && current.Claim == proof.Claim, err
}

func (s *server) declareIssueCheckWait(ctx context.Context, tx pgx.Tx, actor model.Actor, workflow *workflowstore.TaskWorkflow,
	id string, input report.IssueCheckWaitDeclaration, read *verifiedCloseCheckRead,
) (report.IssueCheckWait, *model.Event, error) {
	var zero report.IssueCheckWait
	current, err := checkWaitArchitect(ctx, tx, workflow.Issue, input.IssueCheckWaitHolder)
	if err != nil {
		return zero, nil, err
	}
	if !current {
		return zero, nil, errWorkflowWaitAuthority
	}
	waits, err := workflow.IssueCheckWaits(ctx, tx, &id)
	if err != nil {
		return zero, nil, err
	}
	if len(waits) != 0 {
		held := waits[0]
		if held.IssueCheckWaitHolder == input.IssueCheckWaitHolder && held.WaitingOn == input.WaitingOn && held.WakeAt.Equal(input.WakeAt) &&
			(input.Check == "" || held.Check == input.Check && held.Merge == input.Merge) {
			return held, nil, nil
		}
		return zero, nil, errorf(apicode.IssueChanged, "the wait id already names another declaration")
	}
	if !workflow.Open || read == nil {
		return zero, nil, errorf(apicode.IssueClosed, "a closed issue takes no new wait")
	}
	basis, _, err := s.closeCheckInputsFor(ctx, tx, workflow.Issue, true)
	if err != nil {
		return zero, nil, err
	}
	if !read.inputs.equal(basis) {
		return zero, nil, closeCheckInputsChanged(workflow.Issue)
	}
	held := report.IssueCheckWait{IssueCheckWaitDeclaration: input, ID: id, Issue: workflow.Issue,
		Current: true, CurrentSession: input.Session, CurrentClaim: input.Claim}
	var source *workflowstore.TaskPull
	var digest string
	for _, check := range read.checks {
		_, pending := closeCheckVerdicts([]displaymodel.CheckBlock{check})
		if check.When != checkWhenAfterMerge || len(pending.keys) == 0 || input.Check != "" && check.BlockID != input.Check {
			continue
		}
		for _, subject := range check.ComparedWith {
			merge := subject.MergeCommit
			if merge == "" || input.Merge != "" && input.Merge != merge {
				continue
			}
			repo := cmp.Or(subject.Repo, check.Repo, basis.basis.repo)
			for _, pull := range workflow.PullRequestsForClose() {
				if !pull.Protected || pull.Merge != merge || !strings.EqualFold(pull.Repository, repo) {
					continue
				}
				if source != nil {
					return zero, nil, errorf(apicode.InvalidAsk, "name one pending after-merge check and one protected merge")
				}
				source = &pull
				held.Check, held.CheckArtifact, held.CheckVersion = check.BlockID, check.ArtifactID, check.Version
				held.Repository, held.PullRequest, held.Merge, digest = pull.Repository, pull.Number, merge, check.SHA256
			}
		}
	}
	if source == nil {
		return zero, nil, errorf(apicode.IssueChanged, "the issue has no matching pending after-merge check at a protected merge")
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(workflow.Issue).event("workflow.wait.declared", actor,
		map[string]any{"wait_id": id, "issue_check_wait": held.IssueCheckWaitDeclaration}))
	if err != nil {
		return zero, nil, err
	}
	held.DeclarationEvent, held.DeclaredAt = event.ID, event.CreatedAt
	if err := workflow.InsertIssueCheckWait(ctx, tx, held, *source, digest); err != nil {
		return zero, nil, err
	}
	return held, &event, nil
}

func (s *server) receiveIssueCheckWait(ctx context.Context, tx pgx.Tx, actor model.Actor, workflow *workflowstore.TaskWorkflow,
	id string, wake report.IssueCheckWaitWake,
) (report.IssueCheckWait, *model.Event, error) {
	var zero report.IssueCheckWait
	current, err := checkWaitArchitect(ctx, tx, workflow.Issue, wake.IssueCheckWaitHolder)
	if err != nil {
		return zero, nil, err
	}
	if !current {
		return zero, nil, errWorkflowWaitAuthority
	}
	waits, err := workflow.IssueCheckWaits(ctx, tx, &id)
	if err != nil {
		return zero, nil, err
	}
	if len(waits) != 1 {
		return zero, nil, errorf(apicode.WorkflowWaitMissing, "the issue has no check wait with that id")
	}
	held := waits[0]
	deadline := wake.DeadlineEvent > 0
	if wake.DeclarationEvent != held.DeclarationEvent || deadline == (wake.ResultEvent > 0) {
		return zero, nil, errorf(apicode.InvalidAsk, "name the declaration and either its due deadline or exact result event")
	}
	if deadline && wake.DeadlineEvent == held.DeclarationEvent && held.DeadlineReceipt > 0 ||
		!deadline && held.ResultReceipt > 0 && wake.ResultEvent == held.ResultEvent {
		return held, nil, nil
	}
	if !held.Current {
		return zero, nil, errorf(apicode.IssueChanged, "the issue check wait no longer applies")
	}
	now := s.clock().Now()
	if deadline && (wake.DeadlineEvent != held.DeclarationEvent || now.Before(held.WakeAt) ||
		held.ResultAt != nil && !held.ResultAt.After(held.WakeAt)) || !deadline && (wake.ResultEvent != held.ResultEvent ||
		held.ResultAt == nil || held.ResultAt.After(held.WakeAt) && held.DeadlineReceipt == 0) {
		return zero, nil, errorf(apicode.IssueChanged, "the event does not name the next due wake of this issue check wait")
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(workflow.Issue).event("workflow.wait.acknowledged", actor,
		map[string]any{"wait_id": id, "issue_check_wait": wake}))
	if err != nil {
		return zero, nil, err
	}
	if err := workflowstore.AcknowledgeIssueCheckWait(ctx, tx, workflow.Issue, id, event.ID, event.CreatedAt, wake.ResultEvent, deadline); err != nil {
		return zero, nil, err
	}
	if held.EndedAt == nil {
		held.EndedAt = &event.CreatedAt
	}
	if deadline {
		held.DeadlineReceipt = event.ID
	} else {
		held.ResultReceipt, held.Current = event.ID, false
	}
	return held, &event, nil
}
