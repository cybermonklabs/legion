package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

// errMergeGroupNotRecorded is a merge group event of a repository of the merge-group cancel's that
// recordMergeGroupCancel could not record, which deliver hands back to NATS for redelivery.
var errMergeGroupNotRecorded = errors.New("the merge group event was not recorded for the merge-group cancel")

// recordMergeGroupCancel records a merge group event of a repository the merge-group cancel's
// entries name (cancels, DISPATCH_MERGE_GROUP_CANCELS), once for each workflow they name for it
// (cancel.RecordEvent), under the envelope's dedupe key and with its source_event_id, GitHub's
// delivery GUID; never under its event_id, which each publish generates anew, so a repeated
// delivery of the same webhook finds the event the first recorded. It records only the two actions
// the cancel acts on, checks_requested and destroyed, of a group whose head_ref is a merge queue
// branch (cancel.QueueRefPrefix) and whose head it names, and ignores any other merge group event
// of such a repository with one log line; a repository the entries do not name it ignores with
// none, since such a merge group reaches the intake for the merge window alone. It makes no GitHub
// request and waits on no timer: the cancel worker reads GitHub, woken by the record's
// notification (cancel.Channel).
//
// A record that fails is errMergeGroupNotRecorded, which deliver hands back for redelivery as it
// hands back a head row that was not stored, since nothing else records the event: acknowledged,
// the envelope would lose its group's cancel. An envelope that carries no dedupe key or no
// delivery GUID is refused with another error, which deliver logs and acknowledges, since a
// redelivery carries the same envelope.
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

// recordMergeGroupRunHint records the run a workflow run envelope names (cancel.RecordRunHint),
// with the attempt and status it names, where the run's event is merge_group, or workflow_dispatch
// as a replacement's is, on a merge queue branch, of a repository and workflow file an entry of the
// cancel names (cancels). The listener relays the runs of a merge queue branch, since they name no
// pull request (contracts.GithubEnvelopes). Any NATS user granted GitHub's lane can publish such an
// envelope, so the worker reads a recorded run by its ID before it uses it. Each repeated action
// of an attempt, and each redelivery, changes no attempt or status. It makes no GitHub request. A
// run it could not record is logged and costs nothing else: the worker lists the runs as it does
// with no record, so the envelope is acknowledged as every workflow run's is.
func (in *Intake) recordMergeGroupRunHint(ctx context.Context, envelope *contracts.Envelope, payload map[string]string) {
	repo, branch, headSHA, event := payload["repo"], payload["head_branch"], payload["head_sha"], payload["event"]
	if (event != "merge_group" && event != "workflow_dispatch") || !strings.HasPrefix("refs/heads/"+branch, cancel.QueueRefPrefix) || headSHA == "" {
		return
	}
	at := slices.IndexFunc(in.cancels, func(entry cancel.Entry) bool {
		return strings.EqualFold(entry.Repo, repo) && payload["path"] == cancel.WorkflowPath(entry.Workflow)
	})
	if at < 0 {
		return
	}
	entry := in.cancels[at]
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil || runID <= 0 {
		in.tuning.log.Warn("dispatch delivery: a merge_group workflow run names no run ID the merge-group cancel can read",
			"repo", entry.Repo, "workflow", entry.Workflow, "run_id", payload["run_id"], "delivery_guid", envelope.SourceEventID)
		return
	}
	attempt, _ := strconv.Atoi(payload["run_attempt"])
	hint := cancel.RunHint{Repo: entry.Repo, Workflow: entry.Workflow, HeadBranch: branch, HeadSHA: headSHA, RunID: runID,
		Event: event, Attempt: max(attempt, 0), Status: payload["status"]}
	recorded, woken, err := cancel.RecordRunHint(ctx, in.pool, hint, time.Now())
	if err != nil {
		in.tuning.log.Warn("dispatch delivery: a merge_group run hint was not recorded for the merge-group cancel; the cancel lists the asking run",
			"repo", entry.Repo, "workflow", entry.Workflow, "run_id", runID, "delivery_guid", envelope.SourceEventID, "error", err)
		return
	}
	in.tuning.log.Info("dispatch delivery: recorded a merge_group run hint for the merge-group cancel",
		"record", recorded.String(), "events_woken", woken, "repo", entry.Repo, "workflow", entry.Workflow, "head_branch", branch,
		"head_sha", headSHA, "run_id", runID, "event", event, "run_attempt", hint.Attempt, "status", hint.Status,
		"action", payload["action"], "delivery_guid", envelope.SourceEventID)
}
