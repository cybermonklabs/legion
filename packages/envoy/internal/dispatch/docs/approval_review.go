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
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore/reviewbasis"
)

// An approval ask's fixed options: the labels a human's answer is matched against, and the ones
// the approval request route offers.
const (
	ApprovalOptionApprove        = "Approve"
	ApprovalOptionRequestChanges = "Request changes"
)

// A review's kind: who gave it. ReviewKindPerson is a person's review, given by answering an
// approval request or from the document header; ReviewKindPlanReview is a plan review's approval
// of a plan version, which no person is asked for (the approval request route refuses a plan
// document). A review Dispatch carries to a later version keeps the kind of the review it
// carries (writeCarriedReview), so a restored plan version is still the plan review's approval.
const (
	ReviewKindPerson      = "person"
	ReviewKindPlanReview  = "plan_review"
	ReviewKindParentOwner = reviewbasis.ParentOwner
)

// ReviewKinds are the kinds that may be recorded on an artifact review.
var ReviewKinds = []string{ReviewKindPerson, ReviewKindPlanReview, ReviewKindParentOwner}

const recordedParentApprovalSQL = reviewbasis.RecordedParentApprovalSQL
const currentParentSQL = reviewbasis.CurrentParentSQL

// CurrentReviewAuthoritySQL leaves historical parent reviews in the review list but excludes them
// from reads of standing approvals after the issue moves to another parent.
const CurrentReviewAuthoritySQL = reviewbasis.CurrentReviewAuthoritySQL

// HistoricalDesignReviewSQL preserves a requirement to run checks once approved, even after the
// approval can no longer authorize new work.
const HistoricalDesignReviewSQL = `((kind = '` + ReviewKindPerson + `' and actor->>'kind' = 'user' and actor->>'id' <> ''
	and state = 'approved') or ` + recordedParentApprovalSQL + `)`

// DesignReviewAuthoritySQL selects reviews that can decide a design version.
const DesignReviewAuthoritySQL = designPersonReviewSQL + " or (" + recordedParentApprovalSQL + " and " + currentParentSQL + "))"

const designPersonReviewSQL = `(
	(kind = '` + ReviewKindPerson + `' and actor->>'kind' = 'user' and actor->>'id' <> ''
		and state in ('approved', 'changes_requested'))`

// StandingDesignVersionSQL selects the highest version whose newest authorized verdict approves it.
func StandingDesignVersionSQL(artifactID string) string {
	return standingDesignVersionSQL(artifactID, "", DesignReviewAuthoritySQL)
}

// StandingDesignVersionAtSQL reads the standing approval through an owner event sequence.
func StandingDesignVersionAtSQL(artifactID, sequence, parent string) string {
	authority := designPersonReviewSQL + " or (" + recordedParentApprovalSQL + " and parent_issue_key = " + parent + "))"
	return standingDesignVersionSQL(artifactID, "and (event_seq is null or event_seq <= "+sequence+")", authority)
}

func standingDesignVersionSQL(artifactID, cutoff, authority string) string {
	return `
		select version
		from (
			select distinct on (version) version, state
			from artifact_reviews
			where artifact_id = ` + artifactID + ` and ` + authority + `
				` + cutoff + `
			order by version, ` + ReviewOrder + `
		) latest
		where state = 'approved'
		order by version desc
		limit 1`
}

// ReviewColumns selects one artifact_reviews row in the order ScanReview reads it.
const ReviewColumns = `id::text, artifact_id::text, version, state, kind, carries_version, actor, reason, ask_id::text, created_at, event_seq, content_sha256, content_sha256_source, parent_issue_key, query_revision`

// ReviewOrder sorts a document's reviews newest first by the order their events committed: the
// event sequence each review kept on its document's owner, then, for a review recorded before the
// sequence was kept, its own time and id. Every review written once migration 0120 committed
// carries a sequence, whichever release wrote it: this release's QueueReview writes it, and the
// migration's deferred trigger gives one to a review the release before it writes during a
// rollout or a rollback. A row without one was committed before that migration, so every row that
// carries a sequence is newer than every row without one, which `nulls last` says. created_at is
// the review's transaction start, so it places two reviews only when neither carries a sequence.
// This holds only while QueueReview is the one writer of the table: the code-rule analyzer
// reviewwrite (internal/lint/reviewwrite) refuses an insert into or update of artifact_reviews
// anywhere else in the module. Its id is the table's column, artifact_reviews.id: a bare `id` in
// an order by names the output column ReviewColumns selects, `id::text`, which orders the same
// and which no index holds, so artifact_reviews_by_artifact_event_seq could not give the order
// whole. Every read that orders by it selects from artifact_reviews under that name.
const ReviewOrder = reviewbasis.ReviewOrder

// ScanReview decodes one ReviewColumns row.
func ScanReview(row pgx.Row) (model.ArtifactReview, error) {
	var review model.ArtifactReview
	var actor []byte
	if err := row.Scan(&review.ID, &review.ArtifactID, &review.Version, &review.State, &review.Kind, &review.CarriesVersion, &actor, &review.Reason, &review.AskID, &review.CreatedAt, &review.EventSeq, &review.ContentSHA256, &review.ContentSHA256Source, &review.ParentIssueKey, &review.QueryRevision); err != nil {
		return model.ArtifactReview{}, err
	}
	if err := json.Unmarshal(actor, &review.Actor); err != nil {
		return model.ArtifactReview{}, fmt.Errorf("decode review actor: %w", err)
	}
	return review, nil
}

// QueueReview records a review of artifact pinned to version and appends its event,
// artifact.approved or artifact.changes_requested, on the document's owner: its issue when it
// belongs to one, else the document itself. kind is who gave it (ReviewKindPerson,
// ReviewKindPlanReview). askID is the approval ask the review answers, nil
// when it was given from the document header with no request open. The review row keeps the
// event's sequence on that owner (event_seq), which places a read of the review among the owner's
// events. It records no carry: the review's carries_version is null, which only a carry's own
// write sets (writeCarriedReview, queueReview).
//
// Every caller already holds the owner's lock before it queues this, and its statements go on one
// write phase's batch: the row is inserted before the event is appended and its sequence written
// after. The review's id is chosen here, so the statement that writes that sequence names the row,
// and takes the sequence from the event the statements before it appended (store.LatestEventID):
// nothing is read back in Go between them. The update that writes the sequence runs the
// foreign-key checks again, since Postgres re-checks a row its own transaction inserted, and so
// asks for the same FOR KEY SHARE locks the insert took: the transaction already holds them, so
// the request never waits. Migration 0120's trigger, which gives the release before this one's
// reviews their sequence, would give this row its sequence too, but only at the commit, the first
// moment the event exists for every release; so the batch writes it itself, and the row is right
// for any read the caller makes before it commits. The trigger then finds the row sequenced and
// leaves it. written receives the review and its event as the batch leaves them, and the caller,
// which owns the transaction, publishes the event after its commit.
//
// It belongs to no service, so the warning of a review whose version names no stored text goes to
// the default logger as it is when the batch runs. A caller joined to a service's transaction
// queues through its ledger instead (Ledger.QueueReview), whose warning goes to that service's.
func QueueReview(b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, written func(model.ArtifactReview, model.Event)) error {
	return queueReview(nil, b, broker, artifact, version, state, kind, actor, reason, askID, nil, nil, nil, written)
}

// QueueReview is the package's QueueReview for a caller joined to this ledger's transaction, its
// warning going to the logger of the service that joined it (Join), or where the default points
// for a ledger of no service. A non-nil binding is the stored snapshot of the issue's spec query
// that a person's review of the spec binds (ReadReviewBinding).
func (l *Ledger) QueueReview(b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, binding *ReviewBinding, written func(model.ArtifactReview, model.Event)) error {
	return queueReview(l.logger(), b, broker, artifact, version, state, kind, actor, reason, askID, nil, nil, binding, written)
}

// PlanParentReview queues an exact-version approval and publishes its event after commit.
func (l *Ledger) PlanParentReview(ctx context.Context, broker *events.Broker, artifact model.Artifact, version int, parent string, actor model.Actor, reason string, written func(model.ArtifactReview, model.Event)) error {
	sink := eventSink(ctx)
	return l.Queue(func(b *store.WriteBatch) error {
		return queueReview(l.logger(), b, broker, artifact, version, "approved", ReviewKindParentOwner, actor, &reason, nil, nil, &parent, nil, func(review model.ArtifactReview, event model.Event) {
			sink(event)
			written(review, event)
		})
	})
}

func queueReview(logger *slog.Logger, b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, carriesVersion *int, parentIssueKey *string, binding *ReviewBinding, written func(model.ArtifactReview, model.Event)) error {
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
	var queryRevision *int64
	if binding != nil {
		queryRevision = &binding.Revision
	}
	b.Queue("", `
		insert into artifact_reviews (id, artifact_id, version, state, kind, carries_version, actor, reason, ask_id, parent_issue_key, query_revision)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		returning `+ReviewColumns, id, artifact.ID, version, state, kind, carriesVersion, actorJSON, reason, askID, parentIssueKey, queryRevision).QueryRow(func(row pgx.Row) error {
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
		update artifact_reviews
		set event_seq = (select seq from events where id = `+store.LatestEventID+`),
		    recorded_at = clock_timestamp()
		where id = $1
	`, id).Exec(func(pgconn.CommandTag) error {
		seq := int64(event.Seq)
		review.EventSeq = &seq
		written(review, event)
		return nil
	})
	if binding != nil && binding.Stale != nil {
		if err := broker.QueueAppend(b, binding.Stale.Event(actor), func(appended model.Event) {
			if binding.Appended != nil {
				binding.Appended(appended)
			}
		}); err != nil {
			return fmt.Errorf("append artifact.digest after %s: %w", eventType, err)
		}
	}
	return nil
}

// ReviewBinding is the stored snapshot of an issue's spec query that a person's review of the
// issue's spec binds: Revision, the snapshot's revision, and Stale, the verdict that the review's
// write appends as artifact.digest after its own event where the review approves a snapshot whose
// digest is not the head's. The review's own event says approved, which a reader of events takes
// for an approval that stands; the digest event that follows it in the same transaction says it
// does not, as the approval read says.
// Appended, where set, receives that event as the batch leaves it, for its caller to publish.
type ReviewBinding struct {
	Revision int64
	Stale    *specquery.Verdict
	Appended func(model.Event)
}

// ReadReviewBinding reads, in q, the binding of a review in state of version of artifact, the
// spec of its issue, at revision of the issue's spec query, whose snapshot its caller stored; nil
// for a review that binds no revision.
func ReadReviewBinding(ctx context.Context, q store.Queryer, artifact model.Artifact, version int, state string, revision *int64) (*ReviewBinding, error) {
	if revision == nil {
		return nil, nil
	}
	if artifact.IssueKey == nil {
		return nil, fmt.Errorf("a review of the document %s binds revision %d of a spec query, and the document belongs to no issue", artifact.ID, *revision)
	}
	binding := &ReviewBinding{Revision: *revision}
	if state != "approved" {
		return binding, nil
	}
	var latest int
	var retired bool
	var current, approved *string
	if err := q.QueryRow(ctx, `
		select coalesce((select max(v.number) from artifact_versions v where v.artifact_id = $2::uuid), 0),
			exists (select from artifact_retirements r where r.artifact_id = $2::uuid),
			(select h.digest from spec_query_heads h where h.issue_key = $1),
			(select s.digest from spec_query_snapshots s where s.issue_key = $1 and s.revision = $3)`,
		*artifact.IssueKey, artifact.ID, *revision).Scan(&latest, &retired, &current, &approved); err != nil {
		return nil, fmt.Errorf("read the spec query of %s that a review binds: %w", *artifact.IssueKey, err)
	}
	if current == nil || approved == nil {
		return nil, fmt.Errorf("a review of %s binds revision %d of its spec query, which has no head or no snapshot stored at that revision", *artifact.IssueKey, *revision)
	}
	verdict := specquery.NewVerdict(*artifact.IssueKey, artifact.ID, artifact.Name, latest, retired, *current, state, version, *approved)
	if !verdict.Current {
		binding.Stale = &verdict
	}
	return binding, nil
}

// ReviewHashFill counts rows pinned by the repair and rows whose version has no stored text.
type ReviewHashFill struct{ Filled, Unhashable int }

// FillReviewContentHashes pins old reviews in bounded batches, newest first in ReviewOrder, so a
// batch is the same set of rows on every process that runs it. The update trigger derives the
// true hash and marks its provenance backfill; an existing pin never moves.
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

// NewestReview is the newest review of artifactID in any state, whoever gave it, or nil when
// nobody has reviewed the document. It orders as every newest-review read does, by the order the
// reviews' events committed (ReviewOrder): artifact_reviews.created_at is its transaction's start
// and its id is random, so a review that committed later can carry the earlier pair - an approval
// a version write carries forward (carryApproval) against an approval committed while that write
// was open, among others.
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
