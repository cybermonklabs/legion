package delivery

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
)

var errMergeGroupNotRecorded = errors.New("the merge group event was not recorded for the merge-group cancel")

func (in *Intake) recordMergeGroupCancel(ctx context.Context, envelope *contracts.Envelope, payload map[string]string) error {
	repo := payload["repo"]
	listed := func(entry cancel.Entry) bool { return strings.EqualFold(entry.Repo, repo) }
	if !slices.ContainsFunc(in.cancels, listed) {
		return nil
	}
	action, headRef, headSHA := cancel.Action(payload["action"]), payload["head_ref"], payload["head_sha"]
	if (action != cancel.ChecksRequested && action != cancel.Destroyed) || !strings.HasPrefix(headRef, cancel.QueueRefPrefix) || headSHA == "" {
		in.tuning.log.Info("dispatch delivery: the merge-group cancel ignores a merge group event of an action or a ref it does not act on",
			"repo", repo, "action", action, "head_ref", headRef, "head_sha", headSHA, "delivery_guid", envelope.SourceEventID)
		return nil
	}
	if envelope.DedupeKey == "" || envelope.SourceEventID == "" {
		return fmt.Errorf("the merge group envelope of %s names no dedupe key or no delivery GUID (dedupe_key %q, source_event_id %q), so the merge-group cancel cannot record it",
			repo, envelope.DedupeKey, envelope.SourceEventID)
	}
	receivedAt := time.Now()
	for _, entry := range in.cancels {
		if !listed(entry) {
			continue
		}
		recorded, err := cancel.RecordEvent(ctx, in.pool, cancel.Delivery{
			Key: envelope.DedupeKey, GUID: envelope.SourceEventID, Repo: entry.Repo, Workflow: entry.Workflow, Action: action,
			HeadRef: headRef, HeadSHA: headSHA, BaseRef: payload["base_ref"], BaseSHA: payload["base_sha"],
			Reason: payload["reason"], IssuedAt: time.UnixMilli(envelope.IssuedAt),
		}, receivedAt)
		if err != nil {
			return fmt.Errorf("%w: %w", errMergeGroupNotRecorded, err)
		}
		in.tuning.log.Info("dispatch delivery: recorded a merge group event for the merge-group cancel",
			"record", recorded.String(), "repo", entry.Repo, "workflow", entry.Workflow, "action", action, "head_ref", headRef,
			"head_sha", headSHA, "reason", payload["reason"], "delivery_guid", envelope.SourceEventID)
	}
	return nil
}

func (in *Intake) recordMergeGroupCancelRun(ctx context.Context, payload map[string]string) {
	repo, branch := payload["repo"], payload["head_branch"]
	if !strings.HasPrefix("refs/heads/"+branch, cancel.QueueRefPrefix) {
		return
	}
	file := path.Base(payload["path"])
	for _, entry := range in.cancels {
		if !strings.EqualFold(entry.Repo, repo) || entry.Workflow != file {
			continue
		}
		runID, idErr := strconv.ParseInt(payload["run_id"], 10, 64)
		attempt, attemptErr := strconv.ParseInt(payload["run_attempt"], 10, 32)
		updated, updatedErr := time.Parse(time.RFC3339, payload["updated_at"])
		if err := errors.Join(idErr, attemptErr, updatedErr); err != nil {
			in.tuning.log.Warn("dispatch delivery: a workflow run's payload names no run, attempt or update time the merge-group cancel can record",
				"repo", repo, "workflow", entry.Workflow, "run_id", payload["run_id"], "run_attempt", payload["run_attempt"],
				"updated_at", payload["updated_at"], "error", err)
			return
		}
		if _, err := cancel.RecordRun(ctx, in.pool, cancel.RunRecord{
			Repo: entry.Repo, Workflow: entry.Workflow, ID: runID, Attempt: int(attempt), Event: payload["event"],
			HeadBranch: branch, HeadSHA: payload["head_sha"], Status: payload["status"], UpdatedAt: updated,
		}, time.Now()); err != nil {
			in.tuning.log.Warn("dispatch delivery: a workflow run was not recorded for the merge-group cancel",
				"repo", entry.Repo, "workflow", entry.Workflow, "run_id", runID, "status", payload["status"], "error", err)
		}
	}
}
