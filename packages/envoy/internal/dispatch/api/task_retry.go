package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskRetryKey struct{}

type taskRetryRecovery struct {
	Issue    string            `json:"task_retry_issue"`
	Project  string            `json:"task_retry_project"`
	Status   int               `json:"status"`
	Grant    *report.TaskGrant `json:"grant,omitempty"`
	Refusal  *errorBody        `json:"refusal,omitempty"`
	EventIDs []int64           `json:"event_ids"`
}

func writeTaskRetry(w http.ResponseWriter, receipt taskRetryRecovery) {
	if receipt.Refusal != nil {
		WriteJSON(w, receipt.Status, receipt.Refusal)
		return
	}
	WriteJSON(w, receipt.Status, receipt.Grant)
}

func (s *server) replayTaskRetry(w http.ResponseWriter, r *http.Request, receipt taskRetryRecovery, _ []byte) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if receipt.Issue != r.PathValue("key") || !writer.provesProjectDaemon(receipt.Project) {
		s.writeHandlerError(w, r, errReportDaemon)
		return
	}
	pool, err := s.readyPool()
	if err == nil {
		err = taskSourceScope(r.Context(), pool, writer, receipt.Issue)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = errorf(apicode.IssueNotFound, "issue not found")
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, namesRecipients := w.(*writeRecipientWriter); namesRecipients && receipt.Grant != nil && receipt.EventIDs != nil {
		WriteJSON(w, receipt.Status, struct {
			report.TaskGrant
			writeRecipientFields
		}{*receipt.Grant, writeRecipientFields{Recipients: s.writeRecipients(r.Context(), receipt.EventIDs)}})
		return
	}
	writeTaskRetry(w, receipt)
}

func decodedTaskRetry(r *http.Request) bool {
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		return false
	}
	take, ok := decoded.body.(report.TaskTake)
	return ok && take.Retry != nil
}

func taskRetryRefusal(r *http.Request, err error) (*errorBody, int) {
	var refused *apiError
	if !errors.As(taskWriteError(err), &refused) {
		return nil, 0
	}
	name, status := renderCode(requestAPIVersion(r), refused.code, refused.statusOverride)
	if status != http.StatusConflict && status != http.StatusForbidden && status != http.StatusNotFound && status != http.StatusBadRequest {
		return nil, 0
	}
	return &errorBody{Code: name, Error: refused.message}, status
}

func validateTaskRetryRequest(r *http.Request, take report.TaskTake) (*http.Request, error) {
	key, ok := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !ok || key.key != take.RequestID {
		return r, errorf(apicode.KeyInvalid, "a task retry requires an Idempotency-Key matching request_id")
	}
	if take.HeldAttempt != "" {
		return r, errorf(apicode.RunReportInput, "a task retry cannot observe a held grant")
	}
	if take.Retry.Round == "" && (take.Retry.CI == nil || len(take.Retry.Reports) != 0) {
		return r, errorf(apicode.RunReportInput, "a task retry needs a failure round with its reports or a CI failure")
	}
	return r.WithContext(context.WithValue(r.Context(), taskRetryKey{}, true)), nil
}

func readTaskGraphForWrite(ctx context.Context, tx pgx.Tx, writer issueWriter, issue, teamIssue string, retry bool) (*workflowstore.TaskWorkflow, error) {
	dependencies := taskDependencyContext(ctx, writer.callerProject)
	if !retry {
		if err := store.LockOwners(ctx, tx, taskTakeOwners(issue, teamIssue)...); err != nil {
			return nil, err
		}
		if err := taskSourceScope(ctx, tx, writer, issue); err != nil {
			return nil, err
		}
		return workflowstore.ReadTaskWorkflow(dependencies, tx, issue)
	}
	if err := taskSourceScope(ctx, tx, writer, issue); err != nil {
		return nil, err
	}
	return restartOnNewOwners(func() (*workflowstore.TaskWorkflow, error) {
		_, keys, err := workflowstore.ReadTaskWorkflowWithDependencyOwners(dependencies, tx, issue)
		if err != nil {
			return nil, err
		}
		return lockTaskRetryGraph(ctx, dependencies, tx, writer, issue, teamIssue, keys)
	})
}

// A savepoint releases the entire owner set if a dependency acquired a different
// owner during discovery. Each round takes the source, team and inputs together.
func lockTaskRetryGraph(ctx, dependencies context.Context, tx pgx.Tx, writer issueWriter, issue, teamIssue string, keys []string) (*workflowstore.TaskWorkflow, error) {
	held, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer held.Rollback(ctx)
	owners := taskTakeOwners(issue, teamIssue)
	for _, key := range keys {
		if key != issue && key != teamIssue {
			owners = append(owners, store.IssueOwner(key))
		}
	}
	if err := store.LockOwners(ctx, held, owners...); err != nil {
		return nil, err
	}
	if err := taskSourceScope(ctx, held, writer, issue); err != nil {
		return nil, err
	}
	w, current, err := workflowstore.ReadTaskWorkflowWithDependencyOwners(dependencies, held, issue)
	if err != nil {
		return nil, err
	}
	for _, key := range current {
		if key != teamIssue {
			if _, found := slices.BinarySearch(keys, key); !found {
				return nil, errEvidenceOwnersChanged
			}
		}
	}
	if err := held.Commit(ctx); err != nil {
		return nil, err
	}
	return w, nil
}
