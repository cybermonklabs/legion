package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A version whose tree does not render as its stored markdown (R15). A reconciliation's pass over
// a document, or over an issue room, states the tree it reads; where the rendering of that tree, or
// of a fragment of the room, is not the stored markdown of the version it states, byte for byte -
// a version whose writer wrote a tree that does not render as the markdown it stored - the pass
// records no time, no seq and no digest on that version's row and marks it tree_mismatch
// (recordTreeMismatch), so the version answers its stored bytes, artifact_version_text_sha256 the
// digest of its stored markdown, an approval of that digest stands with nothing carried, and the
// census counts the row in a class of its own and refuses while it does. Each tick of the
// reconciliation begins with the repair of the rows already marked (repairTreeMismatches), which
// restates such a version from its stored bytes, or closes its mark where a later version's pass
// has moved its document's blocks past it. A pass that gives a version's row its time and its
// record's digest first runs the carry of R14 to it once the row stands, and appends the version's
// artifact.digest (carryFirstStated), so an approval of a deferred or a repaired version, taken
// before the pass, stands on that version's record.

// recordTreeMismatch records on the ledger that runs tx's write phase that the pass of tx that
// stated versions stated a tree that does not render as each version's stored markdown: each one
// a pass of tx stated (recordStatedVersions) leaves the versions whose rows the write phase dates
// and is marked tree_mismatch instead (Ledger.mismatched, queueTreeMismatch). A version no pass of
// tx stated - one whose pass lost the revision fence and stated nothing - is no version of it.
func recordTreeMismatch(ctx context.Context, tx pgx.Tx, versions refs.Versions) {
	ledger := writePhaseOf(ctx, tx)
	if ledger == nil {
		return
	}
	for _, artifactID := range slices.Sorted(maps.Keys(versions)) {
		version := statedVersion{artifactID: artifactID, number: versions[artifactID].Number}
		if !slices.Contains(ledger.stated, version) {
			continue
		}
		ledger.stated = slices.DeleteFunc(ledger.stated, func(stated statedVersion) bool { return stated == version })
		ledger.mismatched = append(ledger.mismatched, version)
	}
}

// queueTreeMismatch queues on b the mark tree_mismatch on the version_renders row of version, a
// version a pass of the transaction found its tree does not render as (recordTreeMismatch): only
// on a row that holds no time, which its writer inserted for the first pass to state (R15). A row
// that holds a time keeps it and takes no mark, and a version with no row answers its stored bytes
// already.
func queueTreeMismatch(b *store.WriteBatch, version statedVersion) {
	b.Queue("mark the version_renders row of version "+fmt.Sprint(version.number)+" tree_mismatch", `
		update version_renders set tree_mismatch = true
		where artifact_id = $1 and number = $2 and at is null`,
		version.artifactID, version.number)
}

// carryFirstStated runs, in tx, the carry of R14 to each of versions, the versions whose
// version_renders row a pass of tx gave its time and its record's digest first
// (Ledger.firstStated), once those rows stand, and appends each one's artifact.digest
// (queueDigestEvent, R14's hash gate). The insert trigger of artifact_reviews pins the digest
// artifact_version_text_sha256 answers at the insert, which is the record's from the row on. Where
// the document's newest review is an approval of that same version - a person's or a plan
// review's, given while its row held no time and so pinned the digest of its stored markdown - it
// carries through carryNewestApproval, on that function's own conditions: every ask block of the
// version agrees with its node, and then the render as of the row's time (RenderVersion) is
// compared with the stored markdown the approval approved, the version's own
// (restoresApprovedText), so a render equal to it carries with the restore's reason
// (restoredReason), naming the version the person approved (approvalOrigin), and one that differs
// carries only by carryVerdict's cases. That carry moves one version's approval from the digest of
// its stored markdown onto its record's digest, at the same version, as the conversion's carry
// moves a standing approval onto the record at the converted version; it never carries an approval
// from one version to another. A version whose row holds no record's digest, of a document no
// query's record covers, takes neither. Its writes go on a write phase of their own in tx
// (queueWrites), and it answers the events they appended, for its caller to publish once tx has
// committed.
func (s *Service) carryFirstStated(ctx context.Context, tx pgx.Tx, versions []firstStatedVersion) ([]model.Event, error) {
	if len(versions) == 0 {
		return nil, nil
	}
	ctx, ledger := queueWrites(ctx, tx)
	for _, stated := range versions {
		if stated.digest == "" {
			continue
		}
		id, number := stated.version.artifactID, stated.version.number
		newest, err := NewestReview(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if newest != nil && newest.State == "approved" && newest.Version == number {
			if err := s.carryStatedApproval(ctx, tx, id, number, *newest); err != nil {
				return nil, err
			}
		}
		document, err := reviewedArtifact(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if document.IssueKey == nil {
			continue
		}
		if err := s.queueDigestEvent(ctx, tx, *document.IssueKey, id, document.Name, number, stated.digest, nil); err != nil {
			return nil, err
		}
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return nil, err
	}
	return ledger.events, nil
}

// carryStatedApproval is carryFirstStated's carry of newest, an approval of version number of the
// document id itself, to that version once its row holds its record's digest, weighed against the
// version's render as of the row's time.
func (s *Service) carryStatedApproval(ctx context.Context, tx pgx.Tx, id string, number int, newest model.ArtifactReview) error {
	if err := refuseSecondCarry(ctx, tx, id); err != nil {
		return err
	}
	rendered, err := RenderVersion(ctx, tx, model.ServerReader, id, number)
	if err != nil {
		return err
	}
	tree, err := pmdoc.ParseRendering(rendered.Markdown)
	if err != nil {
		return skipUnreadableVersion(s.logger, id, number, err)
	}
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), id, number, rendered.Markdown, tree, newest, s.origins, decisionStepCases{}, eventSink(ctx))
}

// commitPass ends the transaction tx of a reconciliation's pass (indexOwedDocument, indexOwedRoom,
// the repair's restate): the write phase of ledger, the pass's (runQueue), which writes the row of
// each version the pass stated and marks each it found mismatched; then, in tx and after those
// rows, the carry of R14 to each version whose row took its time from it (carryFirstStated); then
// beforeCommit, where it is given, and the commit, after which it publishes the events the pass
// appended - the artifact.indexed of a pass that cleared an owed index (queueIndexedEvent) - and
// then those the carry appended, in the order they were appended.
func (s *Service) commitPass(ctx context.Context, tx pgx.Tx, ledger *Ledger, beforeCommit func() error) error {
	if err := ledger.runQueue(ctx, nil); err != nil {
		return err
	}
	carried, err := s.carryFirstStated(ctx, tx, ledger.firstStated)
	if err != nil {
		return err
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range ledger.events {
		s.events.Publish(event)
	}
	for _, event := range carried {
		s.events.Publish(event)
	}
	return nil
}

// The two ways the repair of a version marked tree_mismatch takes, which its log line names.
const (
	treeMismatchRestated = "restated"
	treeMismatchClosed   = "closed"
)

// markedVersion is a version whose version_renders row a pass marked tree_mismatch, as the repair
// lists it (treeMismatchesStatement): the version, its reference, <ref_key>@v<n>, which the repair's
// log line names, and the issue room its document is edited in, "" for a document that is its own.
type markedVersion struct {
	version statedVersion
	ref     string
	room    string
}

// treeMismatchesStatement lists at most $1 versions marked tree_mismatch, by document and number
// (the partial index version_renders_tree_mismatch): each one's document, number and reference,
// and the issue room its document is edited in - its document_rooms row's room, or the document
// itself where it is a room's tree artifact (issue_trees), as owedDocuments lists a document's
// room - and "" for any other document.
const treeMismatchesStatement = `
	select r.artifact_id::text, r.number, a.ref_key || '@v' || r.number,
	       coalesce((select d.room::text from document_rooms d where d.artifact_id = r.artifact_id),
	                (select t.artifact_id::text from issue_trees t where t.artifact_id = r.artifact_id), '')
	from version_renders r
	join artifacts a on a.id = r.artifact_id
	where r.tree_mismatch
	order by r.artifact_id, r.number
	limit $1`

// clearTreeMismatchStatement clears the mark of version $2 of the document $1 and sets
// tree_mismatch_repaired_at to the time of the repair's transaction, either way the repair takes:
// where it closes the mark the row keeps no time, no digest and no seq, and the version answers its
// stored bytes for good; where it restates the version the statement runs in the write phase
// before the pass's rows are written (writeStatedRenders), which then give the row its time, its
// seq and its record's digest.
const clearTreeMismatchStatement = `
	update version_renders set tree_mismatch = false, tree_mismatch_repaired_at = now()
	where artifact_id = $1 and number = $2 and tree_mismatch`

// repairTreeMismatches is the repair each tick of the block-index reconciliation begins with
// (ReconcileBlockIndex, R15), over at most blockIndexDocumentBatch of the rows marked tree_mismatch
// when the tick begins (treeMismatchesStatement), so a mark is repaired one tick after the pass
// that set it at the earliest. Each one's document, or for a document of an issue room its room, is
// repaired in a transaction of its own under the owner lock (repairTreeMismatch). A version it
// cannot repair is logged and keeps its mark for a later tick, and holds back none of the others.
func (s *Service) repairTreeMismatches(ctx context.Context) error {
	rows, err := s.store.Pool.Query(ctx, treeMismatchesStatement, blockIndexDocumentBatch)
	if err != nil {
		return fmt.Errorf("list the versions marked tree_mismatch: %w", err)
	}
	marked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markedVersion, error) {
		var version markedVersion
		err := row.Scan(&version.version.artifactID, &version.version.number, &version.ref, &version.room)
		return version, err
	})
	if err != nil {
		return fmt.Errorf("list the versions marked tree_mismatch: %w", err)
	}
	for _, version := range marked {
		err := s.repairTreeMismatch(ctx, version)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			s.log().Error("dispatch: block index could not repair a version marked tree_mismatch; its mark stands",
				"version", version.ref, "error", err)
		}
	}
	return nil
}

// repairTreeMismatch repairs marked, a version marked tree_mismatch, in one of two ways, or leaves
// its mark where neither applies yet: for a document of an issue room over its room
// (repairRoomMismatch), and for any other document over the document alone
// (repairDocumentMismatch). A room no document has joined yet is its tree artifact alone, repaired
// as a document, as indexOwedRoom indexes one.
func (s *Service) repairTreeMismatch(ctx context.Context, marked markedVersion) error {
	if marked.room == "" {
		return s.repairDocumentMismatch(ctx, marked)
	}
	read, err := readDocumentRoom(ctx, s.store.Pool, marked.room)
	if err != nil {
		return err
	}
	if len(read.layout) == 0 {
		return s.repairDocumentMismatch(ctx, marked)
	}
	return s.repairRoomMismatch(ctx, marked, read.layout)
}

// logTreeMismatchRepaired logs the one line the repair of a version marked tree_mismatch writes,
// with the version's reference and the way it took (treeMismatchRestated, treeMismatchClosed).
func (s *Service) logTreeMismatchRepaired(ref, way string) {
	s.log().Info("dispatch: block index repaired a version marked tree_mismatch", "version", ref, "way", way)
}

// documentMismatchStatement reads, under the document owner's lock, what the repair of version $2
// of the document $1 decides on (repairDocumentMismatch): whether its row still holds
// tree_mismatch; the version the document's blocks stand at (document_block_versions.version),
// null where no pass has stood them or a pass is owed; whether a pass is owed by either mark;
// whether the document's pending settlement stands (doc_settlements_pending); and the version's
// stored markdown and created_at.
const documentMismatchStatement = `
	select r.tree_mismatch, b.version, b.version is null or b.store_owed_at is not null,
	       exists (select 1 from doc_settlements_pending p where p.artifact_id = r.artifact_id),
	       v.markdown, v.created_at
	from version_renders r
	join artifact_versions v on v.artifact_id = r.artifact_id and v.number = r.number
	left join document_block_versions b on b.artifact_id = r.artifact_id
	where r.artifact_id = $1::uuid and r.number = $2`

// repairDocumentMismatch repairs marked, a version marked tree_mismatch of a document that is its
// own room, in a transaction holding the document owner's lock (lockArtifactOwner). It reads the
// document the server serves (TextWithBlocks), whose blocks lend their ids to the version's, then
// the drain and the count test of the passes (roomHoldsUnstoredUpdate), with no transaction held,
// then, under the lock, the stand it tests (documentMismatchStatement). Where a later version's
// pass has moved the document's blocks past the version it closes the mark (closeTreeMismatch): the
// revision fence refuses a pass at a version older than the one the blocks stand at, so no pass can
// state it again. Where the blocks still stand at the version, no pass is owed, no pending row
// stands and the room holds no update in flight, it restates the version from its stored markdown
// (restatedVersion), and only then owes the document its index (oweDocumentIndex), so the pass,
// which reads the stand after that, wins the fence at the version the blocks stand at: a repair
// that owed first would test no stand, since the fence admits a pass at any version over a null
// one. The pass is the reconciliation's (restateDocumentVersion), in the same transaction, after the
// statement that clears the mark; its last write appends one artifact.indexed on the document's
// issue naming the document, whose owed index it clears, as indexOwedDocument's pass does
// (queueIndexedEvent), so a page that reads the issue's tree reads it again; and it records the
// row's time, its seq and its record's digest and runs the carry of R14 (commitPass). Where neither
// way applies - an update in flight, a pending row, a pass owed, or a stored markdown that does not
// read back as its own bytes - it changes nothing, and the mark stands for a later tick.
func (s *Service) repairDocumentMismatch(ctx context.Context, marked markedVersion) error {
	id, number := marked.version.artifactID, marked.version.number
	live, liveBlocks, err := s.TextWithBlocks(ctx, id)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
		live, liveBlocks = "", nil
	case err != nil:
		return err
	}
	inFlight := s.roomHoldsUnstoredUpdate(id)
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := graphstore.PlanAtCurrentSizes(ctx, tx); err != nil {
		return err
	}
	queued, ledger := queueWrites(ctx, tx)
	owner, _, err := lockArtifactOwner(queued, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var still, owed, pending bool
	var stand *int
	var stored *string
	var versionAt time.Time
	err = tx.QueryRow(queued, documentMismatchStatement, id, number).Scan(&still, &stand, &owed, &pending, &stored, &versionAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the version %s marked tree_mismatch: %w", marked.ref, err)
	}
	switch {
	case !still:
		return nil
	case stand != nil && *stand > number:
		return s.closeTreeMismatch(queued, tx, ledger, marked)
	case inFlight || pending || owed || stand == nil || *stand != number || stored == nil:
		return nil
	}
	indexed, err := indexedBlocks(queued, tx, id)
	if err != nil {
		return err
	}
	tree, markdown, offsets, err := restatedVersion(*stored, live, liveBlocks, indexed)
	if err != nil {
		s.log().Warn("dispatch: block index cannot restate a version marked tree_mismatch: its stored markdown does not read back as its own bytes; the mark stands",
			"version", marked.ref, "error", err)
		return nil
	}
	if err := oweDocumentIndex(queued, tx, id, s.markingRule); err != nil {
		return err
	}
	if err := writeExec(queued, tx, "clear the tree_mismatch mark of "+marked.ref, clearTreeMismatchStatement, id, number); err != nil {
		return err
	}
	if err := s.restateDocumentVersion(queued, tx, owner, id, number, versionAt, markdown, offsetBlocks(offsets, nil), tree); err != nil {
		return err
	}
	if err := s.queueIndexedEvent(queued, tx, owner.IssueKey, []string{id}); err != nil {
		return err
	}
	if err := s.commitPass(ctx, tx, ledger, nil); err != nil {
		return err
	}
	s.logTreeMismatchRepaired(marked.ref, treeMismatchRestated)
	return nil
}

// closeTreeMismatch closes the mark of marked in tx, the repair's transaction under the owner
// lock, whose write phase ledger runs (clearTreeMismatchStatement), and commits.
func (s *Service) closeTreeMismatch(ctx context.Context, tx pgx.Tx, ledger *Ledger, marked markedVersion) error {
	if err := writeExec(ctx, tx, "close the tree_mismatch mark of "+marked.ref, clearTreeMismatchStatement, marked.version.artifactID, marked.version.number); err != nil {
		return err
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.logTreeMismatchRepaired(marked.ref, treeMismatchClosed)
	return nil
}

// roomMismatchStatement reads, under the issue room $1's owner lock, what its repair of version $3
// of its document $2 decides on beside the stands (repairRoomMismatch): the documents the room's
// layout holds, as indexOwedRoom re-reads them; whether that version's row still holds
// tree_mismatch; and whether the room's pending settlement stands, keyed by its tree artifact.
const roomMismatchStatement = `
	select array(select d.artifact_id::text from document_rooms d join artifacts a on a.id = d.artifact_id
	             where d.room = $1::uuid and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) order by 1),
	       coalesce((select r.tree_mismatch from version_renders r where r.artifact_id = $2::uuid and r.number = $3), false),
	       exists (select 1 from doc_settlements_pending p where p.artifact_id = $1::uuid)`

// roomStandsStatement reads, for each document the array $1 names, in its order, the stand its
// room's repair tests (repairRoomMismatch): its ref_key; whether it holds a document_block_versions
// row, the version that row's blocks stand at and whether a pass is owed it by either mark; whether
// it holds any markdown version; the stored markdown and created_at of the version its blocks stand
// at; and whether that version's row holds tree_mismatch.
const roomStandsStatement = `
	select a.ref_key, b.artifact_id is not null, b.version,
	       b.artifact_id is not null and (b.version is null or b.store_owed_at is not null),
	       exists (select 1 from artifact_versions h where h.artifact_id = s.id and h.markdown is not null),
	       v.markdown, v.created_at,
	       coalesce((select r.tree_mismatch from version_renders r where r.artifact_id = s.id and r.number = b.version), false)
	from unnest($1::uuid[]) with ordinality as s (id, position)
	join artifacts a on a.id = s.id
	left join document_block_versions b on b.artifact_id = s.id
	left join artifact_versions v on v.artifact_id = s.id and v.number = b.version
	order by s.position`

// roomStand is one document of an issue room as roomStandsStatement reads it.
type roomStand struct {
	refKey    string
	held      bool
	version   *int
	owed      bool
	versioned bool
	markdown  *string
	at        *time.Time
	marked    bool
}

// repairRoomMismatch repairs marked, a version marked tree_mismatch of a document of the issue
// room marked.room, of layout, over the room whole, in a transaction holding the room's owner lock
// (lockArtifactOwner on its tree artifact), as indexOwedRoom reconciles it. It reads the room the
// server serves (roomTree), each fragment of which lends its blocks' ids to the version's, then the
// drain and the count test of the passes (roomHoldsUnstoredUpdate), with no transaction held, then,
// under the lock, the stand of every document of the room (roomStandsStatement), before it owes any
// of them anything. Where a later version's pass has moved the marked document's blocks past the
// version it closes the mark (closeTreeMismatch). Where those blocks still stand at the version, no
// document of the room is owed a pass, no pending row stands and the room holds no update in
// flight, it restates the room: every fragment from the stored markdown of its document's version
// at its stand - the marked document's the marked version - read back with its blocks' ids
// (restatedVersion), a fragment whose document holds no version as empty, as indexDocumentInRoom
// takes one, and only where every one of those reads back as its own stored bytes; it then owes
// every document of the room its index (oweDocumentIndex), since the room's pass states every
// fragment and the fence admits a pass at the version a document's blocks stand at only while the
// document holds the mark, clears the mark of each document whose version at its stand is marked,
// the marked one's among them, and runs the reconciliation's pass over the room (stateRoom); the
// pass's last write appends one artifact.indexed on the room's issue naming every document of the
// room, its tree artifact among them, each of whose owed index it clears, sorted, as
// indexOwedRoom's pass does (queueIndexedEvent), so a page that reads the issue's tree reads it
// again; and the pass records each row's time, seq and digest and runs the carry of R14
// (commitPass). Where neither way applies, or a stored markdown does not read back as its bytes, it
// changes nothing: it states no block of the room, marks no other version, and the mark stands.
func (s *Service) repairRoomMismatch(ctx context.Context, marked markedVersion, layout roomLayout) error {
	room := marked.room
	documents := layout.documents(room)
	live := make([]string, len(documents))
	liveBlocks := make([][]model.ArtifactBlock, len(documents))
	tree, counts, err := s.roomTree(ctx, room, layout)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
	case err != nil:
		return err
	default:
		for index, part := range layout.parts(tree, counts) {
			if markdown, offsets, err := renderFragment(part); err == nil {
				live[index], liveBlocks[index] = markdown, offsetBlocks(offsets, nil)
			}
		}
	}
	inFlight := s.roomHoldsUnstoredUpdate(room)
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := graphstore.PlanAtCurrentSizes(ctx, tx); err != nil {
		return err
	}
	queued, ledger := queueWrites(ctx, tx)
	owner, _, err := lockArtifactOwner(queued, tx, room)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var held []string
	var still, pending bool
	if err := tx.QueryRow(queued, roomMismatchStatement, room, marked.version.artifactID, marked.version.number).Scan(&held, &still, &pending); err != nil {
		return fmt.Errorf("read the room of the version %s marked tree_mismatch: %w", marked.ref, err)
	}
	at := slices.Index(documents, marked.version.artifactID)
	if !still || at < 0 || !slices.Equal(held, slices.Sorted(slices.Values(documents[1:]))) {
		return nil
	}
	rows, err := tx.Query(queued, roomStandsStatement, documents)
	if err != nil {
		return fmt.Errorf("read the stands of room %s: %w", room, err)
	}
	stands, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (roomStand, error) {
		var stand roomStand
		err := row.Scan(&stand.refKey, &stand.held, &stand.version, &stand.owed, &stand.versioned, &stand.markdown, &stand.at, &stand.marked)
		return stand, err
	})
	if err != nil {
		return fmt.Errorf("read the stands of room %s: %w", room, err)
	}
	if len(stands) != len(documents) {
		return nil
	}
	if version := stands[at].version; version != nil && *version > marked.version.number {
		return s.closeTreeMismatch(queued, tx, ledger, marked)
	}
	if inFlight || pending || stands[at].version == nil || *stands[at].version != marked.version.number {
		return nil
	}
	versions := refs.Versions{}
	parts := make([]*pmdoc.Node, len(documents))
	markdowns := make([]string, len(documents))
	offsets := make([][]pmdoc.BlockOffset, len(documents))
	var restated []markedVersion
	for index, id := range documents {
		stand := stands[index]
		switch {
		case stand.owed, !stand.held && stand.versioned, stand.held && stand.version != nil && *stand.version > 0 && (stand.markdown == nil || stand.at == nil):
			return nil
		case !stand.held || *stand.version == 0:
			parts[index] = &pmdoc.Node{Type: "doc"}
			continue
		}
		number := *stand.version
		versions[id] = refs.Version{Number: number, At: *stand.at}
		if stand.marked {
			restated = append(restated, markedVersion{version: statedVersion{artifactID: id, number: number}, ref: graphstore.VersionID(stand.refKey, number), room: room})
		}
		if *stand.markdown == "" {
			parts[index] = &pmdoc.Node{Type: "doc"}
			continue
		}
		indexed, err := indexedBlocks(queued, tx, id)
		if err != nil {
			return err
		}
		if parts[index], markdowns[index], offsets[index], err = restatedVersion(*stand.markdown, live[index], liveBlocks[index], indexed); err != nil {
			s.log().Warn("dispatch: block index cannot restate a version marked tree_mismatch: a fragment of its issue room does not read back as its own stored bytes; the mark stands",
				"version", marked.ref, "room", room, "fragment", id, "error", err)
			return nil
		}
	}
	for _, id := range documents {
		if err := oweDocumentIndex(queued, tx, id, s.markingRule); err != nil {
			return err
		}
	}
	for _, version := range restated {
		if err := writeExec(queued, tx, "clear the tree_mismatch mark of "+version.ref, clearTreeMismatchStatement, version.version.artifactID, version.version.number); err != nil {
			return err
		}
	}
	if err := s.stateRoom(queued, tx, owner, room, layout, documents, versions, parts, markdowns, offsets); err != nil {
		return err
	}
	if err := s.queueIndexedEvent(queued, tx, owner.IssueKey, slices.Sorted(slices.Values(documents))); err != nil {
		return err
	}
	if err := s.commitPass(ctx, tx, ledger, nil); err != nil {
		return err
	}
	for _, version := range restated {
		s.logTreeMismatchRepaired(version.ref, treeMismatchRestated)
	}
	return nil
}

// errRestatedOtherwise refuses the restate of a version whose stored markdown, read back, renders
// otherwise than its own bytes.
var errRestatedOtherwise = errors.New("docs: the version's stored markdown, read back, renders otherwise than its own bytes")

// blockSpan is a block of a rendering by its type and its range in it, which two parses of one
// markdown give the same block and no two blocks of one rendering share.
type blockSpan struct {
	typ      string
	from, to int
}

// restatedVersion is the tree the repair of a version marked tree_mismatch restates, with its
// rendering and its blocks' ranges in it (R15): stored, the version's stored markdown, read back
// (pmdoc.ParseRendering) and rendered with its blocks' offsets (documentMarkdownWithOffsets), each
// block under the id of the index row or the live block that accounts for it, as
// closedVersionBlocks gives them - live and liveBlocks the document, or the fragment, as the server
// serves it, indexed its index's rows - and every other block under the new id the read-back
// minted. Where stored is a writer's defect its blocks match no row and no live block, and each
// takes a new id. It refuses a markdown that does not read back, and one whose rendering is not its
// own bytes, byte for byte (errRestatedOtherwise).
func restatedVersion(stored, live string, liveBlocks []model.ArtifactBlock, indexed []indexedBlock) (*pmdoc.Node, string, []pmdoc.BlockOffset, error) {
	_, accounted, err := closedVersionBlocks(stored, live, liveBlocks, indexed)
	if err != nil {
		return nil, "", nil, err
	}
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		return nil, "", nil, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return nil, "", nil, err
	}
	if markdown != stored {
		return nil, "", nil, errRestatedOtherwise
	}
	ids := make(map[blockSpan]string, len(accounted))
	for _, block := range accounted {
		ids[blockSpan{typ: block.Type, from: block.From, to: block.To}] = block.ID
	}
	renamed := make(map[string]string, len(accounted))
	for _, offset := range offsets {
		if id, held := ids[blockSpan{typ: offset.Type, from: offset.From, to: offset.To}]; held && id != offset.ID {
			renamed[offset.ID] = id
		}
	}
	if len(renamed) == 0 {
		return tree, markdown, offsets, nil
	}
	renameBlockIDs(tree, renamed)
	if markdown, offsets, err = documentMarkdownWithOffsets(tree); err != nil {
		return nil, "", nil, err
	}
	if markdown != stored {
		return nil, "", nil, errRestatedOtherwise
	}
	return tree, markdown, offsets, nil
}

// renameBlockIDs gives each block of tree whose id renamed names the id it maps it to.
func renameBlockIDs(tree *pmdoc.Node, renamed map[string]string) {
	if id, held := tree.Attrs[pmdoc.BlockIDAttr].(string); held {
		if to, named := renamed[id]; named {
			tree.Attrs[pmdoc.BlockIDAttr] = to
		}
	}
	for _, child := range tree.Children {
		renameBlockIDs(child, renamed)
	}
}
