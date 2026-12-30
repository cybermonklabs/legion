package specquery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore/reviewbasis"
)

// Verdict is what artifact.digest says of an issue whose latest review of its spec binds a stored
// snapshot of its spec query: the spec, its latest version, Digest the digest of the query's head,
// and Current whether that review approves a snapshot of Digest. ApprovedVersion and
// ApprovedDigest name the version and the snapshot digest the review approved, nil where it asks
// for changes.
type Verdict struct {
	Issue, ArtifactID, Name string
	Version                 int
	Digest                  string
	Current                 bool
	ApprovedVersion         *int
	ApprovedDigest          *string
}

// NewVerdict is the verdict of a review in state (approved or changes_requested) of version of the
// issue's spec that binds a snapshot of approved, the head's digest being current. An approval of a
// retired spec is not current, as the approval read says (api's applyApprovals).
func NewVerdict(issue, artifactID, name string, latest int, retired bool, current, state string, version int, approved string) Verdict {
	verdict := Verdict{Issue: issue, ArtifactID: artifactID, Name: name, Version: latest, Digest: current}
	if state == "approved" {
		verdict.ApprovedVersion, verdict.ApprovedDigest = &version, &approved
		verdict.Current = approved == current && !retired
	}
	return verdict
}

// Event is the artifact.digest event that v says, on its issue, as actor's.
func (v Verdict) Event(actor model.Actor) model.Event {
	issue := v.Issue
	return model.Event{IssueKey: &issue, Type: model.ArtifactDigestEventType, Actor: actor, Payload: model.ArtifactDigestEventPayload{
		ArtifactID: v.ArtifactID, Name: v.Name, Version: v.Version, ContentSHA256: v.Digest,
		ApprovalCurrent: v.Current, ApprovedVersion: v.ApprovedVersion, ApprovedSHA256: v.ApprovedDigest,
	}}
}

// ReconcileActor is who a head's reconcile appends artifact.digest as (Reconcile).
var ReconcileActor = model.Actor{Kind: "system", ID: "dispatch-spec-heads"}

// digestEvents appends the events of appendVerdicts. Its stream has no subscriber: the outbox sends
// each event once its transaction commits, as it sends every event no caller publishes.
var digestEvents = events.NewBroker()

const verdictsSQL = `
	select h.issue_key, spec.id::text, spec.name,
		coalesce((select max(v.number) from artifact_versions v where v.artifact_id = spec.id), 0),
		exists (select from artifact_retirements r where r.artifact_id = spec.id),
		h.digest, latest.state, latest.version, s.digest
	from spec_query_heads h
	join artifacts spec on spec.issue_key = h.issue_key and spec.is_primary
	cross join lateral (
		select state, version, query_revision
		from artifact_reviews
		where artifact_id = spec.id and ` + reviewbasis.CurrentReviewAuthoritySQL + `
		order by ` + reviewbasis.ReviewOrder + `
		limit 1
	) latest
	join spec_query_snapshots s on s.issue_key = h.issue_key and s.revision = latest.query_revision
	where h.issue_key = any($1::text[])
	order by h.issue_key`

// appendVerdicts appends, in tx, artifact.digest as actor's on each of issues whose latest
// applicable review of its spec binds a stored snapshot, saying whether that review still approves
// the head's digest, and nothing on every other issue. Advance and Reconcile call it for the issues
// whose head's digest their write changed, holding those heads; the event takes the issue's owner
// lock, which a writer of the issue's nodes already holds and Reconcile takes before the head.
func appendVerdicts(ctx context.Context, tx pgx.Tx, issues []string, actor model.Actor) error {
	if len(issues) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, verdictsSQL, issues)
	if err != nil {
		return fmt.Errorf("read the approvals of the spec queries of %v: %w", issues, err)
	}
	verdicts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Verdict, error) {
		var issue, artifactID, name, current, state, approved string
		var latest, version int
		var retired bool
		if err := row.Scan(&issue, &artifactID, &name, &latest, &retired, &current, &state, &version, &approved); err != nil {
			return Verdict{}, err
		}
		return NewVerdict(issue, artifactID, name, latest, retired, current, state, version, approved), nil
	})
	if err != nil {
		return fmt.Errorf("read the approvals of the spec queries of %v: %w", issues, err)
	}
	if len(verdicts) == 0 {
		return nil
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, verdict := range verdicts {
			if err := digestEvents.QueueAppend(b, verdict.Event(actor), func(model.Event) {}); err != nil {
				return fmt.Errorf("append artifact.digest on %s: %w", verdict.Issue, err)
			}
		}
		return nil
	})
}
