package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewbasis"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WorkflowPeople is the people, waits and outstanding notices in one issue snapshot.
type WorkflowPeople struct {
	Status    WorkflowStatus     `json:"status"`
	Approvals []WorkflowApproval `json:"approvals" nullable:"false"`
	Asks      []WorkflowAsk      `json:"asks" nullable:"false"`
	Waits     []WorkflowWait     `json:"waits" nullable:"false"`
	Notices   []WorkflowNotice   `json:"notices" nullable:"false"`
}

// WorkflowPeopleOf assembles one issue's people records.
// readAsks reads through the same database snapshot as q.
func WorkflowPeopleOf(ctx context.Context, q store.Queryer, issue string, readAsks func() ([]WorkflowAsk, error)) (WorkflowPeople, error) {
	var people WorkflowPeople
	var err error
	if people.Status, err = workflowStatusOf(ctx, q, issue); err != nil {
		return WorkflowPeople{}, err
	}
	if people.Approvals, err = workflowApprovalsOf(ctx, q, issue); err != nil {
		return WorkflowPeople{}, err
	}
	if people.Asks, err = readAsks(); err != nil {
		return WorkflowPeople{}, err
	}
	if people.Waits, err = workflowWaitsOf(ctx, q, issue, nil); err != nil {
		return WorkflowPeople{}, err
	}
	if people.Notices, err = workflowNoticesOf(ctx, q, issue); err != nil {
		return WorkflowPeople{}, err
	}
	for _, wait := range people.Waits {
		if !wait.Current || wait.Answered == nil || wait.AcknowledgedEventID != nil || wait.Declared == nil {
			continue
		}
		seq := int64(wait.Answered.Seq)
		people.Notices = append(people.Notices, WorkflowNotice{
			ID: wait.ID, Kind: "wait_answer", Recipient: "role:architect", SourceID: wait.AskID,
			OriginalSession: wait.Declared.Actor.ID, SourceEvent: &wait.Answered.ID, Sequence: &seq,
			OwedAt: wait.Answered.At, State: "pending",
		})
	}
	return people, nil
}

// WorkflowPeopleSource identifies a writer's actual event in the owner's sequence.
type WorkflowPeopleSource struct {
	ID    int64       `json:"event_id"`
	Seq   int         `json:"sequence"`
	At    time.Time   `json:"at"`
	Actor model.Actor `json:"actor"`
}

// WorkflowStatus keeps the current issue status beside the event that set it.
type WorkflowStatus struct {
	Value         string                `json:"value" closedset:"issue_status"`
	IssueRevision int                   `json:"issue_revision"`
	Changed       *WorkflowPeopleSource `json:"changed"`
	WriteID       *string               `json:"write_id,omitempty"`
	Role          *string               `json:"writer_role,omitempty"`
}

// WorkflowApproval identifies the current document revision and its standing review basis. Current
// is whether that review approves the document as it stands (specquery.ApprovalCurrent), for an
// issue's spec document also against the issue's spec now.
type WorkflowApproval struct {
	Artifact      string                  `json:"artifact_id"`
	LatestVersion int                     `json:"latest_version"`
	Review        *model.ArtifactReview   `json:"review"`
	Sequence      *int64                  `json:"sequence"`
	Retired       bool                    `json:"retired"`
	Current       bool                    `json:"current"`
	Gates         []WorkflowPublishedGate `json:"gates" nullable:"false"`
}

// WorkflowPublishedGate is the recorded binding of a design-gate step to its document.
type WorkflowPublishedGate struct {
	Step        string     `json:"step"`
	Holds       *bool      `json:"holds"`
	PublishedAt *time.Time `json:"published_at"`
}

// WorkflowPublicActor returns the actor fields exposed in a workflow snapshot.
func WorkflowPublicActor(actor model.Actor) model.Actor {
	public := model.Actor{Kind: actor.Kind, ID: actor.ID, Proven: actor.Proven}
	if actor.Act != nil && (actor.Act.Session != "" || actor.Act.Agent != "" || actor.Act.Run != "") {
		public.Act = &model.ActorAct{
			Session: actor.Act.Session, SessionProven: actor.Act.SessionProven,
			Agent: actor.Act.Agent, Run: actor.Act.Run,
		}
	}
	return public
}

// NewWorkflowPeopleSource projects a complete event and its public actor.
func NewWorkflowPeopleSource(id *int64, seq *int, at *time.Time, actor *model.Actor) *WorkflowPeopleSource {
	if id == nil || seq == nil || at == nil || actor == nil {
		return nil
	}
	return &WorkflowPeopleSource{ID: *id, Seq: *seq, At: at.UTC(), Actor: WorkflowPublicActor(*actor)}
}

func workflowStatusOf(ctx context.Context, q store.Queryer, issue string) (WorkflowStatus, error) {
	var status WorkflowStatus
	var id *int64
	var seq *int
	var at *time.Time
	var writer *model.Actor
	err := q.QueryRow(ctx, `
		select i.status, i.last_seq, change.id, change.seq, change.created_at, change.actor,
		       change.payload->>'write_id', change.payload->>'status_role'
		from issues i
		left join lateral (
			select e.id, e.seq, e.created_at, e.actor, e.payload
			from events e where e.issue_key = i.key
			  and (e.type in ('issue.created', 'issue.closed', 'issue.reopened')
			    or (e.type = 'issue.updated' and e.payload->'changed' @> '"status"'::jsonb))
			order by e.seq desc limit 1
		) change on change.payload->>'status' = i.status
		where i.key = $1
	`, issue).Scan(&status.Value, &status.IssueRevision, &id, &seq, &at, &writer, &status.WriteID, &status.Role)
	if err != nil {
		return WorkflowStatus{}, fmt.Errorf("read standing status of %s: %w", issue, err)
	}
	status.Changed = NewWorkflowPeopleSource(id, seq, at, writer)
	return status, nil
}

func workflowApprovalsOf(ctx context.Context, q store.Queryer, issue string) ([]WorkflowApproval, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, coalesce(v.number, 0), to_jsonb(review), review.event_seq,
		       exists(select from artifact_retirements r where r.artifact_id = a.id),
		       coalesce((
		           select jsonb_agg(jsonb_build_object('step', g.step, 'holds', g.holds, 'published_at', p.published_at) order by g.step)
		           from design_gates g left join design_gate_publications p on p.issue = g.issue
		           where g.issue = $1 and g.artifact_id = a.id::text and g.step <> 'decisions'
		       ), '[]'::jsonb),
		       review.spec_digest, a.is_primary, `+specquery.FactSQL(`a.issue_key`)+`
		from artifacts a
		left join lateral (
			select number from artifact_versions where artifact_id = a.id order by number desc limit 1
		) v on true
		left join lateral (
			select id, artifact_id, version, state, kind, actor, reason, ask_id, created_at,
			       event_seq, carries_version, content_sha256, content_sha256_source, parent_issue_key, spec_digest
			from artifact_reviews where artifact_id = a.id and `+reviewbasis.CurrentReviewAuthoritySQL+`
			order by `+reviewbasis.ReviewOrder+` limit 1
		) review on true
		where a.issue_key = $1 and a.kind = 'doc' and a.session_id is null
		  and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		order by a.id
	`, issue)
	if err != nil {
		return nil, fmt.Errorf("read approval basis of %s: %w", issue, err)
	}
	defer rows.Close()
	approvals := []WorkflowApproval{}
	for rows.Next() {
		var approval WorkflowApproval
		var reviewed *string
		var spec specquery.Fact
		var held bool
		if err := rows.Scan(&approval.Artifact, &approval.LatestVersion, &approval.Review, &approval.Sequence, &approval.Retired, &approval.Gates,
			&reviewed, &held, &spec.Digest, &spec.SettledCriterion); err != nil {
			return nil, fmt.Errorf("read approval basis of %s: %w", issue, err)
		}
		if approval.Review != nil {
			approval.Review.Actor = WorkflowPublicActor(approval.Review.Actor)
			approval.Review.SpecDigest = reviewed
			approval.Current = specquery.ApprovalCurrent(*approval.Review, approval.LatestVersion, approval.Retired, spec, held)
		}
		approvals = append(approvals, approval)
	}
	return approvals, rows.Err()
}
