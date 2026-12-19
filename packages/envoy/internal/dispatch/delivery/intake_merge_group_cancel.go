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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

// errMergeGroupNotRecorded is a merge group event of a repository of the merge-group cancel's that
// recordMergeGroupCancel could not record, which deliver hands back to NATS for redelivery.
var errMergeGroupNotRecorded = errors.New("the merge group event was not recorded for the merge-group cancel")

type streamSeqKey struct{}

// withStreamSeq is ctx carrying seq, the stream sequence of the NATS message deliver handles, for
// the merge-group record (recordMergeGroupCancel): a stream replay hands the intake a message under
// the sequence it had, so the record can tell it from a redelivery (cancel.Delivery.StreamSeq).
func withStreamSeq(ctx context.Context, seq uint64) context.Context {
	return context.WithValue(ctx, streamSeqKey{}, seq)
}

// streamSeqOf is the stream sequence withStreamSeq put in ctx, 0 for none.
func streamSeqOf(ctx context.Context) uint64 {
	seq, _ := ctx.Value(streamSeqKey{}).(uint64)
	return seq
}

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
			Reason: payload["reason"], IssuedAt: time.UnixMilli(envelope.IssuedAt), StreamSeq: streamSeqOf(ctx),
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
