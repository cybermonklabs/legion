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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

var errMergeGroupNotRecorded = errors.New("the merge group event was not recorded for the merge-group cancel")

// MergeGroupCancelEvents is the merge-group cancel events the delivery intake records for msg, a
// message of the notification stream, under the DISPATCH_MERGE_GROUP_CANCELS entries cancels: one
// for each entry of the repository of a merge_group delivery the intake takes, whose action the
// cancel acts on, on a merge queue's ref at a head commit, and whose envelope names its dedupe key
// and delivery GUID; none for any other message. The intake takes the message by the same reading
// (intakeKey, decodePayload) and records each event by cancel.RecordEvent, which opens it unless a
// row of its key and workflow stands that cancel.Reopened does not name.
func MergeGroupCancelEvents(msg *natsgo.Msg, cancels []cancel.Entry) []cancel.Delivery {
	_, envelope, wanted := intakeKey(msg, nil, cancels)
	if !wanted || envelope == nil || envelope.Payload == "" {
		return nil
	}
	fields, kind, err := decodePayload(envelope.Payload)
	if err != nil || kind != "merge_group" {
		return nil
	}
	events, _, err := mergeGroupCancelDeliveries(envelope, flatPayload(fields), cancels)
	if err != nil {
		return nil
	}
	return events
}

func mergeGroupCancelDeliveries(envelope *contracts.Envelope, payload map[string]string, cancels []cancel.Entry) (events []cancel.Delivery, ignored bool, err error) {
	repo := payload["repo"]
	listed := func(entry cancel.Entry) bool { return strings.EqualFold(entry.Repo, repo) }
	if !slices.ContainsFunc(cancels, listed) {
		return nil, false, nil
	}
	action, headRef, headSHA := cancel.Action(payload["action"]), payload["head_ref"], payload["head_sha"]
	if (action != cancel.ChecksRequested && action != cancel.Destroyed) || !strings.HasPrefix(headRef, cancel.QueueRefPrefix) || headSHA == "" {
		return nil, true, nil
	}
	if envelope.DedupeKey == "" || envelope.SourceEventID == "" {
		return nil, false, fmt.Errorf("the merge group envelope of %s names no dedupe key or no delivery GUID (dedupe_key %q, source_event_id %q), so the merge-group cancel cannot record it",
			repo, envelope.DedupeKey, envelope.SourceEventID)
	}
	for _, entry := range cancels {
		if listed(entry) {
			events = append(events, cancel.Delivery{
				Key: envelope.DedupeKey, GUID: envelope.SourceEventID, Repo: entry.Repo, Workflow: entry.Workflow, Action: action,
				HeadRef: headRef, HeadSHA: headSHA, BaseRef: payload["base_ref"], BaseSHA: payload["base_sha"],
				Reason: payload["reason"], IssuedAt: time.UnixMilli(envelope.IssuedAt),
			})
		}
	}
	return events, false, nil
}

func (in *Intake) recordMergeGroupCancel(ctx context.Context, envelope *contracts.Envelope, payload map[string]string) error {
	events, ignored, err := mergeGroupCancelDeliveries(envelope, payload, in.cancels)
	if ignored {
		in.tuning.log.Info("dispatch delivery: the merge-group cancel ignores a merge group event of an action or a ref it does not act on",
			"repo", payload["repo"], "action", payload["action"], "head_ref", payload["head_ref"], "head_sha", payload["head_sha"], "delivery_guid", envelope.SourceEventID)
		return nil
	}
	if err != nil {
		return err
	}
	receivedAt := time.Now()
	for _, event := range events {
		recorded, err := cancel.RecordEvent(ctx, in.pool, event, receivedAt)
		if err != nil {
			return fmt.Errorf("%w: %w", errMergeGroupNotRecorded, err)
		}
		if recorded != cancel.EventUnchanged {
			projectionCommitted(ctx, projectionMergeGroupCancel, time.Now())
		}
		in.tuning.log.Info("dispatch delivery: recorded a merge group event for the merge-group cancel",
			"record", recorded.String(), "repo", event.Repo, "workflow", event.Workflow, "action", event.Action, "head_ref", event.HeadRef,
			"head_sha", event.HeadSHA, "reason", event.Reason, "delivery_guid", event.GUID)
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
		wrote, err := cancel.RecordRun(ctx, in.pool, cancel.RunRecord{
			Repo: entry.Repo, Workflow: entry.Workflow, ID: runID, Attempt: int(attempt), Event: payload["event"],
			HeadBranch: branch, HeadSHA: payload["head_sha"], Status: payload["status"], UpdatedAt: updated,
		}, time.Now())
		switch {
		case err != nil:
			in.tuning.log.Warn("dispatch delivery: a workflow run was not recorded for the merge-group cancel",
				"repo", entry.Repo, "workflow", entry.Workflow, "run_id", runID, "status", payload["status"], "error", err)
		case wrote:
			projectionCommitted(ctx, projectionMergeGroupCancel, time.Now())
		}
	}
}
