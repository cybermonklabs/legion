package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	ReviewKindPerson     = "person"
	ReviewKindPlanReview = "plan_review"
)

// ReviewColumns selects one artifact_reviews row in the order ScanReview reads it.
const ReviewColumns = `id::text, artifact_id::text, version, state, kind, actor, reason, ask_id::text, created_at, event_seq, content_sha256, content_sha256_source`

// ReviewReadColumns selects a stored review and its carry source without adding a round trip.
// The write's RETURNING list still uses ReviewColumns: a carry's row of artifact_review_carries is
// written by a statement of its own (reviewWrite.queueEvent).
const ReviewReadColumns = ReviewColumns + `, (select carried_from_version from artifact_review_carries where review_id = artifact_reviews.id)`

// ReviewStandJoin joins, to the artifact_reviews row unaliased, stand: what a gate needs of the
// document the review names (ApprovalStand). stand.query is whether the document is a query node
// of a converted issue - its issue holds an issue_trees row and its node carries the supertag query
// - stand.retired whether it is retired, and stand.latest its newest version. A caller joins it
// after it has picked the review it reads, so it runs once per document and not once per review.
//
// ReviewStandJoinAtCut is ReviewStandJoin in a statement bound at a cut (asof.Bind). It reads the
// issue_trees row beside its tree's row in the artifacts shadow, so only where the tree stood at
// the cut: a conversion writes the tree and makes the issue's documents query nodes in one
// transaction (docs' writeTree, writeQueries), so a document of an issue converted after the cut
// is no query document at the cut (asof.CutReadTables, issue_trees). stand.query is true only
// where the records give that the document was its query node at the cut
// (QueryNodeDatedAtCutSQL), and stand.undated where it is a query node of a converted issue now
// whose node moved after the cut, so its row does not tell whether it was one then.
var (
	ReviewStandJoin = reviewStandJoin(`t.issue_key is not null and n.id is not null as query`,
		`t.issue_key = a.issue_key`)
	ReviewStandJoinAtCut = reviewStandJoin(`t.issue_key is not null and n.id is not null and `+QueryNodeDatedAtCutSQL("n", "a")+` as query,
		       t.issue_key is not null and n.id is not null and not `+QueryNodeDatedAtCutSQL("n", "a")+` as undated`,
		`t.issue_key = a.issue_key and exists (select 1 from artifacts issue_tree where issue_tree.id = t.artifact_id)`)
)

// reviewStandJoin is ReviewStandJoin with query, the select list's first columns, what it says
// of the document's query node, and tree, the condition its issue_trees row is joined on.
func reviewStandJoin(query, tree string) string {
	return `
	left join lateral (
		select ` + query + `,
		       exists (select 1 from artifact_retirements r where r.artifact_id = a.id) as retired,
		       a.ref_key,
		       (select max(v.number) from artifact_versions v where v.artifact_id = a.id) as latest
		from artifacts a
		left join issue_trees t on ` + tree + `
		left join graph_nodes n on ` + graphstore.QueryNodeSQL("n", "a") + `
		where a.id = artifact_reviews.artifact_id
	) stand on true`
}

// QueryNodeDatedAtCutSQL is true, in a statement bound at a cut (asof.Bind), of the graph_nodes
// row aliased node, the query node of the artifacts row aliased artifact (graphstore.QueryNodeSQL),
// where the records give that it was that query node at the cut. A node's supertag and attributes
// change only by a move of its row (graphstore's nodeMove), which writes the row's source_event,
// the event that caused the move; a write that keeps the cause moves the state alone
// (graphstore.PlanState). So a node whose source_event is an event at or before the cut (the
// events shadow) held then the supertag and the query value it holds now. A query node at the
// sentinel (graphstore.NoEvent) was made one with its artifacts row, which the artifacts shadow
// gives at the cut, or by its issue's conversion (writeQueries, writeDecisionsQuery), which writes
// the issue's tree in the same transaction (writeTree), so it was one at the cut where that tree
// stood then (issue_trees, beside the tree's row in the artifacts shadow). Every other query node
// moved after the cut, and its row does not tell what it was before: QueueConvertedDocument makes
// a file, an image or a document with no role a query node under the event of the upload that
// converts it. A later write may give a node at the sentinel its own cause and move nothing else
// (graphstore's append), which can only make a node that was that query node then read as one
// that moved.
func QueryNodeDatedAtCutSQL(node, artifact string) string {
	return `(exists (select 1 from events node_moved where node_moved.id = ` + node + `.source_event)
		or ` + node + `.source_event = ` + strconv.FormatInt(graphstore.NoEvent, 10) + ` and exists (select 1 from issue_trees dated_tree
			join artifacts dated_tree_row on dated_tree_row.id = dated_tree.artifact_id where dated_tree.issue_key = ` + artifact + `.issue_key))`
}

// reviewPin selects, of the artifact_reviews row unaliased, the digest the review stands on, which
// every gate compares with the digest of the current query (R14): the record's digest on its row
// of artifact_review_carries where that row holds one (the fill's repin of the conversion's carry,
// fillOwedDigests), and else its content_sha256 (R14: "Every read that compares a review with the
// current query's digest reads that column where it holds a digest, and the review's
// content_sha256 elsewhere"). A carry whose row holds no record's digest - a carry the release
// before wrote, which names no row or one the backfill wrote, and a carry of this build before its
// version's fill - stands on the digest its own version answers (carriedReasonPin).
const reviewPin = `coalesce(
		(select c.record_sha256 from artifact_review_carries c where c.review_id = artifact_reviews.id),
		` + carriedReasonPin + `,
		artifact_reviews.content_sha256)`

// carriedReasonPin is reviewPin's arm for a review whose reason opens as a carry's
// (model.CarriedReviewReasonPrefix): the digest its own version answers
// (artifact_version_text_sha256). A version the release before wrote answers its stored markdown
// for good (madeQueryVersion), which is the digest such a carry pinned, and a carry of this build
// pinned what its version answered at the insert, which the fill moves onto its row
// (queueFilledDigest) as it moves the version's. It serves the carries a writer of the release
// before leaves with no row of artifact_review_carries while builds roll, until the backfill writes
// their rows.
// kept for one release: carried-reason-fallback
const carriedReasonPin = `case when starts_with(artifact_reviews.reason, '` + model.CarriedReviewReasonPrefix + `')
		then artifact_version_text_sha256(artifact_reviews.artifact_id, artifact_reviews.version) end`

// sameStandingDefinition compares the reviewed and latest version nodes, never the mutable query
// node. A missing definition cannot match a different, recorded definition.
const sameStandingDefinition = `(
	(select v.attributes->>'` + graphstore.AttributeDefinitionVersion + `'
	 from graph_nodes v where v.kind = '` + graphstore.KindVersion + `'
	   and v.id = stand.ref_key || '@v' || artifact_reviews.version::text)
	is not distinct from
	(select v.attributes->>'` + graphstore.AttributeDefinitionVersion + `'
	 from graph_nodes v where v.kind = '` + graphstore.KindVersion + `'
	   and v.id = stand.ref_key || '@v' || stand.latest::text))`

// approvalCurrentSQL is, of the artifact_reviews row unaliased joined to stand (ReviewStandJoin),
// whether the review is an approval that stands now, as a gate reads the document's newest review
// beside its latest version (ApprovalStand.Approves). A query document needs the same definition
// and the current digest. A markdown document needs the latest version number. Retired documents
// stand under neither rule. It is the
// approval_current a review's event carries (queueCompletion).
const approvalCurrentSQL = `coalesce(artifact_reviews.state = 'approved' and not coalesce(stand.retired, false) and case
		when coalesce(stand.query, false)
		then ` + sameStandingDefinition + ` and case
			when ` + reviewPin + ` is not null
			then ` + reviewPin + ` = artifact_version_text_sha256(artifact_reviews.artifact_id, stand.latest)
			else artifact_reviews.version = stand.latest end
		else artifact_reviews.version = stand.latest end, false)`

// ReviewStandColumns selects, after ReviewReadColumns of the artifact_reviews row unaliased joined
// to stand (ReviewStandJoin), what a gate compares of the review (ScanReviewStand): whether its
// document is a query node of a converted issue, whether that document is retired, and, for such a
// document alone, the digest the review stands on (reviewPin) and the digest of the current query.
// The current digest is the one artifact_version_text_sha256 answers for the document's newest
// version: the record's where that version's version_renders row holds one, and else the digest of
// its stored markdown. Every other document reads neither, so its approval read computes no digest
// at all.
const ReviewStandColumns = `coalesce(stand.query, false), coalesce(stand.retired, false),
	case when stand.query then ` + reviewPin + ` end,
	case when stand.query and stand.latest is not null then artifact_version_text_sha256(artifact_reviews.artifact_id, stand.latest) end,
	coalesce(stand.latest, 0), case when stand.query then not ` + sameStandingDefinition + ` else false end`

// ReviewStandColumnsAtCut is ReviewStandColumns in a statement bound at a cut (asof.Bind), over
// stand as ReviewStandJoinAtCut reads it: whether the records give that the document was a query
// node of a converted issue at the cut and whether it was retired then, its newest version at the
// cut, no digest and no definition, which no statement at a cut reads, and last whether it is a
// query node now whose node moved after the cut (ApprovalStand.QueryUndated). The review's pin
// (reviewPin) reads the record's digest that the fill writes into artifact_review_carries after
// the review with no record of when, and the digest of the current query
// (artifact_version_text_sha256) the record's digest that the fill writes into version_renders the
// same way, and the function reads artifact_versions by its bare name, which a read at a cut may
// read only through its shadow. So ScanReviewStandAtCut reads a nil Pin and Current, and
// ApprovalStand.Approves the version rule, which the read at a cut answers only where R14's digest
// would answer the same: a review of the newest version (api's applyApprovals, which leaves out
// the state of every other approval of a document that is, or may have been, a query document at
// the cut).
const ReviewStandColumnsAtCut = `coalesce(stand.query, false), coalesce(stand.retired, false), null::text, null::text, coalesce(stand.latest, 0), false,
	coalesce(stand.undated, false)`

// ApprovalStand is what a gate compares of a document's newest review (R14, T14 of the issue-tree
// plan): Query, whether the document is a query node of a converted issue, Retired, whether it is
// retired, and for such a query document Pin, the digest the review stands on, and Current, the
// digest of the current query (ReviewStandColumns). QueryUndated is set by a read at a cut alone
// (ScanReviewStandAtCut), for a document that is a query node now whose node moved after the cut:
// the read does not tell whether it was a query document then.
type ApprovalStand struct {
	Query, Retired      bool
	Pin, Current        *string
	Latest              int
	DifferentDefinition bool
	QueryUndated        bool
}

// Approves reports whether an approval of version, read beside the document's version latest,
// stands. A retired document never stands. For a query document of a converted issue the
// definition and digest decide: a version whose record and definition did not move leaves the
// approval standing, and a historical review authorizes no later version whose definition or
// digest differs. A review
// of such a document that holds no digest yet - written before migration 20261105084017 and not
// filled - stands on its version alone, as every review did before. Every other document keeps the
// rule it always had: the approval stands at the version it names alone.
func (stand ApprovalStand) Approves(version, latest int) bool {
	if stand.Retired || stand.DifferentDefinition {
		return false
	}
	if !stand.Query || stand.Pin == nil {
		return version == latest
	}
	return stand.Current != nil && *stand.Pin == *stand.Current
}

// ScanReview decodes one ReviewColumns row.
func ScanReview(row pgx.Row) (model.ArtifactReview, error) {
	return scanReview(row, false)
}

// ScanReviewStandAtCut reads ReviewReadColumns and then ReviewStandColumnsAtCut, a read at a cut.
func ScanReviewStandAtCut(row pgx.Row) (model.ArtifactReview, ApprovalStand, error) {
	var stand ApprovalStand
	review, err := scanReview(row, true, &stand.Query, &stand.Retired, &stand.Pin, &stand.Current, &stand.Latest, &stand.DifferentDefinition, &stand.QueryUndated)
	return review, stand, err
}

// ScanReviewWithCarry reads ReviewReadColumns. Only a missing carry row falls back to the
// legacy reason, so reviews stored by the previous release are readable before backfill.
func ScanReviewWithCarry(row pgx.Row) (model.ArtifactReview, error) {
	return scanReview(row, true)
}

// ScanReviewStand reads ReviewReadColumns and then ReviewStandColumns: the review as
// ScanReviewWithCarry reads it, and what a gate compares of it.
func ScanReviewStand(row pgx.Row) (model.ArtifactReview, ApprovalStand, error) {
	var stand ApprovalStand
	review, err := scanReview(row, true, &stand.Query, &stand.Retired, &stand.Pin, &stand.Current, &stand.Latest, &stand.DifferentDefinition)
	return review, stand, err
}

// scanReview reads one row of ReviewColumns, of ReviewReadColumns where withCarry is set, and then
// into extra the columns its caller selected after them.
func scanReview(row pgx.Row, withCarry bool, extra ...any) (model.ArtifactReview, error) {
	var review model.ArtifactReview
	var actor []byte
	dest := [...]any{&review.ID, &review.ArtifactID, &review.Version, &review.State, &review.Kind, &actor, &review.Reason, &review.AskID, &review.CreatedAt, &review.EventSeq, &review.ContentSHA256, &review.ContentSHA256Source, &review.CarriedFromVersion}
	columns := dest[:len(dest)-1]
	if withCarry {
		columns = dest[:]
	}
	if err := row.Scan(append(columns, extra...)...); err != nil {
		return model.ArtifactReview{}, err
	}
	if err := json.Unmarshal(actor, &review.Actor); err != nil {
		return model.ArtifactReview{}, fmt.Errorf("decode review actor: %w", err)
	}
	// A review a writer of the release before carried names its source in its reason alone, until
	// the backfill writes its row of artifact_review_carries.
	// kept for one release: carried-reason-fallback
	if withCarry && review.CarriedFromVersion == nil && review.Reason != nil {
		if version, carried := model.CarriedFromVersion(*review.Reason); carried {
			review.CarriedFromVersion = &version
		}
	}
	return review, nil
}

// QueueReview records a review of artifact pinned to version and appends its event,
// artifact.approved or artifact.changes_requested, on the document's owner: its issue when it
// belongs to one, else the document itself. kind is who gave it (ReviewKindPerson,
// ReviewKindPlanReview). askID is the approval ask the review answers, nil
// when it was given from the document header with no request open. The review row keeps the
// event's sequence on that owner (event_seq), which places a read of the review among the owner's
// events.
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
	return queueReview(nil, b, broker, artifact, version, state, kind, actor, reason, askID, nil, written)
}

// QueueReview is the package's QueueReview for a caller joined to this ledger's transaction, its
// warning going to the logger of the service that joined it (Join), or where the default points
// for a ledger of no service.
func (l *Ledger) QueueReview(b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, written func(model.ArtifactReview, model.Event)) error {
	return queueReview(l.logger(), b, broker, artifact, version, state, kind, actor, reason, askID, nil, written)
}

// queueReview is QueueReview with its warning going to logger, which it resolves (logTo) inside
// the insert's callback, as the batch runs, rather than as the review is queued, for a review that
// carriedFrom names the source of: the version a carry carries an approval from
// (writeCarriedReview), whose row of artifact_review_carries is written right after the event's
// append, and nil for a review that is no carry.
func queueReview(logger *slog.Logger, b *store.WriteBatch, broker *events.Broker, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, carriedFrom *int, written func(model.ArtifactReview, model.Event)) error {
	review, err := newReviewWrite(logger, artifact, version, state, kind, actor, reason, askID, carriedFrom)
	if err != nil {
		return err
	}
	review.queueRow(b)
	if err := review.queueEvent(b, broker); err != nil {
		return err
	}
	review.queueCompletion(b, written)
	return nil
}

// reviewWrite is one review as its writer queues it on a write phase's batch, back to back, in
// three parts: its row (queueRow), its event with, for a carry, the row that records the carry's
// source (queueEvent), and the two statements that complete each from the other - the event's
// payload with the row's digest and whether the review stands, and the row's event_seq with the
// event's seq (queueCompletion). The review's id is chosen here, so each statement names the row;
// review and event are what the statements left, read by their callbacks. logger is where the
// row's warning goes (queueReview).
type reviewWrite struct {
	logger      *slog.Logger
	id          string
	artifact    model.Artifact
	version     int
	state, kind string
	actor       model.Actor
	actorJSON   []byte
	reason      *string
	askID       *string
	carriedFrom *int
	eventType   string
	review      model.ArtifactReview
	event       model.Event
}

// newReviewWrite is the write of one review of artifact at version; carriedFrom is the version a
// carry carries it from, nil for a review that is no carry.
func newReviewWrite(logger *slog.Logger, artifact model.Artifact, version int, state, kind string, actor model.Actor, reason *string, askID *string, carriedFrom *int) (*reviewWrite, error) {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return nil, fmt.Errorf("encode review actor: %w", err)
	}
	eventType := "artifact.approved"
	if state == "changes_requested" {
		eventType = "artifact.changes_requested"
	}
	return &reviewWrite{
		logger: logger, id: uuid.NewString(), artifact: artifact, version: version, state: state, kind: kind,
		actor: actor, actorJSON: actorJSON, reason: reason, askID: askID, carriedFrom: carriedFrom,
		eventType: eventType,
	}, nil
}

// queueRow queues the review's row. Its insert's trigger pins the digest artifact_version_text_sha256
// answers for the version at the insert (migration 20261105084017).
func (w *reviewWrite) queueRow(b *store.WriteBatch) {
	b.Queue("", `
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		returning `+ReviewColumns, w.id, w.artifact.ID, w.version, w.state, w.kind, w.actorJSON, w.reason, w.askID).QueryRow(func(row pgx.Row) error {
		scanned, err := ScanReview(row)
		if err != nil {
			return fmt.Errorf("insert artifact review: %w", err)
		}
		w.review = scanned
		w.review.CarriedFromVersion = w.carriedFrom
		if w.review.ContentSHA256 == nil {
			logTo(w.logger).Warn("dispatch: review recorded with no content hash: the version names no stored text",
				"artifact", w.artifact.ID, "version", w.version, "review", w.review.ID)
		}
		return nil
	})
}

// queueEvent queues the review's event. For a carry it then records the carry's source on the
// review's row of artifact_review_carries, which a reader of the review takes its
// carried_from_version from (ReviewReadColumns).
func (w *reviewWrite) queueEvent(b *store.WriteBatch, broker *events.Broker) error {
	if err := broker.QueueAppend(b, documentAskEvent(
		artifactOwner{IssueKey: w.artifact.IssueKey}, w.artifact.ID, w.eventType, w.actor,
		model.ArtifactReviewEventPayload{
			ArtifactID:         w.artifact.ID,
			Name:               w.artifact.Name,
			Version:            w.version,
			Kind:               w.kind,
			Actor:              w.actor,
			Reason:             w.reason,
			AskID:              w.askID,
			CarriedFromVersion: w.carriedFrom,
			// content_sha256, content_sha256_source and approval_current are not set here: the
			// insert's trigger derives the first two, and the completion writes all three into
			// this payload.
		},
	), func(event model.Event) {
		w.event = event
	}); err != nil {
		return fmt.Errorf("append %s: %w", w.eventType, err)
	}
	if w.carriedFrom != nil {
		b.Queue("record the carried review's source", `
			insert into artifact_review_carries (review_id, carried_from_version) values ($1, $2)
		`, w.id, *w.carriedFrom)
	}
	return nil
}

// reviewCompletionStatement writes, into the payload of the event the statements before it
// appended (store.LatestEventID), the digest the review $1 pinned at its insert and that digest's
// source, and whether the review stands as an approval of its document now (approvalCurrentSQL,
// R14's hash gate), read off the row joined to what a gate compares of its document
// (ReviewStandJoin), and returns the three.
var reviewCompletionStatement = `
	update events set payload = payload || jsonb_build_object(
		'content_sha256', artifact_reviews.content_sha256,
		'content_sha256_source', artifact_reviews.content_sha256_source,
		'approval_current', ` + approvalCurrentSQL + `)
	from artifact_reviews` + ReviewStandJoin + `
	where artifact_reviews.id = $1 and events.id = ` + store.LatestEventID + `
	returning artifact_reviews.content_sha256, artifact_reviews.content_sha256_source, ` + approvalCurrentSQL

// queueCompletion queues the two statements that complete the review and its event, each naming
// the event the statements before them appended (store.LatestEventID), and written receives both
// as the batch leaves them. The digest of the bytes the review approves is the row's, which the
// insert's trigger wrote (migration 20261105084017), and the event's payload must carry the same
// two values, with whether the review stands now (reviewCompletionStatement). Nothing of the batch
// is read in Go before the event is appended - the write phase sends every statement back to back
// - so the payload takes them in SQL, from the row the batch inserted, as the row's event_seq takes
// the event's sequence.
func (w *reviewWrite) queueCompletion(b *store.WriteBatch, written func(model.ArtifactReview, model.Event)) {
	b.Queue("record the approved bytes' digest on "+w.eventType, reviewCompletionStatement, w.id).QueryRow(func(row pgx.Row) error {
		var digest, source *string
		var current bool
		if err := row.Scan(&digest, &source, &current); err != nil {
			return fmt.Errorf("record the approved bytes' digest on %s: %w", w.eventType, err)
		}
		payload, ok := w.event.Payload.(model.ArtifactReviewEventPayload)
		if !ok {
			return fmt.Errorf("%s payload must be model.ArtifactReviewEventPayload", w.eventType)
		}
		payload.ContentSHA256, payload.ContentSHA256Source, payload.ApprovalCurrent = digest, source, &current
		w.event.Payload = payload
		return nil
	})
	b.Queue("record the sequence of "+w.eventType, `
		update artifact_reviews set event_seq = (select seq from events where id = `+store.LatestEventID+`)
		where id = $1
	`, w.id).Exec(func(pgconn.CommandTag) error {
		seq := int64(w.event.Seq)
		w.review.EventSeq = &seq
		written(w.review, w.event)
		return nil
	})
}

// ReviewHashFill counts rows pinned at boot and rows whose version has no stored text.
type ReviewHashFill struct{ Filled, Unhashable int }

// FillReviewContentHashes pins old reviews in bounded batches. The update trigger
// derives the true hash and marks its provenance backfill; an existing pin never moves.
func FillReviewContentHashes(ctx context.Context, q Queryer) (ReviewHashFill, error) {
	var result ReviewHashFill
	for {
		rows, err := q.Query(ctx, `
			update artifact_reviews set content_sha256 = artifact_version_text_sha256(artifact_id, version)
			where id in (
				select id from artifact_reviews
				where content_sha256 is null and artifact_version_text_sha256(artifact_id, version) is not null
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

// latestApprovedReviewQuery selects the newest approval of the document $1 names. Like
// latestReviewByQuery it reads one row from artifact_reviews_by_artifact_event_seq (migration
// 0120), the index in model.ReviewOrder's own order, rather than sorting every review of the document.
const latestApprovedReviewQuery = `
	select ` + ReviewReadColumns + `
	from artifact_reviews
	where artifact_id = $1 and state = 'approved'
	order by ` + model.ReviewOrder + `
	limit 1
`

// latestReviewByQuery selects the newest review of the document $1 names given by the person
// whose canonical login $2 names.
const latestReviewByQuery = `
	select ` + ReviewReadColumns + `
	from artifact_reviews
	where artifact_id = $1 and actor->>'kind' = 'user' and lower(trim(actor->>'id')) = $2
	order by ` + model.ReviewOrder + `
	limit 1
`

// newestReviewQuery selects the newest review of the document $1 names, in any state. Like the
// two above it reads one row from artifact_reviews_by_artifact_event_seq (migration 0120), the
// index in model.ReviewOrder's own order, rather than sorting every review of the document.
const newestReviewQuery = `
	select ` + ReviewReadColumns + `
	from artifact_reviews
	where artifact_id = $1
	order by ` + model.ReviewOrder + `
	limit 1
`

// newestReviewStandQuery is newestReviewQuery with what a gate compares of the review
// (ReviewStandJoin, ReviewStandColumns), read off the same index in the same order: the join runs
// for the one row the limit keeps.
var newestReviewStandQuery = `
	select ` + ReviewReadColumns + `, ` + ReviewStandColumns + `
	from artifact_reviews` + ReviewStandJoin + `
	where artifact_reviews.artifact_id = $1
	order by ` + model.ReviewOrder + `
	limit 1
`

// LatestApprovedReview is the newest approval of artifactID, whoever gave it, or nil when nobody
// has approved the document at any version.
func LatestApprovedReview(ctx context.Context, q Queryer, artifactID string) (*model.ArtifactReview, error) {
	return newestReview(ctx, q, "latest approved review", latestApprovedReviewQuery, artifactID)
}

// NewestReview is the newest review of artifactID in any state, whoever gave it, or nil when
// nobody has reviewed the document. It orders as every newest-review read does, by the order the
// reviews' events committed (model.ReviewOrder): artifact_reviews.created_at is its transaction's start
// and its id is random, so a review that committed later can carry the earlier pair - an approval
// a version write carries forward (carryApproval) against an approval committed while that write
// was open, among others.
func NewestReview(ctx context.Context, q Queryer, artifactID string) (*model.ArtifactReview, error) {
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
// A document counts as approved only when its newest review, in any state, is an approval that
// stands (ApprovalStand.Approves): for a query node of a converted issue, one whose pin is the
// digest of the current query, whatever version it names (R14); for every other document, an
// approval of the version the request names. A review this transaction queued is read by its
// version alone, as it always was. The newest approval alone cannot see a later request for
// changes, so a request a person answered "Request changes" on would otherwise read as settled
// and the person never be asked again about the document they rejected.
func NamedDocumentsApproved(ctx context.Context, q Queryer, documents []model.AskApprovalDocument, known string, knownApproved bool) (bool, error) {
	return namedDocumentsApproved(ctx, q, documents, known, knownApproved, nil)
}

// namedDocumentsApproved is NamedDocumentsApproved with the reviews ledger has queued and not yet
// written (Ledger.PendingReview) read in place of the stored newest review of the documents they
// review: a queued review is newer than every stored one. A nil ledger queues none.
func namedDocumentsApproved(ctx context.Context, q Queryer, documents []model.AskApprovalDocument, known string, knownApproved bool, ledger *Ledger) (bool, error) {
	for _, document := range documents {
		if document.ArtifactID == known {
			if !knownApproved {
				return false, nil
			}
			continue
		}
		var review *model.ArtifactReview
		var stand ApprovalStand
		if pending, queued := ledger.PendingReview(document.ArtifactID); queued {
			review = &pending
		} else {
			stored, held, err := newestReviewStand(ctx, q, document.ArtifactID)
			if err != nil {
				return false, err
			}
			review, stand = stored, held
		}
		if review == nil || review.State != "approved" || !stand.Approves(review.Version, document.Version) {
			return false, nil
		}
	}
	return true, nil
}

// latestReviewBy is the newest review of artifactID a person gave, in any state, by his canonical
// login (model.CanonicalLogin), or nil when he has reviewed the document at no version.
func latestReviewBy(ctx context.Context, q Queryer, artifactID, login string) (*model.ArtifactReview, error) {
	return newestReview(ctx, q, fmt.Sprintf("latest review by %q", login), latestReviewByQuery, artifactID, login)
}

// changesRequestedSince reports whether anyone requested changes on review's document after
// review was given, in the order the two events committed: by their sequences when both carry one,
// else a sequenced request after one that carries none, and by time and id when neither does
// (model.ReviewOrder's rule, read one row at a time).
func changesRequestedSince(ctx context.Context, q Queryer, review model.ArtifactReview) (bool, error) {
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

func reviewedArtifact(ctx context.Context, q Queryer, artifactID string) (model.Artifact, error) {
	artifact := model.Artifact{ID: artifactID}
	if err := q.QueryRow(ctx, `select name, issue_key from artifacts where id = $1`, artifactID).Scan(&artifact.Name, &artifact.IssueKey); err != nil {
		return model.Artifact{}, fmt.Errorf("read the document for its review: %w", err)
	}
	return artifact, nil
}

// newestReview runs a query selecting ReviewReadColumns of at most one row and returns that review,
// nil when the query selects none; what names the read in the error any other failure wraps.
func newestReview(ctx context.Context, q Queryer, what, query string, args ...any) (*model.ArtifactReview, error) {
	review, err := ScanReviewWithCarry(q.QueryRow(ctx, query, args...))
	if err == nil {
		return &review, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return nil, fmt.Errorf("read %s: %w", what, err)
}

// newestReviewStand is the newest review of artifactID in any state, as NewestReview reads it, with
// what a gate compares of it (ApprovalStand), and nil where nobody has reviewed the document.
func newestReviewStand(ctx context.Context, q Queryer, artifactID string) (*model.ArtifactReview, ApprovalStand, error) {
	review, stand, err := ScanReviewStand(q.QueryRow(ctx, newestReviewStandQuery, artifactID))
	if err == nil {
		return &review, stand, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ApprovalStand{}, nil
	}
	return nil, ApprovalStand{}, fmt.Errorf("read the newest review and the digest it stands on: %w", err)
}
