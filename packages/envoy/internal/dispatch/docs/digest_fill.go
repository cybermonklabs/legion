package docs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The fill of a record digest a write left owed (R15). A version write keeps main's window: its
// batch inserts the version's version_renders row with the cut it takes in SQL and, where a query's
// record covers the version, its digest owed (queueStatedRenders), so a review its batch inserts -
// the conversion's carry, the one carry such a write still holds (R14) - pins the digest of the
// version's stored markdown, which artifact_version_text_sha256 answers until the fill. Right after
// the COMMIT, and before the server publishes the write's events, the fill reads each owed
// version's record at its row's cut and records its digest (fillOwedDigests), in a transaction of
// its own whose window is its reads, then one batch and its COMMIT, and appends one artifact.digest
// for each version it filled: R14's hash gate, by which Dispatch alone says whether an approval
// stands at that version (ApprovalStand.Approves) and writes no carried review for it. The drain of
// an issue's query marks runs the fill of the issue first (drainQueryMark), the block-index tick
// repairs a fill a request lost (fillLostDigests), and a person's review of a version whose digest
// is owed fills it in the review's own transaction first (FillReviewedDigests), so the review pins
// the record's digest.

// DigestFillActor is the system actor of every artifact.digest: the fill's, the first pass's and
// the drain's record of a version's digest.
var DigestFillActor = model.Actor{Kind: "system", ID: "digest-fill"}

// VersionDigest is what an artifact.version says of the digest an approval of its version covers
// (R14's hash gate, ArtifactVersionEventPayload): ContentSHA256, the digest
// artifact_version_text_sha256 answers for the version once its write commits, and Owed, whether a
// query's record covers the version and its digest is not known yet. Such a version answers the
// digest of its stored markdown until the fill after its write's COMMIT, or the first pass that
// states it, records its record's digest and appends its artifact.digest (queueDigestEvent); a gate
// holds the version unapproved until that event. The zero value omits both fields on versions of
// documents that have no query record.
type VersionDigest struct {
	ContentSHA256 string
	Owed          bool
}

// WrittenVersionDigest is the VersionDigest of a version a write stores as markdown, of a document
// whose versions take owner (ReadVersionOwner): a version of a query node's document, which this
// build's version write makes a query version (graphstore.VersionFacts), owes its record's digest.
// Only those versions announce the hash gate.
func WrittenVersionDigest(markdown string, owner graphstore.VersionOwner) VersionDigest {
	if !owner.Query {
		return VersionDigest{}
	}
	sum := sha256.Sum256([]byte(markdown))
	return VersionDigest{ContentSHA256: hex.EncodeToString(sum[:]), Owed: true}
}

// owedDigestSelect reads, of each version whose record digest is owed (version_renders.digest_owed)
// of a document whose node is a query node, the document's issue and name, its id and the number,
// the cut its row records and the query of its document's node, whose record covers it.
var owedDigestSelect = `
	select a.issue_key, r.artifact_id::text, a.name, r.number, r.at, r.read_seq, n.attributes->>'` + graphstore.AttributeQuery + `'
	from artifacts a
	join version_renders r on r.artifact_id = a.id and r.digest_owed
	join graph_nodes n on ` + graphstore.QueryNodeSQL("n", "a")

// owedDigestsStatement is owedDigestSelect of every document of the issue $1, by document and
// number.
var owedDigestsStatement = owedDigestSelect + `
	where a.issue_key = $1
	order by r.artifact_id, r.number`

// owedReviewedDigestsStatement is owedDigestSelect of the versions a review names, each document
// of $1 at the version of $2 beside it, by document and number.
var owedReviewedDigestsStatement = owedDigestSelect + `
	join unnest($1::uuid[], $2::int[]) as named (artifact_id, number) on named.artifact_id = r.artifact_id and named.number = r.number
	where a.issue_key is not null
	order by r.artifact_id, r.number`

// owedCarriesStatement is each carried review of version $2 of the document $1 whose row of
// artifact_review_carries holds no record digest yet: the conversion's carry, which its batch
// inserted pinned to the digest of the version's stored markdown (R14). It orders no rows: the fill
// repins the reviews it answers as one set (queueFilledDigest, `review_id = any(...)`), so no review
// of them comes before another.
const owedCarriesStatement = `
	select c.review_id::text
	from artifact_reviews r
	join artifact_review_carries c on c.review_id = r.id
	where r.artifact_id = $1 and r.version = $2 and c.record_sha256 is null`

// lostDigestsStatement lists the issues a version of whose documents still owes its record digest
// though the write that left it owed has committed - a fill a request lost to a failure or a stop
// - at most $1 of them. A row whose write has not committed is no row of it.
const lostDigestsStatement = `
	select distinct a.issue_key
	from version_renders r
	join artifacts a on a.id = r.artifact_id
	where r.digest_owed and a.issue_key is not null
	limit $1`

// owedDigest is one version whose record digest is owed, as owedDigestSelect reads it, with the
// record the fill read at its row's cut and the carried reviews of its write's batch the fill
// repins.
type owedDigest struct {
	issue, name string
	version     statedVersion
	cut         refs.TreeCut
	query       string
	record      QueryRecord
	carries     []string
	// Nonzero only when the fill read a standing approval for this document's newest version.
	approvedVersion int
}

// readOwedDigests reads, through tx, each version statement (owedDigestSelect) answers for args.
func readOwedDigests(ctx context.Context, tx pgx.Tx, statement string, args ...any) ([]owedDigest, error) {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the record digests owed: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDigest, error) {
		var version owedDigest
		err := row.Scan(&version.issue, &version.version.artifactID, &version.name, &version.version.number, &version.cut.At, &version.cut.ReadSeq, &version.query)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the record digests owed: %w", err)
	}
	return owed, nil
}

// fillOwedDigests fills, in a transaction of its own, the record digest of each version of a
// document of the issue issueKey whose digest is owed, and answers the events it appended. It
// takes the issue's owner lock (store.LockOwner), which every writer of a version of the issue's
// documents takes, reads each owed version (readOwedDigests) and fills them (fillDigests): none of
// its reads gives the transaction an id, and its one batch records each record's digest on its
// version's row, clearing digest_owed, repins the conversion's carry of such a version to it, and
// appends each version's artifact.digest. The COMMIT follows the batch, so the fill's window is
// main's batched shape. An issue that owes no digest runs nothing past its reads. Each lock wait of
// the transaction lasts at most wait, where wait is not zero (boundLockWaits), set before the
// owner lock: a write's caller bounds its fill (fillOwed, DrainOwedQueries), and the tick's repair
// (fillLostDigests) does not.
func (s *Service) fillOwedDigests(ctx context.Context, issueKey string, wait time.Duration) ([]model.Event, error) {
	if hold := s.fillHold.Load(); hold != nil {
		(*hold)(issueKey)
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the fill of the record digests %s owes: %w", issueKey, err)
	}
	defer tx.Rollback(ctx)
	if err := boundLockWaits(ctx, tx, wait); err != nil {
		return nil, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return nil, err
	}
	owed, err := readOwedDigests(ctx, tx, owedDigestsStatement, issueKey)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	ctx, ledger := queueWrites(ctx, tx)
	if err := s.fillDigests(ctx, tx, owed, true); err != nil {
		return nil, err
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the fill of the record digests %s owes: %w", issueKey, err)
	}
	return ledger.events, nil
}

// FillReviewedDigests fills, in tx, the record digest each of documents owes at the version it
// names, before the review that names them is queued in tx (api's queueApprovalReviews): a person's
// review, or a plan review's, of a version whose digest its write left owed - given between that
// write's COMMIT and its fill - then pins the record's digest at its insert, as one given after the
// fill does, and no fill carries anything to it afterwards (R14's hash gate). The caller holds the
// documents' issue's owner lock, which the fill takes too. Its reads run where it is called, tx's
// read phase, and its writes - each version's digest, the repin of the conversion's carry, and the
// version's artifact.digest - are queued on the ledger of the transaction ctx joined, before the
// review's, whose Commit publishes the events. A version that owes nothing reads nothing past the
// one statement that finds none.
func (s *Service) FillReviewedDigests(ctx context.Context, tx pgx.Tx, documents []model.AskApprovalDocument) error {
	ids, numbers := make([]string, 0, len(documents)), make([]int, 0, len(documents))
	for _, document := range documents {
		ids, numbers = append(ids, document.ArtifactID), append(numbers, document.Version)
	}
	owed, err := readOwedDigests(ctx, tx, owedReviewedDigestsStatement, ids, numbers)
	if err != nil || len(owed) == 0 {
		return err
	}
	// A review can already be answering the request. Leave its transition to the review route.
	return s.fillDigests(ctx, tx, owed, false)
}

// fillDigests reads, through tx, each of owed's query record at the cut its row records
// (cutRecords), the view and the issues above judged from the chain the row recorded with that cut
// (view_chain, readChainAt), so a fill that runs after an ancestor closed records the digest of the
// record the version was written with; and the carried reviews of its write's batch
// (owedCarriesStatement). It queues in tx's write phase (write) each version's fill
// (queueFilledDigest) and its artifact.digest (queueDigestEvent). The review's content_sha256
// cannot move, since the update trigger of artifact_reviews refuses it, so a carry is repinned on
// its own row of artifact_review_carries, with no second review row and no artifact.approved.
// When closeRequests is true, a newest version whose approval stands also retracts each open
// request for an earlier version in the same batch (closeSatisfiedApprovalRequests), with no
// review or artifact.approved.
func (s *Service) fillDigests(ctx context.Context, tx pgx.Tx, owed []owedDigest, closeRequests bool) error {
	if err := refs.TurnJITOff(ctx, tx); err != nil {
		return err
	}
	for index := range owed {
		version := &owed[index]
		records := cutRecords{cut: version.cut}
		var err error
		if version.record, err = records.record(ctx, tx, queryOf{issue: version.issue, query: version.query}); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, owedCarriesStatement, version.version.artifactID, version.version.number)
		if err != nil {
			return fmt.Errorf("read the carried reviews of version %d of %s: %w", version.version.number, version.version.artifactID, err)
		}
		if version.carries, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("read the carried reviews of version %d of %s: %w", version.version.number, version.version.artifactID, err)
		}
	}
	for index, version := range owed {
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			queueFilledDigest(b, version)
			return nil
		}); err != nil {
			return err
		}
		artifactID, number := version.version.artifactID, version.version.number
		payload, latest, err := readDigestVerdict(ctx, tx, artifactID, version.name, number, version.record.Digest, version.carries)
		if err != nil {
			return err
		}
		if err := s.appendDigestEvent(ctx, tx, version.issue, payload); err != nil {
			return err
		}
		if closeRequests && latest && payload.ApprovalCurrent && payload.ApprovedVersion != nil {
			owed[index].approvedVersion = *payload.ApprovedVersion
		}
	}
	for _, version := range owed {
		if version.approvedVersion > 0 && version.approvedVersion < version.version.number {
			if err := s.closeSatisfiedApprovalRequests(ctx, tx, version, owed); err != nil {
				return err
			}
		}
	}
	return nil
}

// closeSatisfiedApprovalRequests retracts requests superseded by the standing approval. The
// issue's owner lock protects the open rows, and the fill batches their resolutions with the
// digests. Version can already have been moved by the write; RequestedVersion records the
// version actually handed to the reviewer.
func (s *Service) closeSatisfiedApprovalRequests(ctx context.Context, tx pgx.Tx, version owedDigest, filled []owedDigest) error {
	id, number := version.version.artifactID, version.version.number
	rows, err := tx.Query(ctx, `
		select `+AskColumns+` from asks a
		where a.issue_key = $1 and a.kind = 'approval' and a.state = 'open'
		  and `+ApprovalDocumentsJSONPath+` ? $2
		order by a.id
	`, version.issue, id)
	if err != nil {
		return fmt.Errorf("read approval requests superseded by version %d of %s: %w", number, id, err)
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Ask, error) { return ScanAsk(row) })
	if err != nil {
		return err
	}
	ledger := queueFor(ctx, tx)
	for _, ask := range requests {
		if _, resolved := ledger.settledAsks[ask.ID]; resolved {
			continue
		}
		document := ask.Approval.Document(id)
		if document == nil || document.RequestedVersion >= number || document.Version > number {
			continue
		}
		allStand, err := otherApprovalDocumentsStand(ctx, tx, ask.Approval.Documents, id, filled)
		if err != nil {
			return err
		}
		if !allStand {
			continue
		}
		reason := fmt.Sprintf("No longer needed: %s version %d matches the standing approval of version %d.", version.name, number, version.approvedVersion)
		var held graphstore.Uncaused
		resolved, err := WriteAskResolution(ctx, tx, ask, "retracted", reason, DigestFillActor, &held)
		if err != nil {
			return err
		}
		event := model.Event{
			IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Type: "ask.resolved", Actor: DigestFillActor,
			Payload: model.NewAskEventPayload(resolved, model.ReferenceChanges{}),
		}
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.events.QueueAppendWithLogins(b, event, events.ThreadLoginsOf(ask.ID), eventSink(ctx)); err != nil {
				return err
			}
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			graphstore.QueueHeads(b, graphstore.HeldHeads(held))
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// A shared request is no longer needed only if its other documents stand too. Use the verdict
// of this batch for a document it filled, rather than the markdown digest still in the store.
func otherApprovalDocumentsStand(ctx context.Context, tx pgx.Tx, documents []model.AskApprovalDocument, known string, filled []owedDigest) (bool, error) {
	for _, document := range documents {
		if document.ArtifactID == known {
			continue
		}
		if index := slices.IndexFunc(filled, func(version owedDigest) bool {
			return version.version.artifactID == document.ArtifactID && version.version.number == document.Version
		}); index >= 0 {
			if filled[index].approvedVersion == 0 {
				return false, nil
			}
			continue
		}
		if stands, err := NamedDocumentsApproved(ctx, tx, []model.AskApprovalDocument{document}, "", false); err != nil || !stands {
			return stands, err
		}
	}
	return true, nil
}

// queueFilledDigest queues on b the fill of version's record digest: the digest on its
// version_renders row, only while that row still owes it, and the same digest on the row of
// artifact_review_carries of each carried review of its write's batch.
func queueFilledDigest(b *store.WriteBatch, version owedDigest) {
	b.Queue(fmt.Sprintf("fill the record digest of version %d", version.version.number), `
		update version_renders set record_sha256 = $3, digest_owed = false
		where artifact_id = $1 and number = $2 and digest_owed`,
		version.version.artifactID, version.version.number, version.record.Digest)
	if len(version.carries) > 0 {
		b.Queue(fmt.Sprintf("repin the carried reviews of version %d", version.version.number), `
			update artifact_review_carries set record_sha256 = $2
			where review_id = any($1::uuid[]) and record_sha256 is null`,
			version.carries, version.record.Digest)
	}
}

// queueDigestEvent queues in tx's write phase (write) the artifact.digest of version number of
// the document artifactID, named name, of the issue issueKey, whose query's record digests to
// digest (R14's hash gate), in DigestFillActor's name: whether the document's newest review stands
// as an approval at that digest (approval_current, ApprovalStand.Approves, with the digest as the
// current one), and that review's version and the digest it stands on where it is an approval.
// repinned names the carried reviews this transaction repins to digest (queueFilledDigest), whose
// pin is digest from then on; a review this transaction queued (Ledger.PendingReview) - the first
// pass's carry to the version itself (carryFirstStated) - is the newest, pinned to digest by its
// insert. Its reads run where it is called, tx's read phase.
func (s *Service) queueDigestEvent(ctx context.Context, tx pgx.Tx, issueKey, artifactID, name string, number int, digest string, repinned []string) error {
	payload, _, err := readDigestVerdict(ctx, tx, artifactID, name, number, digest, repinned)
	if err != nil {
		return err
	}
	return s.appendDigestEvent(ctx, tx, issueKey, payload)
}

// readDigestVerdict evaluates approval at number's filled digest and identifies the newest version.
func readDigestVerdict(ctx context.Context, tx pgx.Tx, artifactID, name string, number int, digest string, repinned []string) (model.ArtifactDigestEventPayload, bool, error) {
	payload := model.ArtifactDigestEventPayload{ArtifactID: artifactID, Name: name, Version: number, ContentSHA256: digest}
	review, stand, err := newestReviewStand(ctx, tx, artifactID)
	if err != nil {
		return payload, false, err
	}
	if pending, queued := queueFor(ctx, tx).PendingReview(artifactID); queued {
		review, stand.Query, stand.Pin = &pending, true, &digest
	} else if review != nil && slices.Contains(repinned, review.ID) {
		stand.Pin = &digest
	}
	if review != nil && review.State == "approved" {
		if review.Version == number {
			stand.DifferentDefinition = false
		} else if stand.Query && number != stand.Latest {
			approved, target, err := readVersionDefinitions(ctx, tx, artifactID, review.Version, number)
			if err != nil {
				return payload, false, err
			}
			stand.DifferentDefinition = (approved == nil) != (target == nil) ||
				(approved != nil && target != nil && *approved != *target)
		}
		stand.Current = &digest
		payload.ApprovalCurrent = stand.Approves(review.Version, number)
		approved := review.Version
		payload.ApprovedVersion, payload.ApprovedSHA256 = &approved, cmp.Or(stand.Pin, review.ContentSHA256)
	}
	return payload, stand.Latest == number, nil
}

func (s *Service) appendDigestEvent(ctx context.Context, tx pgx.Tx, issueKey string, payload model.ArtifactDigestEventPayload) error {
	event := model.Event{IssueKey: &issueKey, Type: model.ArtifactDigestEventType, Actor: DigestFillActor, Payload: payload}
	return write(ctx, tx, func(b *store.WriteBatch) error {
		return s.events.QueueAppend(b, event, eventSink(ctx))
	})
}

// HoldFills sets hold to run at the start of every fill of the record digests a write left owed
// (fillOwedDigests), once that write has committed and before the fill's transaction begins, and
// nil takes it off again. A test pauses the fill there to read the committed row that still owes
// its digest, and to move the head record before the fill reads its own cut.
func (s *Service) HoldFills(hold func(issueKey string)) {
	if hold == nil {
		s.fillHold.Store(nil)
		return
	}
	s.fillHold.Store(&hold)
}

// fillOwed runs the fill of each of issues (fillOwedDigests), each in a transaction of its own,
// once the write that left their digests owed has committed, and answers the events the fills
// appended, in order, for the write's caller to publish after its own. A fill that fails is
// logged, and its digests stay owed for the block-index tick (fillLostDigests); the write stands
// committed either way. A caller still holding a pooled connection fills nothing, since the fill's
// transaction would be a second connection taken while it holds one (store.HoldsPooledConnection),
// and the tick fills those digests too. Its caller holds no room's writer slot either: the fill
// waits for the issue's owner lock, which another writer of the issue takes before it waits for
// that slot (joinLiveWrite), and Postgres cannot see a wait on a slot to break the cycle. So a
// write publishes its rooms' writes first (Ledger.Commit), and a settlement frees its slots first.
// Each fill waits for a lock at most afterCommitWait, as the drain does (DrainOwedQueries): one
// that meets the bound is logged at Warn naming the issue and the bound, and its digests stay owed
// for the tick.
func (s *Service) fillOwed(ctx context.Context, issues []string) []model.Event {
	if len(issues) == 0 || store.HoldsPooledConnection(ctx) {
		return nil
	}
	wait := s.afterCommitWait()
	var appended []model.Event
	for _, issue := range issues {
		filled, err := s.fillOwedDigests(ctx, issue, wait)
		switch {
		case err == nil:
			appended = append(appended, filled...)
		case pgmigrate.IsLockNotAvailable(err):
			slog.Warn("dispatch: the fill of the record digests a write left owed waited past its bound for a lock and left them owed to the block-index tick",
				"issue", issue, "bound", wait, "error", err)
		default:
			slog.Error("dispatch: fill the record digests a write left owed", "issue", issue, "error", err)
		}
	}
	return appended
}

// fillLostDigests is the block-index tick's repair of the fills requests lost: it fills the owed
// digests of up to queryMarkBatch issues (lostDigestsStatement), each in a transaction of its own
// (fillOwedDigests), and publishes what each appended once it has committed. An issue it cannot
// fill is logged and left for the next tick.
func (s *Service) fillLostDigests(ctx context.Context) error {
	rows, err := s.store.Pool.Query(ctx, lostDigestsStatement, queryMarkBatch)
	if err != nil {
		return fmt.Errorf("list the issues that owe a record digest: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the issues that owe a record digest: %w", err)
	}
	for _, issue := range issues {
		filled, err := s.fillOwedDigests(ctx, issue, 0)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Error("dispatch: block index could not fill the record digests an issue owes", "issue", issue, "error", err)
			continue
		}
		for _, event := range filled {
			s.events.Publish(event)
		}
	}
	return nil
}
