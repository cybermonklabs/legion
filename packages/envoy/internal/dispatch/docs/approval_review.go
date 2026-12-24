package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ApprovalOptionApprove        = "Approve"
	ApprovalOptionRequestChanges = "Request changes"
)

const (
	ReviewKindPerson      = "person"
	ReviewKindPlanReview  = "plan_review"
	ReviewKindParentOwner = "parent_owner"
)

var ReviewKinds = []string{ReviewKindPerson, ReviewKindPlanReview, ReviewKindParentOwner}

const recordedParentApprovalSQL = `(kind = '` + ReviewKindParentOwner + `' and actor->>'kind' = 'session' and actor->>'id' <> ''
	and actor->>'proven' = 'true' and state = 'approved' and carries_version is null and parent_issue_key is not null)`

const currentParentSQL = `parent_issue_key = (select i.parent_key from artifacts a join issues i on i.key = a.issue_key
	where a.id = artifact_reviews.artifact_id)`

// CurrentReviewAuthoritySQL leaves historical parent reviews in the review list but excludes them
// from reads of standing approvals after the issue moves to another parent.
const CurrentReviewAuthoritySQL = `(kind <> '` + ReviewKindParentOwner + `' or (` + recordedParentApprovalSQL + ` and ` + currentParentSQL + `))`

// HistoricalDesignReviewSQL preserves a requirement to run checks once approved, even after the
// approval can no longer authorize new work.
const HistoricalDesignReviewSQL = `((kind = '` + ReviewKindPerson + `' and actor->>'kind' = 'user' and actor->>'id' <> ''
	and state = 'approved') or ` + recordedParentApprovalSQL + `)`

// DesignReviewAuthoritySQL selects reviews that can decide a design version.
const DesignReviewAuthoritySQL = `(
	(kind = '` + ReviewKindPerson + `' and actor->>'kind' = 'user' and actor->>'id' <> ''
		and state in ('approved', 'changes_requested')) or
	(` + recordedParentApprovalSQL + ` and ` + currentParentSQL + `)
)`

// StandingDesignVersionSQL selects the highest version whose newest authorized verdict approves it.
func StandingDesignVersionSQL(artifactID string) string {
	return `
		select version
		from (
			select distinct on (version) version, state
			from artifact_reviews
			where artifact_id = ` + artifactID + ` and ` + DesignReviewAuthoritySQL + `
			order by version, ` + ReviewOrder + `
		) latest
		where state = 'approved'
		order by version desc
		limit 1`
}

const ReviewColumns = `id::text, artifact_id::text, version, state, kind, carries_version, actor, reason, ask_id::text, created_at, event_seq, content_sha256, content_sha256_source, parent_issue_key`

const ReviewOrder = `event_seq desc nulls last, created_at desc, artifact_reviews.id desc`

func ScanReview(row pgx.Row) (model.ArtifactReview, error) {
	var review model.ArtifactReview
	var actor []byte
	if err := row.Scan(&review.ID, &review.ArtifactID, &review.Version, &review.State, &review.Kind, &review.CarriesVersion, &actor, &review.Reason, &review.AskID, &review.CreatedAt, &review.EventSeq, &review.ContentSHA256, &review.ContentSHA256Source, &review.ParentIssueKey); err != nil {
		return model.ArtifactReview{}, err
	}
	if err := json.Unmarshal(actor, &review.Actor); err != nil {
		return model.ArtifactReview{}, fmt.Errorf("decode review actor: %w", err)
	}
	return review, nil
}

func QueueReview(b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, written func(model.ArtifactReview, model.Event)) error {
	return queueReview(nil, b, broker, artifact, version, state, kind, actor, reason, askID, nil, nil, written)
}

func (l *Ledger) QueueReview(b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, written func(model.ArtifactReview, model.Event)) error {
	return queueReview(l.logger(), b, broker, artifact, version, state, kind, actor, reason, askID, nil, nil, written)
}

// PlanParentReview queues an exact-version approval and publishes its event after commit.
func (l *Ledger) PlanParentReview(ctx context.Context, broker *events.Broker, artifact model.Artifact, version int, parent string, actor model.Actor, reason string, written func(model.ArtifactReview, model.Event)) error {
	sink := eventSink(ctx)
	return l.Queue(func(b *store.WriteBatch) error {
		return queueReview(l.logger(), b, broker, artifact, version, "approved", ReviewKindParentOwner, actor, &reason, nil, nil, &parent, func(review model.ArtifactReview, event model.Event) {
			sink(event)
			written(review, event)
		})
	})
}

func queueReview(logger *slog.Logger, b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, carriesVersion *int, parentIssueKey *string, written func(model.ArtifactReview, model.Event)) error {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return fmt.Errorf("encode review actor: %w", err)
	}
	eventType := "artifact.approved"
	if state == "changes_requested" {
		eventType = "artifact.changes_requested"
	}
	id := uuid.NewString()
	var review model.ArtifactReview
	var event model.Event
	b.Queue("", `
		insert into artifact_reviews (id, artifact_id, version, state, kind, carries_version, actor, reason, ask_id, parent_issue_key)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		returning `+ReviewColumns, id, artifact.ID, version, state, kind, carriesVersion, actorJSON, reason, askID, parentIssueKey).QueryRow(func(row pgx.Row) error {
		scanned, err := ScanReview(row)
		if err != nil {
			return fmt.Errorf("insert artifact review: %w", err)
		}
		review = scanned
		if review.ContentSHA256 == nil {
			logTo(logger).Warn("dispatch: review recorded with no content hash: the version names no stored text",
				"artifact", artifact.ID, "version", version, "review", review.ID)
		}
		return nil
	})
	if err := broker.QueueAppend(b, documentAskEvent(
		artifactOwner{IssueKey: artifact.IssueKey}, artifact.ID, eventType, actor,
		model.ArtifactReviewEventPayload{
			ArtifactID:     artifact.ID,
			Name:           artifact.Name,
			Version:        version,
			Kind:           kind,
			CarriesVersion: carriesVersion,
			Actor:          actor,
			Reason:         reason,
			AskID:          askID,
			ParentIssueKey: parentIssueKey,
		},
	), func(appended model.Event) { event = appended }); err != nil {
		return fmt.Errorf("append %s: %w", eventType, err)
	}
	b.Queue("record the approved bytes' digest on "+eventType, `
		update events set payload = payload || jsonb_build_object(
			'content_sha256', review.content_sha256,
			'content_sha256_source', review.content_sha256_source)
		from artifact_reviews review
		where review.id = $1 and events.id = `+store.LatestEventID+`
		returning review.content_sha256, review.content_sha256_source
	`, id).QueryRow(func(row pgx.Row) error {
		var digest, source *string
		if err := row.Scan(&digest, &source); err != nil {
			return fmt.Errorf("record the approved bytes' digest on %s: %w", eventType, err)
		}
		payload, ok := event.Payload.(model.ArtifactReviewEventPayload)
		if !ok {
			return fmt.Errorf("%s payload must be model.ArtifactReviewEventPayload", eventType)
		}
		payload.ContentSHA256, payload.ContentSHA256Source = digest, source
		event.Payload = payload
		return nil
	})
	b.Queue("record the sequence of "+eventType, `
		update artifact_reviews set event_seq = (select seq from events where id = `+store.LatestEventID+`)
		where id = $1
	`, id).Exec(func(pgconn.CommandTag) error {
		seq := int64(event.Seq)
		review.EventSeq = &seq
		written(review, event)
		return nil
	})
	return nil
}

type ReviewHashFill struct{ Filled, Unhashable int }

func FillReviewContentHashes(ctx context.Context, q store.Queryer) (ReviewHashFill, error) {
	var result ReviewHashFill
	for {
		rows, err := q.Query(ctx, `
			update artifact_reviews set content_sha256 = artifact_version_text_sha256(artifact_id, version)
			where content_sha256 is null and id in (
				select id from artifact_reviews
				where content_sha256 is null and artifact_version_text_sha256(artifact_id, version) is not null
				order by `+ReviewOrder+`
				limit 500
			)`)
		if err != nil {
			return result, fmt.Errorf("fill review content hashes: %w", err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, fmt.Errorf("fill review content hashes: %w", err)
		}
		filled := int(rows.CommandTag().RowsAffected())
		result.Filled += filled
		if filled == 0 {
			break
		}
	}
	if err := q.QueryRow(ctx, `select count(*) from artifact_reviews where content_sha256 is null`).Scan(&result.Unhashable); err != nil {
		return result, fmt.Errorf("count unhashable reviews: %w", err)
	}
	return result, nil
}

const latestApprovedReviewQuery = `
	select ` + ReviewColumns + `
	from artifact_reviews
	where artifact_id = $1 and state = 'approved' and kind = '` + ReviewKindPerson + `'
	order by ` + ReviewOrder + `
	limit 1
`

const newestReviewQuery = `
	select ` + ReviewColumns + `
	from artifact_reviews
	where artifact_id = $1 and ` + CurrentReviewAuthoritySQL + `
	order by ` + ReviewOrder + `
	limit 1
`

// LatestApprovedReview returns the newest approval by a person, or nil if there is none.
// A parent approval does not set the baseline for a person's approval request.
func LatestApprovedReview(ctx context.Context, q store.Queryer, artifactID string) (*model.ArtifactReview, error) {
	return newestReview(ctx, q, "latest approved review", latestApprovedReviewQuery, artifactID)
}

func NewestReview(ctx context.Context, q store.Queryer, artifactID string) (*model.ArtifactReview, error) {
	return newestReview(ctx, q, "newest review", newestReviewQuery, artifactID)
}

// NamedDocumentsApproved reports whether every document an approval request names stands
// approved at the version the request names for it. It is the one place that rule is written:
// the approval request route asks it to decide whether a request needs a row at all, and
// carryApproval asks it to decide whether carrying one document's approval answers the open
// request. known is the one document the caller has already judged - the document the request
// was made on, or the one whose approval is being carried - and knownApproved its verdict;
// every other document is read here.
//
// The newest review must be a person's approval of the named version. A later request for
// changes ends that approval. A parent review does not answer a request for a person.
func NamedDocumentsApproved(ctx context.Context, q store.Queryer, documents []model.AskApprovalDocument, known string, knownApproved bool) (bool, error) {
	return namedDocumentsApproved(ctx, q, documents, known, knownApproved, nil)
}

func namedDocumentsApproved(ctx context.Context, q store.Queryer, documents []model.AskApprovalDocument, known string, knownApproved bool, ledger *Ledger) (bool, error) {
	for _, document := range documents {
		if document.ArtifactID == known {
			if !knownApproved {
				return false, nil
			}
			continue
		}
		var review *model.ArtifactReview
		if pending, queued := ledger.PendingReview(document.ArtifactID); queued {
			review = &pending
		} else {
			stored, err := NewestReview(ctx, q, document.ArtifactID)
			if err != nil {
				return false, err
			}
			review = stored
		}
		if review == nil || review.Kind != ReviewKindPerson || review.State != "approved" || review.Version != document.Version {
			return false, nil
		}
	}
	return true, nil
}

func changesRequestedSince(ctx context.Context, q store.Queryer, review model.ArtifactReview) (bool, error) {
	var requested bool
	if err := q.QueryRow(ctx, `
		select exists(
			select 1 from artifact_reviews
			where artifact_id = $1 and state = 'changes_requested'
			and case
				when $4::bigint is not null and event_seq is not null then event_seq > $4::bigint
				when $4::bigint is not null then false
				when event_seq is not null then true
				else (created_at, id) > ($2, $3::uuid)
			end
		)
	`, review.ArtifactID, review.CreatedAt, review.ID, review.EventSeq).Scan(&requested); err != nil {
		return false, fmt.Errorf("read reviews since the approval: %w", err)
	}
	return requested, nil
}

func reviewedArtifact(ctx context.Context, q store.Queryer, artifactID string) (model.Artifact, string, error) {
	artifact := model.Artifact{ID: artifactID}
	var spec *string
	if err := q.QueryRow(ctx, `select a.name, a.issue_key, `+refs.IssueSpec(`a.issue_key`)+` from artifacts a where a.id = $1`, artifactID).
		Scan(&artifact.Name, &artifact.IssueKey, &spec); err != nil {
		return model.Artifact{}, "", fmt.Errorf("read the document for its review: %w", err)
	}
	return artifact, stringOf(spec), nil
}

func newestReview(ctx context.Context, q store.Queryer, what, query string, args ...any) (*model.ArtifactReview, error) {
	review, err := ScanReview(q.QueryRow(ctx, query, args...))
	if err == nil {
		return &review, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return nil, fmt.Errorf("read %s: %w", what, err)
}
