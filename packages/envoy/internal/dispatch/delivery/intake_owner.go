package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type intakeOwnerEventKey struct{}

// withIntakeOwnerEvent binds the attribution write to the normalized envelope, not a later
// reading of the pull request. Only the GitHub intake supplies it.
func withIntakeOwnerEvent(ctx context.Context, envelope *contracts.Envelope) context.Context {
	if envelope.Source == "github" && envelope.EventID != "" && envelope.SourceEventID != "" {
		return context.WithValue(ctx, intakeOwnerEventKey{}, envelope.EventID)
	}
	return ctx
}

func recordIntakeOwner(ctx context.Context, tx pgx.Tx, head PullRequestHead, applied bool) error {
	eventID, _ := ctx.Value(intakeOwnerEventKey{}).(string)
	if eventID == "" || !head.FromEvent {
		return nil
	}
	kind := dispatchwire.IntakeOwnerUnread
	var project, issue *string
	if applied && head.AttributionComplete {
		if head.IssueKey == nil {
			kind = dispatchwire.IntakeOwnerUnowned
		} else {
			var key string
			if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, *head.IssueKey).Scan(&key); err != nil {
				return fmt.Errorf("read the project of the attributed issue: %w", err)
			}
			kind, project, issue = dispatchwire.IntakeOwnerIssue, &key, head.IssueKey
		}
	}
	tag, err := tx.Exec(ctx, `update applied_deliveries set intake_owner_event = $3, intake_owner_kind = $4,
		intake_owner_project = $5, intake_owner_issue = $6
		where delivery_id = $1 and effect = $2 and intake_owner_event is null`,
		deliveryIDOf(ctx), effectPullRequestHead, eventID, string(kind), project, issue)
	if err != nil {
		return fmt.Errorf("record the intake event's owner: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("the pull request head write does not own an empty intake receipt")
	}
	return nil
}

// ReadIntakeOwner takes a project from the authenticated route, not from the event or its caller's
// envelope. A sequence, or a GitHub delivery ID alone, cannot identify the committed attribution.
func ReadIntakeOwner(ctx context.Context, q store.Queryer,
	read func(context.Context, string, uint64) (bus.StoredMessage, error),
	project string, sequence uint64, eventID string,
) (dispatchwire.IntakeOwner, error) {
	unread := dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}
	stored, err := read(ctx, contracts.GithubTopicPrefix+">", sequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return unread, nil
	}
	if err != nil {
		return unread, fmt.Errorf("read stored GitHub notification: %w", err)
	}
	if stored.Sequence != sequence || !strings.HasPrefix(stored.Subject, contracts.GithubTopicPrefix) {
		return unread, nil
	}
	var envelope contracts.Envelope
	if json.Unmarshal(stored.Data, &envelope) != nil || envelope.Topic != stored.Subject ||
		envelope.Source != "github" || envelope.EventID != eventID || envelope.SourceEventID == "" {
		return unread, nil
	}
	var answer dispatchwire.IntakeOwner
	var ownerProject string
	err = q.QueryRow(ctx, `select intake_owner_kind, coalesce(intake_owner_project, ''), coalesce(intake_owner_issue, '')
		from applied_deliveries where delivery_id = $1 and effect = $2 and intake_owner_event = $3`,
		envelope.SourceEventID, effectPullRequestHead, eventID).Scan(&answer.Kind, &ownerProject, &answer.Issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return unread, nil
	}
	if err != nil {
		return unread, fmt.Errorf("read committed GitHub notification ownership: %w", err)
	}
	if !answer.Valid() || (answer.Kind == dispatchwire.IntakeOwnerIssue && ownerProject != project) {
		return unread, nil
	}
	if answer.Kind == dispatchwire.IntakeOwnerUnowned {
		// The receipt decides ownership. The event's repository only limits who can read it.
		var payload struct {
			Repo string `json:"repo"`
		}
		if json.Unmarshal([]byte(envelope.Payload), &payload) != nil {
			return unread, nil
		}
		if _, _, err := refs.SplitGitHubRepo(payload.Repo); err != nil {
			return unread, nil
		}
		repos, err := refs.ProjectRepositories(ctx, q, project)
		if err != nil {
			return unread, err
		}
		if _, found := slices.BinarySearch(repos, strings.ToLower(payload.Repo)); !found {
			return unread, nil
		}
	}
	return answer, nil
}
