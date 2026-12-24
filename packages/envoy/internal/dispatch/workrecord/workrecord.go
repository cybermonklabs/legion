// Package workrecord writes the parts of an issue's engine state and A2 work record that more
// than one part of the Dispatch server commits: the issue's run epoch, mode and mode epoch, and
// the obligations its architect owes, each with its event in the caller's transaction.
package workrecord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ModeA1 = "a1"
	ModeA2 = "a2"

	ObligationReport               = "report"
	ObligationPullRequestFinalized = "pull_request_finalized"
	SourceHandoff                  = "handoff"
	SourcePullRequest              = "pull_request"
)

// Actor writes every event Dispatch derives for the work record: the finalization of a pull
// request and the obligations Dispatch opens.
var Actor = model.Actor{Kind: "system", ID: "work-record"}

// Issue is an issue's engine state: an issue with no engine state row is mode a1 at run epoch
// and mode epoch 1.
type Issue struct {
	Key       string
	Project   string
	Mode      string
	RunEpoch  int64
	ModeEpoch int64
}

// IssueColumns reads an Issue from issues i joined to issue_engine_state s.
const IssueColumns = `i.key, i.project_key, coalesce(s.mode, 'a1'), coalesce(s.run_epoch, 1), coalesce(s.mode_epoch, 1)`

// IssueJoin joins issue_engine_state s to issues i.
const IssueJoin = ` left join issue_engine_state s on s.issue_key = i.key`

// ScanIssue scans IssueColumns.
func ScanIssue(row pgx.Row, extra ...any) (Issue, error) {
	var issue Issue
	err := row.Scan(append([]any{&issue.Key, &issue.Project, &issue.Mode, &issue.RunEpoch, &issue.ModeEpoch}, extra...)...)
	return issue, err
}

// ReadIssue reads the engine state of key.
func ReadIssue(ctx context.Context, q store.Queryer, key string) (Issue, error) {
	return ScanIssue(q.QueryRow(ctx, `select `+IssueColumns+` from issues i`+IssueJoin+` where i.key = $1`, key))
}

// RecordRevision is the revision of key's work record, 0 before its first decision.
func RecordRevision(ctx context.Context, q store.Queryer, key string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key = $1), 0)`, key).Scan(&revision)
	return revision, err
}

// AppendEvent appends an engine event of issue in tx; the caller publishes it after commit.
func AppendEvent(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue Issue, actor model.Actor, eventType string, payload any) (model.Event, error) {
	return broker.Append(ctx, tx, model.Event{IssueKey: &issue.Key, Type: eventType, Actor: actor, Payload: payload})
}

// OpenObligation opens the obligation of kind that the source owes issue's architect, once per
// source, and appends its work.obligation_opened in tx. It answers the obligation's id and the
// event, which is nil where the source had opened its obligation already.
func OpenObligation(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue Issue, kind, sourceKind, sourceID string) (string, *model.Event, error) {
	revision, err := RecordRevision(ctx, tx, issue.Key)
	if err != nil {
		return "", nil, err
	}
	var id string
	var owed time.Time
	err = tx.QueryRow(ctx, `
		insert into work_obligations (obligation_id, issue_key, kind, source_kind, source_id, owed_since, record_revision)
		values ($1, $2, $3, $4, $5, clock_timestamp(), $6)
		on conflict (issue_key, kind, source_id) do nothing
		returning obligation_id::text, owed_since
	`, uuid.NewString(), issue.Key, kind, sourceKind, sourceID, revision).Scan(&id, &owed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select obligation_id::text from work_obligations where issue_key = $1 and kind = $2 and source_id = $3`,
			issue.Key, kind, sourceID).Scan(&id)
		return id, nil, err
	}
	if err != nil {
		return "", nil, fmt.Errorf("open the %s obligation of %s: %w", kind, issue.Key, err)
	}
	event, err := AppendEvent(ctx, tx, broker, issue, Actor, engineevent.EventWorkObligationOpened, engineevent.WorkObligationOpenedPayload{
		RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch, RecordRevision: revision,
		ObligationID: id, Kind: kind, SourceKind: sourceKind, SourceID: sourceID, OwedSince: owed.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return "", nil, err
	}
	return id, &event, nil
}
